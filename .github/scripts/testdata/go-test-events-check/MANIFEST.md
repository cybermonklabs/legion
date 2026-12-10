# The captures and derivatives of go-test-events-check.test.sh

Every file under this directory but this one, SHA256SUMS and MEMBERS.sha256 is a GitHub Actions artifact of cybermonklabs/legion as GitHub served it, or a byte copy of members of one, or, under test2json, a conversion recorded as it was made.
None is altered.
SHA256SUMS holds the SHA-256 of each file kept here, and MEMBERS.sha256 that of each file the harness extracts from the zips and from the gzipped recording; the harness checks both before any row.
An artifact whose events name repository files with line numbers in their test output is kept as its zip, and the recording, which holds the same output, is kept gzipped, so that the citation check of .github/scripts/ci_citations.py, which reads every text file under .github as citations, reads them as no text.
Each artifact was read with gh api --paginate --slurp on repos/cybermonklabs/legion/actions/runs/RUN/artifacts?per_page=100, then gh api on repos/cybermonklabs/legion/actions/artifacts/ID/zip, beside gh api on repos/cybermonklabs/legion/actions/runs/RUN and on repos/cybermonklabs/legion/actions/jobs/JOB.

## Captures

| Kept as | Run, head and event | Job | Artifact id and zip SHA-256 | What it holds |
| --- | --- | --- | --- | --- |
| go-test-events-149205900553.zip | 48555211221, 790e07a723f1f3b1bb416aa6beee53dd51494a4a, pull_request | 149205900553, dispatch-memory / dispatch-memory-cistore, success | 16412549819, df3e5a5ed8fe93b53c37c5c4b14ae51c5a35018e066f29a2dceee60947f65bd7 | the whole artifact go-test-events-149205900553: the ledger, the leg's BEP file, mapping and selection, and the events of //packages/envoy/internal/cistore:cistore_test |
| bazel-bep-dispatch-memory-cistore-1.zip | 48555211221 | 149205900553 | 16413099311, 5d7731636abfa4b4657d6582199cf6c1594dab87e5b3d81a70116e4aaf1afb01 | the whole artifact bazel-bep-dispatch-memory-cistore-1, whose testlogs hold the log those events were converted from |
| go-test-events-149205900728.zip | 48555211221 | 149205900728, envoy-infra-go / envoy-infra-go-share, success | 16415435675, dc422f41f76ec07f71a3a66f93974f37f4f97e4fa7071e59586371f9fb8d094e | the whole artifact go-test-events-149205900728: the ledger, the leg's three files, and the events of core_test, gcp_test and seed_test |
| go-test-events-149205900951/quoted-path-control/samples/space-head.jsonl | 48555211221 | 149205900951, envoy-infra-build / envoy-infra-build-share, success | 16415795078, eb7b5c68e26d7bc0b040e12d32f1b40eb404e666bd39d95f6596abdd9894536a | one member of the artifact go-test-events-149205900951, the native go test -json events of one sample run |
| go-test-events-148984174311/bazel/ | 48496355373, f53363f78514bf4a04da08cd91e243d0491e8b2a, pull_request | 148984174311, envoy-go / envoy-go (skip counter share), success | 16380398567 | the members under bazel of the artifact go-test-events-148984174311: a leg that selected six vet and script targets and no go_test target |
| go-test-events-149000013199/bazel/ | 48495957373, 7c12a92ae4cfb5ef0506c64ead5bafe960cf19c9, pull_request | 149000013199, envoy-go / envoy-go (alone share), cancelled | 16382771924 | the members under bazel of the artifact go-test-events-149000013199: the job was cancelled while Bazel ran, and its BEP file ends after 13 events |

The ledgers of these captures hold the directory's name alone, as .github/actions/bazel-test wrote them before it wrote an invocation's identity; derivative D1 gives each the identity line the action writes now.

