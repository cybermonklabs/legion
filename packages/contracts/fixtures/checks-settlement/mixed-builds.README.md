# mixed-builds.jsonl

Every checks settlement that Envoy's listeners published while the listeners and Dispatches of two builds ran on one NATS server and one CI store: the build of the change that added the CI evidence store, and main's build before it.
The file holds 24 lines, one for each settlement, each `{sequence, pair, envelope}`, in the order the store received them.

- `sequence` names the store, `one store, surface`, on every line.
- `pair` names the step of the run that published the settlement: `prep`, main's builds settling two heads before the change's build starts; `pair1`, the change's listener with main's Dispatch, and `pair1-answer`, after the change's Dispatch answers a read; `pair2`, main's listener with the change's Dispatch; `pair3`, `pair3-next` and `pair3-rows`, a check name two GitHub Apps share, settled by main's listener and then by the change's next write, and three heads with verify off across the change; `pair4`, a rollback to main's listener and Dispatch; and `expiry`, a write of main's build after a record expired.
- `envelope` is the message whole, as the listener published it on `notifications.github.cybermonklabs.legion.pr.<number>.checks`.

The pull request numbers (9101 to 9170) and head SHAs are the run's own, not those of real pull requests.
The check runs are copies of runs GitHub reported for one head of cybermonklabs/legion.
The run changed the conclusions its steps needed, and made one more copy of `lint / lint` under a second App, with the id 146583439511.

## Capture

- Builds: the change's listener and Dispatch from commit `939166f9014f6a7c773ad610566eb4ebeaef6a61`, and main's listener and Dispatch from `2253d5ca9a8831f879a01122746254ff333d17c0`, the merge base of that commit and main.
- Run: the change's mixed-build check (`ce-v-mixed`), on 2026-12-15.
  The envelopes' `issued_at` dates it: the first is 1797325860546 (09:11:00.546Z) and the last 1797330068799 (10:21:08.799Z).
- Capture: `natstail` on `notifications.github.>` took every message of the run, and `jq -c '{sequence: ("one store, " + .store), pair, envelope}'` wrote each one as a line of this file, with no change to its envelope.
- sha256 of the file: `2c5c644677d90cd15df54656d70c7f366b1c9f631656f4493b245c6c477ef671`.

No test writes this file.
It changes only by a new capture.

## Readers

- `TestDecodeChecksReadsTheMixedBuildSettlements` (`packages/daemon/internal/intake/checks_skipped_test.go`) decodes each envelope as the Legion daemon's intake does.
- `TestTheMixedBuildSettlementsNeverReadAsOlder` (`packages/daemon/internal/classify/shared_name_settlements_test.go`) applies each head's settlements in order and finds none older than the last one it applied.
