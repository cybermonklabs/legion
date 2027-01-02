"""usage: body2.py <new head> <run of xxv> <run of xxn>; the description of #20221's real merge, in out/body_next.md"""
import subprocess,sys
D='/legion/scratch/tmp/fd/'; head,vets,named=sys.argv[1:4]
subprocess.run(['python3','-I',D+'jg/body.py',head,named],check=True)
s=open(D+'out/body_next.md').read()
def sub(old,new):
    global s
    assert s.count(old)==1,(s.count(old),old[:80]); s=s.replace(old,new)
sub("#22573 changes other lines and can land before or after this one.","#22573 is on `main` too: it adds the directory `testdata/lock_form_migrations.d/`, in which this change lists its three drops.")
a=s.index('- **The merge after the group of 2 January:**'); b=s.index('\n',a)
s=s[:a]+f"- **The merge of `main` on 2 January:** five files conflicted, and each keeps both changes: `README.md`, `retired_indexes_test.go`, `row_security_classes.go`, `row_security_migrations.go` and `row_security_table.go`. One clash showed only in a test. After a restore, `main`'s key fill ends the rows of tables that left the fill, but did not know a table that is already dropped. `TestTheKeyFillEndsWhereverTheStepsOfItStand` failed on that, and passes now that `endStepsOfLeavingTables` names the dropped tables too. The change was solved and tested first on the merge train's group (`ed1379684a`), and its 818 changed lines are the same here."+s[b:]
sub("| `store_generated_sql_test`, `store_table_classes_test`, `store_one_source_test`, `storetest_test`, `edited_migrations` | `be9432cdf4` | pass |",
f"""| Both Envoy vets, `gazelle_test`, `changelog_fragments_test`, `squawk_migrations`, `edited_migrations`, `store_table_classes_test`, `store_one_source_test` (run `{vets}`), and of `store_test` the five tests of the lock form and `TestTheDropOfRepoProjectsKeepsNoReadOfProjectsWaitingForASecond` (run `{named}`) | `1050e95c20`: `main` with #23076, #22573 and this change | pass |
| `store_test` in 30 parts, `store_generated_sql_test`, `storetest_test`, `asof_test`, `issuestate_test` | `ed1379684a`: this change on the merge train's group of 2 January | 24 of 30 parts pass, and the other targets but one. Parts 3, 10, 20, 21, 25 and 26 and `storetest_test` fail on the time limit alone, and pass at `13344cc5d0`, an earlier solution of the same merge. Runs `20270102T121707Z-ed1379684a4c-6f05`, `20270102T113947Z-13344cc5d09a-1bee`, `20270102T123004Z-ed1379684a4c-2fe1`, `20270102T124440Z-ed1379684a4c-022a`, `20270102T124728Z-ed1379684a4c-422d` |
| The server that ships, built without test hooks: its key fill ends after a restore that opened every row again | `318b285022` on `scratch/INFRA-10507-shipped-fill` | pass, and the control fails. Run `20270102T120603Z-318b285022e1-bbda` |
| `store_generated_sql_test`, `store_table_classes_test`, `store_one_source_test`, `storetest_test`, `edited_migrations` | `be9432cdf4` | pass |""")
sub("`store_test` ran in whole at the joined head of this change. The other runs are at earlier commits of this change, with the same bytes in `20270101142003`, `142004` and `142006`.","`store_test` ran in whole on the merge train's group with this change. Each commit below holds the same bytes in `20270101142003`, `142004` and `142006`.")
sub("The test of all migrations takes 37.0 s at this head,","The test of all migrations took 37.0 s at `d6c56eef3a`,")
sub("which is this head with two tests more","which is `d6c56eef3a` with two tests more")
sub("- **The merges of `main` after that:** the newest one takes #11493.","- **The merges of `main` after that, up to `d6c56eef3a`:** the newest of them takes #11493.")
sub("`main` raised the floor to v102.0.0, so the floor values and the sentence on older builds of this change gave way to `main`'s.","The floor values and the sentence on older builds of this change gave way to `main`'s.")
sub("- **Open pull requests that meet this one:** #21530 (INFRA-9582) leaves `project_role_holder_marks` to this change and lands after it.","- **Open pull requests that meet this one:** #21530 (INFRA-9582) leaves `project_role_holder_marks` to this change and lands after it. The draft #12412 (INFRA-9502) lists the seven tables in `loadtest/copy_rules.go` and `bootwork/inventory_test.go`, and takes them out at its next merge of `main`.")
open(D+'out/body_next.md','w').write(s)