The gzipped file under test2json is the output of go tool test2json -t -p github.com/sjawhar/envoy/internal/cistore (go1.27.3 linux/amd64) over the cistore log above, whose SHA-256 names it, recorded on 2026-12-10: the converter's own Time stamps and its package Elapsed of 0.001 s.
The harness's stand-in go answers with it.
Removing each Time from it and giving its package terminal the result's BEP duration, 94.383 s, gives the captured cistore events byte for byte, as row P1 shows.

## Derivatives

The harness writes each derivative into a scratch copy of its base; the base is always the file MEMBERS.sha256 or SHA256SUMS holds.
CISTORE is the leg directory go-test-events-149205900553/bazel/dispatch-memory-cistore-1, whose BEP file is a6663112a16d4d6724445ccfb56db624a297fbb555c6291c249448795e1229d0, whose mapping is 50a82ce73479727e95a26d23dba2022f6c0617635b660d64e0e460d517a79c92 and whose selection is f697e74e76d77d770269e3d4e7eb4194948c438ecec136fc9e938aa01add655d.
CISTORE EVENTS is that leg's events file at the top of go-test-events-149205900553, 64432fb36517f3a3ac864e508bb55ec4672c7c8c6eee5bedf7baf3db645ff743.
INFRA is the leg directory go-test-events-149205900728/bazel/envoy-infra-go-envoy-infra-go-1, whose BEP file is a8cdb779543ba4a04bfe386224c5311580aa0673723ffd618b7c2d912c8112b5 and whose mapping is 1be66c4677e10f02c35ef7aeb7e822d04846d7dc48b4d92a479eaa5f317eef6b.
A derivative edits only the lines it names; every other line is kept byte for byte.

