import sys
H1='5c1a12f0d4c07b6d27e141a072ca2916c12da006'; H2='2945402b0fb9ba9d3664a39f41a0534b71a39228'
def sub(src,dst,pairs):
    s=open(src).read()
    for a,b in pairs:
        assert s.count(a)==1,(src,s.count(a),a[:90]); s=s.replace(a,b)
    open(dst,'w').write(s)
chain_old=", also when it runs alone. A planner's step still counts as running after 30 seconds, or the test's own 55 seconds run out. With this change on the older `main` `d61a40279a` it passed. It fails since #22009. `main` has the revert since `f31eeba27c`, which this branch does not hold yet."
shard19="- `daemon_test_shard_19`: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` fails on `main` `05d81a8b1c` too, in two of two runs (`20270102T061454Z-05d81a8b1ce1-0b3d` and `20270102T061454Z-05d81a8b1ce1-4504`)."
sub('first.pre10.md','first.md',[
 ("At the head of this pull request, 182 of 183 targets pass.","At the head of this pull request, 178 of 183 targets pass."),
 ("One target and six live proofs fail for a cause that is not this change, and the list below names them.","The list below names the five targets and the six live proofs that fail, each with what I know of the cause."),
 ("These fail for a cause that is not this change:\n","These fail. No Dispatch call was refused in any of the five targets, and this change edits none of the tests that failed in them, except where the list says so:\n"),
 ("`f31eeba27c`, which this branch does not hold yet.\n","`f31eeba27c`, which this branch does not hold yet.\n"+shard19+"\n@@SHARD28@@\n@@THREE@@\n"),
 ("@@HEAD10@@, this pull request | @@ALL@@ |","`5c1a12f0d4`, the head of this pull request | 178 of 183 pass, in run `20270102T061859Z-5c1a12f0d4c0-1822`. The list above names the other five. |\n@@CONTROLROWS@@"),
])
s=open('first.md').read().rstrip('\n')
s+="\n\nChecks: `dispatch results --issue INFRA-10568` at `"+H1+"`. The issue has no Verification document, so that command lists no check.\n"
open('first.md','w').write(s)
sub('last.pre10.md','last.md',[
 ("182 of 183 targets pass. The table below names each run and its commit. The commits after that run change one live test, one script and one guide, and the later rows cover them.","At the head of this pull request, 180 of 183 targets pass. The table below names each run and its commit, and the list below names what fails."),
 ("These fail for a cause that is not this change:\n","These fail:\n"),
 ("`f31eeba27c`, which this branch does not hold yet.\n","`f31eeba27c`, which this branch does not hold yet.\n"+shard19+"\n@@LAST28@@\n"),
 ("The commits of this pull request start at `a26e820c3b`.","The commits of this pull request start at `5c1a12f0d4`."),
 ("| Every target of a changed test, the `//scripts` proofs and `//:gazelle_test` | `2aaf30800f` |","| Every target of a changed test, the `//scripts` proofs and `//:gazelle_test` | `2945402b0f`, the head of this pull request | 180 of 183 pass, in run `20270102T061941Z-2945402b0fb9-cd3e`. The list above names the other three. |\n@@LASTROWS@@\n| The same targets | `2aaf30800f`, before the review |"),
 ("| the same | clean |\n| `goal-context-reader.sh`","| `2945402b0f` | clean |\n| `goal-context-reader.sh`"),
 ("at `a26e820c3bf24d8b2d87bcd2b190f3a7d10b87fe`. Its base","at `"+H1+"`. Its base"),
 ("at `a9259afe8a700945b769b04cc0c0f5f9f1b679d6`. The issue","at `"+H2+"`. The issue"),
])
