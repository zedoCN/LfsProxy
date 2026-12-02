# LfsProxy

用 Go 编写的自托管 Git LFS 服务。Git LFS 客户端通过 HTTP Basic 认证取得 S3 预签名地址，文件内容直接在客户端和对象存储之间传输。文件锁按仓库写入本地 JSON，适合单实例运行。

## 项目结构

| 位置 | 职责 |
| --- | --- |
| `main.go` | 可执行入口、启动检查与关闭流程 |
| `internal/config/` | 读取配置文件、环境变量和监听地址 |
| `internal/lfs/` | HTTP 路由、认证、Batch API、文件锁及其 JSON 存储、Swagger |
| `internal/s3store/` | S3 对象键、元数据查询和预签名 URL |

## 构建与运行

需要 Go 1.24 或更新版本，以及一个已经创建的 S3 或兼容存储桶。

```sh
git clone https://github.com/zedoCN/LfsProxy.git
cd LfsProxy
go build -o bin/lfsproxy .
cp appsettings.example.json appsettings.json
```

在 `appsettings.json` 中填写存储桶、访问密钥和用户。每个用户需要固定的 `Uid`、`Username` 和 `Password`。可以用 `uuidgen` 生成新用户的 UID。示例中的用户列表为空，填写后的结构如下。

```json
"Users": [
  {
    "Uid": "01234567-8910-1112-1314-151617181920",
    "Username": "alice",
    "Password": "<替换为密码>"
  }
]
```

```sh
./bin/lfsproxy -config appsettings.json
```

服务先调用 S3 的 `GetBucketLocation` 检查配置，成功后按示例监听 `localhost:5074`。也可以用 `-listen 127.0.0.1:7983` 指定监听地址。运行时只需要可执行文件、配置和锁目录的读写权限。

## 连接 Git 仓库

LFS 地址包含部署前缀、固定的 `/lfs/` 和仓库标识。例如，团队 `my-team` 的仓库 `my-game` 可以这样配置：

```sh
git lfs install
git config -f .lfsconfig lfs.url https://example.com/lfs-server/lfs/my-team/my-game
git lfs track '*.psd'
git add .lfsconfig .gitattributes
```

将这些文件与资源一起提交，再执行通常的 `git push`。团队成员可使用 `git lfs pull`、`git lfs lock Assets/hero.psd`、`git lfs locks` 和 `git lfs unlock Assets/hero.psd`。配置的用户可访问此服务上的所有仓库。仓库标识决定对象和锁的归属。

## 配置

| 配置项 | 用途 |
| --- | --- |
| `BasePath` | 服务的 URL 前缀。示例为 `lfs-server`，留空可部署在站点根路径。 |
| `Kestrel.Endpoints.Http.Url` | 兼容原配置的 HTTP 监听地址。也支持多个具名 HTTP 端点。未配置端点时读取 `ASPNETCORE_URLS`，默认值为 `http://localhost:5074`。 |
| `AllowedHosts` | 接受的 HTTP Host，可用分号分隔。示例中的 `*` 接受全部主机名。 |
| `Lfs.StoragePath` | 锁文件目录。相对路径以进程工作目录为起点。 |
| `Lfs.PresignedUrlExpirySeconds` | 上传和下载 URL 的有效期，范围为 60 到 86400 秒，默认 3600。 |
| `Lfs.S3.Endpoint`、`Region`、`UseSsl` | 自定义 S3 端点填写完整 URL，让协议与 `UseSsl` 一致。留空端点可按区域使用 AWS S3，默认区域为 `us-east-1`。客户端也需要能访问签名地址中的主机和端口。 |
| `Lfs.S3.BucketName`、`AccessKey`、`SecretKey` | 存储桶和签名凭据。服务需要检查存储桶位置、查询对象元数据并签发 GET 和 PUT 请求。 |
| `Lfs.S3.S3ForcePathStyle` | 设为 `true` 使用 `endpoint/bucket/key`，适合本地 MinIO。设为 `false` 时 AWS SDK 可使用虚拟主机风格地址。 |
| `Lfs.S3.RootPathPrefix`、`PerRepoStorage` | 对象键为 `前缀/团队/仓库/aa/bb/完整OID`，其中 `aa`、`bb` 取自 OID 的前四位。关闭仓库隔离时省略团队和仓库，留空前缀时从下一段开始。 |
| `Lfs.Users` | Basic 认证用户列表。UID 用于判定锁的所有者，空列表会拒绝全部 LFS 请求。 |

服务依次读取配置文件、同目录的环境配置（例如 `appsettings.Production.json`）及环境变量。环境名取自 `DOTNET_ENVIRONMENT` 或 `ASPNETCORE_ENVIRONMENT`，默认为 `Production`。环境变量支持原有的双下划线路径，如 `Lfs__S3__SecretKey`、`Lfs__Users__0__Password`。设置为 `Development` 时，可在部署前缀下访问 `swagger/`。

## 从 C# 版迁移

1. 保留旧的 `appsettings.json`、锁目录和工作目录。保持用户 UID、存储桶、对象前缀和 `PerRepoStorage` 与原部署一致。
2. 停止旧进程，用 Go 可执行文件和原配置启动。若工作目录有变化，请把 `Lfs.StoragePath` 改为原锁目录的绝对路径。同一锁目录同一时间只运行一个服务进程。
3. 使用现有仓库的 `git lfs fetch` 和 `git lfs locks` 检查读取。原对象和锁文件可直接复用；切回旧程序也能读取 Go 版写入的数据。

## 反向代理

由反向代理提供 HTTPS。保留请求的路径、外部 Host 和协议，以便服务生成客户端可访问的验证地址。以下示例使用 `BasePath: lfs-server`，`proxy_pass` 中的地址以端口结尾。

```nginx
location /lfs-server/ {
    proxy_pass http://127.0.0.1:5074;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

## 验证

```sh
go test -race ./...
go vet ./...
```

测试使用临时锁目录和本机模拟 S3 端点，覆盖旧配置与 JSON 锁、并发抢锁、归属和强制解锁、Batch 响应、预签名 URL 和大小验证。
