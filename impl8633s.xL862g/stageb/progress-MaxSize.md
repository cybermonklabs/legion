# MaxSize: progress (fan-out's value limits counting the write's header)

## Done
- Stage-b: jj workspace `maxsz` (/legion/scratch/tmp/ws-maxsz), wip head d42dfacc pushed as
  `push-zstpwutuktxz`; nothing past it. All checks pass (natslive batch, three controls fail as they
  must, vet, gofmt).
- Rows: commit 14b2962646a33ed311811aee7c3a30884b935bcd on 77eb8dfd in /legion/scratch/tmp/gw-rows
  (shared file with its own FanoutMaxPartitions = 256, rows_infra-8633.go rewired, inventory test
  allows listenerwire/native/httpoutage, BUILD names rows_infra-8633.go and its test by hand).
  Patch: stageb/rows-14b29626.patch. Pushed as `push-maxsz-rows-14b29626`
  (/legion/scratch/tmp/maxsz-run/rows-push.log).
- Gazelle could not run: bazelisk cannot download Bazel 8.9.0 in this pod.

## Remains
- Read the rows push's outcome and report.
