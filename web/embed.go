// Package webui 把前端静态文件（web/ 目录）内嵌进二进制。
// 之所以单独用一个和文件同目录的包，是因为 go:embed 的匹配路径是相对当前文件所在目录的，
// 放在 cmd/emmcguard 里会找不到位于项目根目录下的 web/ 文件夹。
package webui

import "embed"

//go:embed index.html assets
var Files embed.FS
