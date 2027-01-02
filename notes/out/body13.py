import re
D='/legion/scratch/tmp/fd/out/'
s=open(D+'body_12.md').read()
def one(s,a,b):
    assert s.count(a)==1,(s.count(a),a[:80]); return s.replace(a,b)
def line(s,start,new):
    L=s.split('\n'); i=[k for k,l in enumerate(L) if l.startswith(start)]; assert len(i)==1,(start,len(i))
    if new is None: del L[i[0]]
    else: L[i[0]]=new
    return '\n'.join(L)
s=one(s,"and `main`'s rollback floor is v91.0.0.","and `main`'s rollback floor is v102.0.0.")
s=one(s,"`main`'s v91.0.0 stands in every script, test and document, and it is newer","`main`'s v102.0.0 stands in every script, test and document, and it is newer")
s=one(s,"Beside v91.0.0, the rollback floor, each step passes too","Beside v91.0.0, the rollback floor of that day, each step passes too")
s=line(s,"- **v91.0.0's key fill with every step open:**",None)
s=line(s,"**Merge order:**","**Merge order:** #22176 lands first. It holds the rule for the locks of such a drop, and this change holds the same text of it, so there is no conflict after it has landed. #22573 changes other lines and can land before or after this one.")
s=line(s,"- **The released servers of Proven by at exactly this head:**","- **The released servers at exactly this head:** the newest run is of the merge just before it, and the others are of earlier commits. The SQL of the four migrations is the same in all.\\n- **The key fill of v102.0.0 itself:** it did not run on a database that these migrations changed. v102.5.0's did.")
i=s.index("- While the migrations ran, each old server took edits"); s=s[:i]+"- **Beside v102.0.0, the rollback floor, and v103.0.1** (`cb0e4883ee` on `scratch/INFRA-10507-proof-next`, run `@@RZ@@`): while the migrations ran, the two servers took 75 and 14 edits, the longest 0.10 s, and answered 391 and 87 reads of the projects. None failed. Each build read what the other wrote, and the next start of the new build dropped the index at once. The run is marked failed for one log line of each older server after the return: it cannot build `ci_merged_head_runs_pull_request`, the index of a table that INFRA-10506 dropped, and that change's fragment says so. No log names one of the seven tables.\n"+s[i:]
a=s.index("`store_test` ran in whole at this head"); b=s.index("| What | Commit | Result |")
s=s[:a]+"@@STORE@@ The other runs are at earlier commits of this change, with the same bytes in `20270101142003`, `142004` and `142006`.\n\n"+s[b:]
s=line(s,"| `store_test`, 30 parts |","@@ROWS@@")
s=line(s,"- **The merges of `main` after that:**","- **The merges of `main` after that:** `main` raised the floor to v102.0.0, so the floor values and the sentence on older builds of this change gave way to `main`'s. `events_repo_project` stands in `retired_indexes.go` after the three narrow indexes, and the tests keep `main`'s lists with that one name added. `main` split `row_security_classes.go` in three (#22102): `repositoryOf` leaves `row_security_edges.go`, and the field `OfRepository` stands in `row_security_table.go`. Each entry of the list equals `main`'s or this change's. No migration of this change writes a stored function, and no newer file on `main` names a dropped table.")
s=line(s,"- **The lock form:**","- **The lock form:** the lock-form test and its guide are those of #22176, where their cases and times are. The test of all migrations takes @@T1@@ s at this head, and the limit is 60 s. With one reader holding `projects`, `TestTheDropOfRepoProjectsKeepsNoReadOfProjectsWaitingForASecond` refuses a read that waits a second.")
s=line(s,"- **Key fills:**","- **Key fills:** the migrations may run while the key fill runs, because `20270101142001` ends the table's step before `20270101142003` drops the table. The one exception is a fill inside the step of `project_role_holder_marks`: it can miss the table once and passes over the step a second later. If its server ends within that second, the fill stays paused with a stop, and no row is lost; `key-fill clear-stop` and `paused = false` let it go on. So right before the merge, the row of that table in production's `key_fills` may not have a `started_at` without a `done_at`. `store/README.md` now gives this rule for every such drop.")
s=s.replace("@@STORE@@","`store_test` ran in whole at `7a04a832ad`, the merge just before this head. This head adds the `main` of 05:47Z, the guide's new rule on the key fill, and the lock test's files as #22176 has them. So the lock tests ran again here.")
s=s.replace("@@ROWS@@","| The lock tests and `TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks` | `@@HEAD@@`, this head | pass. Run `@@R18@@` |\n| `store_test` (30 parts), `store_generated_sql_test`, `store_table_classes_test`, `store_one_source_test`, `storetest_test`, `squawk_migrations`, `dispatch_previous_schema_test` | `7a04a832ad` | 35 of 36 pass. Part 27 of `store_test` fails on time alone: `TestTheFillRepairsTheDirectPostsFromBefore`, a test of `main`, took 61.1 s against the limit of 60 s, beside the 35 others. Run `20270102T054633Z-7a04a832adc6-1e13` |")
s=s.replace("\\n- **The key fill of v102.0.0","\n- **The key fill of v102.0.0").replace("@@RZ@@","20270102T055356Z-cb0e4883ee7c-538e")
s=s.replace("`@@HEAD@@`, this head","`7a4decab95`, this head").replace("@@R18@@","20270102T061043Z-7a4decab953c-8d0b").replace("@@T1@@","21.8").replace("@@HEAD@@","7a4decab953c7eddfcdb550dee627be55183a6ce")
a=s.index("**Merge order:**"); b=s.index("\n",a)
s=s[:a]+"**Merge order:** #22176, which holds the rule for the locks of such a drop, is on `main` as `ee2d660d28`. This change holds the same text of it, so the two do not conflict. #22573 changes other lines and can land before or after this one."+s[b:]
open(D+'body_13.md','w').write(s)
