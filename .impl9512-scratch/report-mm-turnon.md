# Report: block mm-turnon (INFRA-9512), worker MmTurnon

Status (round 3): judge, command, adapters, plan v66's `--owner-serves-label`, the architect's `--hub-release`,
the fanouttest stand-ins and the store rows are built and pass; the 24 controls are in `controls/` and proven (see
"Controls"); the rig cases are not started. Workspace `/legion/workspaces/cybermonklabs/legion/infra-9512`. No
commit, no jj/git write.

Code-rules vet of `turnon` (fresh `GOCACHE`, through `podgo.sh`): `go vet -vettool=$S/code-rules
./internal/fanout/turnon` exit 0, first cold run 332 s; the same with `-tags natslive` exit 0.
fanouttest stand-ins (natslive, through `podgo.sh`): `--- PASS: TestScrapeTargetAnswersTheSelectors (0.02s)`,
`--- PASS: TestPolicyStoreHoldsTheRules (0.00s)`, `ok .../fanouttest 0.204s`. They passed on their first run, so
no red was seen: the helpers were written before the test.
Store rows (`store/marks_live_test.go`, subtest "the turn-on read's planted-key listings through turnon.BusStores"
of `TestEveryMarkListingPages`, run by name through `podgo.sh`): first run failed on my test, not the code
(`marks_live_test.go:779: answered.* through ListKeys holds [], want [...]`: run alone, it had no answered keys,
which the previous subtest plants), so it now plants its own; then `--- PASS: TestEveryMarkListingPages/the_turn-on_read's_planted-key_listings_through_turnon.BusStores (0.04s)`,
`ok .../store 7.213s`. `BusStores` existed before these rows, so they were not seen failing against missing code.

## Where to resume: the rig cases (only what is left)

Write `packages/envoy/internal/fanout/markcheck/marks_vproduction_live_test.go` (natslive) with
`TestMarksVProduction1`, `TestMarksVProduction2` (each fault but `--population`'s) and
`TestMarksVProductionObject`, run each scaled then record on the remote route through `markcheck/remote-case.sh`
at a pushed scratch commit, and record each control's case run (the "then" test in each control's header).

Each case builds `turnon.Inputs` by hand (owner-serves of `stackOwner`-like entry, `OwnerServesLabel`
`example.com/owner-serves`, `HubRelease` `hub-a`, `MarkOwners` the rig's owners, `MarksOnObject`
`gs://marks-on/stack`, a small population), runs `turnon.Read` with these Sources, and judges with `turnon.Judge`:

- `NATS`: `turnon.BusStores(r.Ops.Leader("KV_envoy_session_marks"))`. In the joined rig every store sits in STORE
  (`joinedPlacement`), so that one operator client answers STREAM.INFO of all four streams and CONSUMER.INFO of
  the end readers.
- `MarksObject`: the rig's reader of `r.Object` (`marksobject.New("gs://marks-on/stack", ...)`, rig.go:158);
  `r.Object.Set(...)` plants absent/found/failing.
- `Series`: `fanouttest.NewScrapeTarget(fanouttest.ScrapeTargetOptions{Release: "hub-a", Fanout: []http.Handler{
  f.Handler(), ...}, Roles: []http.Handler{role.Registry().Handler(), ...}, Listeners: ...})`; a planted listener is
  `{Planted: fanouttest.ListenerAtZero}` or `{Planted: fanouttest.ListenerWithoutSeries}`.
- `Policies`: `fanouttest.NewPolicyStore(t, filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))`;
  `Remove`/`Change` plant a missing or disabled policy.
- `Owners` and `Deployment`: small in-test stand-ins (an OwnerReader answering the owner's labels; a
  DeploymentReader answering fan-out's env: `ENVOY_MARKS_ON_OBJECT`, `ENVOY_FANOUT_OWNER_LANES`,
  `ENVOY_FANOUT_PARTITIONS`), since the rig has no GKE or Kubernetes; (3), (4) and (7) are the infra module's.
