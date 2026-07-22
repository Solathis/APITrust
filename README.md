# APITrust

APITrust 是一个单实例 Go HTTP 反向代理。它用账户和密钥认证调用方，按账户授权静态配置的上游，并为每个 `(account, proxy)` 组合持久化固定窗口的客户端 IP 锁。请求不能指定上游地址，因此不能绕过静态代理清单。

## 快速开始：Docker Compose

APITrust 镜像发布到 `ghcr.io/solathis/apitrust`，支持 `linux/amd64` 和 `linux/arm64`。

```bash
cp config.docker.example.yaml config.yaml
cp docker-compose.example.yaml docker-compose.yaml
mkdir -p data
sudo chown 10001:10001 data
docker compose up -d
curl -i http://127.0.0.1:38080/healthz
```

启动前必须修改 `config.yaml` 中的账户密钥和上游地址。Compose 将配置只读挂载到 `/etc/apitrust/config.yaml`，将状态目录挂载到 `/var/lib/apitrust`。不要将真实的 `config.yaml` 提交到版本库。

直接使用 Docker：

```bash
docker run -d --name apitrust \
  --restart unless-stopped \
  -p 38080:8080 \
  --read-only \
  --cap-drop ALL \
  --security-opt no-new-privileges \
  -v "$PWD/config.yaml:/etc/apitrust/config.yaml:ro" \
  -v "$PWD/data:/var/lib/apitrust" \
  ghcr.io/solathis/apitrust:latest
```

Windows PowerShell：

```powershell
Copy-Item config.docker.example.yaml config.yaml
New-Item -ItemType Directory -Force data
docker run -d --name apitrust `
  --restart unless-stopped `
  -p 38080:8080 `
  --read-only `
  --cap-drop ALL `
  --security-opt no-new-privileges `
  -v "${PWD}/config.yaml:/etc/apitrust/config.yaml:ro" `
  -v "${PWD}/data:/var/lib/apitrust" `
  ghcr.io/solathis/apitrust:latest
```

容器以 UID/GID `10001` 的非 root 用户运行。Linux bind mount 的 `data` 目录必须允许该 UID 写入；上例通过 `chown` 设置权限。容器内配置必须使用 `listen: ":8080"` 和可写的 `state_file: "/var/lib/apitrust/state.json"`。一个状态目录只能由一个 APITrust 容器写入，不能通过共享同一目录扩容。

## IP 锁语义

锁键是 `(account ID, proxy ID)`，不是账户、代理或 IP 单独一项。不同账户可使用同一代理；同一账户访问不同代理也有各自的锁。

`lock_duration` 是固定、非滑动窗口：

- `10:00`，IP `203.0.113.10` 首次访问 `alice/example`：写入截止时间 `10:30` 并放行。
- `10:20`，同一 IP 再次访问：放行，但截止时间仍为 `10:30`，不会续期。
- `10:25`，IP `203.0.113.11` 访问：返回 `403 ip_locked`，`retry_after_seconds` 是剩余时间向上取整后的秒数。
- `10:30`，原 IP 再次访问：仍然放行且不会续期，记录仍保留原截止时间。
- `10:31`，不同 IP `203.0.113.11` 访问：重新绑定并将截止时间设为 `11:01`。

同一 IP 在窗口过期后继续访问不会产生新窗口。只有不同 IP 在窗口到期后成功重绑定，才会写入新截止时间。并发的首次绑定或到期重绑定是一个原子操作，竞争 IP 中只能有一个获准。

## 要求与构建

- Go `1.24`，以 `go.mod` 为准。
- 可访问所配置上游的网络环境。
- 生产环境必须通过 HTTPS 暴露 APITrust，参见“安全部署”。APITrust 本身只提供 HTTP 服务，不管理 TLS 证书。

构建并明确指定输出文件：

```bash
go build -o apitrust ./cmd/apitrust
```

PowerShell：

```powershell
go build -o apitrust.exe ./cmd/apitrust
Copy-Item config.example.yaml config.yaml
# 编辑 config.yaml，设置账户 secret、授权代理和上游地址。
```

Bash：

```bash
go build -o apitrust ./cmd/apitrust
cp config.example.yaml config.yaml
# 编辑 config.yaml，设置账户 secret、授权代理和上游地址。
```

