"""usage: body10.py <body9> <out> <with|without>; the version behind #20947, with or without #20938, with marks for the results"""
import sys
t=open(sys.argv[1]).read(); both={'with':True,'without':False}[sys.argv[3]]
def rep(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:80]); t=t.replace(a,b)
rep("The documents say what fails below it, and say to deploy it before this change. The previous release that the tests start stays v80.1.0, as #20039 set it.",
    "The documents say what fails below it, and say to deploy it before this change. The pinned previous release stays v90.0.0, which production runs."+(" In the floor's tests, that release now makes the database before the floor starts: our build refuses one that the floor made (#20938), and the floor must serve while the new migrations run." if both else ""))
rep("#17190, #18300 and #20947, whose migrations need two of the tables, are on `main` and in this head.",
    "#17190, #18300 and #20947, whose migrations need two of the tables, "+("and #20938, which removes the old migration files, " if both else "")+"are on `main` and in this head."+("" if both else " #20938 removes the old migration files and joins behind this change."))
rep("the released servers v93.1.0 (the newest release) and v79.0.0 (the new floor), each on a database of its own, before, during and after the five migrations.",
    "the released servers v94.0.0 (the newest release) and v79.0.0 (the new floor), each on a database of its own, before, during and after the five migrations.")
rep("with v71.0.0, which still uses `doc_conditional_edit_queue`, the same test fails: the edit with a precondition gets HTTP 500, and the log says that the table does not exist. @CTL",
    ("with v71.0.0 in the place of the floor, the same test fails," if both else "with v71.0.0 as the older server, the same test fails,")+" because that release still uses `doc_conditional_edit_queue`: the edit with a precondition gets HTTP 500, and the log says that the table does not exist. @CTL")
a=t.index("- **How long a request waits:**"); b=t.index("- **Under load:**"); t=t[:a]+"- **How long a request waits:** @WAITS\n"+t[b:]
rep("`--two-builds-previous legion-envoy-v88.0.0` for the two-build test. `@HEAD10` is the head.","`--two-builds-previous legion-envoy-v94.0.0` for the two-build test. `@HEAD10` is the head.")
rep("| `dispatch_twobuild_previous_test`, all 24 shards, v88.0.0 | `@HEAD10` | @TB |","| `dispatch_twobuild_previous_test`, all shards, v94.0.0 | `@HEAD10` | @TB |")
rep("| `store_test`, all 30 shards | `@HEAD10` | @STORE |","| `store_test`, all 30 parts | `@HEAD10` | @STORE |")
a=t.index("| `event_store_refused_boot_test`"); b=t.index("@MERGES")
t=t[:a]+"| `dispatch-seed_test` (15 parts), `dispatch-seed_embedding_state_test`, `readiness_test`, `store_one_source_test` | `@HEAD10` | @SEED |\n| `dispatch_test`, and the tests of the API, the documents, the deliveries and the merge bot that open a database, all parts | `@HEAD10` | @PARTS |\n\n"+t[b:]
open(sys.argv[2],'w').write(t)
import re; print(sorted(set(re.findall(r'@[A-Z]+\d*',t))))
