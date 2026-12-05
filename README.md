# 跨场配电迁移计划后端（annot-47767）

展会两批设备接连换场：两份配电单各自安全，但迁移途中旧设备与新设备被同时
接入同一相位/回路，形成过载与相间不平衡。本服务用 Go 实现一个**可复核的
配电迁移规划器**：录入场次、回路、单相/三相设备与锁定接线，预览并确认跨场
配电计划；按批次从冻结状态出发，枚举/搜索断接顺序，保证每一个迁移阶段的
同时使用组都满足回路负载与相差上限，并按

1. **最少停用需连续运行的设备**（`continuous_stopped`）
2. **最少改接**（`reconnects`，即上电/接入操作数）
3. **仍并列时最坏的相间差**（`worst_spread`，所有阶段、所有回路的最大 `max(phase)-min(phase)`）

的字典序选出最优步骤序列；每一步都返回变更内容与受影响场次/回路的负载向量。

验收全部通过**进程内 HTTP 请求**（`httptest.NewRecorder` + `Handler.ServeHTTP`，
不监听端口）完成，见根目录 `acceptance_test.go` / `acceptance_flow_test.go`。

```bash
go test ./... -count=1     # 全部验收 + 单元测试（约 0.1s）
go vet ./...
go run ./cmd/server        # 可选：启动真实 HTTP 服务（默认 :8080，ADDR 可改）
```

## 目录结构

```
go.mod                         module example.invalid/annot-47767
task/migration-overlap.json    题目给出的小例紧凑数据（验收直接读取真实文件）
acceptance_test.go             进程内验收：小例独立枚举预言机 + 逐步向量
acceptance_flow_test.go        进程内验收：预览/确认、冲突、大例预热变更影响、3Φ/校验
cmd/server/main.go             可运行的 net/http 服务入口
internal/power/
  model.go        领域类型、Scenario 校验/索引、紧凑 seed 解析
  constraints.go  负载向量、每相容量与相差上限检查、场次向量聚合
  route.go        由冻结/目标接线 + 预热要求推导每设备动作链
  solver.go       DFS 交织枚举、字典序优选、早退最优、Plan/Step/Metrics
  conflict.go     无合法迁移时的容量冲突 + 等待图/依赖环诊断
  impact.go       两份全量计划的逐步/逐回路影响范围比对
  examples.go     小例（由 seed 构造）、大例、N7 预热变异、影响打包
  solver_test.go  字典序排序、seed 解析、小例枚举、依赖环冲突单测
  testdata/migration-overlap.json  与 task/ 下逐字一致的内嵌副本（/examples/small 用）
internal/api/server.go         HTTP 路由、JSON 编解码、确认计划内存存储
```

## 领域与规则建模

- 相位固定为 `A/B/C`；`Vector=[3]int` 为每相负载。
  - 单相设备 `phase:"A|B|C"`：`Load` 只落到该相。
  - 三相设备 `phase:"ABC"`（`kind:"three"`）：按平衡三相处理，`Load` 为**每相**
    负载，贡献 `[Load,Load,Load]`。
- 回路 `cap:[Ca,Cb,Cc]` 为每相容量；可选 `spread_max`，否则用全局
  `limits.phase_spread_max`。任一阶段对每个回路要求
  `v[p] <= cap[p]` 且 `max(v)-min(v) <= spreadMax`。
  注意：**断电（移除负载）也可能增大相差**（例如只移除低相负载），所以每个
  动作后的状态（含断电）都重新做完整检查。
- 接线 `frozen` 是当前冻结/锁定的旧配电单（搜索起点）；`target` 是核准的新
  配电单（终点）。某设备只出现在 `frozen` 表示旧批次退役（终点为断电）；只出现
  在 `target` 表示新设备上电安装。
- 每台需要移动的设备生成一条固定动作链，链内严格保持
  **断电 →（预热：接入备用回路 → 保持 `duration` 个预热节拍 → 断电）→ 接入目标**：
  - 没有预热的移动设备：`off(源)` → `on(目标)`；
  - 新设备（冻结态即断电）：直接从预热/目标接入开始；
  - 冻结与目标完全相同的设备保持带电、不产生步骤。
- 跨设备的动作可以任意交织（这正是小例要独立枚举的“断接顺序”）；
  `order_dependencies` 是显式先后门（`first` 设备整链完成后 `then` 才可动）；
  `batch_order:["old","new"]` 表示批次屏障：前一批所有设备整链完成后后一批才可动。
- 搜索在“各设备动作进度”状态上做 DFS，候选按“先断电、再接入，再按稳定 key”
  排序，并带支配剪枝。小例用 `EnumerateOrders` **穷举全部合法顺序**；
  `SolvePlan` 用于预览/大例：当第一条可行计划的最坏相差达到冻结起点的相差下界
  时即证明第三目标已最优（前两个指标对固定端点/动作链为常量），立即返回，
  大例全量影响计算约 **5ms**。

