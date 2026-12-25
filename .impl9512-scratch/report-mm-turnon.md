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

## Round 4: the policy form (plans v70 and v71) and the 503 row; stopped at the request budget

### Where to resume (round 4)

1. **The 503 row is written but has not run.** `TestTheTurnOnReadCommandPrintsOneReportAndExits` has the subtest
   "the object answering 503 to every read": it must finish within 3 × `marksobject.ReadTimeout` with
   `object_read` failed naming 503 and `marks_on_object` unreadable. The turn-on read reads the object through
   `marksobject.Reader.Read`, so it inherits VCopyA's `ReadTimeout`, and no production change is needed
   (MmVproduction was told). The control `mm-vproduction-object-read-unbounded` (it removes `Read`'s
   `WithTimeout`, run with `-timeout 90s`) is in `controls/` but not proven. `marksobject` was added to
   fanoutcmd_test's BUILD deps.
2. **The shared tree does not compile** since INFRA-9901 round 1 landed (`store/marks.go:426: unknown field HeldAt`).
   Main said to leave that to MmRecords9901. So the run `/legion/scratch/tmp/tmp.dI7nC6C65T/r503.sh` failed to
   build: the 503 row, its control and the binary use (`--help` showing `--stack`, a malformed `--stack` exiting 2)
   were not seen. The binary it ran was a stale build from round 2. I began a worktree at
   `/legion/scratch/tmp/tmp.la3I0Gq2ye/wt` (detached at snapshot `01c883103c`, `git revert --no-commit a19c22d1b5`)
   to run them in the pod. It is ready: the revert applied with no conflict and stays uncommitted (14 files in
   contracts, `listenerwire/native` and `topology`). Its other files are older than my round-4 edits, so copy those
   in first (turnon, fanoutcmd, `fanouttest/turnon_*.go`, `alerts/rules.go` and its BUILD file, the controls), then
   run `r503.sh` there. Or run `r503.sh` in the shared tree once it compiles again. Remove the worktree with
   `git worktree remove` when you are done with it.
3. Not run in round 4: Gazelle (Main's; `fanouttest/BUILD.bazel` needs `//packages/envoy/alertrules` and
   `//packages/envoy/internal/fanout/turnon`), the Bazel confirm set and `go_vet_live` (remote route), and a second
   run of the 24 older controls (I regenerated them with new hunk offsets only; all 30 pass `git apply --check`).


- `alerts/rules.go` (new, `package alerts`): `//go:embed delivery.rules.yaml` as `alerts.DeliveryRules`, and a
  `go_library` in `alerts/BUILD.bazel` (Main approved; MmAlertsStack told).
- `turnon`: `Inputs.Stack` (`--stack <commit>:<project_id>/<cluster>/<namespace>`, refused like the others) and
  `Inputs.Rules`; `Policy.Severity`, `Policy.Conditions` (`Condition{Query, Duration, EvaluationInterval}`);
  `SeriesReader.Query` (a query as written); `Reading.PolicySelectors`. `promql.go`: a selector scanner
  (`querySelectors`, `withStack`), tested first by `TestQuerySelectorsFindsEverySelector` (red on a stub, then
  pass). The judge's `policy.<name>` check now also needs severity ERROR and exactly one PromQL condition whose
  query, duration and interval equal the declared form (INFRA-9520's, plan v71: the rule's `expr` rendered for
  the stack, its `for`, 30 s; target-down `T == 0 or (absent_over_time(T[5m]) and on () (count_over_time(T[20h]) > 0))`,
  300 s, 30 s), durations compared as times, and each selector of the query answering a series within the stack.
  Red: `TestJudgeFailsEachFault` failed 9 new rows on the stub; then all 4 pure tests pass.
- `fanouttest`: `NewPolicyStore(t, rulesFile, stack, release)` holds the declared form and severity ERROR;
  `ScrapeTargetOptions.Stack` and `ScrapeTarget.Query`. MmVproduction told of the new signature and faults.
- `fanoutcmd`: `--stack`; the rules from `alerts.DeliveryRules`; `promSeries` scopes `Select` to each set part of
  the stack and answers `Query` as written (wait-object keeps its namespace alone); the policy reader reads
  severity and each condition, durations parsed from Cloud Monitoring's `"300s"`/`"0s"` form.
- Red first: `TestJudgeFailsEachFault` (9 new policy rows failed on the scanner stub);
  `TestScrapeTargetAnswersTheSelectors` (`turnon_live_test.go:90: Select up of hub-a-fanout answered map[...]`
  without the stack labels; `:104` the query answered `[]`; `:111` `max(up)` not refused, on a `Query` stub) and
  `TestPolicyStoreHoldsTheRules` (`turnon_live_test.go:125: Policies(envoy_marks_copy_unhandled_hour) = [... Severity: ...]`
  with severity left out). The fanoutcmd adapter and command tests were written first, but their production code
  went in before a red run; the controls `policy-reader-no-condition` and `series-namespace-only` stand as their
  failing proof.
