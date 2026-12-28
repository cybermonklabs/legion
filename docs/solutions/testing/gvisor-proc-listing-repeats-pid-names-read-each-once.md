---
title: "gVisor's /proc lists a pid name more than once in one listing: a reader that walks the whole listing reads each name once"
category: testing
tags:
  - gvisor
  - proc
  - getdents64
  - process-table
  - flaky-tests
date: 2026-12-18
status: active
module: packages/daemon/internal/fault/proc.go
applies_when:
  - Code lists /proc (os.ReadDir, Readdirnames, readdirSync, readdir, os.listdir, a /proc/[0-9]* glob) and counts, kills, signals, waits on or reads each listed process
  - A failure in a gVisor pod names the same process several times, or a count of processes is larger than the processes that run
  - A check that wants exactly one matching process refuses with one pid named twice
related_issues:
  - "INFRA-8839"
  - "google/gvisor#15504"
  - "cybermonklabs/legion#10362"
---

# gVisor's /proc Lists a Pid Name More Than Once

## Symptom

In a gVisor pod (`4.19.0-gvisor`) with a few hundred processes or more, one listing of `/proc` gives
some pid names two or more times. A reader that keeps each listed name counts one process several
times, signals it several times, reads its files several times, or refuses a check that wants
exactly one match. A stuck child's failure once named the same process five times
(cybermonklabs/legion#10362).

## Cause

google/gvisor#15504: when a listing takes several `getdents64` calls and the pids have gaps,
gVisor continues the next call from a count that it then reads as a pid, so the call repeats names.
It never leaves a name out. The caller's read buffer sets where it starts. Measured with N idle
`sleep` processes, one read each:

- Go `os.ReadDir` and Bun `readdirSync`: each name once up to about 300 processes; repeats from
  about 400 (Go gave 1,396 names for 407 processes).
- Node 22 `readdirSync` and coreutils `ls -f`: each name once at 1,215 processes; repeats at about
  1,400. A shell glob and procps (`pgrep`, `pkill`, `ps`) read through glibc's `readdir` as `ls -f`
  does: at 2,131 processes `pgrep -f` printed 2,796 lines for 1,605 processes, so `pkill` signals
  a repeated process again.
- Python `os.listdir`: each name once at 1,215 processes; repeats at 1,615.

`/proc/<pid>/task` and `/proc/<pid>/fd` continue by index or by number, and do not repeat.

## Fix

Read each name of the listing once, and leave a reader that stops at its first match as it is:

- Go daemon code: `fault.ProcEntries(entries)` after `os.ReadDir`, or `fault.ProcNames(names)`
  after `Readdirnames`. Elsewhere in Go, `slices.CompactFunc` on `os.ReadDir`'s sorted listing.
- TypeScript: `new Set(readdirSync("/proc"))`. Python: `dict.fromkeys(os.listdir("/proc"))`.
- Shell: a glob sorts, so skip a name equal to the one before it.
  For `grep` or `find`, write the glob's paths with `printf '%s\0'` and pipe them through `uniq -z` before they reach `xargs -0` or `find -files0-from -`.
  This keeps repeated paths from being opened.
- procps: pipe a `pgrep` listing that is counted or walked through `sort -un`, and send one
  SIGTERM per distinct pid in place of `pkill -TERM`.
- `ps`: `ps -o X= -p PID` walks the whole listing and prints the one process's line once for each
  time the listing names it, so take one line (`sort -un` for a number), or read the field from
  `/proc/PID/stat` without the walk. Key a counted `ps -e` listing by its pid (`ps -eo pid=,…`).
  A `ps` behind a check for `/proc` runs only where there is none (macOS), and needs nothing.

A test that wants to show a reader reads each name once takes a real `os.ReadDir` listing and
repeats its entries, as gVisor does: no directory on a normal file system lists a name twice.