- `TestMarksVProductionObject`: three `r.StartFanout` replicas, `turnon.WaitObject(ctx, scrape, "hub-a",
  deadline)` while one replica's object read is held absent, then present.

Rig changes the three cases need (ask MmVmailC; none exists today):

1. **Listener scrape target.** The markcheck rig runs no listener (`grep` finds none in `markcheck/`). Proposed:
   `func (r *Rig) StartListener(t *testing.T, member int) *Listener` with `Listener.MetricsURL() string`
   (the listener's own `/metrics`, which serves `envoy_listener_mark_families_private`), so a case passes
   `fanouttest.ListenerTarget{URL: l.MetricsURL()}`. If a real listener is too heavy for these cases, the planted
   targets alone cover the faults, but (1)'s pass clause then judges no real listener.
2. **Role stand-ins.** `fanouttest.NewRoleService(t, rig, member, ops)` exists (`fanouttest/roleservice.go:63`,
   with `Registry()`, `SetLegacyPathRoles`; it exports `envoy_roles_marks_reader_ready` once its fenced read
   answers). Proposed: `func (r *Rig) StartRoleServices(t *testing.T, n int) []*fanouttest.RoleService` on members
   0..n-1, so (2)'s "older replica with no such series" is a second target whose registry lacks the series (an extra
   `http.Handler` serving a registry without it).
3. **envoy_fanout byte limit.** fanouttest's declared envoy_fanout has no `max_bytes` (topology's fixed settings
   have none), so `store_room.envoy_fanout` fails "no byte limit". Proposed: `fanouttest.Options.FanoutMaxBytes
   int64` (applied to the state row in `declared`, as `MarksMaxBytes` is to the mark rows) and
   `markcheck.RigOptions.FanoutMaxBytes`. (MmVowner may be editing `fanouttest.go`; coordinate through Main.)
4. **Mark bucket sizes.** `RigOptions.MarksMaxBytes`/`EndsMaxBytes` exist. Proposed helper in markcheck:
   `func turnOnLimits(p turnon.Population, owners uint64, partitions uint32) (marks, ends, fanout int64)`, each
   `ceil(need × 10 / 7)` of `topology.SessionMarksNeedBytes(L, S)`, `SessionEndsNeedBytes(L, S, O)` and
   `FanoutMarkTermsBytes(L, S, O, P)`. At L = 0, S = 0, O = 1, P = 1 these are about 0.71 GB, 0.14 GB and 1.5 GB
   (M = 21,700 dominates; no smaller population exists). Every rig server reserves all three at three replicas;
   testnats' cluster config sets `jetstream {}` with no `max_file_store` unless `StoreRoom` is set, so check the
   runner's disk before the scaled run, and do not set `StoreRoom` (its /dev/shm is 64 MB in the pod).