复制配置后，编辑 `config.yaml` 中的监听地址、账户明文密钥、授权代理和真实上游。`config.yaml` 是敏感文件；不要把本地配置、密钥或状态文件提交到版本库，并应限制服务账户以外的读取权限。

## 配置

完整示例见 `config.example.yaml`：

```yaml
version: 1

server:
  listen: ":8080"
  proxy_prefix: "/proxy/"
  state_file: "data/state.json"
  lock_duration: "30m"
  max_body_bytes: 10485760
  max_concurrent_requests: 32
  upstream_timeout: "60s"
  response_header_timeout: "15s"
  shutdown_timeout: "10s"
  parameters:
    account: "account"
    secret: "secret"
    proxy: "proxy"
  trusted_proxies:
    - "127.0.0.1/32"

accounts:
  - id: "test"
    secret: "replace-with-a-strong-secret"
    allowed_proxies: ["ocr"]

proxies:
  - id: "ocr"
    base_url: "http://192.168.1.120:8080"
    enabled: true
    headers: {}
```

字段说明：

| 字段 | 含义 |
| --- | --- |
| `version` | 配置格式版本，当前必须为 `1`。 |
| `server.listen` | HTTP 监听地址，默认 `:8080`。 |
| `server.proxy_prefix` | 代理路由前缀，必须是以 `/` 开始和结束的规范路径，默认 `/proxy/`。 |
| `server.state_file` | v1 JSON 状态文件路径，默认 `data/state.json`。 |
| `server.lock_duration` | 固定 IP 锁窗口，Go duration 格式，默认 `30m`。 |
| `server.max_body_bytes` | 请求体最大字节数，默认 `10485760`；超限返回 `413`。 |
| `server.max_concurrent_requests` | 全进程同时代理的请求上限，默认 `32`；无空位时返回 `503`。 |
| `server.upstream_timeout` | 单次上游请求总时限，默认 `60s`。 |
| `server.response_header_timeout` | 等待上游响应头的时限，默认 `15s`。 |
| `server.shutdown_timeout` | 收到终止信号后等待在途请求的时限，默认 `10s`。 |
| `server.parameters.account` | 账户查询参数名，默认 `account`。 |
| `server.parameters.secret` | 密钥查询参数名，默认 `secret`。 |
| `server.parameters.proxy` | 代理 ID 查询参数名，默认 `proxy`；三个参数名必须互不相同。 |
| `server.trusted_proxies` | APITrust 直接连接的可信反向代理 CIDR 列表；可省略。 |
| `accounts[].id` | 唯一、非空的账户 ID。 |
| `accounts[].secret` | 账户明文密钥，必须非空；配置文件必须按敏感文件保护。 |
| `accounts[].allowed_proxies` | 此账户可使用的代理 ID 列表。 |
| `proxies[].id` | 唯一、非空的代理 ID。 |
| `proxies[].base_url` | 静态上游 `http` 或 `https` URL，可包含基础路径和普通查询参数，但不能含用户信息或 fragment。 |
| `proxies[].enabled` | 运维手动开关，bool，默认 `true`。`false` 时 `/ocr/apistatus` 返回 `available:false`；不会拦截代理转发本身，只影响状态端点的报告。 |
| `proxies[].headers` | 发往上游的固定请求头；值可以是 YAML 字面文本，也可以在字面文本中包含 `${ENV_NAME}` 插值。固定值在客户端头之后应用，因此同名固定值优先。 |

账户密钥只从 `accounts[].secret` 读取，不进行环境变量插值。`${ENV_NAME}` 插值只发生在 `proxies[].headers` 的值中，且可与字面前后缀组合，例如 `Bearer ${UPSTREAM_API_KEY}`。固定头也可完全使用 YAML 字面值。由于 YAML 包含账户明文密钥，并可能包含固定凭据或其他敏感头值，必须始终将配置文件作为敏感文件保护。其他 YAML 字段不会插值。任何固定头引用的变量缺失或为空都会使启动失败。未知字段、无效版本、重复 ID、未知授权代理、无效 CIDR、时长、限制、前缀或 URL 也会在监听前使启动失败。

