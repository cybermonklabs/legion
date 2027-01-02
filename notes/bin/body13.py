import sys,re
t=open('out/body_3322.md').read(); J=sys.argv[1]
def rep(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:90]); t=t.replace(a,b)
def cut(a,b,new):
    global t
    i=t.index(a); j=t.index(b,i); t=t[:i]+new+t[j:]
rep("no longer holds eight tables and one index","no longer holds seven tables and one index")
cut("- Five migrations drop","- Three of the tables point","- Three migrations drop `repo_projects`, `project_role_holder_marks`, `ci_loss_interior_scan` and the four `merge_bot_runner_*` tables. The server drops the index `events_repo_project` in the background once it serves, because an older build that still runs would build it again after a migration dropped it.\n")
cut("- Three of the tables point","So a read or save waits behind","- `repo_projects` and `project_role_holder_marks` point to `projects`, so their drop needs its lock too. At each try the migration waits at most 500 ms for `projects` alone, and then takes the table that goes with `nowait`. ")
rep("So a read or save waits behind each of the three files for half a second at most","So a read or save of a project waits behind each of the two files for half a second at most")
cut("- The key fill no longer walks","**Merge order:**","- `20270101142001` ends the key fill of `project_role_holder_marks`. Its row in `key_fills` stays, marked as ended, because a server of an earlier release adds a missing row again at each start.\n- `doc_conditional_edit_queue`, which an earlier head dropped too, stays for a later change. Its drop needs `artifacts_row_security_propagate()` written again, and #20481 writes that function as well. The finished work is on `scratch/infra-10507-drop-edit-queue` (`3322fc7a3b`).\n\n")
cut("**Merge order:**","- **Key fills:**","**Merge order:** this change needs no other open one. #21087 takes the form of the lock from here.\n\n")
cut("**Proven by:**","**Not proven:**","""**Proven by:** released servers, each on a database of its own, before, during and after the migrations. The runs are of earlier heads, which dropped these seven tables and `doc_conditional_edit_queue` as well. The three files that drop the seven are the same bytes here. The test passes beside v98.0.0 and v79.0.0, the oldest release that needs none of the tables (`373a3ba16a` on `scratch/infra-10507-floor-drops-proof-merged`, run `20270101T183417Z-373a3ba16a50-5b01`), and beside v94.0.0 and v79.0.0 (`7d794e3673`).

- While the migrations ran, each old server took edits and answered reads of the projects, and none failed.
- Beside the new build, and again alone after it stopped, each old server wrote and read a project's repository, role holders, an edit, and a project document that is renamed and moved. No log named a missing table, column or function.
- After the index `events_repo_project` was built again, as an older server can, the next start of the new build dropped it. In one run that took 65 ms. In another it took one minute: another session held the lock of an index at the first try, and the server tries again after a minute.
- **The control:** the test finds a dropped table that a server still uses. v71.0.0 uses `doc_conditional_edit_queue`, which those heads dropped: its edit gets HTTP 500, and its log says that the table does not exist. Runs `20270101T180301Z-7d794e367365-175b` and `20270101T190113Z-373a3ba16a50-0863`.
- **How long a request waits:** while the migrations ran beside v79.0.0, the longest edit took 0.14 s in one run and 0.27 s in the other, and the longest read of the projects 55 ms. No request failed. Under load, with three such waits where this head has two, the three took 1.33 to 1.46 s together, and the longest issue creation 1.65 s against 0.99 s with no migration (`7272334550`).

""")
cut("- **Beside v90.0.0, the floor on `main`:**","- **On production's data:**","- **At this head:** the test with released servers has not run since `doc_conditional_edit_queue` left the change, and it has not run beside v90.0.0, the floor on `main`. Both follow once `ci` is green.\n")
cut("| `doc_conditional_edit_queue` | v71.1.0","| `project_role_holder_marks`","")
rep("- **Names that stay:** merged migrations and the tests of those migrations;","- **Names that stay:** merged migrations and the tests of those migrations;")
cut(" `doc_conditional_edit_queue` and `project_role_holder_marks` in `droppedTables`","`testdata/standing_tables.txt`"," `project_role_holder_marks` in `droppedTables` (`row_security_migrations.go`), because the tests render the merged migrations and compare them word for word; ")
cut("- **Open pull requests that meet this one:**","- **Stored values:**","- **Open pull requests that meet this one:** #21530 (INFRA-9582) leaves `project_role_holder_marks` to this change and lands after it.\n")
rep("with the same five migration files","with the same bytes in `20270101142003`, `142004` and `142006`")
rep("#21377 removed the checks of old migrations, so the check of `20270101142001` is now a line in the table of the files without a down file. ","")
cut("#21296 (the closed rows of the command bar)","#20677 raised the floor","")
rep("No newer file on `main` writes `artifacts_row_security_propagate()` or names a dropped table.","No migration of this change writes a stored function, and no newer file on `main` names a dropped table.")
cut("- **The edit with a precondition:**","- **A test that this change made fail:**","")
cut("- **Migration numbers:**","- **The lock form:**","")
open('out/body_3d3c.md','w').write(t.replace("3322fc7a3b8ea7713e2f29bf338b8f0715c6b6f2",J)); print(len(t))
