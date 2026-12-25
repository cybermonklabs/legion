# Brief: block mm-vmail, first worker (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (rules, pod limits, controls form, report), then:
- your block `blocks/mm-vmail.md` (plan v65's text is the same as v60's for this block) and `blocks/rows-header.md` with `blocks/rows-mm-vmail.md`;
- `blocks/_global-constraints.md`, `blocks/_decisions.md`, `blocks/_how-confirm.md` (sections "On the remote route", "The negative controls", "The rig cases' small cases", "One test per case");
- Verification v17 (`verification-v17.md`): `v-suspended-mail`, cases (1) to (10) and its left-out list. Each case test follows those words; a left-out clause is left out and its responsible issue goes in your report (for the check result), never in a source comment;
- INFRA-8633's `f-joined` block text, `blocks/8633-f-joined.md`: the form your rig follows (see "The rig" below);
- the reports of the blocks whose code your cases drive: `report-mm-rig-2.md` (stand-ins), `report-mm-service.md` (service wiring, `service.ProgramOptions`, `Options.Marks`), `report-mm-apply*.md`, `report-mm-wakes.md`, `report-mm-moveback.md`, `report-mm-restore*.md`, `report-mm-ends.md`, `report-mm-listener.md`.

## Goal of this worker
Build `packages/envoy/internal/fanout/markcheck` (natslive, test code only): the joined rig `rig.go` with the helpers the block lists, `markcheck/catchupmain` (since `cmd/catchup` binds `unboundHistory{}` as its `ProfileHistory`, `cmd/catchup/main.go:128`), and the case tests `TestMarksVMail1` ... `TestMarksVMail10` in the block's order, starting with the block's small case `TestMarksVMail2b`. Then each control the vmail rows name: where `controls/<name>.patch` already exists (earlier blocks wrote many `mm-vmail-*` patches against their lower-level tests), reuse it and record which lower-level test it already fails; where it does not exist, write it and prove it against its named lowest-level test first.

## The rig
INFRA-8633's `f-joined` (`internal/fanout/service/joined_live_test.go`) is not on any INFRA-8633 branch yet, and its architect agreed that INFRA-9512 builds markcheck's rig from f-joined's text, in test code only, and takes that file's helpers when it lands. Where f-joined's text leaves a decision open (an account, a placement, a grant, a setting), do not choose: stop that part, write the question in your report and return, or message your caller; your caller asks INFRA-8633's architect, so the two rigs do not drift apart.
Case (8)'s move tool stand-in: the block says to ask the architect before writing case (8) where the listener-side step of the move back is not on `main` and INFRA-7053's spec does not state it. Check `main` (`git show origin/main:<path>`, `git grep` on `origin/main`) and INFRA-7053's spec (`dispatch doc-read --issue INFRA-7053 --artifact spec`), and report what you found before writing case (8).

## Running the cases
The cases are heavy joined-service runs: they never run in this pod. In the pod, only compile and vet (`go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/markcheck/...`) and run the lower-level package tests by name, one at a time.
The cases run on the remote route at a pushed commit:
1. Make your own git worktree under `$TMPDIR` (`git -C /legion/workspaces/cybermonklabs/legion/infra-9512 worktree add --detach <dir> <snapshot commit>`), where the snapshot commit is the shared tree's latest snapshot, `git -C /legion/workspaces/cybermonklabs/legion/infra-9512 rev-parse origin/scratch/INFRA-9512-implementer` after `git fetch origin scratch/INFRA-9512-implementer` (your caller pushes a fresh snapshot regularly; tell your caller when you need a fresher one).
2. Copy your files (markcheck, your control patches) from the shared tree into the worktree, commit there with `git -c user.name=... commit` (your own scratch commit; it is never the issue branch), and push it alone: `git -C <dir> push origin HEAD:refs/heads/scratch/INFRA-9512-vmail` with a 30-minute timeout (the pod's pre-push leak check takes 4 to 7 minutes). Never push any other ref.
3. Run `"$LEGION_REMOTE_TEST" --ref <full sha> --go packages/envoy ./internal/fanout/markcheck --tags natslive --run '^TestMarksVMail2b$' -v --p 1 --timeout 20m > <log under $TMPDIR> 2>&1` (async, timeout about 60 minutes). Remote runs use no pod memory: you may run several at once, but keep at most one push at a time. Keep each whole log.
4. A control's case run: a second commit with the patch applied on top, pushed to the same ref, run the same way; it must fail the case at the clause the control breaks.
Measure and report `TestMarksVMail2b`'s time on the remote route (the handoff note needs it). Cases are not bound by the 25 s rule (they are record runs on the remote route), but report each case's time.

## Dependencies still in progress
- MmService owns `internal/fanout/service/` (settings, Options, hooks, series): use its exported API, never edit its files; a change you need there goes to it by `write agent://MmService`.
- MmAlerts owns `packages/envoy/alerts/` (the five mark rules and their promtool tests): the controls `mm-vmail-no-hour-alert` and `mm-vmail-alert-on-unread-wake` target the rule test `envoy_marks_copy_unhandled_hour`; leave those two until your caller tells you MmAlerts is done.
- MmRestoreF owns `scan/marks_restore*` and its tests.
Other writers edit the same tree. Your writable paths: `packages/envoy/internal/fanout/markcheck/` (new) and the `controls/mm-vmail-*.patch` files your rows name that do not exist yet. Re-read each file before each edit. If another worker's half-written file breaks the build, work in a scratch copy and re-run once it builds.

## Checks
- `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/markcheck/...` clean; `gofmt -l` on your files empty.
- `TestMarksVMail2b` passes on the remote route at your scratch commit, with its time; then each case in order.
- Each control: its lowest-level test fails with it (in the pod, by name), and its case fails with it on the remote route.
- Every patch under `controls/` applies (`git apply --check`) on the shared tree.

Report path: `/legion/scratch/tmp/impl9512/report-mm-vmail.md`, kept current, ending with "Where to resume".
