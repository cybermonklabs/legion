from pathlib import Path
import json, subprocess, sys
root=Path(__file__).parent
gh='/work/infra9347/bin/ghx'
head=sys.argv[1]
assert len(head)==40
repo='cybermonklabs/legion'
pr=json.loads(subprocess.check_output([gh,'pr','view','12475','-R',repo,'--json','body,headRefOid,state']))
assert pr['headRefOid']==head and pr['state']=='OPEN', (pr['headRefOid'],pr['state'])
body=pr['body']
marker='### Prose-only update after the replay head'
assert marker not in body
end='\n\n## Merge order'
assert end in body
note='''

### Prose-only update after the replay head

The replay was run at [`45df7ee44dca`](https://github.com/cybermonklabs/legion/commit/45df7ee44dcac84ed95cdea7641fe92711d70247). The delta to the current head is prose only: two stale code comments were deleted, and the plan-size negative-control instructions now point to `blockwire.go`.

```text
packages/contracts/src/dispatch-api-graph.ts                      | 6 ------
packages/daemon/internal/daemon/composed_workflows_live_test.go   | 4 ----
scripts/e2e/docs/plan-task-size.md                                | 2 +-
3 files changed, 1 insertion(+), 11 deletions(-)
```
'''.rstrip()
body=body.replace(end,note+end,1)
path=root/'model-pr-docs-current.md'
path.write_text(body)
subprocess.run([gh,'pr','edit','12475','-R',repo,'--body-file',str(path)],check=True)
fresh=json.loads(subprocess.check_output([gh,'pr','view','12475','-R',repo,'--json','body,headRefOid']))
assert fresh['headRefOid']==head and note in fresh['body']
print('Verified replay provenance and prose diff on',head)
