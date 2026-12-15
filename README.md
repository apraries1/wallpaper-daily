# 每日壁纸 · wallpaper-daily

一个直接从目录读取原图的自托管壁纸服务。单个 Go 程序，内置中文管理页，运行时无需数据库、PHP、Node.js 或外部网络。支持 Linux AMD64 和 ARM64。

- 同一时间，所有设备通过固定链接读到同一张图。默认在上海时间每天 00:00 自动换图，无需访问触发。
- 点击「换一张」立即切换，跳过的图算作本轮已展示。手动操作不推迟下次定时切换。
- 本轮所有可用文件都展示过才会进入下一轮。至少有两张可用时，跨轮也避免紧邻重复。
- 直接返回原始字节，保留格式、尺寸和 EXIF。管理页只列文件名，点开才请求原图。无需入库，不生成缩略图或压缩版。
- 支持搜索、指定本轮未展示图片、排除和恢复、查看最近 50 次切换记录。可在设置中修改时间和间隔，或主动重置轮次。

## 用 1Panel 部署

1. 在「文件」中确认**直接放有原图的目录**，也可以选它的上级目录以包含子文件夹。不要选含缩略图或备份副本的上级目录。容器需要读取文件和进入目录的权限，无需写权限。
2. 在「容器 → 编排」新建编排，名称可用 `wallpaper-daily`，选择手动输入。复制下面的内容，替换密码和 `source` 路径。建议在密码管理器生成至少 24 位随机字母数字密码。示例占位密码无法启动。
3. 如果旧服务已占用 18311，先把下面的 `18311` 改为 `18312`。确认可用后再切换反代端口，或停掉旧容器并改回 18311。保留旧图库和旧服务数据。
4. 部署后在 1Panel 中配置 HTTPS 反向代理，目标为 `http://127.0.0.1:18311`，使用试运行端口时同步修改。保留 `Host`，传递 `X-Forwarded-Proto`，关闭整站和图片缓存。示例端口只绑定本机。反代如果在独立的容器网络中，请使用可达的上游地址或共享 Docker 网络。
5. 访问域名根路径，输入管理密码。检查图片总数，点「换一张」并刷新页面。点击「复制每日原图链接」，把它填到壁纸客户端或网站中即可。老客户端可从「设置」复制 PHP 兼容链接。

```yaml
services:
  wallpaper:
    image: ghcr.io/apraries1/wallpaper-daily:latest
    restart: unless-stopped
    ports:
      - "127.0.0.1:18311:8080"
    environment:
      ADMIN_PASSWORD: 'replace-with-a-random-password'
      TZ: Asia/Shanghai
    volumes:
      - type: bind
        source: /opt/wallpaper-daily/images
        target: /images
        read_only: true
        bind:
          create_host_path: false
      - wallpaper_state:/data
    read_only: true
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true
volumes:
  wallpaper_state:
```

### 命令行部署

仓库的 [compose.yaml](compose.yaml) 支持环境变量。在该文件所在目录运行下面的命令。第一次部署前新建 `.env`，保存后妥善保管密码。已有配置请保留。

```dotenv
ADMIN_PASSWORD=replace-with-a-random-password
WALLPAPER_DIR=/opt/wallpaper-daily/images
WEB_PORT=18311
```

```sh
docker compose pull
docker compose up -d
docker compose logs --tail 30
curl -fsS http://127.0.0.1:18311/api/health
```

更新镜像时重复前两条命令，沿用相同的编排名和数据卷。需要固定版本时可将 `latest` 换成 `sha-完整提交哈希`，使用成功发布镜像的提交。

## 文件与轮播规则

| 位置 | 用途 |
| --- | --- |
| `/images` | 既有原图，只读。递归列出 JPG、JPEG、PNG、GIF、WebP、AVIF、BMP，忽略隐藏项及符号链接 |
| `/data/state.json` | 轮次、已展示和排除的文件标识、切换记录、定时设置及自动生成的取图密钥 |
| `/data/uploads` | 后台上传的额外原图，单张最大 64 MiB，同名拒绝覆盖 |
| `/data/trash` | 上传区文件移入后保留，可手动移回上传目录。挂载的旧图库文件只能排除 |

- 只读目录与数据目录必须分开。镜像以 UID/GID `10001:10001` 运行。若出现权限错误，请检查目录的遍历和文件的读取权限。使用默认命名卷保存可写数据，避免给原图目录开放写权限。
- 标识依据来源和相对路径。相同内容放在不同路径会视为不同文件，改名也会产生新标识。选图时检查常见文件头，未完整解码校验。请把重复或损坏的文件移出或排除。只有一张可用图时会继续显示它。
- 添加文件可点「刷新目录」。服务也会定期重新列目录。删除或排除当前图会补选。主动重置会提前结束一轮，保留当前图作为新一轮第一张。
- 定时按本地日历计算。每 N 天切换一次时，首次切换在下一个指定时间再加 N−1 天。停机跨过切换时间，恢复后补换一次。客户端需要重新请求图片才能看到更新。
- 单实例运行，避免多个进程共享同一份状态。备份时保留原图和整个 `/data` 卷。删除卷会丢失进度、密钥、后台上传与回收站文件。

## 取图与管理

| 请求 | 权限和用途 |
| --- | --- |
| `GET /api/daily/image?key=取图密钥` | 返回当前原图，附加 `&download=1` 可下载 |
| `GET /index.php?key=取图密钥` | 与上面相同的兼容入口，无需安装 PHP |
| `GET /api/daily?key=取图密钥` | 返回当前标识、文件名、下次切换时间与接口路径 |
| `POST /api/daily/next` | 仅管理员登录会话可换图，需带 `X-Wallpaper: 1` 请求头 |
| `GET /api/health` | 公开的进程存活检查 |

取图请求也支持 `Authorization: Bearer <密钥>`。服务首次启动时生成取图密钥。若要沿用已有密钥或作废旧链接，可在编排的 `environment` 设置 `API_KEY`，至少 16 字节，须与管理密码不同。移除该变量会恢复自动生成的密钥。管理密码最少 12 字节，重启会注销管理会话。

含密钥的链接可长期读取原图，可能出现在浏览器历史或代理日志中。请使用 HTTPS，避免记录查询参数，不要公开分享私人图库链接。图片中可能包含拍摄位置等元数据。

## 本地开发

使用 Go 1.25 或更新版本，只有标准库依赖。设置环境变量 `ADMIN_PASSWORD` 并创建 `images` 目录后执行以下命令。

```sh
go test ./...
go vet ./...
LISTEN=127.0.0.1:8080 go run .
```

可用 `IMAGE_DIR`、`DATA_DIR`、`LISTEN` 和 `TZ` 设置路径、地址和时区。默认值为 `images`、`data`、`:8080` 和 `Asia/Shanghai`。自动化测试使用临时生成的 PNG 文件，覆盖整轮 762 张不重复、并发跨日、进程重启、定时器、权限和原图字节一致性。
