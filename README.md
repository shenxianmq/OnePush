<div align="center">

<img src="docs/assets/icon-fatpup-rounded.png" width="112" height="112" alt="OnePush Icon" />

# OnePush (One)

**零成本、纯自建的 iOS Web Push 分频道通知中心**

单 Go 二进制 + 内嵌 Telegram 风格 PWA 前端 · 直连 `web.push.apple.com` · 无需第三方推送中继与后台常驻

[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![License](https://img.shields.io/badge/License-AGPL--3.0-blue?style=flat-square)](LICENSE)
[![iOS](https://img.shields.io/badge/iOS-16.4%2B%20Web%20Push-000000?style=flat-square&logo=apple&logoColor=white)](#ios-真机启用步骤ios-164)
[![Docker](https://img.shields.io/badge/Docker-Ready-2496ED?style=flat-square&logo=docker&logoColor=white)](#快速部署)

[界面预览](#界面预览) · [核心特性](#核心特性) · [快速部署](#快速部署) · [iOS 启用](#ios-真机启用步骤ios-164) · [推送接入](#推送调用方式) · [环境变量](#环境变量)

</div>

---

## 界面预览

<table>
  <tr>
    <td align="center" width="25%">
      <img src="docs/screenshots/list-light.png" alt="频道列表（浅色）" />
      <br />
      <sub><b>频道列表 · 浅色模式</b></sub>
    </td>
    <td align="center" width="25%">
      <img src="docs/screenshots/chat-light.png" alt="富媒体与验证码（浅色）" />
      <br />
      <sub><b>表格 · 剧透 · 验证码 · 代码</b></sub>
    </td>
    <td align="center" width="25%">
      <img src="docs/screenshots/chat-dark.png" alt="图文卡片（深色）" />
      <br />
      <sub><b>图文卡片 · 深色模式</b></sub>
    </td>
    <td align="center" width="25%">
      <img src="docs/screenshots/settings-dark.png" alt="外观定制与双图标（深色）" />
      <br />
      <sub><b>主题配色 · 双犬图标</b></sub>
    </td>
  </tr>
</table>

<p align="center">
  <img src="docs/assets/icon-fatpup-rounded.png" width="48" height="48" alt="我家胖狗" />
  &nbsp;&nbsp;
  <img src="docs/assets/icon-whitepup-rounded.png" width="48" height="48" alt="珊瑚白犬" />
  <br />
  <sub>内置两套桌面 PWA 图标（我家胖狗 / 珊瑚白犬），可在设置页一键切换并动态同步至主屏幕 Manifest</sub>
</p>

## 核心特性

- **纯自建、零中继成本**：单 Go 二进制内嵌全部前端静态资源，直连 Apple Web Push（`web.push.apple.com`）；iOS 添加至主屏幕后彻底划掉后台也能实时收到锁屏通知与真实未读角标。
- **Telegram 风格分频道体验**：液态胶囊分组条、频道置顶/静音、自定义备注名与头像、左滑快捷操作与长按菜单、原生级侧滑返回手势，桌面端与移动端自适应。
- **富媒体与安全隐私保护**：内置 Markdown 表格、代码块一键复制、`||剧透防窥||`（锁屏通知自动脱敏打码）、4–8 位验证码自动识别与一键复制按钮、多图灯箱及自定义内联操作按钮。
- **独立令牌与身份解耦**：PBKDF2-SHA256 账号体系 + 可随时签发/吊销的外部推送令牌（`one_` 前缀）；支持 `channel_id` 稳定归属与令牌备注名自动路由，客户端改名/换头像不影响任何调用脚本。
- **细腻视觉定制**：支持跟随系统 / 深色 / 浅色三档主题、5 套双主题强调色调色板，以及两套犬系 PWA 桌面图标随心切换。

## 快速部署

### 1. Docker Compose（推荐，通过反向代理挂载到 HTTPS 域名下）

```bash
git clone https://github.com/shenxianmq/OnePush.git
cd OnePush
docker compose up -d --build
```

默认监听 `:8787`，数据持久化在 `./data` 目录。首次启动自动在 `./data/state.json` 生成 VAPID 密钥与默认账号（`admin` / `password`）。

> **提示**：iOS Web Push 强制要求通过有效的 **HTTPS 域名** 访问，请配合 Nginx / Caddy / Cloudflare 等反向代理使用。

### 2. 本地源码运行

```bash
go run .
```

## iOS 真机启用步骤（iOS 16.4+）

1. 通过 **HTTPS 域名** 在 iPhone Safari 打开服务页面；
2. 点击底部分享按钮 → **添加到主屏幕**；
3. 从桌面打开 **One** 图标，使用账号密码登录（首次默认 `admin` / `password`，登录后请立即在设置中修改）；
4. 进入右上角 **设置**，打开 **本机通知推送** 授权即可（此后划掉后台也能实时接收锁屏推送）；
5. 在 **设置 → 推送令牌** 为外部工具生成独立 Push Token（`one_...`）。

## 推送调用方式

### 频道 ID（`channel_id`）归属规则

- **解析优先级**：`channel_id`（推荐） > `channel` > `group`（兼容旧参数） > **已命名推送令牌备注名** > `默认频道`。
- **专属令牌免传频道**：在 **设置 → 推送令牌** 创建带备注名（如 `NAS 备份`）的独立令牌后，推送请求**无需传 `channel_id`**，服务端会自动按令牌备注名归入对应频道；同一令牌下若需区分多个会话，再显式传稳定的 `channel_id`（如 `nas_cron`）。
- **显示名与 ID 解耦**：频道建立后，可在 One 界面随时重命名显示备注、更换头像、分配分组、置顶或静音，均按原 `channel_id` 绑定，**调用方脚本无需改动**。

### 1. GET 快捷推送（适合 iOS 快捷指令 / Webhook）

```bash
# 使用已命名推送令牌（自动按令牌备注名归频道）
curl "https://你的域名/push/<TOKEN>/标题/正文内容"

# 显式指定固定频道 ID（亦兼容 ?channel= 与 ?group=）
curl "https://你的域名/push/<TOKEN>/标题/正文内容?channel_id=nas_cron"
```

### 2. POST JSON 富媒体推送（Markdown / 剧透 / 图片 / 内联按钮）

```bash
curl -X POST "https://你的域名/api/push" \
  -H "Authorization: Bearer <TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "channel_id": "server_ops",
    "title": "核心节点每日巡检",
    "body": "服务状态 **正常**，延迟 `3.8ms`\n维护密钥：||secret-9981||",
    "images": ["https://example.com/cover.png"],
    "buttons": [[
      {"label": "查看面板", "kind": "link", "url": "https://example.com", "primary": true},
      {"label": "复制命令", "kind": "copy", "value": "docker ps"}
    ]]
  }'
```

### 3. 上传本地图片并用于推送

```bash
curl -X POST "https://你的域名/api/upload" \
  -H "Authorization: Bearer <TOKEN>" \
  -H "Content-Type: image/png" \
  --data-binary @cover.png
# 返回 {"url":"/media/..."}，可直接填入推送请求的 images 数组
```

## 环境变量

| 变量名 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `LISTEN_ADDR` | `:8787` | HTTP 服务监听地址 |
| `DATA_DIR` | `./data`（Docker 中为 `/data`） | 状态文件 `state.json` 与上传媒体存储目录 |
| `PUSH_TOKEN` | 留空自动生成 | 可选：指定默认推送令牌（推荐在网页端签发独立 `one_` 令牌） |
| `PUSH_SUBJECT` | `push@simplepush.local` | Apple Web Push VAPID Subject（建议设为你的联系邮箱或域名） |
| `TZ` | `Asia/Shanghai` | 容器时区 |

## 开源协议

本项目基于 [GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE) 开源。
