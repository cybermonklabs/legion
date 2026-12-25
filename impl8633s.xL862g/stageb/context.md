# Stage B shared work of INFRA-8633: what every worker shares

## Goal

Build Envoy's production fan-out service's shared parts on fan-out's shared partition owner, as the plan of INFRA-8633 says, block by block.
The issue's architect opened every shared block whole (newest plan: `dispatch doc-read --issue INFRA-8633 --artifact plan-md`).
Only three things wait and go to f-prune: f-program's arm wiring (which arm the service runs, with the reviewed partition count), `TestThePodGraceCoversTheDrainLimit`, and every row that only the read-once (router) arm needs.
Its decisions (the architect):
- f-ops' adapter tests are in;
- the readiness put's rows other than the router slot, the clock-skew hold dl19 (`scan.Partition` runs in both arms' owners), the hub check and `fanoutread` are open;
- both hold gauges are built in f-resolver part (3), and f-ops keeps their inventory rows.
- `ENVOY_FANOUT_CONTEXT_CAP` is required, no default, from 2 to `listenerwire.CatchupSlotsMax` (64).
- `ENVOY_FANOUT_PROJECTS` holds at most `listenerwire.FanoutWakeProjectsMax`, 25; a longer list stops startup naming the setting.
- The omitted-source fault's seam is `scan.Config.Omit`, checked at the top of `scan.Partition.decide`.
- `service.Run` keeps `scan.New` as its arm until f-prune: no arm interface.
- The kept commit is 1c65ef184c05e63a325161820d31fe97ef47e8ae.
- The stage-b line (legion/INFRA-8633.stage-b) is pushed at e0f6bc98337d2aff35f6c8770adf30e2af44cae9: the kept commit, #9133's forward merge, #9239 at c6264e37, main at e36c277a and the five integrated slices (756c4c79 f-ops shared parts, 16426202 f-program, ac6801e1 the resolver's first parts, 75208242 f-visibility's first half, 6e0888d8 f-deployread, cc8b2116 Gazelle, e47cc649 textcheck, 2c2683e8 R_ctx, and the merge of 1c65ef18).
- Main moved `internal/clock` to `clock` and `clock/clocktest`.
- Verification v72 is approved (spec v96 unchanged): fanout-v-ops-replay's gauge case is six tests; spans a test chooses are at least 3 s and readings hold over 2 s within 1 s; only the lag read's timer runs on a fake clock of its own.

## The pod was replaced at 2026-12-24T15:18Z

Every workspace and every file under /legion/scratch/tmp was lost; only what was pushed survived. Your own transcript holds what you did: rebuild your change from it in the fresh workspace your task names, at e0f6bc98, then go on. From now on, after each step you finish and before the next, push your working copy so a pod loss costs nothing:
    jj -R <your workspace> commit -m 'wip(<your name>): <step>'
    setsid nohup bash -c 'timeout 1800 jj -R <your workspace> git push --remote origin --change @- > $TMPDIR/<your name>-push.log 2>&1; echo exit $? >> $TMPDIR/<your name>-push.log' </dev/null >/dev/null 2>&1 &

The push runs in the background because the pre-push leak check takes 5 to 10 minutes while several workers push; never wait on it in your turn, and read its log at your next step.

That pushes a `push-<change id>` branch; name it in your report. A wip commit is no final commit: the parent re-commits your work. If the pre-push hook refuses a push, send the parent its lines and change nothing to get past it.

## Session transcripts and the shared sessions database

Search a session's transcript from its local JSONL file, never by SQL on the shared sessions store (the database in OMP_SESSION_SQL_DSN_FILE, which every pod shares). On 2026-12-24 one regex query over omp_session_files_parts scanned about 679 GB for 72 minutes and held back vacuum for the whole instance until the controller cancelled it. Where SQL is unavoidable, run `SET statement_timeout = '60s'` first and select by `path COLLATE "C" LIKE '<prefix>%'` alone, which the path index serves; never a regex, a leading wildcard or a match on the content column.

## Rules from main that bind every line you write

