import os,re,subprocess,sys
R=os.environ["TMPDIR"]+"/ow/"; GD="/legion/repos/github.com/cybermonklabs/legion/.git"
J,M=sys.argv[1:3]; T=open(R+"tree43").read().strip()
env={**os.environ,"GIT_INDEX_FILE":R+"j43.index"}
def git(*a,inp=None):
    p=subprocess.run(["git","--git-dir="+GD,*a],input=inp,capture_output=True,env=env)
    if p.returncode: sys.exit(p.stderr.decode())
    return p.stdout
W="packages/dispatch/web/src/"; D="docs/site/src/content/docs/"; K="packages/contracts/src/dispatch-tools/"; E="packages/envoy/internal/dispatch/"
conf=[l.rsplit(" in ",1)[1].strip() for l in open(R+"c43d.txt") if l.startswith("CONFLICT (")]
git("read-tree",T)
H=re.compile(r"^<<<<<<< [^\n]*\n(.*?)^\|\|\|\|\|\|\| [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n",re.S|re.M)
def text(f,c=T): return git("show",c+":"+f).decode()
def put(f,t):
    b=git("hash-object","-w","--stdin",inp=t.encode()).decode().strip(); git("update-index","--cacheinfo","100644,%s,%s"%(b,f))
def sub(s,prs,f):
    for a,b in prs:
        if s.count(a)<1: sys.exit(f"{f}: not found: {a!r}")
        s=s.replace(a,b)
    return s
A=("the session","the agent")
deliv="import { deliveryCauseText } from \"@legion/contracts/dispatch-api-constants\";\n"
S={
D+"dispatch/agents.md":[[],[("modes the session takes","modes the agent takes"),("**Send as**","**Delivery mode**"),("in the session's working directory","in the agent's working directory"),("can run per session at a time","can run per agent at a time"),("After two minutes the session stops the command","After two minutes the agent stops the command"),("The session answers it","The agent answers it")]],
D+"dispatch/inbox-and-asks.md":[[("you sent an agent session is","you sent an agent is"),("when the session has","when the agent has"),("that the session took","that the agent took")]],
D+"legion/concepts.md":[[("questions an agent asks you","asks an agent opens for you")]],
K+"dispatch_ask.ts":[[("creates no question","creates no ask")]],
K+"dispatch_comment.ts":[[("role or session targets","role or agent targets")]],
K+"dispatch_read.ts":"read",
"packages/dispatch/e2e/inbox-compose.e2e.ts":[[("import type { Comment }","import { type Comment, deliveryCauseText }")]],
"packages/dispatch/e2e/issue-page-threads.e2e.ts":[[("Waiting on me","Waiting on you")]]*2,
"packages/dispatch/e2e/shard-weights.json":[[("Waiting on me","Waiting on you")]]*2,
W+"features/agent-view/send-status.test.ts":[[("this session","this agent")]],
W+"features/agent-view/send-status.ts":[[("THIS_SESSION","THIS_AGENT")]]*2,
W+"features/agent-view/use-session-switch.ts":[[("import type { DirectPostInput }",deliv+"import type { DirectPostInput }")]],
W+"features/agents/BroadcastPage.test.tsx":[[]],
W+"features/conversation/CommentDeliveryList.tsx":[[("import { DELETED_POST_DELIVERY_ERROR } from","import {\n  DELETED_POST_DELIVERY_ERROR,\n  deliveryCauseText,\n} from")]],
W+"features/conversation/ConversationTab.test.tsx":[[("new RegExp(`failed · ${NO_LIVE_SESSION} s1`)","/failed · no live agent s1/")],[('"questions"','"asks"')],[('"questions"','"asks"'),("the questions' line","the asks' line")],[("questions: (before.questions ?? 0)","asks: (before.asks ?? 0)")]],
W+"features/conversation/ConversationTab.tsx":[[('"questions"','"asks"')]],
W+"features/conversation/TargetedMessageCard.test.tsx":[[A],[('"that found no session", `${NO_LIVE_SESSION} s1`, `${NO_LIVE_SESSION} s1.`','"that found no session", `${NO_LIVE_SESSION} s1`, "no live agent s1."'),("RECEIPT_TIMEOUT_CAUSE, RECEIPT_TIMEOUT_CAUSE]","RECEIPT_TIMEOUT_CAUSE, deliveryCauseText(RECEIPT_TIMEOUT_CAUSE)]"),("STORE_UNCONFIRMED_CAUSE, STORE_UNCONFIRMED_CAUSE]","STORE_UNCONFIRMED_CAUSE, deliveryCauseText(STORE_UNCONFIRMED_CAUSE)]"),("    KEPT_FORWARD_UNCONFIRMED_CAUSE,\n    KEPT_FORWARD_UNCONFIRMED_CAUSE,\n","    KEPT_FORWARD_UNCONFIRMED_CAUSE,\n    deliveryCauseText(KEPT_FORWARD_UNCONFIRMED_CAUSE),\n")],[("${NO_LIVE_SESSION} s1","no live agent s1")],[("no live session s1","no live agent s1")],[("${NO_LIVE_SESSION} s1","no live agent s1")]],
W+"features/conversation/delivery.test.ts":[[]],
W+"features/conversation/delivery.ts":[[],[],[("The session answered","The agent answered")]],
W+"features/inbox/ComposeDialog.tsx":"compose",
W+"features/issue-page/details-more.test.tsx":[[("no live session planner","no live agent planner")],[("no live session merger","no live agent merger")],[]],
W+"features/issue-page/page-words.ts":[[("refresh the questions","refresh the asks")]],
W+"features/issue/event-description.ts":[[("the session's","the agent's")]],
W+"features/project/DocumentList.tsx":[[("Project documents","Project artifacts")]],
W+"features/search/NewIssueOffer.test.tsx":[[("the session sess-1","the agent sess-1")]],
"packages/envoy-client/src/dispatch-commands/conversation.ts":[[("that session is stopped","that agent is stopped")]],
E+"api/conversations/message_delivery.go":[[]],
E+"graphstore/conversation_nodes.go":[[("a requirement it serves","a statement it serves"),("e.Kind, e.ID, e.ToKind","KindWord(e.Kind), e.ID, e.ToKind")]],
E+"graphstore/conversationnodes/move_post.go":[[],[]],
"scripts/e2e/lib/dispatch-session-settings.ts":[[('"The session answered: "','"The agent answered: "')]],
}
for f in conf:
    if f.endswith(".png") or f.endswith("_generated.go"):
        e=git("ls-tree",M,"--",f).decode().split(); git("update-index","--cacheinfo",f"100644,{e[2]},{f}"); print("main's",f); continue
    t=text(f); hs=list(H.finditer(t))
    if "v1-member-bytes" in f:
        o,b,m=hs[0].groups()
        i=next(k for k in range(len(b)) if b[k]!=o[k]); i=b.rindex('"',0,i); x=b[i:b.index('"',i+1)+1]; y=o[i:o.index('"',i+1)+1]
        assert x in m and len(x)>60,f
        put(f,H.sub(lambda _: m.replace(x,y),t)); continue
    r=S.pop(f)
    if r=="read":
        o,b,m=hs[0].groups(); l=m.split("\n")[0]; assert "stored as a comment" in l; rs=[l+"\n"+o]
    elif r=="compose": rs=[hs[0].group(3)+deliv]
    else:
        assert len(r)==len(hs),(f,len(r),len(hs)); rs=[sub(h.group(3),p,f) for h,p in zip(hs,r)]
    it=iter(rs); t=H.sub(lambda _: next(it),t); assert "<<<<<<<" not in t and ">>>>>>> " not in t,f
    put(f,t)
