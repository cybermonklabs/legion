import sys,re
t=open('out/final_without.md').read(); J=sys.argv[1]
def rep(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:90]); t=t.replace(a,b)
def cut(a,b,new):
    global t
    i=t.index(a); j=t.index(b,i); t=t[:i]+new+t[j:]
rep("The pinned previous release stays v90.0.0, which production runs.","The pinned previous release stays as `main` has it, v93.1.0.")
rep("#20938 removes the old migration files and joins behind this change.","#20938 removes the old migration files in parts. #21254, #21376 and #21377 are on `main` and in this head, and the rest joins behind this change.")
cut("**Proven by:**","- While the migrations ran, each old",f"""**Proven by:** released servers, each on a database of its own, before, during and after the five migrations. The test is one file on top of this change. It passes beside v98.0.0 and v79.0.0, the new floor (`373a3ba16a` on `scratch/infra-10507-floor-drops-proof-merged`, run `20270101T183417Z-373a3ba16a50-5b01`), and beside v94.0.0 and v79.0.0 (`7d794e3673`). Both commits hold the same five migration files as this head.

""")
rep("@INDEX","In one run that took 65 ms. In another it took one minute: another session held the lock of an index at the first try, and the server tries again after a minute.")
rep("@CTL","Runs `20270101T180301Z-7d794e367365-175b` and `20270101T190113Z-373a3ba16a50-0863`. In both, the half with v79.0.0 passes.")
rep("@WAITS","while the migrations ran beside v79.0.0, the longest edit with a precondition took 0.14 s in one run and 0.27 s in the other, and the longest read of the projects 55 ms. No request failed.")
cut("The runs are on the build cluster","- **A test that this change made fail:**",f"""**No test has run outside CI at exactly this head.** The pod that prepared it is near its memory limit, and its guard ended the uploads to the build cluster, so `go_vet_linux`, `store_generated_sql_test` and `gazelle_test` could not run there before the push. `ci` runs `go_vet_linux` and `gazelle_test`. The runs below are on the build cluster, at earlier commits of this change with the same five migration files.

| What | Commit | Result |
|---|---|---|
| `store_test`, 30 parts | `be9432cdf4` | 29 pass. Part 23 failed on time alone: one test took 68 s against a cap of 60 s, with 37 targets on the machine. It reads `comments`, which this change does not touch. |
| `store_generated_sql_test`, `store_table_classes_test`, `store_one_source_test`, `storetest_test`, `edited_migrations` | `be9432cdf4` | pass |
| `go_vet_linux`, `gazelle_test` | `be9432cdf4` | fail, for a fault that `main` had at that moment: the build file of the route tests lacked a package. #21232 repairs it, and this head holds that. |
| `store_calibration_test`, `squawk_migrations`, `changelog_fragments_test`, `gazelle_test`, `dispatch_previous_schema_test`, `readiness_test`, `dispatch-seed_test` (15 parts), `dispatch-seed_embedding_state_test` | `ac47a813a9` | pass |
| `dispatch_twobuild_previous_test`, 23 parts, beside v94.0.0 | `87b0c266ef` | 22 pass. One failed on time alone: `TestTwoReleasesEditAPictureAfterEachOther`, 63 s against 60 s. |
| `dispatch_test` (24 parts), `dispatch_multiprocess_test` (16 parts), and the tests of the API, `asof` and the deliveries that this change edits: 73 targets | `87b0c266ef` | 67 pass. The other 6 pass when they run again with less beside them: part 14 of `dispatch_test` and `asof_test` at `be9432cdf4`, and `dispatch_multiprocess_test`, `rest_test_shard_1`, `delivery_test_shard_11` and `asof_test` at `c0170a1688`. |

- **The red `ci` at `87b0c266ef`:** `go_vet_linux` builds the store's tests without the tag `testhooks`, and a file without the tag called a method that only a tagged file has. The value now goes through a field.
- **The merges of `main` after that:** #21296 (the closed rows of the command bar) put two newer layers over the keys of direct posts, so those files are rendered from `main`'s `contentBeforeClosedRows()`, and `changedStatements` adds the dropped tables to both sides that it compares. #21377 removed the checks of old migrations, so the check of `20270101142001` is now a line in the table of the files without a down file. No newer file on `main` writes `artifacts_row_security_propagate()` or names a dropped table.
""")
rep("- **Key fills:** none may start","- **Key fills:** none may start")
t=t.replace("@HEAD40","`"+J+"`")
left=sorted(set(re.findall(r'@[A-Z]+\d*',t))); print('marks left:',left,len(t)); assert not left
open('out/body_18db.md','w').write(t)
