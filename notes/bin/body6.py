"""usage: body6.py: final_body4.md -> final_body6.md, with the facts of the merge, the numbers and the 500 ms waits"""
D='/legion/scratch/tmp/fd/out/'
t=open(D+'final_body4.md').read()
def r(a,b):
    global t
    assert t.count(a)==1,(t.count(a),a[:80]); t=t.replace(a,b)
r("At each try the migration waits at most a second for that busy table alone, and then takes the table that goes with `nowait`. So a read or save waits behind it for a second at most, and the runner tries again.",
  "At each try the migration waits at most 500 ms for that busy table alone, and then takes the table that goes with `nowait`. So a read or save waits behind each of the three files for half a second at most, and the runner tries again.")
r("#17190, whose migration needs two of the tables, is on `main` and in this head.","#17190 and #18300, whose migrations need two of the tables, are on `main` and in this head.")
r("The migrations are the same files.","Since then the migrations have new numbers and wait half as long.\n- **Under load:** @LOAD")
r(" #18300 and #17900 write `artifacts_row_security_propagate()` too. Whichever merges later writes that function again from the generator, with numbers above the highest on `main`.",
  " #17900 writes `artifacts_row_security_propagate()` too. Whichever merges later writes that function again from the generator, with numbers above the highest on `main`.")
r("- **Rollback files:** `20261231060000_one_plan.down.sql` and `20261231231143_primary_key_stamp_read.down.sql` name an object that this change drops, so each fails whole and changes nothing once it has run. `store/README.md` says so. A rollback to the floor or later needs neither.",
  "- **Migration numbers:** the five files have numbers above `20270101125500_insert_pass` (#18300), which writes `artifacts_row_security_propagate()` with an update of `doc_conditional_edit_queue`. With lower numbers, a new database ran that file after the drop, and each change of a document's project failed. @RED\n- **Rollback files:** `20261231060000_one_plan.down.sql` and `20261231231143_primary_key_stamp_read.down.sql` name an object that this change drops, so each fails whole and changes nothing once it has run. `20270101125500_insert_pass.down.sql` is worse: it ends without an error and puts back a function that writes to the dropped table, so a later change of a document's project or owner fails. `store/README.md` names all three. A rollback to the floor or later needs none of them.")
r("With one reader holding `projects`, the longest read beside the drop took 1.0016 s.","With one reader holding `projects`, `TestTheDropOfRepoProjectsKeepsAReadOfProjectsWaitingForHalfASecondAtMost` refuses a read that waits a second.")
open(D+'final_body6.md','w').write(t); print('ok')
t=open(D+'final_body6.md').read()
r("@LOAD","beside 8 issue creations at once in one project every 3 s, and one writer of each other kind, the three waits took 1.33 to 1.46 s together. The longest issue creation took 1.61 s beside v88.0.0 and 1.65 s beside v79.0.0, against 0.70 s and 0.99 s with no migration, and no other request took over 1.25 s. This ran on the earlier files with the waits at 500 ms (`7272334550`).")
r("@RED","`TestMeaningVectorOwnersAndChanges` at `95bd6ca1dc`, which holds the lower numbers, fails with SQLSTATE `42P01`.")
open(D+'final_body6.md','w').write(t); print('load ok')
t=open(D+'final_body6.md').read()
r("theorem-labs/agent-infra#28166 (or theorem-labs/agent-infra#28121) before this one, because operators read the rollback floor there and it says v56.2.3. #17190","theorem-labs/agent-infra#28121, where operators read the rollback floor, is merged. #17190")
open(D+'final_body6.md','w').write(t); print('order ok')
