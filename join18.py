import os,re,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
mine,theirs=sys.argv[1:3]
env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"j18.index")
def git(*a,inp=None,ok=(0,)):
    r=subprocess.run(["git",*a],env=env,input=inp,capture_output=True); assert r.returncode in ok,r.stderr; return r.stdout
res=git("merge-tree","--write-tree",mine,theirs,ok=(0,1)).decode(); T=res.splitlines()[0]
conf=sorted({l.split(" in ")[-1] for l in res.splitlines() if l.startswith("CONFLICT")})
git("read-tree",T)
D="docs/site/src/content/docs/dispatch/"
W="packages/dispatch/web/src/features/"
S={
D+"agents.md":[("  If the session runs an older plugin, or Legion no longer holds the older turns,","  If the agent runs an older plugin, or Legion no longer holds the older turns,")],
"packages/daemon/internal/prompts/roles/architect.md":[
 ("A requirement that it adds goes to the root's spec.","A statement that it adds goes to the root's spec.",2),
 ("the root's gate, its blockers or a free admission slot","the root's gate, an issue that it needs or a free admission slot",2)],
"packages/daemon/internal/prompts/roles/controller.md":[("Skip blocked, claimed or queued work.","Skip work that is claimed or queued, or that needs another open issue.",2)],
W+"agent-view/AgentConversationPage.test.tsx":[('  "The agent does not answer",\n  "This session\'s conversation is unavailable",','  "The agent does not answer",\n  "This agent\'s conversation is unavailable",')],
W+"agent-view/AgentConversationPage.tsx":[("""  unavailable: connectionPresence(
    connectionDotFailed,
    "This session's conversation is unavailable"
  ),
""","""  unavailable: connectionPresence(connectionDotFailed, "This agent's conversation is unavailable"),
""")],
W+"agent-view/send-status.ts":[("deliveryAttempts([latest], THIS_SESSION, source.target)","deliveryAttempts([latest], THIS_AGENT, source.target)")],
W+"doc/requirement-slots.test.ts":[('import type { BlockTypeSchema } from "@legion/contracts";\n','import type { BlockTypeSchema } from "@legion/contracts";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
W+"inbox/Inbox.tsx":[('import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";\n','import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
W+"issue-threads/ThreadsTab.tsx":[('label: `Snooze the ${reading ? "open" : "focused"} question`','label: `Snooze the ${reading ? "open" : "focused"} ask`')],
W+"margin/CommentsTab.tsx":[('import type { Ask } from "@legion/contracts";\n','import type { Ask } from "@legion/contracts";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
W+"plan/PlanTab.tsx":[('import type { Artifact, ReferenceTarget, StepRecord } from "@legion/contracts";\n','import type { Artifact, ReferenceTarget, StepRecord } from "@legion/contracts";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
W+"project/board-model.ts":[('import type { IssuePriority, IssueSummary, UpdateIssueInput } from "@legion/contracts";\n','import type { IssuePriority, IssueSummary, UpdateIssueInput } from "@legion/contracts";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
"packages/envoy-client/src/dispatch-execute.ts":[("  OPEN_BLOCK_ASK_THE_HUMAN,\n","  OPEN_BLOCK_ASK_THE_PERSON,\n")],
"packages/envoy-client/src/dispatch-commands/document-targets.ts":[('import { dispatchDocumentRef, type Owner } from "../dispatch-owner";\n','import { dispatchDocumentRef, type Owner } from "../dispatch-owner";\nimport { turnWord } from "../stored-words";\n')],
}
# lines of main alone, where this change's word comes in with no conflict
M={"packages/dispatch/web/src/components/list-pane/useListKeys.ts":[("Pick an option of the open question","Pick an option of the open ask")]}
assert set(conf)==set(S),(set(conf)^set(S))
S.update(M)
for p in [*conf,*M]:
    print("conflict",p)
    t=git("show",f"{T}:{p}").decode()
    t=re.sub(r"^<<<<<<< [^\n]*\n(?:.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n",r"\1",t,flags=re.S|re.M); assert "<<<<<<<" not in t
    for a,b,*n in S[p]:
        assert t.count(a)==(n[0] if n else 1),(p,t.count(a),a); t=t.replace(a,b)
    b=git("hash-object","-w","--stdin",inp=t.encode()).decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
print(git("commit-tree",git("write-tree").decode().strip(),"-p",mine,"-p",theirs,"-m","merge main with its shared list pane into the words of Dispatch (INFRA-10508)").decode().strip())
os.remove(R+"j18.index")