- Green, one package at a time under the pod's one go slot (`greens.sh`):
  - fanouttest (natslive): `--- PASS: TestScrapeTargetAnswersTheSelectors (0.01s)`, `--- PASS: TestPolicyStoreHoldsTheRules (0.01s)`, `ok ... 0.589s`
  - turnon (natslive): `--- PASS: TestJudgeFailsEachFault (0.59s)`, `TestQuerySelectorsFindsEverySelector`,
    `TestTheTurnOnReadListsBothBuckets (8.91s)`, `TestThePolicyNamesAreTheMarksRulesAsRendered`,
    `TestJudgePassesAnOffStackWithNoOwners`, `TestWaitObjectWaitsForEveryReplica`, `ok ... 14.342s`
  - fanoutcmd (`GOWORK=off`): all 15 named tests pass, among them `TestTheTurnOnReadCommandPrintsOneReportAndExits (2.90s)`
    (the whole command against the stand-ins, policies in the declared form), `TestThePolicyReaderReadsPoliciesAndChannels`,
    `TestTheSeriesReaderAnswersPromQL`, `TestMarksVProduction3`, `TestMarksVProduction7`; `ok ... 9.889s`;
    envoy-infra `--- PASS: TestHelpNamesVersion`.
- BUILD files edited by hand to match the sources (Gazelle is Main's): `turnon` gains `promql.go`,
  `promql_test.go`, `//packages/envoy/alertrules` and `//packages/envoy/alerts`; `fanoutcmd` and its test gain both.
  `fanouttest/BUILD.bazel` is not edited; Gazelle must add `//packages/envoy/alertrules` and
  `//packages/envoy/internal/fanout/turnon` for `turnon_policies.go` and `turnon_scrape.go`.
- Vet (`vets.sh`, under the slot): `go vet ./internal/fanout/turnon ./alerts` exit 0; with `-tags natslive`
  `./internal/fanout/turnon ./internal/fanout/fanouttest` exit 0; `GOWORK=off go vet ./fanoutcmd ./cmd/envoy-infra`
  exit 0; code-rules vettool (rebuilt from `./cmd/code-rules`) over `turnon` exit 0 (122 s), and with natslive over
  `turnon` and `fanouttest` exit 0. `gofmt -l` over every changed file prints nothing.

## The rig cases: MmVproduction's share

Main gave `TestMarksVProduction1`, `TestMarksVProduction2` and `TestMarksVProductionObject`
(`markcheck/marks_vproduction_live_test.go`) and each control's second run to MmVproduction
(`brief-mm-vproduction.md`, report `report-mm-vproduction.md`), on the rig MmVmailC extended. They are not
in this report. The stand-ins they use are mine: `fanouttest.NewScrapeTarget` (now with `Stack`, `Query`),
`fanouttest.NewPolicyStore(t, rulesFile, stack, release)` and `turnon.BusStores`.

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

All 29 are in `packages/envoy/internal/fanout/controls/mm-vproduction-<name>.patch` (24 from round 3, regenerated
in round 4 so their context lines match the moved code; 5 new for the policy form, proved by `prove2.sh`, which
holds the pod's one go slot across apply, run and reverse; log `/legion/scratch/tmp/tmp.dI7nC6C65T/prove-r4.log`), made by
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
| severity-ignored | TestJudgeFailsEachFault | `judge_test.go:446: check policy.envoy_marks_reconcile_held is {... Result:pass ...} (found true), want failed` (row a_policy_of_another_severity) |
| policy-form-ignored | TestJudgeFailsEachFault | `judge_test.go:446: check policy.envoy_marks_reconcile_held is {... Result:pass ...}, want failed` (rows a_policy_whose_query_differs_from_the_rule's, ..._duration_differs_...) |
| selector-no-series-passes | TestJudgeFailsEachFault | `judge_test.go:446: check policy.envoy_marks_copy_unhandled_hour is {... Result:pass ...}, want failed` (row a_policy_whose_selector_answers_no_series) |
| policy-reader-no-condition | TestThePolicyReaderReadsPoliciesAndChannels | `turn_on_adapters_test.go:145: Policies = [{... Severity:ERROR Conditions:[] ...}]` |
| series-namespace-only | TestTheSeriesReaderAnswersPromQL | `turn_on_adapters_test.go:271: Select = [], query up{namespace="envoy"}: answered 400, bad_data: unexpected query` |
