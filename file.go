package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var (
	errFileTooLarge = errors.New("文件超过大小限制")
	errBadFileName  = errors.New("非法的文件名")
)

type savedFile struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodPost, http.MethodPut) {
		return
	}

	dirParam := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dirParam == "" {
		dirParam = "."
	}
	dir, err := s.resolvePath(dirParam)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "mkdir_failed", err.Error())
		return
	}
	info, err := os.Stat(dir)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}
	if !info.IsDir() {
		writeError(w, http.StatusBadRequest, "bad_path", fmt.Sprintf("%s 不是目录", dir))
		return
	}

	overwrite := queryBool(r, "overwrite", true)
	nameOverride := strings.TrimSpace(r.URL.Query().Get("name"))
	if nameOverride != "" {
		if err := validateName(nameOverride); err != nil {
			writeFileError(w, err)
			return
		}
	}

	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var saved []savedFile

	if mediaType == "multipart/form-data" {
		saved, err = s.receiveMultipart(r, dir, nameOverride, overwrite)
	} else {
		if nameOverride == "" {
			writeError(w, http.StatusBadRequest, "bad_request",
				"非 multipart 上传需要通过 ?name= 指定文件名，或改用 multipart/form-data")
			return
		}
		var sf savedFile
		sf, err = s.saveFile(filepath.Join(dir, nameOverride), r.Body, overwrite, s.maxUpload)
		if err == nil {
			saved = []savedFile{sf}
		}
	}

	if err != nil {
		writeFileError(w, err)
		return
	}
	for _, file := range saved {
		logOperation(r, "upload", file.Path)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dir":   dir,
		"files": saved,
	})
}

func (s *server) receiveMultipart(r *http.Request, dir, nameOverride string, overwrite bool) ([]savedFile, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, fmt.Errorf("解析 multipart 失败: %w", err)
	}

	var saved []savedFile
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return saved, fmt.Errorf("读取上传内容失败: %w", err)
		}

		if part.FileName() == "" {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			continue
		}

		name := part.FileName()
		if nameOverride != "" {
			name = nameOverride
		}
		// 兼容客户端把完整路径（C:\dir\a.txt 或 /tmp/a.txt）当作文件名发送。
		name = strings.ReplaceAll(name, "\\", "/")
		name = path.Base(name)
		if err := validateName(name); err != nil {
			_ = part.Close()
			return saved, err
		}

		sf, saveErr := s.saveFile(filepath.Join(dir, name), part, overwrite, s.maxUpload)
		_ = part.Close()
		if saveErr != nil {
			return saved, saveErr
		}
		saved = append(saved, sf)
	}

	if len(saved) == 0 {
		return nil, errors.New("没有收到文件，multipart 字段名任意，但需要设置 filename")
	}
	return saved, nil
}

// saveFile 先写入同目录的临时文件，成功后再原子改名，避免覆盖时丢数据或暴露半个文件。
func (s *server) saveFile(dst string, src io.Reader, overwrite bool, limit int64) (savedFile, error) {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".winremote-upload-*")
	if err != nil {
		return savedFile{}, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	hash := sha256.New()
	reader := io.Reader(src)
	if limit > 0 {
		reader = io.LimitReader(src, limit+1)
	}
	n, err := io.Copy(io.MultiWriter(tmp, hash), reader)
	if err != nil {
		cleanup()
		return savedFile{}, err
	}
	if limit > 0 && n > limit {
		cleanup()
		return savedFile{}, fmt.Errorf("%w: 单个文件最多 %d 字节", errFileTooLarge, limit)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return savedFile{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return savedFile{}, err
	}
	_ = os.Chmod(tmpName, 0o644)

	if !overwrite {
		if _, err := os.Lstat(dst); err == nil {
			_ = os.Remove(tmpName)
			return savedFile{}, fmt.Errorf("%w: %s", os.ErrExist, dst)
		}
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return savedFile{}, err
	}

	return savedFile{
		Path:   dst,
		Name:   filepath.Base(dst),
		Size:   n,
		SHA256: hex.EncodeToString(hash.Sum(nil)),
	}, nil
}

func validateName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("%w: %q", errBadFileName, name)
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("%w: 不能包含路径分隔符", errBadFileName)
	}
	if strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: 包含 NUL 字符", errBadFileName)
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(name, `<>:"|?*`) {
			return fmt.Errorf("%w: Windows 文件名不能包含 <>:\"|?*", errBadFileName)
		}
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			return fmt.Errorf("%w: Windows 文件名不能以点或空格结尾", errBadFileName)
		}
	}
	return nil
}

func writeFileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errFileTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", err.Error())
	case errors.Is(err, os.ErrExist):
		writeError(w, http.StatusConflict, "file_exists", err.Error())
	case errors.Is(err, errBadFileName):
		writeError(w, http.StatusBadRequest, "bad_name", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "io_error", err.Error())
	}
}

func (s *server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	target, err := s.resolvePath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}

	f, err := os.Open(target)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "stat_failed", err.Error())
		return
	}
	if info.IsDir() {
		writeError(w, http.StatusBadRequest, "is_dir", "目标是目录，请使用 /api/ls 浏览")
		return
	}

	name := info.Name()
	logOperation(r, "download", target)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
}

type fileEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	IsDir   bool      `json:"is_dir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"mod_time"`
	Target  string    `json:"target,omitempty"`
}

func (s *server) handleLS(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodGet, http.MethodHead) {
		return
	}

	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		raw = "."
	}
	dir, err := s.resolvePath(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}
	info, err := os.Stat(dir)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if !info.IsDir() {
		writeError(w, http.StatusBadRequest, "not_dir", fmt.Sprintf("%s 不是目录", dir))
		return
	}

	limit := 1000
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit 必须是正整数")
			return
		}
		if n > 100000 {
			n = 100000
		}
		limit = n
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read_dir_failed", err.Error())
		return
	}
	logOperation(r, "ls", dir)

	files := make([]fileEntry, 0, len(entries))
	for _, entry := range entries {
		if len(files) >= limit {
			break
		}
		full := filepath.Join(dir, entry.Name())
		item := fileEntry{
			Name:  entry.Name(),
			Path:  full,
			IsDir: entry.IsDir(),
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(full); err == nil {
				item.Target = target
			}
		}
		if info, err := entry.Info(); err == nil {
			item.IsDir = info.IsDir()
			item.Size = info.Size()
			item.Mode = info.Mode().String()
			item.ModTime = info.ModTime()
		}
		files = append(files, item)
	}

	parent := filepath.Dir(dir)
	if parent == dir {
		parent = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      dir,
		"parent":    parent,
		"count":     len(files),
		"truncated": len(entries) > len(files),
		"entries":   files,
	})
}

// resolvePath 把相对路径解析到服务进程工作目录下。
func (s *server) resolvePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("path 不能为空")
	}
	p := filepath.FromSlash(raw)
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.workDir, p)
	}
	return filepath.Clean(p), nil
}