固定头名称必须是合法 HTTP token，值不能包含非法控制字符；按大小写不敏感比较的重复头会使启动失败。`Host`、hop-by-hop 头（如 `Connection`、`Keep-Alive`、`TE`、`Trailer`、`Transfer-Encoding`、`Upgrade`、`Proxy-Authenticate`、`Proxy-Authorization`、`Proxy-Connection`）以及 APITrust 管理的 `Forwarded`、`X-Real-IP` 和整个 `X-Forwarded-*` 头族均禁止配置。

客户端发送的 `Authorization` 默认转发给上游；如果 `proxies[].headers` 配置了固定 `Authorization`，固定值会覆盖客户端值。

## 启动和调用

```powershell
.\apitrust.exe -config config.yaml
```

```bash
./apitrust -config config.yaml
```

不指定 `-config` 时读取 `config.yaml`。配置、状态和固定头引用的环境变量全部在启动时读取；不支持热重载，修改后必须正常停止并重启。

健康检查：

```bash
curl -i http://127.0.0.1:8080/healthz
```

仅精确的 `GET /healthz` 返回 `200` 和 `ok`。它表示进程已完成启动并正在响应，不会探测上游，也不代表上游、外部网络或凭据可用。

### 代理可用性状态

```
GET /{proxy_id}/apistatus?account=<ACCOUNT>&secret=<ACCOUNT_SECRET>
```

返回某个代理的运维开关状态。响应为 JSON：

```json
{"proxy":"ocr","available":true}
```

该端点复用与代理转发请求相同的认证、`allowed_proxies` 授权和 IP 锁链：调用方必须提供与该 proxy 配对的账户和密钥，账户必须被授权使用该 proxy ID，且必须通过该 `(account, proxy)` 的 IP 锁。未认证、未授权或 IP 锁冲突分别返回 `401`、`403`、`403 ip_locked`，与代理转发端点的语义一致。账户未获授权的 proxy ID 返回 `403`，不会泄露其可用性。

`available` 的值只反映配置文件中 `proxies[].enabled` 的静态 bool，由服务端权威产出，请求侧没有任何字段能改变它。该值不代表上游实时可用性。`enabled` 为 `true`（默认）时 `available` 为 `true`；为 `false` 时 `available` 为 `false`。修改 `enabled` 需要编辑配置并重启。

`proxy` 控制参数不应出现在该端点的查询字符串中；出现会被拒绝为 `400 bad_request`，因为 proxy ID 已经由路径段确定。

调用示例（密钥不应进入 shell 历史，参见上文安全输入方式）：

```bash
curl 'http://127.0.0.1:38080/ocr/apistatus?account=test&secret=<ACCOUNT_SECRET>'
```

### OCR 调用示例

以下示例假设账户和代理均为 `test`/`ocr`，监听端口为 `38080`。实际密钥不要写入 shell 历史；生产环境应使用受控客户端并对查询参数日志脱敏。

JSON 上游接口：

```bash
curl 'http://127.0.0.1:38080/proxy/ocr?account=test&secret=<ACCOUNT_SECRET>&proxy=ocr' \
  -H 'Content-Type: application/json' \
  --data-raw '{"image":"data:image/jpeg;base64,...","token":"<OCR_TOKEN>"}'
```

若上游 OCR 要求 multipart 表单，必须使用 form-data；APITrust 会透明保留 multipart body 和 boundary：

```bash
curl 'http://127.0.0.1:38080/proxy/ocr?account=test&secret=<ACCOUNT_SECRET>&proxy=ocr' \
  --form-string 'image=data:image/jpeg;base64,...' \
  --form-string 'token=<OCR_TOKEN>'
```

上传文件：

```bash
curl 'http://127.0.0.1:38080/proxy/ocr?account=test&secret=<ACCOUNT_SECRET>&proxy=ocr' \
  --form 'file=@./image.jpg' \
  --form-string 'token=<OCR_TOKEN>'
```

不要手动设置 multipart 的 `Content-Type`；curl/Apifox 必须生成包含 boundary 的请求头。使用 `curl --location` 跟随 `302` 时不要额外指定 `--request POST`，否则 curl 可能在跳转后继续 POST 并造成上游重定向循环。

以下 URL 只展示请求结构，其中 `<ACCOUNT>`、`<ACCOUNT_SECRET>` 和 `<PROXY_ID>` 都是故意无效的占位符：

