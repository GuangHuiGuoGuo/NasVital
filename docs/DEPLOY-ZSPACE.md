# 极空间 NAS Docker Compose 部署指南

适用于支持 Docker 的极空间 x86 / ARM 机型，镜像已支持 `linux/amd64` 与 `linux/arm64` 双架构。

## 1. 新建项目与复制 data 路径

1. 在你常用的 Docker 目录下新建 `NasVital` 文件夹，并在其内部创建 `data` 子文件夹（用于持久化近 90 天健康记录与首次免责声明状态，更新镜像时请保留）。
2. 打开极空间 **Docker → Compose → 新增项目**：
   - **项目名称**：填写 `nasvital`
   - **存储位置**：点 **浏览** 选择 `NasVital`（项目根目录，而非里面的 `data`）
   - **复制数据路径**：点 **查询路径**，选中 `data` 文件夹并点 **复制路径**（通常形如 `/tmp/zfsv3/<存储池>/<你的账号>/data/Docker/NasVital/data`，以本机实际复制为准）
   - 保持勾选 **创建项目后立即启动**，不勾选「添加.env」与「所有合规文件夹添加最大读写权限」。

![极空间创建项目表单填法](forum-kit/images/02-compose-form.png)

## 2. 粘贴 Compose 配置并启动

将以下配置粘贴到编辑区，并把 `./data` 替换为第 1 步复制出的真实路径：

```yaml
services:
  nasvital:
    # 务必写 666uos/nasvital:latest，不要加 registry-1.docker.io/ 前缀，否则会绕过极空间内置加速源导致拉取失败
    image: 666uos/nasvital:latest
    container_name: NasVital
    # 首次调试可先写 "no" 避免异常循环重启，正常使用后可改为 unless-stopped 随 NAS 自启
    restart: unless-stopped
    network_mode: bridge
    pid: host
    ports:
      - "15688:5000"
    volumes:
      # 将左边的 ./data 替换为上一步复制的 data 绝对路径，右边的 /data 保持不变
      - ./data:/data
    environment:
      - TZ=Asia/Shanghai
      - EMMCGUARD_INTERVAL=5m
      - EMMCGUARD_RETAIN=4320h
    privileged: true
```

![Compose 配置标注说明](forum-kit/images/03-config.png)

- **无需挂载 `/sys` 或 `/proc`**：极空间 Compose 表单安全校验会拦截 `/sys` 挂载路径；容器默认已具备只读内核视图，程序会自动回退读取。
- **`15688` 端口冲突时**：仅修改冒号左侧数字，右侧 `5000` 保持不变。
- **`privileged: true` 为可选项**：开启后可读取 NVMe / SATA 硬盘 SMART 详情（对机械盘默认带 `-n standby` 不唤醒休眠盘）；删掉此行也能完整监控 eMMC、主机负载与硬盘基础容量及读写速率。
- **拉取失败 `connection refused` 排查**：切勿在 `image:` 前拼接 `registry-1.docker.io/`（Docker 会把完整域名视为独立仓库而跳过极空间自带加速源，国内无代理环境必定连接被拒）；直接写 `666uos/nasvital:latest` 即可走内置加速源。

## 3. 打开面板并确认使用声明

容器启动完成后，在同一局域网下打开浏览器访问：

```text
http://<你的极空间局域网IP>:15688
```

首次访问会自动弹出 **使用与免责声明**，勾选确认后即可进入主仪表盘（状态保存于 `data/consent.json`，后续不再重复弹出）。

![打开面板、确认声明与写入曲线](forum-kit/images/04-consent-and-cockpit.png)

![主机实时负载与物理硬盘健康](forum-kit/images/05-sysload-and-disks.png)

## 常见问题

- **未检测到 eMMC 设备**：部分机型系统盘并非板载 eMMC，此时顶部 eMMC 区域提示无设备属正常情况，下方主机实时负载与 NVMe / SATA 物理盘体检可正常使用。
- **如何更新版本**：停止 `nasvital` 项目并备份 `data` 文件夹，重新拉取 `latest` 镜像后重建项目即可（仅点击重启容器不会更新镜像）。
