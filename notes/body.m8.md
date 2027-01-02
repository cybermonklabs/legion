**Outcome:** Dispatch keeps the runs of its `merge-window` check, and its attempts to post them, in the two tables that hold those of every other check, and no open pull request gets a second run because of the move.

**Why:** INFRA-10507. Two pairs of tables hold the same kind of value: `merge_window_verdicts` and `merge_window_post_attempts` for one check, `check_run_verdicts` and `check_run_post_attempts` for the others. Each statement stood twice, and the budget of writes to GitHub added up both. This is the first of two releases: it moves the values and deletes no table, and a later one deletes the old pair.

**Change:**

- **Values:** the update copies each row into the newer pair, under the check name `merge-window`, and compares the two pairs in both directions. A row that differs stops the update. An attempt keeps its number, because GitHub holds it in the run's `external_id`.
- **Older releases:** until a later release deletes the old pair, triggers copy each write into the other pair. So an older build beside the new one, or after a return to it, finds each run.
- **Two builds at one attempt:** they take turns at its row, as on `main` today. A process that stops holds up only the attempts that it was writing.
- **Budget:** one write to GitHub counts once in each build. Both builds together stop at 60 writes in a minute and 480 in an hour, as one build does.
- **GitHub App:** each run is stored with the id of its App. A run that an older build stored has no id at first. It counts as a run of the App that the server signs as, and the next post at its head stores the id. A change of its conclusion stores the id also where GitHub refuses the change.
- **The merge bot** reports its check as not sent where it could not reserve the write, and not as one whose end is unknown.

**Proven by:** @@PROVEN@@

**Not proven:** @@NOTPROVEN@@ **One deadlock stays possible, and nobody has played it.** This build reserves a post, and its process then stands still for over an hour. An older build deletes that expired reservation at the same instant as the old process wakes up and deletes it too. PostgreSQL then ends one of the two writes. By the source, no value is lost and GitHub gets no second run, and a later pass does the write again. The limit of 480 writes in an hour was not tried with two builds at once: `TestTheHourCountsBothPublicationJournals` covers it for this build alone, with rows that an older build wrote. Nothing here ran against the real GitHub or on production data.

## How two builds write at one time

- **The order of the rows.** An attempt has a row in both tables. The older build locks the one in `merge_window_post_attempts` first, and a trigger then locks the one in `check_run_post_attempts`. Each write here that changes or deletes an attempt locks the old row first too, through the SQL function `check_run_attempts_in_turn`, in the same statement (`inTurn` in `mergewindow/publisher.go`). In the other order, each build could hold the row that the other one needs. PostgreSQL would end one of them, and where that is the recovery of a lost post, the window would post a failure twice.
- **14 places.** `check_write_budget.go` 1, `evaluator.go` 1, `evaluator_state.go` 9, `post_verdicts.go` 3. The merge bot's deletion of its own reservation has no old row, because the triggers copy only the rows named `merge-window`. The window's test harness has a trigger that refuses a change of an attempt whose old row is not locked.
- **The condition of each write stands twice,** in the call and outside it. After a wait PostgreSQL checks only the outer one again. Without that one, a recovery would overwrite the receipt that an older build stored meanwhile (`TestARecoveryKeepsTheReceiptThatItWaitedFor`).
- **Who may call the function.** `PUBLIC` may not, and there is no grant, because all 14 writes use the server's own pool. In production every table and function of `public` belongs to the login `dispatch`, and every server session has that login (read on 2027-01-02). A server under a second login would need a grant.
- **One exception, which does no harm.** A reservation of an older build deletes settled attempts that are over an hour old from `check_run_post_attempts` directly, so there it takes the new row first. Only another reservation of the same installation deletes such an attempt, and the budget's lock keeps the two apart.
- **Verdicts need no order.** Each build writes the window's verdicts only on the session that holds the lease `merge-window`, so two such writes never meet.
- **One sequence.** Both attempts tables take new ids from one sequence, which starts above the last id of either.
- **A copy is not counted twice.** A copied attempt has `mirrored:` before its installation, so the older build's sum over both tables does not see it. The new build reads one table, under both names.
- **What ends this.** Once the rollback floor names this release, a later one compares the two pairs again and deletes the old pair, the copies and the name `mirrored:`. This release still calls `check_run_attempts_in_turn` then, so that migration gives it a body that locks nothing, and the release after it drops the function. No product code from this release on names the old pair.

## Contract change census

- **Writers of the four tables:** `internal/dispatch/mergewindow` alone. The merge bot reserves its writes through `mergewindow.ReserveCheckWrite`, with the check name `merge-bot`, and deletes one that it did not use in `mergebot/mergebotgithub/land_writes.go`.
- **Readers:** the same files, and `internal/dispatch/delivery/window_queue.go` (`carryAgainstHeld`), which now reads the rows with the check name `merge-window`. Search: `git grep -n -E "merge_window_(verdicts|post_attempts)|check_run_(verdicts|post_attempts)"` over the whole repository. Outside `packages/envoy/internal/dispatch` only `packages/dispatch/e2e/reset.ts` names them, and it empties all four.
- **Other repositories:** `theorem-labs/agent-infra` at `be246363` names none of the four tables.
- **In the database:** no function, trigger, view, policy or foreign key named the four tables at schema `20270101011039` (`pg_proc.prosrc`, `pg_trigger`, `pg_views`, `pg_policies`, `pg_constraint`).
- **`CheckPublisher`:** its fields, `Publish` and `CheckRunTables` stay. `WindowTables` is removed, because nothing outside the package used it.
- **Rollout:** any order. The migrations run first, and an older process beside a new one reads and writes the old pair. A return to an older release needs no step.

## Verification

@@VERIFICATION@@

Checks: `dispatch results --issue INFRA-10507`, head `@@HEAD@@`
