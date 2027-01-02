# usage: fill-last.py <final head 40> <main commit joined 10+> <squash of 22551> <result of the three shards on plain main> <row of the final head>
import sys
H,M,SQ,CTRL,ROW=sys.argv[1:6]
J='813d98c1b344daab6e18397fdfc4c94577834795'
s=open('last.pre10.md').read()
def r(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a[:100]); s=s.replace(a,b)
def cut(a,b):
    global s
    i=s.index(a); j=s.index(b,i); s=s[:i]+s[j:]
r("The first one is #22551.","The first one is #22551, which is on `main` as `"+SQ[:10]+"`.")
r("182 of 183 targets pass. The table below names each run and its commit. The commits after that run change one live test, one script and one guide, and the later rows cover them.",
  "With both changes joined with `main` `a81f3478b3` (`813d98c1b3`), 187 of 190 targets pass. The head of this pull request differs from that commit only by newer commits of `main`, and none of them changes a file of this change. The table below names each run and its commit, and the list below names what fails.")
cut("- The target `daemon_step_models_chain_test`","- `role-holders-real-sessions.sh`")
r("These fail for a cause that is not this change:\n\n","These fail for a cause that is not this change:\n\n- Three tests in files that this change does not edit: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost`, `TestAnAgentReadsEachPieceOfNewsOnceInItsNewestWords` and `TestOneOtherWordInTheTreeLeavesAWrittenTextAlone`. "+CTRL+" `main` has the repairs since #22731 and #22876, and the head of this pull request holds them.\n")
r("The commits of this pull request start at `a26e820c3b`.","The commits of this pull request start at `5c1a12f0d4`, the last commit of #22551.")
r("| Every target of a changed test, the `//scripts` proofs and `//:gazelle_test` | `2aaf30800f` | 182 of 183 pass. The other one is `daemon_step_models_chain_test`. |",
  "| Every target of a changed test, the `//scripts` proofs and `//:gazelle_test` | `813d98c1b3`, both changes joined with `main` `a81f3478b3` | 187 of 190 pass, in run `20270102T074010Z-813d98c1b344-9deb`. The list above names the other three. |\n"+ROW+"\n| The same targets as in the first row | `2945402b0f`, both changes on `main` `33a246ccc7` | 180 of 183 pass, in run `20270102T061941Z-2945402b0fb9-cd3e`. The other three fail on `main` too, or passed a time limit there. |")
i=s.index("| `goal-context-reader.sh`"); k=s.rindex("| the same | clean |",0,i); s=s[:k]+"| `813d98c1b3` | clean |"+s[k+len("| the same | clean |"):]
i=s.index("Chain: this pull request"); j=s.index("\n",i)
s=s[:i]+"Chain: this pull request started from `INFRA-10568/first` (#22551) at `5c1a12f0d4c07b6d27e141a072ca2916c12da006`. #22551 is on `main` as `"+SQ+"`, and the base is `main` now. `main` `"+M[:10]+"` is joined. The one conflict was in `settledFor` of `dispatch_broker_live_test.go`: the address stays `/api/v2`, and the type is the one that #11493 brought."+s[j:]
r("at `a9259afe8a700945b769b04cc0c0f5f9f1b679d6`. The issue","at `"+H+"`. The issue")
r("in 50 test files, go to `/api/v2`.","in 51 test files, go to `/api/v2`. Two of these files got such calls from `main` while this pull request was open.")
r("135 calls of a real Dispatch use them","138 calls of a real Dispatch use them")
cut("`scripts/e2e/goal-context-reader.ts`, which","**Proven by:**")
cut("INFRA-10463's open work changes","Checks: `dispatch results")
open('last.md','w').write(s)
