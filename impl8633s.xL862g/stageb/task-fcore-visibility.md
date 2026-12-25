# The core decides a project's visibility by the pass lines (f-core fix)

The rule below is confirmed. Build on ResolverRest's contract-only commit 28df2327964909bfcf76bc62a33e67cb433a926a, which adds `pass_visibility` and `pass_visibility_revision` to `FanoutAuthorityState`. Its protocol files (route.go, eligibility.go, protocol.go) are the newest form of the core.
Workspace: make it first with `timeout 900 jj -R /legion/workspaces/cybermonklabs/legion/infra-8633 workspace add /legion/scratch/tmp/ws-fcore --name fcore -r 28df2327964909bfcf76bc62a33e67cb433a926a`. Work only there, and commit with `jj -R /legion/scratch/tmp/ws-fcore commit -m 'wip(FCore): <step>' <paths>`.
ResolverRest is still editing service.go and scan.go in its own workspace, for its boundary wait. Keep your edits to those two files to what the deletion needs.

Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first.
Its rules bind you: the comment rule, no time.Sleep, tests well inside 60 s, the build lock, the shared sessions database rule, background pushes and the report form.
The pod has 2 CPUs.

## The defect

R6 of spec v100 (/legion/scratch/tmp/impl8633s.xL862g/stageb/spec-v100.md, line 180) says: "Fan-out takes `originVisibility` from the pass records: the visibility in force at the source's position, under the freshness rule of a repository set. A visibility that is not fresh is unknown, and an unknown visibility permits nothing beyond the listed projects and project-less mail."
Plan v486's f-core says the same.

At stage-b the core decides from a different source.
`protocol/route.go:131-141` (`permitsScope`) calls `p.cfg.Visibility`, which is `service/visibility.go`'s `privateProjects`: a 30 s cache of the private-projects bucket, with no revision, wired at `service/service.go:130`.
`protocol/authority.go:180-212` (`applyPass`) takes from each pass line only its repository-read outcome.

So f-visibility's confirmation (`store/visibility.go:162-167`, `confirm`) names `fanout_applied_revision` r on a premise the core does not meet: "a partition decides each source by the newest pass record before it".

## The rule (the architect, Envoy 2026-12-24T21:26Z)

The newest trusted pass line that names the project before the source decides.
A line with no visibility, from a failed read or emptied by the lagging rule, makes the project's visibility unknown, and an older public line does not outlive it.
A line with a visibility holds within the repository-set freshness window (`within`, `authority.go:250-255`) and is unknown after it.
This follows R6's "a failed read gives the project no visibility" and its fail-closed rule.
The repository sets differ on purpose: there a failed read keeps the older set while it is fresh.

## Change

1. In `applyPass`, for each line that `decides` the source's identities, keep the line's visibility and `visibility_revision` in the partition's per-project state (`p.state.Authority[project]`). Use `pass_visibility` and `pass_visibility_revision`, beside `PassSeq` and `PassAt`.
   - A line with no visibility clears them.
   - A change of stream identity clears them, as it clears `PassSeq`.
   - Keep the time the line's pass covered, so freshness can be judged. If `PassAt` already serves, say so in your report.
2. `permitsScope` takes the origin project's visibility from that state at the source.
   - It is unknown where the state holds none, or where it is not fresh for the source.
   - A copy with no project has no visibility to read, as today.
   - GitHub copies call the predicate with each fresh project of the set and its visibility, by the same rule.
3. Delete `protocol.Config.Visibility`, `scan.Config.Visibility` (scan.go:216-219, 357) and its two pass-throughs (scan/partition.go:424, 598), `service/visibility.go` and its wiring at service.go:130.
   - Delete `protocol.VisibilityReader` from the core. The authority writer still reads Dispatch's membership answer through `store.Config.Visibility` (store/authority.go:78; `store.NewDispatchVisibility`). Declare the interface it needs in `store`, the package of its only remaining caller and its only implementation, and keep its behaviour unchanged.
4. Update every caller that sets the deleted fields.
   - The test rigs: protocol, scan, router, replay, fenceproof and the store tests listed by `grep -rln 'Visibility:' --include=*_test.go internal/fanout`.
   - Stage-b's `cmd/fanoutproto`, which has its own bucket reader (main.go:409-440) and passes it in. On stage-b it decides as production does. The deciding run uses 1c65ef18's build, so this changes nothing measured.
5. The size: if `FanoutAuthorityState`'s encoding grows, the size test and `FanoutPersistedKinds` move with it. ResolverRest's commit already sizes the new fields: check that its numbers still hold.

## Tests (natslive, written first, each failing before the change)

- In `protocol/eligibility_live_test.go`: `TestAProjectsVisibilityIsThePassLineInForceAtTheSource`.
  - A private line at revision r, then a source of the project, decided while the bucket the old reader read still says public. A `public` scope of another project gets no copy.
  - A later public line, fresh, then a source: the copy goes.
  - A line with no visibility (a failed read), then a source: unknown. A context that lists the project still gets it, and a `public` scope does not.
  - An older public line, still fresh, then a newer line with no visibility (a failed read, and in a second subtest a line the lagging rule emptied), then a source: unknown. A `public` scope of another project gets no copy. The architect asked for this case.
  - A line older than the freshness window: unknown.
  - Its controls:
    - `controls/visibility-read-from-the-bucket.patch` puts the bucket reader back in `permitsScope`. Show that it fails the first case.
    - `controls/no-visibility-line-keeps-the-older-line.patch` keeps the older line's visibility past a newer line with no visibility. Show that it fails the older-public-line case.
- In `store/visibility_live_test.go`: `TestAConfirmationNamesARevisionOnlyAfterEveryPartitionDecidedASourceByALineAtOrAboveIt`.
  - Two partitions. One is held behind the pass record by the rig's proxy.
  - Before the held one decides a source after the line at r, no line names `fanout_applied_revision` r.
  - After it does, a line names r.
  - Assert the partitions' own decisions, which are their copies or their absence, beside the writer's line.
  - Say whether `TestTheAppliedRevisionWaitsForEveryPartitionAndNeverFalls` (store/visibility_live_test.go:253) already covers this. If it does, extend it instead of adding a test, and name the control that breaks the premise.
- Run the existing eligibility, scan, router and replay tests that the deletion touches. Run `go -C packages/envoy vet -tags natslive` on every changed package. Use the build lock.

## Report

Report each command with its outcome, each new test's measured time, the red runs, every path you changed, the rule as the architect confirmed it, and your wip commit ids.
Do not push.
