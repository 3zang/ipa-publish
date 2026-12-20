# IPA 发布器

一个面向 Windows 的轻量 IPA HTTP 发布工具。将 IPA 文件放入指定目录后，程序会自动读取应用名称、版本、Bundle ID 和图标，并在网页中生成安装入口与二维码。

## 功能

- 递归扫描发布目录中的 `.ipa` 文件。
- 读取 `Info.plist`，支持 XML 与二进制 plist。
- 调用 `https://api.palera.in/genPlist` 生成 OTA manifest，`fetchurl` 指向本机 IPA 下载地址。
- 提供 `itms-services://` 安装链接。
- 网页展示应用名称、版本、Bundle ID、最低系统版本和图标。
- 安装按钮可直接调起 iPhone 安装流程。
- 二维码指向应用安装页，使用 iPhone 相机扫码后即可继续安装。
- 发布目录内的所有文件均可通过“文件目录”浏览和下载。
- 支持 IPA Range 下载和手机响应式布局。
- 主题支持“自动 / 白天 / 夜间”循环切换：自动模式跟随 Windows 系统外观，手动选择会保存在浏览器中。
- 常驻 Windows 通知区域：双击托盘图标打开网页，右键菜单提供“开机自启”“重启”和“退出”。
- 双击 EXE 启动后，独占的命令行窗口会在 20 秒后自动隐藏，服务继续在后台运行。
- 单个 EXE，无需安装运行时；前端页面已内嵌。

## 快速开始

1. 将 `IPA发布器.exe`、`config.ini` 和 `ipas` 文件夹放在同一目录。
2. 把需要发布的 `.ipa` 文件放入 `ipas` 文件夹，也可以放入其子目录。
3. 双击 `IPA发布器.exe`。
4. 浏览器会自动打开管理页面，同时通知区域会出现“IPA 发布器”图标；命令行窗口将在 20 秒后自动隐藏，双击托盘图标可再次打开网页。
5. 确保 iPhone 与电脑连接同一个 Wi-Fi，然后使用页面显示的局域网地址访问。
6. 点按“安装”，或点按“二维码”后使用 iPhone 相机扫码。

程序启动时会扫描一次 IPA；之后可在网页上点击“重新扫描”加载新增或更新的文件。

## 配置

配置文件为 `config.ini`，默认与 EXE 位于同一目录：

```ini
[server]
directory = ipas
port = 8080
bind = 0.0.0.0
open_browser = true
public_url =
```

| 配置项 | 说明 |
| --- | --- |
| `directory` | 发布目录。相对路径以 `config.ini` 所在目录为基准，也可填写绝对路径。目录不存在时会自动创建。 |
| `port` | HTTP 监听端口，范围为 `1-65535`。默认 `8080`。 |
| `bind` | 监听地址。`0.0.0.0` 允许局域网访问；`127.0.0.1` 仅允许本机访问。 |
| `open_browser` | 是否在启动后自动打开浏览器，可填 `true` 或 `false`。 |
| `public_url` | 可选。通过 HTTPS 反向代理发布时填写外部地址，例如 `https://ipa.example.com`。填写后 `fetchurl`、安装页、安装链接和二维码中的本机地址都会使用该地址。 |

修改配置后需要重启程序。可右键点击通知区域图标，选择“重启”；这里重启的是 IPA 发布器进程，不会重启电脑。

## OTA manifest 生成方式

安装按钮使用以下链接格式：

```text
itms-services://?action=download-manifest&url=<URL 编码后的 genPlist 地址>
```

`genPlist` 地址由程序根据 IPA 元数据拼接：

```text
https://api.palera.in/genPlist?bundleid=<Bundle ID>&name=<应用名称>&version=<版本>&fetchurl=<本机 IPA 下载地址>
```

其中：

- `bundleid`：IPA 的 `CFBundleIdentifier`。
- `name`：应用显示名称。
- `version`：`CFBundleShortVersionString`。
- `fetchurl`：本机发布的 IPA 地址，例如 `http://192.168.1.20:8080/ipa/<id>.ipa`。

`api.palera.in` 返回的 plist 会使用 `fetchurl` 从本机下载 IPA。因此 iPhone 必须同时能够访问 `api.palera.in` 和本机发布地址。

## 命令行参数

```text
IPA发布器.exe -config <配置文件路径>
IPA发布器.exe -autostart
IPA发布器.exe -version
```

- `-config`：使用指定位置的 `config.ini`。
- `-autostart`：由开机自启或托盘“重启”调用，启动服务时不自动打开浏览器。
- `-version`：显示版本号。

## 通知区域与开机自启

