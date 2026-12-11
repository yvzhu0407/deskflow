#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"

echo "==> 1. 构建单文件前端 UI (pnpm)"
cd ui
pnpm install --prefer-offline
pnpm run build
cd ..

mkdir -p dist

echo "==> 2. 编译 macOS arm64 原生窗口二进制"
CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o dist/Deskflow-mac-arm64 .

echo "==> 3. 交叉编译 Windows amd64 原生窗口二进制 (无控制台黑框)"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-s -w -H windowsgui" -o dist/deskflow.exe .

ls -lh dist/Deskflow-mac-arm64 dist/deskflow.exe
