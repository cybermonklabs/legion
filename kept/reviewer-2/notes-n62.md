# The park of a production check, then a person's `todo`

- `rv2_sixth.go.txt` (test X) puts a root at `verifying` with an open production check and an open flow run, then gives it 31 histories in 7 orders, with and without a parent.
- Seed the phase with `putOutboxIssue`, not with an update of `issues.phase`: the phase is worked out again from the plan's tasks, so a phase set alone falls back to `implementing` at the first event. The first run of this probe had that fault, and its rows say nothing.
- `python3 -I sixth.py <rows>` groups the rows by their end. `python3 -I sixth.py <new> <old>` lists the rows that differ.
- Control: `128badb6702faf826bde4eb993c53806c34b3143`.
- Run: `./go4.sh <commit> '^TestRV2X' <name> rv2_sixth.go.txt`.

## What the two sides show

- Control `128badb6702f`, 434 rows (`r-f6-base.txt`): 61 rows fail with "the Todo did not readmit generation 2", all of a root with no parent. The same histories of a root with a parent resume.
- The same commit with `!record.VerificationParked(*current)` added to the condition of `readmitGeneration` (`r-f6-try.txt`, through `go5.sh`): no row fails. 85 rows differ, all of a root with no parent. In the plain history (the park, then a person's `todo`) the root resumes in its own run in 7 of 7 orders: no stop, the flow run open, the check closed as not run, which is what `workflow/verification_park_effects_test.go` asks for.
- Seen, and no fault of the repair: after the resume, an edit of the issue while it still shows `todo` starts a new run (7 of 7 orders). A root with a parent does that already on the control.
- Seen, and not realistic: a stop from above that is older than the park and arrives after the `todo` holds a root with no parent (2 rows). Such a root has nobody above it.
