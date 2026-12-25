# Part (11): the move-back endpoint (f-resolver)

Workspace: /legion/scratch/tmp/ws-p11. It is a git worktree, detached at 9bfed2fb3d, which is stage-b's newest local head. Commit there with git, `git -C /legion/scratch/tmp/ws-p11 commit -m 'wip(Part11): <step>' -- <paths>`, holding only your own paths. Do not push: send the parent each commit id in a progress note, and the parent pushes.

The plan's text for this part is /legion/scratch/tmp/impl8633s.xL862g/stageb/part11.md. It is plan v486's f-resolver item (11), verbatim. Read it whole: it is the requirement. Where this brief is shorter, part11.md wins.

Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you: the comment rule, no time.Sleep, tests well inside 60 s, the build lock, the shared sessions database rule, and the report form. Read also packages/envoy/AGENTS.md, docs/testing.md and docs/testing/a-go-test-that-opens-a-nats-client.md.

## What already exists at 9bfed2fb

- `listenerwire/moveback_sender.go`: `CheckMoveBackSender(h map[string][]string, rawHeaderLen int) error`, the sender rule's one home. Its tests are `moveback_sender_test.go` (a plain literal) and `moveback_sender_natslive_test.go` (the recapture under `testnats.StartWithCalloutAccounts`). Do not change those files: INFRA-9901 takes the first two byte for byte.
- `internal/testnats/callout.go`: `CalloutAccounts.Shared` and `Exporters`, which give a shared import.
- `service/hooks.go`: the `MoveOps` interface, `RegisterMoveBack` and `RegisterRetireEnd`, under part (2)'s hook rules.
- `scan.Partition.Retire` and the retire step, from part (2) (scan/hold.go). The retire step calls the retire-end hook.

## What to build (part11.md has the details)

1. **The subscription.** A queue-group subscription on the literal subject `envoy.fanout.v1.moveback`, in one queue group across the replicas.
   - A replica subscribes only after its hub check passes and before it reports ready.
   - It drops the subscription with its others when it stops serving, inside the table-declared drain limit.
   - The service subscribes nothing until `RegisterMoveBack` has registered a handler.
   - Before it calls the handler, the subscription computes `rawHeaderLen` = `Msg.Size()` less the subject, the reply and the payload, and calls `listenerwire.CheckMoveBackSender`. A request the check refuses is answered with nothing done.
2. **MoveOps' implementation.** `Retire(sid)`:
   - The owner of each partition that holds a context of the session publishes that context's retirement request, through its absence retirement path, under its copy fence.
   - Requests for partitions that another replica owns are forwarded on `envoy.fanout.v1.route.retire.<p>`. Each partition's owner subscribes it when the partition activates and drains it when the partition deactivates, in either layout.
   - Retire reports done only once each request is published, each partition that owns one of the session's contexts holds that context's retirement in its own heads view, and each such partition's retire-end hook has reported done.
   - It reports not done otherwise, including when no responder answers.
3. **The grant.** Add to `nativeaccounts.FanoutGrant` the queue subscription on `envoy.fanout.v1.moveback` and the publish of its answers on `_R_.>`. The retire forward falls under `envoy.fanout.v1.route.>`, which the grant already holds.
   - `TestTheFanoutUserIsRefusedOutsideItsPermissions` gains an admitted row for each.
   - Control: `controls/fanout-grant-no-moveback.patch`.
4. **The rig.** `fanouttest.RigConfig.Clients` (or a better name), opt-in: a `CLIENTS` account under an auth callout, as part11.md describes. It holds a shared import of FANOUT's export of `envoy.fanout.v1.moveback`. The export is rendered through a `nativeaccounts.Layout` field, and the layout gains no `CLIENTS`.

## Test and controls (natslive, written first and failing)

`TestTheMoveBackEndpointRetiresForTheOperatorAloneWhileServing`, in `service/moveback_live_test.go`, with every case part11.md lists. The small case is:
`go -C packages/envoy test -tags natslive -run '^TestTheMoveBackEndpointRetiresForTheOperatorAloneWhileServing$' ./internal/fanout/service/`

Controls, each failing the test by its own command:
- `moveback-answers-not-serving`
- `moveback-any-requester`
- `moveback-retire-done-on-publish`
- `moveback-retire-own-partitions-only`
- `moveback-retire-no-responder-done`
- `retire-done-without-end-hook`
- `end-hook-before-heads-view`
- `fanout-grant-no-moveback`

Each control patch starts with the header form the other controls use: its name and fault, "It must fail <Test>:", then the command.

## Pod rules (the pod is short of CPU and memory: the parent was OOM-killed at 04:03Z)

- Run one go command at a time, under the lock, `flock -o -w 3600 /legion/scratch/tmp/impl8633s.xL862g/build.lock`.
- In the pod, run only vet of the packages you touch, the new test by name, and `TestTheFanoutUserIsRefusedOutsideItsPermissions`.
- Run the service and scan package tests and the controls in one builds Job, through `/legion/scratch/tmp/impl8633s.xL862g/remote-go-test.sh`. It takes a jj workspace, so for this git worktree, read it and make a copy that diffs with `git -C /legion/scratch/tmp/ws-p11 diff --binary 9bfed2fb3d` instead. Launch at most one Job at a time, and retry a Job once on "cannot get credentials".
- Run gofmt on the files you change. BUILD.bazel entries are added by hand, since Bazel cannot run in this pod.
- Add a changelog fragment under packages/envoy/.changes/unreleased/.

## Report

Report each command with its outcome, each test's measured time, the red runs, every path you changed, and your commit ids.
If your assignment needs CI status, read the assigned head's checks once.
Report running checks as running.
Do not wait for or poll CI.
Never run `gh run watch` or `gh pr checks --watch`.
Do not loop or `sleep` around a CI read.
Return the result to your caller.
Your caller waits for CI on Envoy events.
