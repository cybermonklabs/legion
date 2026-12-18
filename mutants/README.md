# Mutant run for t-land-direct (LandDirectC, 2026-12-18)

Each planted fault of the checks t-land-direct serves must make a named case fail, run alone, at the final code, off the box.

## Layout (this directory is copied into the scratch commit as `mutants/` at the repository root)
- `<id>.patch`: one planted fault, a unified diff against the scratch commit's tree, applied with `git apply` from the repository root. Its first lines are comments the runner reads (a patch may start with comment lines before the first `diff --git`; `git apply` ignores them):
  - `# fault: <the fault, in the words of the check's control>`
  - `# check: <c-tree | c-foreign-entry | c-ready | c-stack | c-no-early-writes | c-recovery | journal | stage-era | ruleset-guard | mergebotgithub>`
  - `# pkg: ./internal/dispatch/mergebot/` (package path from packages/envoy)
  - `# run: ^TestName$` or `^TestName$/^subtest_name$` (the `-run` regex of the named case that must fail)
- `run-mutants.sh <shard> <shards>`: from the repository root; first runs every distinct `# run` once on the unplanted tree (control: each must PASS, else the shard exits 3 naming it); then for each patch of its shard (sorted by name, index mod shards == shard): `git apply`, `go test -count=1 -timeout 20m -run '<run>' <pkg>` from packages/envoy, then `git apply -R`. A mutant counts as CAUGHT only when the output holds `--- FAIL: <the top test name>` and no build failure (`[build failed]`, `FAIL ... [setup failed]`). Prints one line per mutant: `MUTANT <id> CAUGHT|SURVIVED|BUILD_FAILED|APPLY_FAILED`, and exits 0 only when every mutant of the shard is CAUGHT.
- Off-box command (LandDirectC runs it): `rtC/legion-remote-test.sh --ref <scratch sha> --sh 'bash mutants/run-mutants.sh <k> <n>' --timeout ... --title ... --owner sjawhar --project infra --out mutants-C/run-<k>.log`, one Job per shard.
