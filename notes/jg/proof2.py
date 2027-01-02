p='/legion/scratch/tmp/fd/out/fill_proof.md'
run107=open('/legion/scratch/tmp/fd/jn_107.0.0.sum').readline().strip()
s=open(p).read()
a=s.index('**What it does not show:**'); b=s.index('**If #17900 or another change')
new=f"""**Proof 2, 2 January 11:08Z: once the five feeding steps have ended, the fill of an older release reaches its end beside the deletions.** It held beside v102.0.0, v102.6.0 and v107.0.0. The test deletes the seven tables in the first four rows and `project_role_holder_marks`.

| Case | Result |
|---|---|
| The five steps have ended, and the tables go while the older fill runs | No step left and no stop, beside all three releases |
| The same, and the older server starts again after the deletions | No step left and no stop, beside all three releases |
| Control: `messages` and `comments` are still open | The fill stops: `cannot run its step messages: 42P01`, `embedding_window_states` |

Runs `20270102T105629Z-3e92955f7b62-e7c9` and `{run107}`, commit `3e92955f7b` on `scratch/INFRA-10507-fill-beside-drops`. **Both runs count as failed**, because the test also refuses any error line in the log of a server that starts again. It found two, and neither comes from the fill:
- **`comment_fallback_copies` is still read.** At start, all three releases log that they cannot count its rows, which is a warning alone. But `routedEventToRole` (`outbox/role_expiry_notices.go`) reads the table too, in the transaction that handles the expiry notice of a role's kept copy. I read that in the code of v102.0.0, v102.6.0, v107.0.0 and of `main` at `cd01f1d739`; the test does not reach it. Without the table that transaction fails, and the notice stays unhandled. **So the table can go only once the rollback floor is a release without these reads.**
- `ci_merged_head_runs_pull_request` cannot be built, on v102.0.0 and v102.6.0. INFRA-10506 dropped its table, and that change's fragment says so.

**An earlier version of this test found a fault.** It deleted the row of `project_role_holder_marks` from `key_fills`, as `second-wave` planned. All three releases then tried the table that was gone, and stopped with 42P01 (runs `20270102T102114Z-21eb29d560d5-af81` and `20270102T102354Z-21eb29d560d5-7325`). So `second-wave` deletes no row of `key_fills`.

**What the proofs do not show:**
- **The second after a miss.** If a fill is inside the step of a table while it goes, it misses the table once and passes over it a second later. If its server ends within that second, the fill stays stopped. The code of v102.0.0 shows that (`fillKeys`, `prepareKeyFill`), and no case here covers it. A row with both times, or a paused fill, rules it out.
- The steps `answer_agreements` and `decision_keeps` stood as ended, because `20270101135900` on `main` refuses to run beside a begun fill before they have ended.
- The deletions ran on `main` at `709c2b48aa`, with files that were joined for this test. The final files need the run again.

"""
open(p,'w').write(s[:a]+new+s[b:])
