import sys
s=open('out/body_e77c.md').read(); old=open('fin9').read().strip(); new=open('fin10').read().strip()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:80]); s=s.replace(a,b)
r(old,new)
r("`main`'s rollback floor is v90.0.0 since #20677.","`main`'s rollback floor is v91.0.0.")
r("- This change raises no rollback floor: `main`'s v90.0.0 stands in every script, test and document. `server/processes.md` gains what fails on a build that still uses the tables, and says to deploy v79.0.0 or later before this change.\n","- This change raises no rollback floor: `main`'s v91.0.0 stands in every script, test and document, and it is newer than each release that still uses one of these tables.\n")
r("- `20270101142001` ends the key fill of `project_role_holder_marks`. Its row in `key_fills` stays, marked as ended, because a server of an earlier release adds a missing row again at each start.\n",
"- `20270101142001` ends the key fill of `project_role_holder_marks`. Its row in `key_fills` stays, because a server of an earlier release adds a missing row again at each start. The row gets both `started_at` and `done_at`: with `done_at` alone, the fill of an earlier release would begin the step after a rollback and stop on the missing table. The query in `server/backfills.md` that asks whether a fill has begun leaves this row out.\n")
r("and the lock-form test refuses a second table that stays, a longer wait, and a wait for the dropped table.","and the lock-form test refuses a second table that stays, a dropped table that does not point to the busy one, a longer wait, and a wait for the dropped table.")
i=s.index("- **At this head:**"); j=s.index("\n",i)
s=s[:i]+"- **At this head:** the test with released servers has not run since `doc_conditional_edit_queue` left the change. It has also not run beside v91.0.0, the floor on `main`, and no fill of a released server has run on the migrated database. All three runs follow."+s[j:]
r("`events_repo_project` in `retired_indexes.go`, because a marked build makes that index and the entry is what keeps it from being built again;","`events_repo_project` in `retired_indexes.go`, because the newest baseline makes that index and no migration drops it, so the entry is what removes it;")
r("the lock-form test refuses 11 variants and accepts 3.","the lock-form test refuses 12 variants and accepts 3.")
i=s.index("- **The merges of `main` after that:**"); j=s.index("\n",i)
s=s[:i]+"- **The merges of `main` after that:** `main` raised the floor to v91.0.0, so the floor values and the sentence on older builds of this change gave way to `main`'s. #20938 deleted the migration files that the newest baseline covers. `events_repo_project` stands in `retired_indexes.go` between the three narrow indexes and the two older repeat keys of `graph_tuples`, and the tests keep `main`'s lists with that one name added. No migration of this change writes a stored function, and no newer file on `main` names a dropped table."+s[j:]
open('out/body_6883.md','w').write(s)
