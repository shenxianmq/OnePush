# OnePush（One）

零成本、纯自建的 iOS Web Push 分频道通知中心（单 Go 二进制 + 内嵌 Telegram 风格 PWA 前端，直连 `web.push.apple.com`，无任何第三方推送中继）。

## 快速启动

### 本地运行
```bash
go run .
# 默认监听 :8787，首次启动自动在 ./data/state.json 生成 VAPID 密钥与默认账号（admin / password）
```

### Docker 部署（推荐通过反向代理挂载到 HTTPS 域名下）
```bash
docker compose up -d --build
```

## iOS 真机启用步骤（iOS 16.4+）
1. 通过 **HTTPS 域名** 在 iPhone Safari 打开服务页面；
2. 点击底部分享按钮 → **添加到主屏幕**；
3. 从桌面打开 **One** 图标，使用账号密码登录（首次默认 `admin` / `password`，登录后请在设置修改）；
4. 进入右上角设置打开 **本机通知推送** 授权即可（此后彻底划掉后台也能实时收到锁屏通知）；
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

### 2. POST JSON 富媒体推送
```bash
curl -X POST "https://你的域名/api/push" \
  -H "Authorization: Bearer <TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"channel_id":"nas_cron","title":"任务完成","body":"备份已结束","url":"https://example.com"}'
```

## 开源协议

本项目基于 [GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE) 开源。
