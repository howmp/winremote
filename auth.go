package main

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
)

// auth 使用 HTTP Basic 认证保护 /api/* 接口。
func (s *server) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		userOK := ok && secureEqual(user, s.username)
		passOK := ok && secureEqual(pass, s.password)
		if !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="winremote", charset="UTF-8"`)
			writeError(w, http.StatusUnauthorized, "unauthorized",
				"需要 HTTP Basic 认证，请使用 curl -u <用户名>:<密码>（自签名证书需加 -k）")
			return
		}
		next(w, r)
	})
}

func secureEqual(got, want string) bool {
	if got == "" || want == "" || len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// validateUsername 限制用户名为安全字符，避免破坏 Basic 认证头和文档示例。
func validateUsername(name string) error {
	if name == "" {
		return errors.New("用户名不能为空")
	}
	if len(name) > 64 {
		return errors.New("用户名不能超过 64 字节")
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == '@':
		default:
			return fmt.Errorf("用户名 %q 含不支持的字符；仅允许字母、数字和 . _ - @", name)
		}
	}
	return nil
}
