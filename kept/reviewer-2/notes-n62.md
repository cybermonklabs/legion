# The park of a production check, then a person's `todo`

- `rv2_sixth.go.txt` (test X) puts a root at `verifying` with an open production check and an open flow run, then gives it 31 histories in 7 orders, with and without a parent.
- Seed the phase with `putOutboxIssue`, not with an update of `issues.phase`: the phase is worked out again from the plan's tasks, so a phase set alone falls back to `implementing` at the first event. The first run of this probe had that fault, and its rows say nothing.
- `python3 -I sixth.py <rows>` groups the rows by their end. `python3 -I sixth.py <new> <old>` lists the rows that differ.
- Control: `128badb6702faf826bde4eb993c53806c34b3143`.
- Run: `./go4.sh <commit> '^TestRV2X' <name> rv2_sixth.go.txt`.
