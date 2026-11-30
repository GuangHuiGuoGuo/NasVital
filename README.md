# NasVital（EmmcGuard）—— NAS 系统盘寿命、主机负载与硬盘健康实时监控面板

面向普通 NAS 用户的轻量级只读硬件监控仪表盘（单 Go 二进制 + 零构建原生前端，支持 `linux/amd64` 与 `linux/arm64`）。将晦涩的 Linux 内核 JEDEC eMMC 寿命寄存器（`life_time` / `pre_eol_info`）、写入统计、主机系统负载以及 NVMe / SATA 物理硬盘 SMART 信息，汇聚为一个开箱即用、支持秒级实时刷新的中文 Web 仪表盘。

![NasVital 监控面板预览](docs/forum-kit/images/01-cover.png)

## 核心能力

- **eMMC 系统盘寿命驾驶舱**：解析 `/sys/block/mmcblk*/device/life_time`（SLC `Type A` 与主存 `Type B`）与 `pre_eol_info` 预寿命状态，直观呈现剩余健康比例与高危冲突提示。
- **剩余可用时长动态推算**：结合当前瞬时写入速率、累计 24 小时日均写入量及可选耐写倍率基准（`500× TLC / 1000× 标准 / 3000× MLC`）实时动态调节理论剩余可用时长。
- **实时写入曲线与热点分区排查**：秒级刷新整盘及各分区写入速率（B/s）、IOPS 曲线与 DWPD（24h 全盘写入倍数），自动标注热点写入分区，快速定位异常狂写日志的容器或服务。
- **独立主机实时负载监控**：无阻塞采集 CPU 总占用 / User / Sys / IOWait%、Load Average（1m / 5m / 15m）、运行时长、内存缓存与 Swap、宿主机物理网卡上下行吞吐，以及 `thermal_zone` / `hwmon` 温感与风扇转速（RPM）。
- **独立物理磁盘 SMART 体检**：支持 NVMe SSD（已用寿命%、备用块%、累计写入 TBW、媒体错误）与 SATA HDD/SSD（`05` 重映射、`C5` 待映射、`C6` 不可纠正坏道、温度、通电时长与实时读写 I/O），机械盘默认启用 `-n standby` 避让休眠盘，无特权模式时平滑降级展示容量与实时读写。
- **长期磨损追踪与深浅主题**：90 天每日状态热力图、12 个月磨损档位统计、健康事件流，内置 4 套高对比度深浅配色主题（黑金香槟 / 轻简青绿 × 深色 / 浅色）。

## 快速部署（Docker Compose）

支持极空间、飞牛、群晖、威联通及通用 Linux 主机。镜像已发布于 Docker Hub：`666uos/nasvital:latest`（支持 `linux/amd64`、`linux/arm64`）。

新建目录 `NasVital` 及子目录 `data`，保存以下 `docker-compose.yml` 后启动：

```yaml
services:
  nasvital:
    image: registry-1.docker.io/666uos/nasvital:latest
    container_name: NasVital
    restart: always
    network_mode: bridge
    pid: host
    ports:
      - "15688:5000"
    volumes:
      # 极空间等 NAS 请将左边的 ./data 替换为通过“查询路径”复制的 data 绝对路径
      - ./data:/data
    environment:
      - TZ=Asia/Shanghai
      - EMMCGUARD_INTERVAL=5m
      - EMMCGUARD_RETAIN=4320h
    privileged: true
```

启动后在同一局域网浏览器访问：`http://你的NAS局域网IP:15688`

> - **无需手动挂载 `/sys` 或 `/proc`**：Linux 容器默认自带只读内核视图，程序会自动读取；避免部分 NAS（如极空间）Compose 表单拦截 `/sys` 挂载路径。
> - **`pid: host`**：用于在 `bridge` 网络模式下读取宿主机物理网卡实时上下行吞吐。
> - **`privileged: true`（可选）**：仅用于允许容器内 `smartctl` 读取 NVMe / SATA 硬盘 SMART 详情；若不希望开启特权模式，删掉此行即可，其余监控功能与盘级实时读写不受影响。
> - 极空间图形化图文步骤详见 [极空间 Docker Compose 部署说明](docs/DEPLOY-ZSPACE.md)。

## 端口或镜像拉取调整

- **端口冲突**：将 `"15688:5000"` 冒号左侧的 `15688` 改为任意空闲端口，右侧 `5000` 保持不变。
- **镜像加速**：如拉取 `registry-1.docker.io` 较慢，可将 `image` 改为 `666uos/nasvital:latest` 走 NAS 已配置的镜像加速源。

## 本地开发与构建

需要 Go 1.25+，前端采用零构建原生 HTML/CSS/JS 并通过 `//go:embed` 打入单一二进制：

```bash
# 运行单元测试
go test -count=1 -v ./...

# 本地编译并在演示模式下预览界面（不读取真实硬件）
go build -o emmcguard ./cmd/emmcguard
./emmcguard -demo -listen 127.0.0.1:15699 -data /tmp/nasvital-demo

# 多架构 Docker 镜像构建
docker buildx build --platform linux/amd64,linux/arm64 \
  --build-arg VERSION=0.2.1 -t yourname/nasvital:latest --push .
```

## 技术原理简述

eMMC 芯片按 JEDEC 标准维护两个与寿命相关的 EXT_CSD 寄存器，Linux 内核以只读 sysfs 文件暴露：

- `life_time`（`DEVICE_LIFE_TIME_EST_TYP_A/B`）：芯片自估磨损档位，`0x01 ~ 0x0A` 每档约对应 10% 已用寿命；`0x0B`（第 11 档）及以上代表已超出厂商预估上限。A/B 分别对应 SLC 缓存与主存储区，面板取较差档位预警。
- `pre_eol_info`（`PRE_EOL_INFO`）：三级预警（`0x01` 正常、`0x02` 警告、`0x03` 紧急）。部分主控在 `life_time` 超限后仍可能报告 `0x01`，面板会明确提示冲突并以更严格状态为准。

## 免责声明

- 本工具为个人独立开发的免费开源只读监测软件，非任何 NAS 厂商官方应用。
- 面板展示的全部寄存器读数、SMART 指标、负载统计及「剩余预估可用时长」**仅供日常运维参考**，受主控固件、写放大系数、温度与负载波动影响存在客观误差，**不构成专业硬件检测或可靠性鉴定报告，亦不可作为设备厂商质保（RMA）、退换货或售后维权凭证**。
- 本软件无法修复或逆转物理存储介质磨损，发现高危或坏道告警请务必立即自行备份重要数据。项目按 MIT 协议以“现状”提供，开发者不对任何数据丢失或硬件故障承担责任。

## 许可

[MIT License](LICENSE)
