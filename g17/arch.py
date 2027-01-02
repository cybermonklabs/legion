import re
p='packages/envoy/ARCHITECTURE.md'; L=open(p).read().split('\n')
sub={2922:"It takes over in the same way what each read that is not whole names and cites (`own_issue_keys`, `own_cited_issues`).",
2932:"A moved issue finds the pull requests that name each issue of the moved subtree in the item and the head, through one index of hashes on each table.",
2940:"- Every write of a pull request's head or item takes the advisory lock of that pull request under the repository's name as it is spelled, in lower case (`store.PullRequestHeadLockOf`).",
2951:"- A write that locks rows of several pull requests takes their heads first and then their items.",
2953:"A transaction that writes several pull requests, as the save of a task plan does, takes the advisory locks of all of them first.",
2965:"Every transaction that settles takes the locks of all its settlements before its first write of a head, whatever it names: a `worker` in the settlement of its one item, and every other one through `lock_unfound_item_sources`.",
2966:"Its first settlement can take an address and a later one show a key, so without that rule a new issue with a link could wait in a circle with it.",
2974:"Before it locks its rows, a finalizing head write locks every event owner it predicts, including dependents notified by a protected or joined merge.",
2976:"If the final event set needs another owner, a head write rolls back and tries again with the larger set, for at most three attempts.",
2977:"Neither of the two acquires another event owner while holding its rows."}
was={2922:'It takes over in the same way the GitHub issues',2932:'A moved issue finds',2940:'- Every write of a pull',2951:'- A write that changes stored runs',2953:'A transaction that writes several',2965:'Every transaction that settles',2966:'Its first settlement',2974:'Before locking those rows',2976:'If the final event set',2977:'None of those paths'}
dele={2916:'The keys of its delivery row',2933:'A project with a new default',2954:'The event of a deploy is appended',2955:'The credit pass notes',2972:'The credit pass commits',2973:'Where it gives way'}
for n,w in {**dele,**was}.items(): assert L[n-1].strip().startswith(w),(n,L[n-1])
for n,t in sub.items():
    L[n-1]=re.match(r'\s*',L[n-1]).group(0)+t
open(p,'w').write('\n'.join(l for i,l in enumerate(L,1) if i not in dele))
def r(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,'w').write(s.replace(a,b))
A='packages/envoy/internal/dispatch/store/advisorystore/'
r(A+'README.md','before its first write of a head or a delivery row.','before its first write of a head.')
r(A+'order.go','''before its first write of a head or a delivery row, whose triggers take the change log's lock; the priority
''','''before its first write of a head; the priority
''')
r(A+'families.go',"A write of a pull request's head, delivery row or links takes it shared","A write of a pull request's head or links takes it shared")
r('docs/site/src/content/docs/dispatch/server/background-loops.md','''because a process of the release before still reads and writes them during a roll.
''','''because a process of the release before still reads and writes them during a roll.
The triggers of `delivery_pull_requests` turn each row that such a process writes into marks of its pull request (`pull_request_item_claim_marks`), so the claims that the row names reach the pull request without a read of the table.
''')
