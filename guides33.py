import os,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
base=sys.argv[1]; env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"g33.index")
def git(*a,inp=None): return subprocess.run(["git",*a],env=env,input=inp,capture_output=True,check=True).stdout
E={"packages/envoy/AGENTS.md":("    Otherwise search can miss them or show them in the wrong project.\n","""
  - A statement that takes a page of keys as an array: was it measured with a large page, after more than five runs of the same prepared statement on one connection?
    PostgreSQL can then choose a generic plan, which can underestimate the length of the array.
    If the generic plan is slower, compare a transaction-local `plan_cache_mode=force_custom_plan`, as `IssuesPlanFacts` sets it in `internal/dispatch/api/issues/issue_list_v2.go`.
"""),
"packages/envoy/cmd/dispatch/AGENTS.md":("- See [The Dispatch server](../../ARCHITECTURE.md#the-dispatch-server) for route and schema changes during rolling releases.\n","""
- An answer type that embeds a model and replaces one of its JSON fields declares the embedded model before the replacement field, as `PlanFactsRead` does in `internal/dispatch/api/core/legionkit/plan_trees.go`.
  `encoding/json` writes the outer field in either order.
  The schema generator keeps the last field with a JSON name, so the other order can leave the model's type in the schema while the answer holds the replacement.
""")}
git("read-tree",base)
for p,(after,new) in E.items():
    t=git("show",f"{base}:{p}").decode(); assert t.count(after)==1,p
    t=t.replace(after,after+new); open(R+"g33-"+p.replace("/","_"),"w").write(t)
    b=git("hash-object","-w","--stdin",inp=t.encode()).decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
M="docs(envoy): two lessons about plans of array keys and replaced JSON fields (INFRA-10508)\n\nThey come from #21927, whose guide changes move here.\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n"
print(git("commit-tree",git("write-tree").decode().strip(),"-p",base,"-m",M).decode().strip()); os.remove(R+"g33.index")
