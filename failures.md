# PR #22680: exit-1 run at the head/merge pair

Run 20270102T084402Z-11e15546b17e-61b6. Pull head 11e15546b17e8ddaceee49f3b2fcbe4fdce0ec1a; proposed merge e3f3dadd43b282dc9db0296fdcd828e367fe8ce8 (main parent 96c9a9ae).
Artifact gs://theorem-build-io-us-central1/results/legion/20270102T084402Z-11e15546b17e-61b6/artifacts.tar.gz, sha256 da468f360b7deda220268229f4e3008573e1a12fc8afd509c51b78e0693d1c8b (V2-B download).
The selectors and omission arms are in admission.md beside this file.

## Cause of most absent rows: the daemon test package does not compile

- `go vet` and the test compile both fail at the head and in the merge arm:
  `internal/daemon/closed_child_rehold_repro_test.go:244:70: undefined: claim`
- So every arm that runs `./internal/daemon` has zero terminals:
  untouched 125 absent; priority 2 absent; proposed-merge 10 absent; saved-topic-probe 1 absent;
  every omission arm a-g, i, j and omit-* absent (expected counts 1-22 each);
  Bazel full and race: the 11 daemon_test shards and daemon_outbox_descriptors_test ABSENT.

## Arms that reached terminals

| Arm | Expected | Result |
|---|---|---|
| registry | 9 pass | 9 pass |
| dispatch-client | 1 pass | 1 pass |
| architecture-ownership | 1 pass | 1 pass |
| Bazel //packages/daemon/internal/outbox:outbox_test (full and race) | pass | 4/4 pass |
| Bazel //:gazelle_test, //packages/envoy/cmd/architecture-check:architecture_notes | pass | pass |
| h-omit-outbox-component-path | TestIndependentOutboxDescriptorBelongsToDaemonState fails with `owns packages/daemon/internal/outbox/descriptor.go, want daemon-state` | failed as expected: fanout_note_test.go:141 `component "daemon" owns packages/daemon/internal/outbox/descriptor.go, want daemon-state` |
| dispatch-route | 2 pass | 1 pass, 1 FAIL |

## The one product-test failure that compiled

- `TestLegionOutageOpensCommentsAndClosesOnce` (dispatch-route, -tags=testhooks):
  `legion_outage_test.go:187: repeated effect under a new key: 422 ... "outage effect BRK/1/11 was already used with different content","code":"KEY_REUSED"`
- `TestLegionOutageJoinAfterItsItemEndedAnswersEnded` passed.
