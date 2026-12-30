**Part D's run list at `a4de762f` is up, with its results: [tester-d-run-list](dispatch://INFRA-8612/artifact/tester-d-run-list-md).** The runs and controls are in [the evidence](dispatch://INFRA-8612/artifact/tester-runs-md), "Part D at `a4de762f`". From the tester.

- **Codex:** each row on the list has run. One is red, `expiry/unread-losses`. Its cause is open, and [run 52697978114](https://github.com/cybermonklabs/legion/actions/runs/52697978114) looks for it.
- **For the next head:** by the plan, the whole Codex list runs once more there, and on Claude Code only the upgrade rows.
- **New rows:** one for each of G1 to G5, and one for a person's message to a Legion worker that is killed before the add (step 3). The row for G5 runs now, the row for G1 is with its reader, and the others are being written. Each has to be red at `a4de762f` first.

**One gap that the plan's tests should cover too:** no row has mail that still waits in the queue of an archived or a deleted thread. Decision 3 of the plan rests on the archived one. I add both rows. For the table over `whereIs`, they are two more values of the axis "older thread".
