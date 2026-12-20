# INFRA-8446 round 4 (plan v190, section "Round 4"): what every worker shares

Repository cybermonklabs/legion, Go module `packages/envoy` (import path `github.com/sjawhar/envoy`). Version control is jj. Public repository: no private infrastructure name (hosts, accounts, buckets, clusters) in any file, path or commit; a tool takes any host or Job name from the environment.

## The plan
The plan's text is the requirement. Its Round 4 parts, one per file, are under `/legion/scratch/tmp/i8446/r4/`: `l6.txt` (opening), `l8.txt` (the diagnosis), `l10.txt` (W1), `l12.txt` (W1's cells), `l14.txt` (W1's product fix), `l16.txt` (W2), `l18.txt` (W3), `l20.txt` (W4), `l22.txt` (W5), `l24.txt` (W6), `l26.txt` (W7), `l28.txt` (the tools' small cases at `3bd920b6`), `l30.txt` (the pass), `l32.txt` (the pilot), `l34.txt` (the heavy runs and hand-off), `l138.txt` (the CI clause's input). Read each with `cat` or the read tool's `:raw` form: the default read cuts long lines. The whole task block is `/legion/scratch/tmp/i8446/p190.txt` (one paragraph a line).
Other inputs: spec v19 `/legion/scratch/tmp/i8446/r4/spec-v19.md`, Verification v24 `/legion/scratch/tmp/i8446/r4/ver-v24.md`, the pull request body as it stands at `3bd920b6` (the ledger) `/legion/scratch/tmp/i8446/r4/pr-body-3bd920b6.md`, the tester's round-3 evidence extracted under `/legion/scratch/tmp/i8446/r4/tester-r3/` (`findings-r3.md`, `RUNS.md`, `plant-sizefirst/`, `plant-aftersub/`, `plant-hdr/`, ...).

## Commits
- The head the tools' small cases read: `3bd920b6ae84f565708dcfc68ed80822b90c9d49` (H). Its merge base with `main`: `055ea8883d68512432aa89faf5919e96b39781fa`.
- The closed pull requests' heads: #5701 `940ad3a2b1fb`, #5734 `26bc6a24f5f9`, #5052 `9f9fed491c1e`, #5200 `d6289a6f2de7` (all fetched into the repository).
- The planner's merge that took `main`'s whole tree: `e36680f91d1a6125eaad1895fd01de0ef7dfadb1`.
- Read git objects from the repository at `/legion/workspaces/cybermonklabs/legion/infra-8446` (a jj workspace colocated with git). Name commits by SHA; never rely on the working copy's HEAD.

## The controls tree and the tools module
- The controls tree is `/legion/scratch/tmp/i8446/r4ctl/i8446-controls/` (round 3's controls are already in it: `manifest.tsv`, `inputs.tsv`, `forced-run.sh`, `job.sh`, `files/`). It is committed later by the implementer on a never-merged tag; nothing of it goes into the pull request.
- The tools are standard-library Go in the module `/legion/scratch/tmp/i8446/r4ctl/i8446-controls/tools/` (`go.mod`: `module i8446controls/tools`, `go 1.27`). Each tool is one `main` package under `tools/<name>/`, run with `GOWORK=off go run ./<name> ...` from `tools/` (the repository's `go.work` does not list this module).
- Read git objects through the shared package `i8446controls/tools/internal/gitobj` (`gitobj.Open(repoDir)`, `repo.File(commit, path)`, `repo.Object(rev)`, `repo.Git(args...)`): one `git cat-file --batch` per process. Do not edit `internal/gitobj`; if it lacks something, put a helper in your own package and say so in your report.
- Write data files under `data/` of the controls tree, with the names your brief gives.

## Pod limits (REQUIRED; a shared pod with 2.5 CPUs)
- Every compile, test, vet or `go run` goes under the shared lock: `flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go ... -p=1 ...`. Never two at once; never a backgrounded loop; no `xargs -P`.
- A test run is one exact name per run of one compiled binary (`go test -c -o "$TMPDIR/<name>.test" ./<pkg>/`, then `-test.run '^Name$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m`). Never a grouped `-run`. A case over 3 minutes is not run in the pod: name it in your report.
- No `builds` Job, no GitHub run of any kind, no push, no tag, no bookmark move, no commit unless your brief says so. Scratch under `$TMPDIR` only.
- Postgres tests: `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` set to `$LEGION_TEST_PG_DSN`.

## The comment rule (REQUIRED)
A comment says why, and only where the code cannot show it: it never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO.

## Report
Write your report to the path your brief gives: what you built (paths), each command you ran and its result line, each negative control's output, what you could not run and why, and anything in the plan you could not do as written (stop and say so rather than improvise a product change the plan does not name). Return only a short status and the report path.