- Comments: the root AGENTS.md says "Do not add comments except documentation comments on exported names and tool directives." Write no other comment: none on an unexported function, type, field or constant, and none inside a function body. A rule a reader needs goes in the package's doc comment (packages/envoy/AGENTS.md: "Each package's doc comment holds the rules of that package."). The existing comments stay until one cleanup commit after f-prune; do not delete or rewrite them in this round, except where your own change makes one false.
- Test sleeps: no new `time.Sleep` in a test. Wait on a fact with internal/testwait's `Until`, `Receive` or `Eventually`, move time with `clock/clocktest.Fake`, or use `synctest`.
- Test time: each new test passes well inside 60 s: wait on facts, move time with a fake clock where the code takes one, and let a long bound be only the failure deadline. Give each new test's measured time in your report.
- Never write `bearer <identifier>` in any text: the pod's leak check reads it as a token.

## Sources, in this order of authority

1. The plan: your block in the newest version (`dispatch doc-read --issue INFRA-8633 --artifact plan-md`).
2. The spec and Verification: `dispatch doc-read --issue INFRA-8633 --artifact spec` and `--artifact verification-md`.
3. The code: your own workspace.

Read these guides whole before your first edit: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/contracts/AGENTS.md (if you touch a wire type), docs/testing.md, docs/testing/a-go-test-that-opens-a-nats-client.md, docs/testing/a-go-change-commits-the-build-files-gazelle-writes.md.
Load skill://test-driven-development and follow it: a failing test first, for each behaviour.

## Your workspace and your paths

- Each worker has its own jj workspace, named in its task. Run every command with an absolute path; give jj the workspace with `-R`.
- Write only the paths your task gives you. Where you need a change to another slice's path, stop and say so in your report.
- Put each new Go file's entry in its package's BUILD.bazel by hand, following its neighbours; the parent runs Gazelle at integration.
- Write a changelog fragment for each behaviour change in packages/envoy/.changes/unreleased/, in the form of the files already there.

## Tests, controls and the pod

- A natslive test is a top-level `Test...` function in a file whose first line is exactly `//go:build natslive`.
- A control is a file packages/envoy/internal/fanout/controls/<name>.patch: a few lines naming the control, its fault and the tests it must fail, each test's exact `go -C packages/envoy test -tags natslive -count=1 -timeout <n>s -run '^...$' ./<pkg>/` command on its own line indented two spaces, a blank line, then a unified diff against the working tree that puts the fault in. A control fails its tests by its own command with `--- FAIL` and no timeout.
- The pod's memory is shared by every agent of this issue. Run every go build, test, vet and gofmt of more than a file under the build lock, one at a time: `flock -o -w 3600 /legion/scratch/tmp/impl8633s.xL862g/build.lock <command>`. Name the packages and tests you run; never `./...` of a module, never Docker, never Bazel, never a whole-package run of store, scan or router.
- A test run over about two minutes, or a batch of tests, goes to a builds Job: `bash /legion/scratch/tmp/impl8633s.xL862g/remote-go-test.sh <your workspace> <out prefix under $TMPDIR> <go test args>`. It applies your working copy's diff from the pushed stage-b commit (BASE, default e0f6bc98) and runs `go test` there, in about 6 to 8 minutes. Run it in the background and read `<prefix>.log` and `<prefix>.exit` when it ends.
- `go -C packages/envoy vet -tags natslive ./<each package you touched>/` and `gofmt -l` on your files before you report.
- Keep scratch under $TMPDIR. Delete only the paths you made.

## CI

If your assignment needs CI status, read the assigned head's checks once.
Report running checks as running.
Do not wait for or poll CI.
Never run `gh run watch` or `gh pr checks --watch`.
Do not loop or `sleep` around a CI read.
Return the result to your caller.
Your caller waits for CI on Envoy events.

## Your report

- The plan's items you built, each with its tests and controls, and each test's and control's result as you ran it (command and outcome).
- What you did not build, and why, with the plan's words.
- Every path you changed, and the scratch branch you last pushed.
- Each place you need another slice's path.
