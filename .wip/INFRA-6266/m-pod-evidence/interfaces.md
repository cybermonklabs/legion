# m-pod historical replay interfaces

Baseline: `5dd96109c02aa298ac93eeeeada36be58cadc953`, extracted with `git archive`.
The overlay copies the common brief's runner/model files and the evidence drafts only.
No production Go source is overwritten.
`replay-baseline.sh` records the resulting tree in `baseline/tree.txt` and runs the replay by name.
The draft is not part of the model change; p11 owns its permanent integration.

## Real code and fixtures reused

| Rig | Reused symbols | What the draft reads |
| --- | --- | --- |
| U | `newPodUpdateRigWith`, `readyWorker`, `tick`, `awaitRound`, `awaitAsked`, `answersWithoutReport`, `reportsBackgroundWork`, `reportsNothingRunning`, `handle`, `clockAt`, `restart`, `settleAll`, `notices`; real machines, PostgreSQL store, workflow engine, production ask executor | Stored claims, exact round/answer/session state, `roundClock.roundBound`, pending delivery acknowledgement, actual fake-runtime calls and controller notice rows. |
| P | `newPauseDaemonRig`, `running`, `root`, `seed`, `boot`, `pauseProject`, `advance`, `handle`, `claim`, `awaitState`; production pause API and executor | Durable `project_pause_stops`, claim session, real runtime Suspend count. The executor decision is compared at the model's `decide-stop` scheduling point. |
| I | `newIdleRig`, `workflowRuntime.releaseIdlePods`, `idleRig.drain`, `releaseRuntime.reads`, `marked`, actual machine claim | Workspace-read decline, release mark, Sandbox teardown and suspension, through the real outbox lane. |
| S | `newRig`, `workerSpec`, `spawn`, `resumeNext`, `recreatePod`, `rigLauncherHello`, `redial`, `failedLaunch`, `advance`, `editPod`, `withOptions`, `withWorkspaceRead`, `fakeStore.retire/close`; real `sandbox.Runtime` | Tracked pod/Sandbox UID, Secret-read refusal, `Runtime.Probe`, `Runtime.PodDrift`, and orphan sweep deletion. The dirty-work reply is available on the real authenticated launcher connection, not an adapter predicate. |
| L | `newSessionRig`, real `launcher.Run`, `rig.told`, production environment merge/removal | What real generation 1 and 2 child processes receive as PostgreSQL/NATS address, monitor and lock variables. Environment is not claimed to prove a live service. |
| D | `newIdleWakeRig`, `awaitStartTask`, agent plans/reports, `awaitHeld`, `awaitReleased`, real daemon/Sandbox runtime/launcher | Real activity route, idle rule, tracked pod presence, release/hold records and daemon decision logs. |
| Worker stream | `startListener`, `resolver`, `dial`, `harness.connect`, real `Listener.register`, `harness.next` | Real frames and sockets; new-generation refusal or old Closed/new Hello order; same-generation duplicate refusal and log identity fields. The old socket remains open and sends no FIN. |
| Completion API | `newHandoffHarness`, `newHandoffGitHub`, `seedIssueAt`, `newLiveClaim`, `liveClaim.grant`, `testSupervisor.restart`, real `handoff/complete` handler | Actual authenticated HTTP status for old-contract-in-turn, current unknown-field, and open-round exception cases. A stored registration is changed as a fixture and restored through the real machine, not re-registered through a different lifecycle path. |
| Shared replay | `modelreplay.Quint`, `RunOptions`, `Replay`, `State`, `Record`, `List` from the existing public library | Pinned fixed-seed traces, decoded by the existing ITF implementation. `helpers.go` only resolves imported field names and type-checks decoded values. |

No new daemon simulator, fake recovery implementation, charging counter, hold-age counter or ITF reader is used.
Fake boundary inputs remain in the existing rigs; all actual decisions come from production code.
PostgreSQL is reached only through `LEGION_TEST_PG_DSN` and the package's existing clone/template teardown.
The daemon test binary gets its own external NATS server on kernel-chosen ports; its clients and resets remain the existing named fixture's.
No shared test postmaster is killed, reset or loaded with a large database.
No session store is read or copied by the replay draft.

## Case accounting

All these names are subtests of `TestIssuePodModelAgreesWithTheCode` in the named package.
No row below is an observed pass or red result until `baseline/replay.log` contains its run.

