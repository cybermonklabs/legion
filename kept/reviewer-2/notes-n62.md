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

## The commit: `ab87639348fe`, then `5156c804590c` (only its test file differs)

- `r-f6-ab87.txt` (434), `r-f7-ab87.txt` (688), `r-f8-ab87.txt` (224, the daemon's own `todo`): no row fails or gets stuck. Without the repair: `r-f6-base.txt` (on `128badb6702f`) 73 rows fail, `r-f7-base.txt` (on `d98b87ef1923`) 69.
- An edit after the resume starts nothing: 78 of 78 rows (X and Y). Before, a root with a parent got a new run there.
- The one new run that is lost: the controller's `todo` on a root at `verifying` that nobody parked, then an edit (`Tc E`, 6 rows). Read by its event, that `todo` starts nothing on both sides; the later edit started the run by accident.
- Rare, and the same on the base for a root with a parent: the controller's park, a close by hand, a `todo`, all read late. The root resumes its old run (`Pc close T`, 12 of 14 rows).
- `python3 -I diffrows.py <new> <control>` lists the rows that differ. Rows: `rv2_seventh.go.txt` (test Y), `rv2_eighth.go.txt` (test Z).
- Verdict to the architect, 2 January: approve. The text of the pull request must lose its sentence on `icebox` until that way out is measured.

## The approve taken back (2 January, after the audits)

- `rv2_ninth.go.txt` (test W): a root that the controller parked at `verifying` on a release that recorded no stop, then a person's `todo`. 96 rows hold a person's `todo`.
- `r-f9-base.txt` (`d98b87ef1923`): none stays parked. `r-f9-5156.txt` (`5156c804590c`): 29 stay parked, all where only listings show the `todo` (with a parent, also after a restart). `r-f9-try.txt` (the same with `record.VerificationParked(recorded)` added to the root's line of `listingReadmits`): none.
- Verdict: changes, for that term and its row. On the next commit: run W, X, Y and Z again.

## `3dbf24e6af255eafef840a8da41c8d090ca8ae98` (2 January, 11:22Z)

- Read: the difference to `5156c804590c` is the term, its four rows, two texts and the shorter close step. No finding.
- Running: `./after62.sh 3dbf24e6af255eafef840a8da41c8d090ca8ae98 f10` (W, X, Y, Z from `rv2_all62.go.txt`). Expected: no row differs from `r-f6-ab87.txt`, `r-f7-ab87.txt`, `r-f8-ab87.txt` and `r-f9-try.txt`. If it does not finish, start it again, then send the architect the verdict.
- Decided by the architect: a bound root with the controller's park, `todo`, a person's `backlog` and `todo`, all late, resumes its old run. It goes to the third pull request.

## Verdict at `3dbf24e6af255eafef840a8da41c8d090ca8ae98`: approve (2 January, 11:55Z)

- `r-f10-3dbf.txt`: all 1,490 rows on the commit alone, none differs from the expected ends.
- `r-f11a.txt` (Y) and `r-f11b.txt` (W, X, Z): the same rows with `10181a958c0b` applied on top (`both62.sh`, `own-1018.diff`), none differs.
- It goes into #17956's push as a commit of its own; reviewer 1 approves that pull request on GitHub. Open: compare its part of the pushed head with this commit if the architect asks.
- Next: #17989's next commit (V, P and S).

## Open: one more run on the commit that lands

- The architect asked for all 1,490 rows on implementer 1's commit (its `existingHoldOf` changed after `10181a958c0b`). Run `./push62.sh <full commit> f12`; where the commit does not hold number 62 yet, name its patch as a third argument. Expected: no row differs. Half of the rows (745) have a root linked to a parent.
- `after62.sh` compared nothing for Y, Z and W in its first version; corrected, and the comparison repeated on the finished rows of `3dbf24e6af25`: none differs.

## An open retro (2 January, 13:17Z)

- Test R (`rv2_tenth.go.txt`, `retro62.sh`): the root's retro still holds its task in Dispatch while the controller parks the root and a person sets `todo`; then the retro's task closes. Seen by listings or a restart: `r-f13.txt` (`3dbf24e6af25` with `10181a958c0b` on top) 32 of 32 resume in the same run; `r-f13base.txt` (`10181a958c0b` alone) 16 of 16 with no parent stay stopped. A person's park starts a new run in 8 of 8 on both.
- Its rows "live" and "late in order" fail in the test itself (it waits for an idle worker). `rv2_eleventh.go.txt` and `retro62b.sh` play them; results `r-f14.txt` and `r-f14base.txt`, running at 13:25Z. Tester 1 has the same histories on the push commit.

## The push commit `3157e3690e25192a812617e6dc37f13538a61f3f`

- Number 62 in it is `4bf2849d2075803a71592137ec61fe5f9002f56e`, line for line the approved commit.
- Running since 13:21Z: `./push62.sh 3157e3690e25192a812617e6dc37f13538a61f3f f12`, result in `out-f12.txt`. Tell the architect whether a row differs.

## Results of 2 January, 14:10Z

- Push commit `3157e3690e25192a812617e6dc37f13538a61f3f`: `r-f12a.txt` (Y) and `r-f12b.txt` (W, X, Z), 1,490 rows, none differs. Sent to the architect. The approve holds for `4bf2849d2075803a71592137ec61fe5f9002f56e`.
- Open retro, read by events (`r-f14.txt`, `r-f14base.txt`): with the repair 28 of 28 resume in the same run; without it 14 of 14 with no parent stay stopped. 5 and 4 rows did not play (the test offered an event while the worker was busy).
- Next: #17989's next commit (V, P and S).