assert not S,S.keys()
X={
D+"dispatch/agents.md":[("On any session that supports shell input, a Send","On any agent that supports shell input, a Send")],
K+"dispatch_comment.ts":[("or post to one agent session with --session","or post to one agent with --session"),("direct post in that session's conversation","direct post in that agent's conversation"),("Mentions only that session.","Mentions only that agent."),("at the session's next step","at the agent's next step"),("reaches a mentioned session as a comment card, and the session of a direct post","reaches a mentioned agent as a comment card, and the agent of a direct post"),("for session, that session's conversation","for session, that agent's conversation")],
K+"shared.ts":[("unless session names the direct-post session or","unless session names the agent of a direct post or")],
W+"features/conversation/delivery.ts":[("unless the session restarted since it was sent","unless the agent restarted since it was sent")],
"packages/envoy-client/src/dispatch-commands/conversation.ts":[("`Posted comment ${post.id} to session ${session}; ","`Posted comment ${post.id} to the agent of session ${session}; ")],
E+"api/conversations/direct_post_take.go":[("only a direct post written to this session,","only a direct post written to this agent,"),("taken as the session's turn","taken as the agent's turn"),("a Stop of this session withdrew attempt %d, so the session dropped","a Stop of this agent withdrew attempt %d, so the agent dropped")],
E+"graphstore/conversationnodes/move_post.go":[("an ask, a comment, a requirement or a check of","an ask, a comment, a statement or a check of")],
}
for f,p in X.items():
    t=git("show",":"+f).decode(); put(f,sub(t,p,f))
f=W+"features/conversation/TargetedMessageCard.test.tsx"; t=git("show",":"+f).decode(); put(f,sub(t,[("  DELIVERY_DUPLICATE_WINDOW_MS,\n  KEPT","  DELIVERY_DUPLICATE_WINDOW_MS,\n  deliveryCauseText,\n  KEPT")],f))
tree=git("write-tree").decode().strip()
msg=f"""merge main with every plain-text post a comment into the words of Dispatch (INFRA-10508)

main's model and behaviour stand: a message is a comment (#11493), New document
is in the head of a project's page (#21794), one shared shell runner (#15419).
Our words are put on main's new text: agent, ask, statement, artifacts.

Omp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588
Legion-Role: implementer
"""
print(git("commit-tree",tree,"-p",J,"-p",M,"-F","-",inp=msg.encode()).decode().strip())