| Package/case | Existing path exercised | Intended observation / owner if different |
| --- | --- | --- |
| daemon/round_background | Production round open, answers, activity hold, grace and replacement | Existing work hold and bounded replacement retained; p10a if gate integration differs. |
| daemon/named_end | Round open/ask, shorter grace, restart, sweep | Target fixed end versus baseline current-grace recomputation; p6. |
| daemon/legacy_end | Legacy opening/restatement after setting change | Today's legacy reading retained; p6. |
| daemon/dirty_round, breaking_dirty | Workspace read through update rig and both round categories | Keep dirty nonbreaking disk; retain breaking-drift behavior. The baseline nonbreaking control opens through `newPodUpdateRoute(...).answered(...,requestedRound)` and uses its actual `runtime.DriftRoleOverlays` declaration, not a nonexistent constant. This checks the disk decision, not later start-waits opening support. |
| daemon/held_task | Answer holds a delivery, observed pod end clears round and sends it | Existing `leaveRound` behavior retained; p6 R-fold. |
| daemon/old_report | Every role answers, then a later turn makes its old settled report stale | No early replacement; also the Go negative control's target. |
| daemon/pause_subagent, pause_job | Real project pause over idle current-launch running work | Background hold missing at baseline; p10b. |
| daemon/pause_no_report | Same executor with no report | Compatibility control: stopped as today. |
| daemon/pause_late_report | Turn ends, then its report arrives | Ten-second settle-report window; p10b. A baseline difference can occur before the later report, at the first stop. |
| daemon/pause_turn_bound | Turn crosses ten minutes and ends | No mid-turn cut; at its end, stop with no new ten-minute wait. |
| daemon/leave_work | Existing `RequestSuspend` from daemon row over running reported work | New work hold missing; p10a. |
| daemon/look_bound | Existing held daemon suspension over a turn | New ten-minute row bound; p10a. |
| daemon/refresh_work | Existing `StalePlugin` path on a stale seeded claim with current-launch running work | New unbounded background hold; p10a, while m-claim owns refresh lifecycle/charges. |
| daemon/direct_stop | Existing operator suspension of idle process | Direct row compatibility, actual runtime stop. |
| daemon/idle_dirty, idle_unread, idle_clean | Real release/workspace-check/outbox | Existing dirty/unread protection and clean release controls. |
| daemon/full_daemon_idle | Real daemon, Sandbox runtime, launcher and role stand-in reporting subagent work | Keep then release through the production path, not only a fake runtime call. |
| sandbox/before_hello | Hand delete, controller remake, launch before hello rebind | Remaining R7 adoption defect; p11. |
| sandbox/after_hello | Same remake with current-token hello first | Existing preservation control; not a new defect. |
| sandbox/binding_error | Failed Secret read during real launch | Pod and sibling remain, only launch fails. |
| sandbox/silent_launcher, disconnected_launcher | Real Probe before and at five minutes | Baseline Alive/Uncertain rather than Gone; p9. |
| sandbox/content_drift | Actual fake-API ConfigMap and Secret are changed after launch; real PodDrift is called | No content reason at baseline; p6. |
| sandbox/no_digest | Old pod carries no content annotation | No invented content drift; p6 compatibility control. |
| sandbox/orphan_dirty | Authenticated launcher can report dirty work; tree is confirmed closed and claims retired; real orphan sweep | Old sweep deletes without a disk read; p10a orphan row. |
| sandbox/orphan_clean | Same sweep and a clean workspace | Existing orphan teardown control, in addition to the new gate. |
| stream/new_hello | Higher current generation resolves through real listener while old socket stays open | Baseline rejects it; p9 R5. |
| stream/same_hello | Same-generation duplicate; check old connection and refusal fields | Existing refusal retained; missing peer/token/bound-peer metadata is p9 R5. |
| launcher/service_environment | Real generation environment across two child generations | PostgreSQL owner-address control. Enabled NATS is explicitly an interface gap, not a behavioral failure or pass. |
| launcher/disabled_environment | Disabled launcher with inherited test service variables | PostgreSQL removal retained; inherited NATS address/monitor/lock removal is p3 behavior reachable without a future Config field. |
| api/old_completion | Persist an old plugin registration, restore the real machine in its task's turn, use an authenticated grant and an unknown-field body | Target 409 before decoding versus baseline decode-first behavior; p6 INFRA-3642 R3. |
| api/current_completion | Same real decoder on current contract | Unknown field remains 400. |
| api/round_completion | Old contract in an actual open machine round | The round's stale-contract exception remains; unknown current body field is 400. |

## Exact gaps, not blanket replay exclusions