## HTTP API（均为进程内可测的普通 net/http handler）

| 方法与路径 | 说明 |
|---|---|
| `GET /healthz` | 健康检查 |
| `POST /api/v1/plan/preview` | 录入完整 `Scenario`（裸对象或 `{"scenario":{...}}`），返回最优 `Plan`；无合法迁移返回 `409` + `ConflictReport`；输入非法返回 `400` |
| `POST /api/v1/plan/confirm` | 同 preview，求解后写入内存存储，返回 `201`、带 `id` 与 `confirmed:true` |
| `GET /api/v1/plans/{id}` | 取回已确认计划（未知 id → `404`） |
| `POST /api/v1/ingest/overlap` | 直接接收 `task/migration-overlap.json` 的紧凑元组原文，构造小例并枚举，返回 `{scenario, plan, orders}` |
| `POST /api/v1/examples/small` | 用内嵌的同款 seed 跑小例枚举 |
| `POST /api/v1/examples/large` | 返回大例 `{scenario, plan}` |
| `POST /api/v1/examples/large/impact` | 大例基线 vs “改一台设备预热需求”的全量影响 `LargeImpactBundle` |

`Scenario` 示例（小例的完整形态由 `power.SmallScenario(seed)` 依据题目 seed 构造）：

```json
{
  "name": "small-migration-overlap",
  "limits": {"phase_spread_max": 8},
  "sessions": [{"id": "old", "name": "旧展台", "kind": "old"},
               {"id": "new", "name": "新展台", "kind": "new"}],
  "circuits": [{"id": "x", "cap": [12, 12, 12]}, {"id": "y", "cap": [9, 9, 9]}],
  "devices": [
    {"id": "a", "load": 8, "phase": "A", "kind": "single", "continuous": true,  "batch": "old", "session_id": "old", "preheat": {"circuit": "y", "duration": 2}},
    {"id": "b", "load": 7, "phase": "A", "kind": "single", "continuous": false, "batch": "new", "session_id": "new", "preheat": {"circuit": "y", "duration": 1}}
  ],
  "frozen": [{"device_id": "a", "circuit_id": "x", "phase": "A", "locked": true, "session_id": "old"}],
  "target": [{"device_id": "b", "circuit_id": "x", "phase": "A", "locked": true, "session_id": "new"}]
}
```

响应 `Plan` 中每个 `Step` 含 `index/op/device_id/batch/stage`、
`from_circuit/from_phase`、`to_circuit/to_phase`、`warmup_duration`、
`affected_sessions`，以及该步之后的 `circuit_vectors`（全部回路 `{id:[A,B,C]}`）
与 `session_vectors`（按设备场次/批次聚合）。`Metrics` 即三级目标值；
`order_signatures` 给出全部合法顺序的稳定签名（小例 10 条）。

## 小例：独立枚举断接顺序 / 共享备用回路 / 旧展台冻结

题目 seed：回路 `x(12/12/12)`、`y(9/9/9)`；设备 `a=8/A 连续`、`b=7/A 非连续`；
预热 `a→y 时长2`、`b→y 时长1`。叠加的两份核准单：

- 旧场冻结起点：`a → x/A`（x 相 A=8，安全；这是不可更改的枚举起点）；
- 新场目标：`b → x/A`（单独 7≤12 安全）。

隐患正是两者同回路同相：若 `a、b` 同时在 `x/A`，负载 15 > 12、相差 15 > 上限 8；
共享备用 `y` 容量仅 9，`a(8)+b(7)` 同驻 y/A 为 15 > 9，因此两台的预热必须**串行**。

验收测试在测试内**另写了一套独立枚举预言机**（自行展开两条 3 动作链的全部
`C(6,3)=20` 种交织、自行模拟向量与约束、自行按三级目标排序），与服务端结果
逐一比对：

- 合法顺序共 **10** 条（预言机与服务端一致；每条签名互相包含）；
- 10 条的目标键均为 `[连续停用=1, 改接=3, 最坏相差=8]`（前两级由固定动作链决定，
  第三级在本核中也相同，故按稳定签名取字典序最小者）；
- 最优（确定性规范顺序 P）为旧设备 `a` 先完整走完共享备用预热再退役，随后 `b`
  才使用 `y` 预热并接入 `x`，共 **8 个 emitted 步骤**（6 个拓扑动作 + 2 个预热保持）：

