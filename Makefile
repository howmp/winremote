GO ?= go
VERSION ?= 0.5.0
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN_DIR := bin

ifeq ($(OS),Windows_NT)
EXE := .exe
# Windows 下默认编译 32 位，兼容 32/64 位 Windows。
BUILD_ENV := GOOS=windows GOARCH=386
else
BUILD_ENV :=
endif

.PHONY: all build windows windows-amd64 linux linux-arm64 darwin test vet fmt clean

all: build

build:
	$(BUILD_ENV) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/winremote$(EXE) .

windows:
	GOOS=windows GOARCH=386 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/winremote_windows_386.exe .

windows-amd64:
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/winremote_windows_amd64.exe .

linux:
	GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/winremote_linux_amd64 .

linux-arm64:
	GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/winremote_linux_arm64 .

darwin:
	GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/winremote_darwin_arm64 .

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w *.go

clean:
	rm -rf $(BIN_DIR)