```text
GET https://proxy.example.com/proxy/models?account=<ACCOUNT>&secret=<ACCOUNT_SECRET>&proxy=<PROXY_ID>&limit=10
POST https://proxy.example.com/proxy/chat/completions?account=<ACCOUNT>&secret=<ACCOUNT_SECRET>&proxy=<PROXY_ID>&stream=true
```

**绝不要在上述 URL、命令行或脚本参数中直接用真实密钥替换占位符。** 这样做会把密钥写入 shell history，并可能通过进程参数暴露。实际调用应交互读取密钥、分别 URI 编码控制参数，并通过 curl config 的标准输入传递完整 URL，使真实密钥不出现在命令历史或 curl argv 中。

Bash 安全输入 GET 示例：

```bash
urlencode() {
  local LC_ALL=C input=$1 output= char hex i
  for ((i = 0; i < ${#input}; i++)); do
    char=${input:i:1}
    case $char in
      [a-zA-Z0-9.~_-]) output+=$char ;;
      *) printf -v hex '%%%02X' "'$char"; output+=$hex ;;
    esac
  done
  REPLY=$output
}

read -r -p 'Account: ' account
read -r -p 'Proxy ID: ' proxy_id
read -r -s -p 'Account secret: ' account_secret; printf '\n'
urlencode "$account"; account_q=$REPLY
urlencode "$account_secret"; secret_q=$REPLY
urlencode "$proxy_id"; proxy_q=$REPLY
printf 'url = "https://proxy.example.com/proxy/models?account=%s&secret=%s&proxy=%s&limit=10"\nrequest = "GET"\n' \
  "$account_q" "$secret_q" "$proxy_q" | curl --config -
unset account_secret secret_q REPLY
```

PowerShell 安全输入 POST 示例：

```powershell
$account = Read-Host 'Account'
$proxyId = Read-Host 'Proxy ID'
$secureSecret = Read-Host 'Account secret' -AsSecureString
$bstr = [IntPtr]::Zero
$plainSecret = $null
$url = $null
try {
    $bstr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secureSecret)
    $plainSecret = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($bstr)
    $accountQ = [Uri]::EscapeDataString($account)
    $secretQ = [Uri]::EscapeDataString($plainSecret)
    $proxyQ = [Uri]::EscapeDataString($proxyId)
    $url = "https://proxy.example.com/proxy/chat/completions?account=$accountQ&secret=$secretQ&proxy=$proxyQ&stream=true"
    @(
        "url = `"$url`""
        'request = "POST"'
        'header = "Content-Type: application/json"'
        'data = "{\"model\":\"example\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}"'
    ) | & curl.exe --config -
} finally {
    if ($bstr -ne [IntPtr]::Zero) {
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($bstr)
    }
    $plainSecret = $null
    $url = $null
    $secretQ = $null
    $secureSecret.Dispose()
}
```

这些方式避免真实密钥进入交互命令历史和 curl 的进程参数，但不是完整的本地保密保证：密钥和编码后的 URL 在调用期间仍会存在于调用方及 curl 的进程内存中，也可能被终端录制、调试器、恶意本机工具或外部网络设施观察。仍须遵循“安全部署”中的 HTTPS、日志脱敏和主机访问控制要求。

若 `base_url` 是 `https://api.example.com/v1`，请求路径 `/proxy/chat/completions` 会组成上游路径 `/v1/chat/completions`。`proxy_prefix` 会被移除，基础路径与剩余路径都会保留，转义路径保持其语义。配置的三个控制参数无论采用默认名还是自定义名，所有出现项都会在转发前移除；其他查询参数以及 `base_url` 中的非控制参数会保留。控制参数缺失、为空或重复均返回 `400`。

上游返回相对 `Location` 或指向同一配置上游的绝对 `Location` 时，APITrust 会将其改写到 `proxy_prefix` 下，并加入当前请求唯一的账户、密钥和代理控制参数，使客户端跟随重定向时仍经过 APITrust。指向其他源的重定向保持原样，绝不会附加 APITrust 凭据。若 `base_url` 带基础路径，则只有仍位于该基础路径内的重定向才能无歧义改写；超出基础路径的同源重定向保持原样。重写后的 URL 包含账户密钥，仍须按“安全部署”要求对客户端历史、Referer 和每层日志进行保护。