```
1 disconnect a x/A -> (off)            x=[0 0 0] y=[0 0 0]  old场次=[0 0 0]
2 connect    a -> y/A (预热2)          x=[0 0 0] y=[8 0 0]  old场次=[8 0 0]
3 warmup     a y/A d2                 同上
4 disconnect a y/A -> (off)           全 0
5 connect    b -> y/A (预热1)          y=[7 0 0]             new场次=[7 0 0]
6 warmup     b y/A d1                 同上
7 disconnect b y/A -> (off)            全 0
8 connect    b -> x/A (目标)           x=[7 0 0]             new场次=[7 0 0]
最终：回路 x=[7,0,0], y=[0,0,0]；场次 old=[0,0,0]（旧批退役）, new=[7,0,0]
```

这些数字在 `TestSmallExampleIndependentEnumeration` 中逐步、逐回路、逐场次断言。

## 无合法迁移：可复核的容量与先后依赖冲突

`SolvePlan`/预览在不可行时返回 `409` 与 `ConflictReport`：

- `capacity`：端点、必需落点、搜索中被拒动作遇到的全部容量/相差违例
  （`circuit_id/phase/load/limit/excess/vector`，数字可复算）；
- `required_placement_issues`：即使回路为空也放不下的强制预热/目标落点
  （任何顺序都无法消除的硬容量冲突）；
- `rejections`：每个被安全检查拒绝的候选动作及其当时回路占用者；
- `edges` / `cycles`：由“容量阻塞等待边（等待设备→占用设备）”与显式
  `order_dependencies` 构成的等待图，并用 DFS 找出环。

两个进程内验收用例：

- `TestConflictCapacityViaHTTP`：设备 `big=20/A` 必须落到容量 `5` 的 `dst` 回路
  → `409`，报告含 `dst A load=20 limit=5 excess=15` 与必需落点根因；
- `TestConflictDependencyCycleViaHTTP`：`p↔q` 互换回路且声明
  `p 等 q、q 等 p` 的环 → `409`，报告 `cycle=["p","q","p"]` 与两条 `kind:"order"` 边。

## 大例：改一台设备预热需求，与全量计划核对影响范围

`power.LargeScenario` 规模：9 台旧批 + 9 台新批设备（含三相 `O5/N5`）、
5 条主回路 `c1..c5` 与两条共享预热备用 `bk1(8/相)`、`bk2(9/相)`，
全局相差上限 10，`batch_order:["old","new"]` 并有一条批次交接依赖 `O1→N1`。
基线计划 **33 步**，指标
`{continuous_stopped:5, reconnects:14, disconnects:14, warmup_holds:5, total_steps:33, worst_spread:8}`。

变异只改一台设备 `N7` 的预热需求：`bk2@3 → bk1@5`（端点冻结/目标不变）。
`POST /api/v1/examples/large/impact`（内部 `BuildLargeImpact`）求解两份全量计划并由
`AnalyzeImpact` 按**稳定步骤键**（设备+操作+回路/相+预热时长）比对，输出：

- 新增键恰为 `N7:off:bk1/A`、`N7:on:bk1/A`、`N7:warmup:bk1/A:d5`；
- 删除键恰为 `N7:off:bk2/A`、`N7:on:bk2/A`、`N7:warmup:bk2/A:d3`；
- `affected_devices=["N7"]`、`affected_circuits=["bk1","bk2"]`、
  `affected_sessions=["new"]`；
- `final_vectors_equal=true`（终点接线与最终负载向量完全不变）；
- 逐回路轨迹：`bk1` 峰值相差 `7→8`（N7 的 8A 进入更紧的 bk1），
  `bk2` 峰值相差 `8→4`（只剩旧批 O3 的 C 相 4），`c1..c5` 轨迹均不变；
- 批次屏障在两份计划中都成立（所有 `old` 步先于所有 `new` 步，测试断言）；
- 三相设备 `N5` 接入 `c3/ABC` 时该回路向量恰为 `[3,3,3]`（旧批 c3 设备已先断电）。

`TestLargeImpactViaHTTP` 还把 HTTP 返回的影响与一次全新的进程内直接求解结果
交叉核对，并断言端点耗时 < 15s（实测约 5ms）。

## 设计说明与边界

- 对**固定的冻结/目标端点与强制预热链**，“停用连续设备数”和“改接数”在所有
  合法顺序间是常量，顺序优化实际落在第三级（最坏相差）；三级字典序比较器
  `Metrics.Key()` 仍完整实现并由 `TestLexicographicObjectiveRanking` 用合成候选
  验证（主/次/三级依次决定排序）。若未来允许选择替代落点/停用策略，同一排序与
  搜索框架可直接扩展。
- 所有规划结果只包含通过全部阶段约束的路径；冲突报告与规划器共用同一套约束
  判定，数字可由 `Scenario.CheckVectors` 独立复算。
- 测试不绑定端口：当前隔离环境禁止监听 socket，进程内 `ServeHTTP` 正是题目要求
  的验收方式；`cmd/server` 仍提供标准 HTTP 入口供手工联调。
