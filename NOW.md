# Where things stand at 10:25Z on 2027-01-02

Read this first. `README.md` has the commits and the tools. #20252 is no longer mine: `implementer` joins it with the train's group.

## 1. The repair of the journal's lock (#20257)

- **Decision:** dispatch://INFRA-10507/comment/6280855c-8d93-4762-a128-8773f0365491, and the architect's message of 10:12Z: the second text of `check_run_journal_lock()` (`notes/lock.sql`) is the form, no third one. If one of the four points below fails, write the numbers to the architect first.
- **The commits:** `2100a4b8` (repair, parent `4c1ec4f8`), `0eaea3ca` (App id change on top; branch `scratch/INFRA-10507-lock`), `7d5b59ea` (three other forms as controls; branch `scratch/INFRA-10507-lock-control`).
- **Push `0eaea3ca` to `legion/INFRA-10507.check-journal`** once tester-4's job shows all four, without asking again:
  1. The late write behind a receipt that waits for its row ends within 3 s, also the second and third of one installation.
  2. The receipt whose row comes free after 1.3 s is stored.
  3. `TestHeldRecoveryMeetsTheReceipt` with a recovery that is slow for 2.5 s gives the same as at `4c1ec4f8`.
  4. The deadlock test in SQL is green, and the control is red at `4c1ec4f8` for point 1.
- **My runs:** the lock's tests and controls at `7d5b59ea` first. They have to be red for `WithoutABound` and `WithABoundForEachStatement` in `...NoWriteWaitsThreeSeconds...`, and for `PassesASlowHolder` in `...NoWritePasses...`. Then the six labels at `0eaea3ca`.
- **The text:** `tools/body7.py` makes it from `notes/body.m6.md`. `notes/body.m7.md` shows the result with its open places. Then tell tester-4, reviewer-4 and the architect.
- `0eaea3ca` has no conflict with `main` at `eeefd052`. It conflicts with the train's groups 4 (2 files) and 5 (5 files), and so does `4c1ec4f8`. Group 5 holds the members of group 4.
- **The join with group 5** is `aadf93b4` on `scratch/INFRA-10507-join-g5` (`tools/join_g5.py`, and `running_holder_test.go` goes). Not compiled yet. Group 5 also brings two statements on `merge_window_verdicts` in `check_writes_test.go`; Git shows one of them.
- The architect knows (10:26Z). Unless they say otherwise: push `0eaea3ca` once the four points hold, and after group 5 has landed merge `main` and give tester-4 and reviewer-4 the difference to `aadf93b4` alone.
- The run of the lock's tests and controls is `20270102T101601Z-7d5b59ea82b7-1d42`, Job `legion-rt-7tsh4`.

## 2. The deletion

- `6c3cc161` does NOT pass: its run `20270102T084128Z-6c3cc16191bf-d20b` stops on an unused import (`time`) in `check_run_journal_mirror_migration_test.go`. 14 targets passed, 53 did not build. `tools/resolve5.py` is repaired, and `tools/imports.py` finds such an import without compiling.
- Build it again with `tools/w5.sh` on the head that #20257 then has, merged with `main`, and run the six labels. Then fill in `notes/w5.comment.md`.

## 3. The App id change

- It is in `0eaea3ca`. If the repair is dropped, it gets a pull request of its own, from `5b5ab250` (`notes/app.body.md`).