- 程序启动后会保留通知区域图标，双击图标打开当前发布页面。
- 右键菜单包含“开机自启”“重启”和“退出”；已开启开机自启时，“开机自启”前会显示勾选。
- 开机自启写入当前用户的注册表：
  `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
  值名为 `IPAPublisher`。
- 自启命令会同时带上 `-config <配置文件绝对路径> -autostart`，因此使用自定义配置文件时也能正确启动。
- 开机自启或托盘“重启”启动的实例不会自动打开浏览器，避免登录 Windows 时弹出页面。
- 可右键点击通知区域图标并选择“退出”，也可关闭启动它的控制台窗口或按 `Ctrl+C`。

## 局域网访问与防火墙

1. 使用 `ipconfig` 查看电脑的局域网 IPv4 地址，例如 `192.168.1.20`。
2. 在 iPhone Safari 中打开 `http://192.168.1.20:8080`。
3. 如果无法访问，请确认 Windows 防火墙允许该程序或 TCP 端口入站。
4. 如果电脑有多个网卡，请选择与 iPhone 所在 Wi-Fi 同一网段的地址。
5. 部分路由器开启了“AP 隔离”，会导致同一 Wi-Fi 下的设备无法互相访问，需要在路由器中关闭此功能。

建议使用 Safari 打开安装页。微信、QQ 等内置浏览器可能无法正确调起系统 OTA 安装流程。

## 安装与签名

- 本工具不会修改、重签名或绕过 IPA 的代码签名。
- IPA 必须具有设备认可的签名，例如企业证书、开发证书或 Ad Hoc 描述文件。
- 使用企业证书或开发证书的应用，首次打开时可能需要在 iPhone 的“设置 > 通用 > VPN 与设备管理”中信任对应证书。
- 如果应用安装失败，请检查 Bundle ID、版本号、签名证书、描述文件设备 UDID 和 iOS 版本兼容性。
- OTA 安装要求 iPhone 能访问 `api.palera.in` 以及 `fetchurl` 指向的本机 IPA 地址。正式外网发布建议使用 HTTPS 并配置 `public_url`。

## 安全说明

- 本工具没有登录或访问控制。
- 发布目录内的所有文件都会通过 `/files/` 对外提供下载。
- 请只在可信局域网内运行，不要将发布目录指向包含隐私文件、配置或密钥的目录。
- OTA manifest 由第三方 `api.palera.in` 生成，会向其传递 Bundle ID、应用名称、版本和本机 IPA 下载地址。
- 如需公网访问，请在前面增加 HTTPS 反向代理和身份认证，并设置 `public_url`。
- 不建议直接暴露 Windows 电脑的 HTTP 端口到互联网。

## 目录结构

```text
.github/
  workflows/
    release.yml
README.md
IPA发布器.exe
config.ini
source-code/
  *.go
  go.mod
  go.sum
  web/
  ipas/
    YourApp.ipa
    OtherApp.ipa
```

## 常见问题

### iPhone 打开页面后无法安装

- 确认使用 Safari 打开。
- 确认页面中的访问地址是电脑的局域网 IP，而不是 `127.0.0.1`。
- 确认 IPA 签名有效，描述文件包含当前设备。
- 检查防火墙和路由器 AP 隔离设置。

### 安装时提示无法连接

- 确认 iPhone 能打开 `https://api.palera.in`。
- 确认 `fetchurl` 中的电脑局域网 IP、端口和路径可以从 iPhone 访问。
- 检查 Windows 防火墙是否允许该端口入站。

### 二维码扫码后只打开网页

这是预期行为。二维码会打开该应用的安装页，在 iPhone 上再点按“安装到 iPhone”，系统才会调起 OTA 安装。

### 修改了 IPA 但网页仍显示旧信息

点击页面中的“重新扫描”。程序会根据文件大小和修改时间刷新解析缓存。

### 端口被占用

修改 `config.ini` 中的 `port`，然后重启程序。可用以下命令检查端口占用：

```powershell
Get-NetTCPConnection -LocalPort 8080
```

## GitHub Actions 自动发布

推送到 `main`、手动运行工作流或推送 `v*` 标签时，GitHub Actions 会构建以下 Linux 可执行文件：

- `ipa-publish-linux-arm`
- `ipa-publish-linux-arm64`
- `ipa-publish-linux-amd64`

推送 `v*` 标签（例如 `v1.1.2`）时，三个文件会自动附加到对应的 GitHub Release；普通构建产物可在 Actions 运行记录中下载。

Linux 版本提供 HTTP 发布服务；Windows 托盘图标、开机自启和控制台自动隐藏仅适用于 Windows。

## 版本

当前版本：`1.1.2`