| Obligation | Available baseline interface | Missing operation/state, or why this is not a baseline behavior verdict | Owner |
| --- | --- | --- | --- |
| Construct or pass a disruption permit; refuse zero/wrong target on every stop method | Existing `Suspend`, `Release`, `ReplacePod`, `ReplaceIssuePod`, `SuspendIssue`, `ReleaseIssue`, `CleanupTree`, orphan/launch paths | Their signatures have no Permit, and no `Disruption`, `StopKind`, `PodView`, `NewPermit` or `ErrNoPermit` exists. Calling a future signature would only fail compilation. Existing stop behavior is replayed through its actual entry points above. | p10a inventory/type-checking tests and first tests-only commit. |
| Project capacity suppresses/withdraws rounds; three-hour stored age, repeat-round ordinal and late-event fencing | U has real round machinery but its baseline runtime interface reads only drift/role/pod facts, not a project capacity snapshot | No caller or store operation records a project room-wait read, first hold age, withdrawn round or next ordinal. The Sandbox boot predicate is reachable and modelled/tested, but there is no shared baseline round-capacity entry point to wire it through. No adapter-owned age or injected fake grant is substituted. | p10b first tests-only commit; the permanent p11 adapter adds those operations. |
| Every pause bound/resume/cause combination after a background hold | Existing project pause API, durable AskedAt, executor and machine | Hold histories are reachable inputs, but the old executor stops at their first background decision. Replay stops at that earlier behavioral difference, rather than pretending to reach the target's later bound/resume state. The model still includes every later case and named regression. | p10b. |
| Launcher heartbeat transport and stored last-answer time | `Runtime.Probe` observes connected/disconnected launcher state | No ping/check frame or last-answer record exists. The five-minute observation difference is reachable and replayed; transport implementation is not represented by a made-up heartbeat timestamp in Go. | p9. |
| Full diagnostic record, grace-zero delete, failed-comment fallback and second-hang history | Probe can expose the lack of detection; Kubernetes clients can read ordinary pod state | No hung diagnostic/delete operation or six-hour history is reachable after that old Probe behavior. The trace stops at the earlier observation difference. A helper that deletes the pod itself would test the helper, not the daemon. | p9's first tests-only commit. |
| Fresh-session HTTP acceptance after hung replacement | Actual API recovery exists; Sandbox private rig can Probe | No hung replacement exists first, and a Sandbox same-package test cannot call API-private freshSession; Go internal/private boundaries prevent importing the daemon rig into Sandbox. The existing full daemon D route is used for its reachable idle path, not claimed to implement hung recovery. | p9/p11 API integration. |
| Launcher-owned enabled NATS and restart/real service survival | L runs actual child generations and actual PostgreSQL environment policy | `launcher.Config` has no TestNATS field, supervisor or NATS environment policy. The missing field is reported as `INTERFACE GAP`, never silently mapped to an adapter flag. The daemon D rig starts separate role launchers without RolesDir/TestPostgres and cannot prove shared PID-1 service lifetime as written. | p3; p11 c-gate-live (4). |
| Kill/restart a real test postmaster for lifetime proof | Existing PostgreSQL supervisor and launcher rigs | This pod's test server is shared by other workers and may only be used through LEGION_TEST_PG_DSN. The draft does not kill/reset it or start a second PostgreSQL server to simulate ownership. Environment-only L evidence is explicitly not the live proof. | p11 live proof outside this pod. |
| New stored end, state/read_record response and exact log wording | Real effective `roundBound`, actual rows/prompts/logs are readable | No fixed-end column exists at baseline. The effective behavior difference is replayed; a nonexistent column is not queried and called a behavioral failure. New contract bands/rendering are code-part tests. | p6, p10a/p10b, p11 as mapped in README. |
| Whole tree cleanup authorization and fleet-wide limit pruning/log aggregation | Store cleanup reservation and existing runtime callbacks | Those ownership/serialization protocols remain their existing Go tests and adjacent models. The draft tests pod effects and retained workspace rules, not a second tree lifecycle, limiter or transactional store implementation. | m-fold/m-claim boundaries; p10a callback/permit inventory and p10b fleet tests. |

The first-code-commit allowance is narrow: use it only where a missing shared interface above prevents a behavioral test at 5dd96109.
A compile error, missing tool, failed fixture startup or absent future field is not a behavioral counterexample.
Any additional replay difference not already covered by a requirement must be reported before it can be classified as complete.

## Current evidence status

The final check batch and historical replay have not been run by this worker.
`compile.log` records the granted compile-only run: exit 1 after 802.31 s, for the draft's undefined `runtime.DriftRoles` identifier.
The source was corrected to the actual baseline declaration `runtime.DriftRoleOverlays`, and the nonbreaking control now uses the existing controller route.
That is a draft compilation correction, not a behavioral finding or a proven missing interface.
The corrected draft and subsequent additional cases have not had another Go run.
`check-batch.sh` records every final command/output/status, and `replay-baseline.sh` records the actual historical tree and named test run.
No unrun control is called a pass and no source hypothesis is called a measured defect.