上游 `Set-Cookie` 中的 `Domain` 会被移除，能在配置的 `base_url` 基础路径内无损表示的绝对 `Path` 会映射到 `proxy_prefix` 下；`Secure`、`HttpOnly`、`SameSite`、`Max-Age` 和 `Expires` 等属性保留。越过非根基础路径、无法解析或包含未知/无效属性的 Cookie 整体原样返回。APITrust 不改写 HTML、JavaScript、JSON 或其他响应体中的 URL。

## 错误响应

由 APITrust handler 生成的错误使用 `Content-Type: application/json`，例如：

```json
{
  "code": "ip_locked",
  "message": "client IP is locked",
  "retry_after_seconds": 125
}
```

IP 冲突还会返回 `Retry-After` 响应头。

该表只描述请求进入 APITrust handler 后由其生成的错误。Go `net/http` 在 handler 之前拒绝畸形请求、超大请求头等情况时，响应格式可能不是 JSON；APITrust 也会原样转发上游实际返回的状态和响应体，它们不遵循此错误表。

| 状态 | 典型 `code` | 含义 |
| --- | --- | --- |
| `400` | `bad_request`, `invalid_client_ip` | 路径、控制参数、请求体读取或可信转发信息无效。 |
| `401` | `unauthorized` | 未知账户或密钥错误；二者使用相同响应。 |
| `403` | `forbidden`, `ip_locked` | 账户未获代理授权，或锁窗口内 IP 冲突。 |
| `404` | `not_found` | 路由不存在，或认证后指定了未知代理。 |
| `405` | `method_not_allowed` | 对 `/healthz` 使用了非 GET 方法。 |
| `413` | `body_too_large` | 请求体超过 `max_body_bytes`。 |
| `500` | `internal_error` | 状态持久化失败等内部错误；不会暴露路径和底层错误。 |
| `502` | `bad_gateway` | 上游连接或协议失败。 |
| `503` | `service_unavailable` | `max_concurrent_requests` 已耗尽；请求体不被读取、锁状态不改变、上游不被调用。 |
| `504` | `gateway_timeout` | 在响应头提交前发生上游超时。 |

响应开始流式传输后若 `upstream_timeout` 到期，APITrust 会终止流。HTTP 状态此时已经提交，不能改写为 `504`；客户端必须把短响应或读取错误视为整个请求失败，不能把已收到的 `200` 当作完整成功。

## 可信代理与客户端 IP

默认以直接 TCP peer IP 为准，并忽略其提供的 `Forwarded`、`X-Forwarded-For` 和 `X-Real-IP`。只有直接 peer 位于 `trusted_proxies` 时，APITrust 才读取转发链：优先解析 `Forwarded`，否则解析 `X-Forwarded-For`，从右向左越过可信 hop，选择第一个不可信地址；如果链中所有地址都可信，则选择最左侧声明的地址。没有链时才用 `X-Real-IP`。可信 peer 提供的格式错误地址会被拒绝，而不是猜测。IPv4、IPv6、端口和 IPv4-mapped IPv6 会规范化后比较。

仅信任实际由你运营、且网络边界保证请求必经的反向代理地址。例如 APITrust 与 Nginx 同机时：

```nginx
server {
    listen 443 ssl;
    server_name proxy.example.com;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
    }
}
```

对应配置只加入 `127.0.0.1/32`，并让 APITrust 仅监听回环地址。不要为方便而加入 `0.0.0.0/0`、`::/0`、整个云内网或其他宽泛 CIDR，否则可达该监听端口的主机可能伪造客户端 IP。若 APITrust 直接面向客户端，应省略 `trusted_proxies`，让 direct peer 规则生效。

APITrust 发往上游时会清除收到的 `Forwarded`、`X-Real-IP` 和整个 `X-Forwarded-*` 头族，再根据已解析的规范客户端 IP 生成 `X-Forwarded-For`，并根据 Nginx 到 APITrust 这一直接请求生成 `X-Forwarded-Proto`。上述 Nginx 示例通过 HTTP 连接 APITrust，因此发往最终上游的值是 `http`，不是浏览器到 Nginx 的原始 `https`；不要依赖 APITrust 保留原始客户端 scheme。

## 安全部署

生产环境必须使用 HTTPS，可由受信任的 Nginx、负载均衡器或 ingress 终止 TLS。APITrust 不提供证书管理或内置 TLS 配置。

