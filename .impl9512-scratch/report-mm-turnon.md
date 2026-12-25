# Report: block mm-turnon (INFRA-9512), worker MmTurnon

Status: steps 1 and 2 built and passing; step 3 (controls) started, none written into `controls/` yet; step 4 (rig
cases, fanouttest helpers, store rows) not started; plan v66's `--owner-serves-label` change not yet made.
Workspace `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write.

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
13. Outside my scope, for Main/mm-docs: `packages/envoy/infra/README.md` and a doc page for the two new verbs.

## Where to resume

1. **Plan v66 label change (not started; must come first).** Add the required committed input
   `--owner-serves-label <commit>:<key>` (read with `ParseCommittedInput`; missing flag, malformed key and another
   commit per the refreshed block text, which I had not finished reading: job bg_167's grep of `blocks/mm-turnon.md`).
   Carry the key in `turnon.Inputs` (e.g. `OwnerServesLabel string`) and use it in `judge.go` `owners()` and in
   `targets.go` (delete the constant `ownerServesLabel` there). In fanoutcmd, stop using check_read.go's
   `ownerServesLabel` (INFRA-9901 removes it): `turn_on_standins_test.go` `ownerServesLabels()`, the stand-in
   args/list (add the flag with `example.com/owner-serves`), `turn_on_read_test.go` V3's detail, adapters test.
   Tests and fixtures use only `example.com/owner-serves`; no old key anywhere.
2. **Controls (step 3).** Scratch copies with edits so far are under
   `/legion/scratch/tmp/tmp.dI7nC6C65T/ctl/<name>/` (edited: exit-zero-on-fail, fanout-only, listener-series-ignored,
   off-fails, off-names-owner, one-roles-replica; copied but not edited: object-error-found, skip-account-check,
   skip-planted-check, skip-end-reader, skip-capture, object-name-other, 404-present, in-cluster, dns, older-commit,
   wait-first-replica, check-read-404-passes, check-read-no-credential-exit-1, check-read-drops-skipped-step,
   check-read-label-status, check-read-any-403, check-read-forbidden-other-name, values-only). Recopy them after
   step 1 changes the files. Planned faults: object(): pass Unreadable; firstTurnOn(): account / planted check nil;
   endReaders()/capture(): pass at once; report Name `path.Base(...)`; readObject Absent→Present; buildSources
   Owners through the in-cluster kube; getCluster falls back to `controlPlaneEndpointsConfig.dnsEndpointConfig`;
   ParseCommittedInput drops the commit test; objectNotRead `targets[:1]`; refusalPasses also on 404 / any 403;
   exitCode 1 for no_credential; checkReadDone drops skipped steps; labelStepOf sets HTTPStatus 200;
   forbidsAbsentDeployment drops the name test; storeRoom of marks from values alone. Write each as
   `controls/mm-vproduction-<name>.patch` (`diff -u --label a/packages/envoy/... --label b/...`), header in
   `mm-vstorage-kind-unlisted.patch`'s form, then `git apply --check`, apply, run its test by name, see it fail,
   `git apply -R`, and record the failing line here.
3. **Approved by Main, not started:** fanouttest `turnon_scrape.go` (`ScrapeTarget`, implementing
   `turnon.SeriesReader` from registry `Text()`/listener `/metrics`, `ScrapeTargetOptions.Listeners`),
   `turnon_policies.go` (`PolicyStore`, policies from alertrules' render), `turnon_live_test.go`
   (`TestScrapeTargetAnswersTheSelectors`, `TestPolicyStoreHoldsTheRules`); touch no existing fanouttest file. And
   the rows of `TestEveryMarkListingPages` in `store/marks_live_test.go` for `turnon.BusStores`' listings.
4. **Rig cases (step 4):** `markcheck/marks_vproduction_live_test.go` (`TestMarksVProduction1`, `2`, `Object`), on the
   remote route via `remote-case.sh Production1 [scaled]` from my own worktree at the snapshot Main names, pushed to
   `refs/heads/scratch/INFRA-9512-turnon`. Not started; no remote run is in flight.
5. Vet `turnon` with the code-rules vettool; Gazelle (caller) for both BUILD files.
