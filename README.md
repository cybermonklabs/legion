# INFRA-9352 tester rig (scratch)

- `send/`: Go attacks on #12513 (copy into `packages/envoy/cmd/listener` or `internal/session` of a tree) and `run-03d3.sh`, which runs them with the PR's rows, mutation controls and the previous head.
- `hub/`: the tester's #13157 rows (`tester-rows-13157.ts`, spliced into the head's `registration-retry.test.ts`) and `run-rows13157.sh <head>`, which runs them at the head and with main's production files.