账户密钥位于查询字符串中。即使 APITrust 自身从不记录原始查询，密钥仍可能在请求到达应用之前出现在浏览器地址栏和历史、客户端诊断、Nginx/ingress access log、负载均衡器、CDN 和安全设备日志中。必须在每一层将配置的密钥参数做查询值脱敏，或完全禁用查询字符串日志；仅依赖 APITrust 日志脱敏不够。优先使用不会保存历史的客户端，并限制这些外部日志的读取和保留期限。

限制配置文件、进程环境和状态目录的读取权限。账户密钥以明文保存在 YAML 中；固定上游头可以使用环境变量插值，也可以直接写成 YAML 字面值。二者都不会写入状态 JSON，但 YAML 必须作为承载密钥的敏感文件保护。

## 状态、备份与恢复

`state_file` 是格式版本 `1` 的 JSON 文档，是运行时绑定的唯一持久化事实来源。APITrust 通过同目录临时文件、flush 和原子替换更新它。文件不存在表示空状态；畸形内容、未知字段或未来版本会使启动失败并保持 fail closed，不会静默清锁。

只允许一个 APITrust 进程拥有一个状态文件。不能让多个进程、容器或副本并发读写同一个 JSON 文件，包括共享网络文件系统。需要多实例时，必须迁移到支持跨实例原子操作的共享状态存储；不能通过共享此文件模拟高可用，否则会发生锁丢失或状态覆盖。

运维规则：

- 不要在进程运行时编辑、替换、恢复或复制状态文件作为一致性备份；先正常停止进程。
- 备份时停止进程，复制状态文件及其版本信息，校验备份可读，然后再启动。
- 恢复时停止进程，保留当前文件的独立副本，将同为 v1 且完整的备份放回配置路径，再启动并检查健康与日志。
- 删除状态文件会清除所有锁，只能作为明确授权的破坏性操作，不能作为普通故障恢复手段。
- Unix 上程序以 best effort 用 `0700` 创建状态目录、用 `0600` 创建状态文件；预先存在的父目录权限和部署 umask/文件系统仍需运维核查。
- Windows 不依赖 POSIX mode 提供隔离；必须用 NTFS ACL 仅授予服务账户和必要管理员访问。其他平台也应验证实际 ACL/权限，而不是只看配置。

## 运行行为与日志

- 请求头读取超时为 10 秒，单个请求头块上限为 1 MiB，空闲连接超时为 120 秒；`upstream_timeout` 同时限定入站请求读取和完整上游调度，`response_header_timeout` 单独限制上游响应头等待。
- `max_body_bytes` 限制请求体；APITrust 在绑定 IP 前读取并验证请求体，因此超限请求不会产生绑定。
- `max_concurrent_requests` 是进程级代理调度预算，在认证和授权后、读取请求体和绑定 IP 前获取。完成、失败或超时后都会释放容量。
- 收到 `SIGINT` 或 `SIGTERM` 后停止接受新连接，并在 `shutdown_timeout` 内等待在途请求；超时则强制关闭并以非零状态退出。
- 日志由 `slog` 输出为 JSON，包含 `request_id`、已知时的 `account`/`proxy`、规范客户端 `ip`、`decision`、`status` 和 `duration_ms`。
- 日志不包含原始 URL/查询、请求体、调用方密钥、环境密钥或注入的固定头值。错误体也会净化内部路径和 Go 错误。

## 非目标

本项目不提供：多实例共享状态、高可用、Redis/SQL/分布式锁、管理 UI/API、运行时账户编辑、配置热重载、计费、配额、IP 锁以外的限流或进程内 TLS 证书管理。HTTP 协议升级不在已测试或受支持的契约内：当前实现既不保证支持，也不保证拒绝，并可能受优雅关闭行为影响；运维和客户端不得依赖升级连接。迁移到多实例部署前必须先替换文件状态 owner，并验证共享存储能原子执行完整锁状态机。

## 验证

```bash
gofmt -w cmd internal
go mod tidy
go test ./...
go test -race ./...
go vet ./...
go build -o apitrust ./cmd/apitrust
```

在 Windows 上可将最后一个输出改为 `apitrust.exe`。竞态检测覆盖并发锁和代理请求；生产部署仍应在目标操作系统、文件系统、反向代理及 TLS/日志链路上执行集成验证。
