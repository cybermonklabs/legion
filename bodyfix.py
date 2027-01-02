import sys
p, head = sys.argv[1], sys.argv[2]
s = open(p).read()
def rep(a, b):
    global s
    assert s.count(a) == 1, (a, s.count(a))
    s = s.replace(a, b)
rep("**The join at c2761234647e**", "**The join at `c49cd642ce7a`**")
rep("`issue-threads/ThreadsTab.tsx`, and the imports of", "`issue-threads/ThreadsTab.tsx`, `dispatch-execute.ts` and `document-targets.ts` of `packages/envoy-client`, and the imports of")
rep('the key\'s label says "Pick an option of the open ask".', 'the key\'s label says "Pick an option of the open ask". `e2e/inbox-filter-view.e2e.ts` opens the filter by its new name. The fixture `my-answers-head-v2.json` got the field `labels`, which #22032 added to the answer and left out of the fixture.')
rep("at ef28347cfafeac42284594361d2e9dc4475a4e2b", "at " + head)
open(p, "w").write(s)