| Id | Base and its SHA-256 | Field | Value | Rows |
| --- | --- | --- | --- | --- |
| D1 | the ledger of each capture: fb1d4d9c25998f741827ddaa184606bbf2b7ae3dceb18c9cab4adf99856b0c3e (cistore), 1aef5686104a7a48d74ae7ab1e8d8e35c62336c5cdf1ee48e15716e50e698418 (envoy-infra-go), 006e18d2634ead5126089c13ba587bf8b171e07ccc9718ba1fa23922ddf1a0f6 (skip counter), 826e4a2f26d34a2874aad9a990b6e6d08f2f78d4c751644167f3accbf6d0a08f (alone) | the invocation's line | the identity line: name as before; job, unit, leg 1, legs 1 and the caller's workflow file (ci-job-dispatch-memory, ci-job-envoy-infra-go or ci-job-envoy-go under .github/workflows) from the job; command from the BEP's started event; flags from its explicit command options between --config=ci and --nozip_undeclared_test_outputs; startup_flags from its explicit startup options (none in these four); runtime_id, run_id and run_attempt from its client environment's LEGION_TEST_RUNTIME_ID, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT | every row that reads a capture |
| D2 | CISTORE EVENTS | the file | removed | P2 |
| D3 | CISTORE EVENTS | its last two lines, the package's PASS output and its pass | removed | P2 |
| D4-local | the BEP file, the mapping and CISTORE EVENTS | testResult.cachedLocally; the mapping's line; the events file | true; removed, so the mapping is empty; removed | P3 |
| D4-remote | the same | testResult.executionInfo.cachedRemotely; the mapping's line; the events file | true; removed; removed | P3 |
| D5 | the BEP file of CISTORE | testResult.cachedLocally | true, with the mapping and the events kept | P3 |
| D6 | the selection of the skip counter leg, 67b1f2ac39437cfe30e528f1338a48c228b294b06c02faa4451dcdf317880302 | a line appended | //packages/envoy/internal/cistore:cistore_test | P4 |
| D7 | the BEP file of CISTORE | the file | removed | P5 |
| D8 | the BEP file of INFRA | the testResult event of //packages/envoy/infra/gcp:gcp_test | removed | P5 |
| D9 | the BEP file of CISTORE and CISTORE EVENTS | testResult.status; testSummary.overallStatus and its list passed; finished.overallSuccess and finished.exitCode; the package pass, the package output PASS and the pass of TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles | FAILED; FAILED, the list renamed failed; removed, and an exitCode of name TESTS_FAILED and code 3, the shape of the failure capture under tools/bazelci/testdata/bazel; fail, FAIL, fail | P6 |
| D10 | the BEP file of CISTORE | lines appended | copies of its testResult and testSummary events with the configuration id c0ffee0000000000000000000000000000000000000000000000000000000002 | P7 |
| D11 | the mapping of CISTORE | a line appended | a copy of its line with that configuration id, naming the same events file | P7 |
| D12 | the selection, BEP file and mapping of CISTORE | a line appended; the pattern of the started event's children and of the pattern event; lines appended; a line appended | //packages/envoy-internal/cistore:cistore_test; that label added; copies of its targetConfigured event (with no children), testResult and testSummary events with that label; a copy of its mapping line with that label, naming the same events file | P7 |
| D13 | the BEP file and mapping of CISTORE and CISTORE EVENTS | testResult.status; testSummary.overallStatus, totalRunCount and attemptCount; a BEP line appended; a mapping line appended; the package pass; an events file added | FAILED; FLAKY, 2 and 2, the shape of the flaky capture under tools/bazelci/testdata/bazel; a copy of the testResult event with attempt 2, testAttemptDurationMillis 93001 and testAttemptDuration 93.001s; a copy of the mapping line with attempt 2 naming the events file of attempt 2; fail; the events file of attempt 2, a copy of the events with a package Elapsed of 93.001 | P7 |
| D14 | the ledger of the cistore capture with D1 | a line appended | the same line again | P7 |
| D15-NAME | the BEP file of CISTORE and CISTORE EVENTS | testResult.testAttemptDurationMillis and testAttemptDuration, as the harness's table DURATIONS names each; the package Elapsed | the value the table gives; the seconds the row keeps, or 0 where it refuses the duration | P8 |
| D16 | CISTORE EVENTS | the package Elapsed | 0.001, the converter's own, from the recording | P10 |
| D17 | the recording, c16c039fe14e4368733c1f2f72872cb3c338fe218c6e15ebaa79cbd0a57e065e, as CISTORE EVENTS | the package Elapsed | 94.383, with every Time kept | P10 |
| D18 | CISTORE EVENTS | the package Elapsed | 93.062: the testAttemptDurationMillis 93062 of the same result id in run 48513455183, job dispatch-memory / dispatch-memory-cistore, artifact bazel-bep-dispatch-memory-cistore-1 (id 16391467496, zip 344d9953cac79f758652a968086fea7b3122bce3d39d479a09ee302d57b009ab), whose BEP file is e9ee9e29b39177803fa97d585227632e089fbd31fff811b7a2f017ecef358641 | P10 |
| D19 | the mapping of INFRA | the events of core_test and of seed_test | each the other's | P10 |
| D20 | the BEP file of CISTORE | testResult.status | FAILED, with the events kept | P10 |
| D21 | the ledger of the cistore capture with D1 | the third flag; runtime_id | --test_timeout=600; 64 zeros | P10 |
| D22 | the BEP file of CISTORE, as the stand-in bazel writes it | started.command; the explicit command and startup options; the client environment's GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT and LEGION_TEST_RUNTIME_ID; each test.log URI | its own command, options and environment, as Bazel writes its own; the cistore log extracted into the harness's scratch directory | P1, P5, P7 |
| D23 | a BEP file as the harness hands it to the events step of bazel-test alone | each test.log URI | the cistore log extracted into the harness's scratch directory | P7, P8 |

Row P9's directory that holds only the CPU record's runner file holds the line stand-in in it, and no capture: the native check reads only whether a .jsonl file is there.
