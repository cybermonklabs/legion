import sys
t=open('out/body_18db.md').read(); J=sys.argv[1]
def rep(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:90]); t=t.replace(a,b)
def cut(a,b,new):
    global t
    i=t.index(a); j=t.index(b,i); t=t[:i]+new+t[j:]
rep("`legion-envoy-v79.0.0` needs none of them, and production has run v82.0.0 (`b19cafb0ef`) or later since 09:10Z on 2027-01-01. So v79.0.0 is now the oldest build to roll back to (INFRA-10507).","No build from `legion-envoy-v79.0.0` on needs any of them, and `main`'s rollback floor is v90.0.0 since #20677. Production has run v82.0.0 (`b19cafb0ef`) or later since 09:10Z on 2027-01-01 (INFRA-10507).")
cut("- The rollback floor of the two-build tests","- Five migrations drop","- This change raises no rollback floor: `main`'s v90.0.0 stands in every script, test and document. `server/processes.md` gains what fails on a build that still uses the tables, and says to deploy v79.0.0 or later before this change.\n")
rep("beside v98.0.0 and v79.0.0, the new floor (","beside v98.0.0 and v79.0.0, the oldest release that needs none of the tables (")
rep("**Not proven:**\n","**Not proven:**\n- **Beside v90.0.0, the floor on `main`:** the proof has not run there yet. It passes beside releases on both sides of it, v79.0.0 and v94.0.0. v90.0.0 names the eight tables in the same places as v79.0.0.\n")
cut("#20182 raises the same floor","#17900 writes","")
rep("This change needs v79.0.0 or later on every serving process. `main` already asks for more:","This change needs v79.0.0 or later on every serving process. `main` already asks for more:")
rep("The pod that prepared it is near its memory limit, and its guard ended the uploads to the build cluster, so `go_vet_linux`, `store_generated_sql_test` and `gazelle_test` could not run there before the push. `ci` runs `go_vet_linux` and `gazelle_test`.","The pod that prepared it is near its memory limit and its guard ends such runs, so none ran before the push. `ci` runs the tests that it places on a pull request, `go_vet_linux` and `gazelle_test` among them.")
rep("No newer file on `main` writes `artifacts_row_security_propagate()` or names a dropped table.\n","#20677 raised the floor to v90.0.0, so the floor values of this change gave way to `main`'s, and `events_repo_project` stands in `retired_indexes.go` beside its four indexes. No newer file on `main` writes `artifacts_row_security_propagate()` or names a dropped table.\n- **The red `ci` at `18dbae7ab2`:** 795 of 797 tests passed, `go_vet_linux` among them. `e2e_layout_shard_21` compares two reads of a page from the same build, and the page moved between them. `dispatch_memory_stored_tables_links_test` ran out of time while it waited for a server to end, with no memory bound exceeded.\n- **The edit with a precondition:** `TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated` now makes it on the rollback floor too, after the migrations. This test has not run since that change.\n")
rep("TestTheDropOfRepoProjectsKeepsAReadOfProjectsWaitingForHalfASecondAtMost","TestTheDropOfRepoProjectsKeepsNoReadOfProjectsWaitingForASecond")
rep("18dbae7ab2c9cb34a06d328fd0cbe2d35a484682",J)
open('out/body_3322.md','w').write(t); print(len(t))
