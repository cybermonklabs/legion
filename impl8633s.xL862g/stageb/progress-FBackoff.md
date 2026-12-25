# FBackoff progress (workspace /legion/scratch/tmp/ws-fb, jj workspace `fb`, on e0f6bc98)

## Commits
- `qznswnvwmvrm` 9ee35103: the whole change (pushed, push-qznswnvwmvrm).
- `mpnqztyo` dee31ad2: drops the comment on the acquisition-wait constants group (local; Main pushes).

## Remote pass (staged by /legion/scratch/tmp/fbr/batch2.sh; logs /legion/scratch/tmp/fbr/out2/)
- change Job (exit 0): compile `-run '^$'` and `go vet -tags natslive` of protocol, scan, router, store, fenceproof, replay: exit 0. All new tests pass; all existing scan and router tests pass; the fenceproof callers pass.
- controls Job: the stub run and all 12 control runs end `--- FAIL`, none by a panic timeout.
- replay Job (second try, Quint 0.35.0 installed by install-model-tools): both arm tests PASS, 55 traces each.

## Done. Final report sent to Main.