Not run in this round: Gazelle (Main's), the Bazel confirm set (remote route), and the infra module's
`go_vet_live`.

## Round 2: the label key and the hub release

- `turn-on-read` takes two more required committed inputs, refused like the others (missing flag, no
  `<commit>:`, a commit not 40 lower-case hex digits: exit 2; another commit: a failed check named
  `owner_serves_label` / `hub_release`, exit 1): `--owner-serves-label <commit>:<key>`, which must be a Kubernetes
  label key (INFRA-9901's `isLabelKey` in `check_read.go`; else exit 2), and `--hub-release <commit>:<release>`, a
  DNS label of 1 to 54 bytes (else exit 2). The key goes to `turnon.Inputs.OwnerServesLabel`, the label step's
  only key; the release to `Inputs.HubRelease`. A refused key leaves the owner checks out; a refused release leaves
  the series, role and listener checks out. `wait-object` takes `--hub-release <release>` (no commit: it has no
  applied commit) beside `--deadline`.
- No copy of the key remains: `git grep -n 'theorem' -- packages/envoy/internal/fanout/turnon
  packages/envoy/infra/fanoutcmd` prints nothing (INFRA-9901's keyed commit already removed check_read.go's lines
  and rewrote `deployment.json`). The test mark owner is `example-mark-owner`; tests use check_read_test.go's
  `standInLabel` (`example.com/owner-serves`) and the release `hub-a`.
- check_read helper reading the old constant: none. `gkeOwners` calls only `getCluster` and `newKubeAPI` and
  decodes the labels itself; it never called `holdsOwnerServesRules`.
- Scrape jobs and names, all from the release (`turnon/targets.go`, one place):
  - fan-out `job="<release>-fanout"` (`FanoutJob`), and fan-out's Deployment `<release>-fanout`, which the
    in-cluster read gets: the hub in this repository renders no fan-out, so I used the same rule (a PodMonitoring
    named after its workload);
  - role service `job="<release>-roles"` (`RolesJob`), the architect's form;
  - listeners `job="<release>-listener"` (`ListenerJobs`): `clusteredHubListenerName(release)`,
    `packages/envoy/infra/gcp/clusteredhub_listener.go:62`. The PodMonitoring form is `clusteredhub_kube.go:180`
    (the hub's own, named `s.name`, the release) and `clusteredhub_catchup.go:433` (named
    `clusteredHubCatchupName(release)`, :327). The hub's listener has no PodMonitoring in this repository; the
    capture's `envoy-nats-listener` job matches `<release>-listener` for release `envoy-nats`. The capture's other
    listener job, `envoy-listener` (a Deployment the hub does not render), is not read: **open for the
    architect** whether a listener outside the hub (beside Dispatch) must read 1 too, and under which name.
- Runs after the change (pod, through `podgo.sh`): turnon's four pure tests PASS; the 15 fanoutcmd tests and
  `TestHelpNamesVersion` PASS (`ok .../fanoutcmd 3.700s`, `ok .../cmd/envoy-infra 0.036s`); `go vet` of both infra
  packages clean; gofmt clean. New rows: judge "an owner labelled under another key alone"; command rows for a
  missing / commitless / non-key label and a missing / commitless / non-name release (exit 2, no read), and each at
  another commit (failed check, exit 1); wait-object without or with a bad release (exit 2).
- Outside my list, as Main allowed: `packages/envoy/alerts/BUILD.bazel` exports_files visibility adds
  `//packages/envoy/internal/fanout/turnon:__pkg__`; `packages/envoy/infra/README.md` gains the two command entries
  (no doc page; each points at its `--help`).

## Files changed

New, `packages/envoy/internal/fanout/turnon/`:
- `turnon.go`: types (Owner, NamedOwner, Owners with `Expected()`, Population, Refusal and the input names, Inputs,
  Sources, the reader interfaces StoreReader/SeriesReader/PolicyReader/OwnerReader/DeploymentReader, ErrMissing,
  Selector with PromQL `String()`, Sample, Policy, Channel, Reading and its parts, Check, ObjectReport, Report).
- `targets.go`: scrape jobs (`envoy-fanout`, `envoy-roles`, listeners `envoy-listener`, `envoy-nats-listener`),
  ReplicaSeries/PartitionSeries, role and listener series names, PolicyNames, OwnerServesRules.
- `judge.go`: `Judge`, `Report.Passed`, every check; `plantedListings`.
- `read.go`: `Read` (every read; each error kept in the Reading), `seriesSelectors`.
- `stores.go`: `BusStores(*bus.Client)`: STREAM.INFO / CONSUMER.INFO on the client's connection with bus' leader
  rule, `ListSubjects` for mark.*, `StreamStatus` pages for envoy_fanout's prefixes.
- `wait.go`: `WaitObject` (polls each second).
- `BUILD.bazel` (hand-written; Gazelle not run): `turnon_test` small/deadline 60, `turnon_natslive_test`
  go_tagged_test of it, small, deadline 60, `services = []`, `tags = []`.
- Tests: `judge_test.go` (TestJudgeFailsEachFault, TestJudgePassesAnOffStackWithNoOwners), `wait_test.go`
  (TestWaitObjectWaitsForEveryReplica), `policies_test.go` (TestThePolicyNamesAreTheMarksRulesAsRendered, mine),
  `read_live_test.go` (natslive, package turnon_test: TestTheTurnOnReadListsBothBuckets).

New, `packages/envoy/infra/fanoutcmd/`:
- `turn_on_read.go`: `turn-on-read` usage and command, `ParseCommittedInput`, `ErrAnotherCommit`, `DecodePopulation`
  (S rounded up), `DecodeOwnerServes`, `turnOnAPIs`, `buildSources`, `connectStores` (bus.Connect with
  `WithCredential(nats.UserCredentials(path), nil)`, `WithoutStreamSubjects`, `WithRemoteNATSAuthorization(true)`),
  ADC credential with its project.
- `turn_on_adapters.go`: `gkeOwners` (GKE clusters.get, refuses no endpoint / no CA, then kubeAPI GET),
  `fanoutDeployment` (in-cluster token and CA, Envoy's namespace, Deployment `envoy-fanout`, literal env only),
  `readInCluster`, `promSeries` (Managed Prometheus query API, adds `namespace="<own namespace>"`),
  `monitoringPolicies` (monitoring/v3 policy list by `display_name = "<name>"`, channel list by `name = "<name>"`).
- `wait_object.go`: `wait-object --deadline <duration>`.
- Tests: `turn_on_inputs_test.go`, `turn_on_adapters_test.go`, `turn_on_read_test.go`, `turn_on_standins_test.go`
  (stand-ins of GKE, two clusters' Kubernetes APIs, Cloud Monitoring, Managed Prometheus, Cloud Storage, and an
  in-memory StoreReader; built from mm-fixtures' captures).
Changed: `fanoutcmd/command.go` (two rows in the verbs table), `fanoutcmd/BUILD.bazel` (srcs and deps by hand;
Gazelle not run), `infra/cmd/envoy-infra/main_test.go` (TestHelpNamesVersion names the two new usage lines).

## Checks run (last runs, on the final edits of steps 1 and 2)

`go -C packages/envoy test -p 2 -tags natslive -parallel 1 -count=1 -v ./internal/fanout/turnon -run '^(TestTheTurnOnReadListsBothBuckets|TestJudgeFailsEachFault|TestJudgePassesAnOffStackWithNoOwners|TestWaitObjectWaitsForEveryReplica|TestThePolicyNamesAreTheMarksRulesAsRendered)$'`
```
--- PASS: TestJudgeFailsEachFault (0.03s)
--- PASS: TestTheTurnOnReadListsBothBuckets (5.11s)
--- PASS: TestThePolicyNamesAreTheMarksRulesAsRendered (0.00s)
--- PASS: TestJudgePassesAnOffStackWithNoOwners (0.00s)
--- PASS: TestWaitObjectWaitsForEveryReplica (0.00s)
ok  	github.com/sjawhar/envoy/internal/fanout/turnon	9.915s
```
`GOWORK=off go -C packages/envoy/infra test -p 2 -parallel 1 -count=1 -v ./fanoutcmd -run '^(TestParseCommittedInputRefusesAnotherCommit|TestDecodePopulationRefusesAMissingFigure|TestDecodeOwnerServes|TestMarksVProduction2OwnerServes|TestTheTurnOnReadCommandPrintsOneReportAndExits|TestTheOwnerReadGoesThroughTheNamedCluster|TestAClusterWithoutEndpointOrCAIsRefused|TestThePolicyReaderReadsPoliciesAndChannels|TestTheSeriesReaderAnswersPromQL|TestMarksVProduction2Population|TestMarksVProduction3|TestMarksVProduction4|TestMarksVProduction7|TestTheWaitObjectCommandExitsByItsWait|TestTheCheckReadModeExitsByItsSteps)$'`
```
--- PASS: TestTheCheckReadModeExitsByItsSteps (0.33s)
--- PASS: TestTheOwnerReadGoesThroughTheNamedCluster (0.03s)
--- PASS: TestTheWaitObjectCommandExitsByItsWait (2.06s)
--- PASS: TestMarksVProduction7 (0.22s)
--- PASS: TestMarksVProduction4 (0.20s)
--- PASS: TestMarksVProduction3 (0.13s)
--- PASS: TestMarksVProduction2Population (0.30s)
--- PASS: TestMarksVProduction2OwnerServes (0.10s)
--- PASS: TestTheTurnOnReadCommandPrintsOneReportAndExits (0.78s)
--- PASS: TestDecodeOwnerServes (0.00s)
--- PASS: TestDecodePopulationRefusesAMissingFigure (0.00s)
--- PASS: TestParseCommittedInputRefusesAnotherCommit (0.00s)
--- PASS: TestTheSeriesReaderAnswersPromQL (0.01s)
--- PASS: TestThePolicyReaderReadsPoliciesAndChannels (0.04s)
--- PASS: TestAClusterWithoutEndpointOrCAIsRefused (0.02s)
PASS
ok  	github.com/sjawhar/envoy/infra/fanoutcmd	4.281s
```
First measured `GOWORK=off go test ./fanoutcmd` run in the pod (cold compile included): 125.6 s wall to a build
failure, then 56.8 s, 113.5 s (with vet) and 50.5 s warm.
`GOWORK=off go -C packages/envoy/infra vet ./fanoutcmd`: no output (clean). `gofmt -l internal/fanout/turnon
infra/fanoutcmd infra/cmd/envoy-infra`: no output, after `gofmt -w` of `turn_on_read_test.go`.
Not run: the code-rules vettool vet of `turnon`, `TestHelpNamesVersion`, any Bazel.

Red runs: every turnon test failed on stubbed bodies (`the passing stack's report passed false with checks []`,
`WaitObject returned after 0 polls`, `planted_keys ... (found false)`); the policy-names test is data and passed at
once. The fanoutcmd tests ran red on stub functions (`TestTheOwnerReadGoesThroughTheNamedCluster` panicked on the
nil reader), then all passed on the first run of the implementation.

## Using the change

Built `envoy-infra` to `/legion/scratch/tmp/tmp.dI7nC6C65T/envoy-infra`:
- `fanout marks turn-on-read --applied-commit abc`: `missing --host-users, --mark-owners, ...` and the usage, exit 2.
- All flags with `--nats-creds /nonexistent`: `--nats-creds names no file that can be read`, exit 2.
- `fanout marks wait-object --deadline soon`: `invalid value "soon" for flag -deadline`, exit 2.
- `fanout marks wait-object --deadline 15s` in this pod (real ADC, real in-cluster namespace `builds`, real Managed
  Prometheus, read only): `at its deadline ..., up lists no envoy-fanout target`, exit 1.

## Decisions and departures

1. `Sources.NATS` is the interface `turnon.StoreReader`, built by `turnon.BusStores(*bus.Client)`, not
   `*bus.Client`: the infra module's tests run the whole read on stand-ins with no NATS server; the natslive test
   and the markcheck cases run `BusStores` on real servers.
2. `bus.StreamStatus`/`ConsumerState` lack the compared settings, so `BusStores` asks STREAM.INFO and CONSUMER.INFO
   itself with bus' leader rule; listings use `ListSubjects` (mark.*) and `StreamStatus` (envoy_fanout), as written.
3. Scrape job names are constants (`envoy-fanout`, `envoy-roles` chosen by me; listener jobs from mm-fixtures'
   capture). INFRA-7057/INFRA-9520's PodMonitoring names must agree.
4. Component 7's series: replica series from every fan-out target `up` lists; partition series (partition lag,
   ends lag, held sessions, reconcile held) must cover every partition below the count from some target.
5. Partition count from fan-out's Deployment `ENVOY_FANOUT_PARTITIONS`.
6. "30% free room": need × 10 ≤ max_bytes × 7; no byte limit fails; envoy_fanout gets the room check of its mark
   terms only; settings compared (two mark stores only) as listed in `judge.go` `storeSettings`.
7. Policy names are constants held by `TestThePolicyNamesAreTheMarksRulesAsRendered` to alertrules' render of the
   `owner: marks` rules plus `envoy-fanout-target-down`. **Outside my scope:** `packages/envoy/alerts/BUILD.bazel`'s
   `exports_files` visibility must add `//packages/envoy/internal/fanout/turnon:__pkg__` for that test's data.
8. A channel passes when enabled with verificationStatus absent, `VERIFICATION_STATUS_UNSPECIFIED` or `VERIFIED`;
   a policy needs a channel. `envoy_roles_legacy_path_roles` is read with no job matcher.
9. `ParseCommittedInput` returns the value beside `ErrAnotherCommit`, so a refused `--marks-on-object` still reads
   the given object; a refused `--owner-serves`/`--population` leaves the checks that need it out of the report.
10. A missing input file, a malformed mark-owner token and a `--marks-on-object` that is not `gs://<bucket>/<name>`
    exit 2; a Google credential or in-cluster configuration that cannot start exits 2; a NATS connect failure exits 1.
11. The credential's keeper is nil (a mounted `.creds` file needs none); the block's "keeper INFRA-7057's runner
    names" is unknown to me.
12. `marks_on_object.name` is the value after the commit (the object name), not the raw `<commit>:<value>`.
13. The README entries for the two verbs are in (round 2); no doc page was written.

## Controls

All 24 are in `packages/envoy/internal/fanout/controls/mm-vproduction-<name>.patch`, made by
`/legion/scratch/tmp/tmp.dI7nC6C65T/mkctl.py` from exact substrings of the current files (headers in the
controls' form, naming the check, the fault, the test and its command, and the rig case after "then"). Each was
applied, its header's command(s) run by name through `podgo.sh`, and reversed (`git apply -R`, no failure; proof
log `/legion/scratch/tmp/tmp.dI7nC6C65T/prove.log`). The case runs (the "then" rig tests) are not run: the rig
cases do not exist yet. First failing line of each:

| Control | Test | First failing line |
| --- | --- | --- |
| exit-zero-on-fail | TestJudgeFailsEachFault | `judge_test.go:358: the report passed: [...]` (row a_listener_replica_reading_0) |
| exit-zero-on-fail | TestTheTurnOnReadCommandPrintsOneReportAndExits | `turn_on_read_test.go:56: exit 0, want 1; failed: [object_read: ... Error 403: Forbidden]` |
| fanout-only | TestTheTurnOnReadListsBothBuckets | `read_live_test.go:108: planted_keys' detail "envoy_fanout holds markheld.ses_planted" does not name "envoy_session_marks holds mark.ses_planted"` |
| listener-series-ignored | TestJudgeFailsEachFault | `judge_test.go:362: check listener_mark_families_private is {... Result:pass ...}, want failed` |
| off-fails | TestJudgePassesAnOffStackWithNoOwners | `judge_test.go:428: the off stack failed: [owner.controller: the owner's state is off]` |
| off-names-owner | TestJudgePassesAnOffStackWithNoOwners | `judge_test.go:431: owners is []turnon.Owner{turnon.Owner{Key:"controller", ...}}, want empty` |
| one-roles-replica | TestJudgeFailsEachFault | `judge_test.go:362: check roles_marks_reader_ready is {... Result:pass ...}, want failed` (row an_older_role_service_replica_with_no_such_series; the first run failed to build, `answer` declared twice, and the patch was cut again) |
| object-error-found | TestJudgeFailsEachFault | `judge_test.go:362: check object_read is {... Result:pass ...}, want failed` |
| skip-account-check | TestJudgeFailsEachFault | `judge_test.go:362: check first_turn_on_account is {... Result:pass ...}, want failed` |
| skip-planted-check | TestJudgeFailsEachFault | `judge_test.go:362: check planted_keys is {... Result:pass ...}, want failed` (row a_mark.<sid>_record_planted) |
| skip-end-reader | TestJudgeFailsEachFault | `judge_test.go:362: check end_readers is {... Result:pass ...}, want failed` |
| skip-capture | TestJudgeFailsEachFault | `judge_test.go:362: check notifications_capture is {... Result:pass ...}, want failed` |
| values-only | TestJudgeFailsEachFault | `judge_test.go:362: check store_room.envoy_session_marks is {... Result:pass ...}, want failed` |
| object-name-other | TestTheTurnOnReadCommandPrintsOneReportAndExits | `turn_on_read_test.go:62: marks_on_object is {Name:example-marks-on/marks-on State:absent}, want gs://example-marks-on/marks-on absent` |
| 404-present | TestTheTurnOnReadCommandPrintsOneReportAndExits | `turn_on_read_test.go:62: marks_on_object is {Name:gs://example-marks-on/marks-on State:present}, want ... absent` |
| in-cluster | TestTheOwnerReadGoesThroughTheNamedCluster | `turn_on_adapters_test.go:45: the owner read answered the labels map[... example.com/owner-serves:restore-last-intent.lane-reader.owner-lane], which hold the planted Deployment's label` |
| dns | TestAClusterWithoutEndpointOrCAIsRefused | `turn_on_adapters_test.go:78: OwnerLabels = map[...], <nil>; want a refusal naming the endpoint` |
| older-commit | TestParseCommittedInputRefusesAnotherCommit | `turn_on_inputs_test.go:48: ParseCommittedInput("89abcdef...:owner-serves-staging.json") = "owner-serves-staging.json", <nil>; want ErrAnotherCommit` |
| older-commit | TestMarksVProduction7 | `turn_on_read_test.go:271: exit 1, check owner_serves {...} (found false); want exit 1 with it failed naming "89abcdef..."` |
| wait-first-replica | TestWaitObjectWaitsForEveryReplica | `wait_test.go:56: WaitObject returned after 1 polls, while the third target read 0 before the third` |
| check-read-404-passes | TestTheCheckReadModeExitsByItsSteps | `check_read_test.go:266: exit 0, report {... "other_refused","ok":true,"http_status":404 ...}` |
| check-read-any-403 | TestTheCheckReadModeExitsByItsSteps | `check_read_test.go:287: exit 0, report {... "other_refused","ok":true,"http_status":403 ...}` (an empty body) |
| check-read-forbidden-other-name | TestTheCheckReadModeExitsByItsSteps | `check_read_test.go:287: exit 0, report {...}` (row ..._Forbidden_Status_naming_another_Deployment) |
| check-read-no-credential-exit-1 | TestTheCheckReadModeExitsByItsSteps | `check_read_test.go:252: exit 1, stdout "{... "error":"no_credential","steps":[]}"; want exit 2` |
| check-read-drops-skipped-step | TestTheCheckReadModeExitsByItsSteps | `check_read_test.go:252: exit 1, stdout "{... steps without the skipped label ...}"; want ... "label","ok":false,"skipped":true ...` (vector deployment-denied) |
| check-read-label-status | TestTheCheckReadModeExitsByItsSteps | `check_read_test.go:252: exit 0, stdout "{... "label","ok":true,"http_status":200 ...}"` (vector all-pass) |
