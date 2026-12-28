---
title: "Go counts the host's CPUs under a quota set above its own cgroup, so a fuzz run names its workers"
category: testing
tags:
  - go
  - fuzz
  - gomaxprocs
  - cgroup
date: 2026-12-16
status: active
module: tools/models
related_issues:
  - "INFRA-9204"
---

# Go counts the host's CPUs under a quota set above its own cgroup, so a fuzz run names its workers

- **Go 1.25 and later read a CPU quota, but only the quota of the process's own cgroup.** Go
  1.27.3 reads the `cpu.max` of the cgroup `/proc/self/cgroup` names and no cgroup above it. On an
  agent box whose cgroup root grants 8 of 288 CPUs, every process sits in a child cgroup with no
  limit of its own (`max`), so `runtime.GOMAXPROCS(0)` is 288. In a scope given its own
  `CPUQuota=400%`, the same binary reads 4.
- **`go test -fuzz` with no `-parallel` starts a worker for each CPU Go counts.** On that box the
  airlock's fuzz started 288 workers, each a process with its own model process. In two minutes it
  reached its scope's 24 GiB memory cap (11,559 times) and its fuzz stage used 797 s of CPU. With
  `-parallel 8` and `GOMAXPROCS=8` it peaked at 2.6 GB and used 348 s.
- **Give every fuzz run its worker count and `GOMAXPROCS`, from the CPUs the process may use:** the
  least of Go's own count and the quota of each cgroup from the process's own up to the mount root,
  in cgroup v2 and v1 (Legion issue pods mount v1). `tools/models/internal/runner/cpus.go` counts
  them; `go -C tools run ./models/cmd/models cpus` prints the count for a script.
- **Do not judge the cost by inputs found in one short run.** One 30-second run with 288 workers
  ran 61 inputs and found none; a later two-minute run on the same box found as many new inputs as
  8 workers did. The steady cost is memory and CPU, which a run's peak and its CPU seconds show.
