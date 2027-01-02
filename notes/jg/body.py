"""usage: body.py <new head> <run> [unrepaired] ; out/body_20221.md with the key fill's rule of the joined head, in out/body_next.md"""
import sys
D='/legion/scratch/tmp/fd/out/'; head,run=sys.argv[1],sys.argv[2]
s=open(D+'body_20221.md').read()
a=s.index('- **Key fills:**'); b=s.index('\n',a)
s=s[:a]+"- **Key fills:** the migrations may run while the key fill of the release before runs, because `20270101142001` ends the table's step before `20270101142003` drops the table. **Right before the merge, and again right before the deploy, read the row of `project_role_holder_marks` in production's `key_fills`: it has both `started_at` and `done_at`, or the fill is paused.** Otherwise the fill can be inside that step as the table goes. It then misses the table once and passes over it a second later, but if its server ends within that second, the fill stays stopped until `key-fill clear-stop` and `paused = false`. No row is lost. `store/README.md` gives this rule for every such drop."+s[b:]
old="Both times are the same, so the query in `server/backfills.md` that asks whether a fill has begun passes over this row."
assert s.count(old)==1
s=s.replace(old,old+" If a restore opens every row again, the new build ends the rows of dropped tables itself (`endStepsOfLeavingTables`).")
old="- **The lock form:** the lock-form test"
assert s.count(old)==1
s=s.replace(old,f"- **The merge after the group of 2 January:** five files conflicted, and each keeps both changes. One clash showed only in a test: the group's key fill ends again, after a restore, the rows of tables that leave the fill, and not those of a table that is already dropped. `TestTheKeyFillEndsWhereverTheStepsOfItStand` failed on that, and passes now that `endStepsOfLeavingTables` names the dropped tables too. Two recorded statements that lock `repo_projects` leave `testdata/classof_sent.tsv.zst`. Run `{run}`.\n"+old)
s=s.replace('d6c56eef3aaf2b85935287fc4b08e96505b4cd03',head).replace('| `d6c56eef3a`, this head |','| `d6c56eef3a` |').replace('`store_test` ran in whole at this head.','`store_test` ran in whole at the joined head of this change.')
for old,new in (("`main`'s rollback floor is v102.0.0.","`main`'s rollback floor is v102.3.0."),
                ("`main`'s v102.0.0 stands in every script","`main`'s v102.3.0 stands in every script"),
                ("**Beside v102.0.0, the rollback floor, and v103.0.1**","**Beside v102.0.0, which is older than the rollback floor, and v103.0.1**"),
                ("`project_role_holder_marks` in `droppedTables` (`row_security_migrations.go`), because","`project_role_holder_marks` in `droppedTables` (`row_security_classes.go`), because"),
                ("and the stored event type `settings.repo_project.updated`.","the stored event type `settings.repo_project.updated`; and `keysBeforeRowSecurity` in `storetest/release_states_test.go`, which lists the columns of a fixed old schema."),
                ("`main` already asks for more: since #20660, every serving process must hold #19560, which v82.0.0 is the first release to hold, and the documents keep that note.","`main` already asks for more, v102.3.0, in `server/processes.md`, and the changelog fragment names that release.")):
  assert s.count(old)==1, old
  s=s.replace(old,new)
if sys.argv[3:]==['unrepaired']:
  at='**Not proven:**\n'; assert s.count(at)==1
  s=s.replace(at,at+"- **`projects_test` fails on this head, and not because of this change:** its check for lost indexes finds that one statement of `ReadIssueParts` (`issue_read.go`) reads `comments` whole. The merge train has the same failure on its group without this change (`22525e23`), where #21708 causes it together with the group. The repair is `fa333277` and `669885ef` (INFRA-7350), green in run `20270102T122143Z-669885ef8c84-02ad`. This change does not touch `issue_read.go`.\n")
open(D+'body_next.md','w').write(s)
