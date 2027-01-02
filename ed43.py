import os,sys,re
W=os.environ["TMPDIR"]+"/ow/videos-ws/"; A="packages/envoy/internal/dispatch/api/apicode/"
E={
A+"agents_codes.go":[("The agent's session did not answer with a valid page","The agent did not answer with a valid page"),("The agent's session was absent, did not answer","The agent was absent, did not answer"),("a read of a session's answers","a read of an agent's answers"),('"The session is subscribed only through','"The agent is subscribed only through'),("carry the request to the agent's session","carry the request to the agent"),('"The session is not subscribed, so','"The agent is not subscribed, so'),("unknown, of another session, or","unknown, of another agent, or")],
A+"asks_codes.go":[("names no expected_edited_at, the version of the question it answers.","names no expected_edited_at, the revision of the ask it answers."),("A session follows or unfollows an ask or a comment thread only for itself; acting for another session needs","An agent follows or unfollows an ask or a comment thread only for itself; acting for another agent needs"),("The session does not follow this ask.","The agent does not follow this ask.")],
A+"check_in_other_session_code.go":[("The check-in names another agent session, and only that session records","The check-in names another agent, and only that agent records")],
A+"checks_codes.go":[("The session that carries the pass filed","The agent that carries the pass filed"),("a signed-in person or a session proved by its credential","a signed-in person or an agent proved by its credential"),("Only the session that recorded the result, the session that holds the issue's Dispatch claim,","Only the agent that recorded the result, the agent that holds the issue's Dispatch claim,")],
A+"codes.go":[("only the asking session or a credential","only the asking agent or a credential")],
A+"documents_codes.go":[("The asking session answered a definition's side question","The asking agent answered a definition's side question")],
A+"graph_codes.go":[("The node is the block of a question in a document,","The node is an ask block in a document,"),("and only a proposed node is settled;","and only a proposed node is accepted;"),("may not settle the node or take its settlement back; on a requirement,","may not accept the node or take its acceptance back; on a statement,"),("a node it wrote into or out of proposed or settled.","a node it wrote into or out of the stored states `proposed` and `settled`."),("A requirement or a check would stand under","A statement or a check would stand under"),("a check under a requirement it does not serve","a check under a statement it does not serve"),("The node is not settled, and only a settled node is unsettled;","The node is not accepted, and only an accepted node is made proposed again;"),("the requirement, check or supersession is not one it wrote itself that was never settled,","the statement, check or supersession is not one it wrote itself that was never accepted,"),("The error names it: settle it to agree to it,","The error names it: accept it to agree to it,"),("a check serving no requirement that is not gone.","a check serving no statement that is not gone."),("or keep a requirement they serve.","or keep a statement they serve.")],
A+"identity_codes.go":[("the p0 scope for priority 0,","the p0 scope for priority level 0,"),("the close of another session's approval request","the close of another agent's approval request")],
A+"issues_codes.go":[("or the issue would have more blockers than its cap.","or the issue would need more issues than its cap."),("The priority is not an integer from 0 to 3 or null, or a priority filter value","The priority level is not an integer from 0 to 3 or null, or a priority level filter value"),("would make an issue wait on itself,","would make an issue need itself,")],
A+"legion_codes.go":[("Only the session that holds the architect claim on the child's parent issue, on that session's proven credential,","Only the agent that holds the architect claim on the child's parent issue, on that agent's proven credential,"),("No task is ready for the session:","No task is ready for the agent:"),("The session's newest launch was taken from it:","The agent's newest launch was taken from it:")],
A+"posts_codes.go":[("taken as the session's turn","taken as the agent's turn"),("A session accepts only its own delivery,","An agent accepts only its own delivery,"),("Only a direct message to this session,","Only a direct message to this agent,"),("No selected session can receive","No selected agent can receive"),("it names no session, too many sessions, or a session id","it names no agent, too many agents, or a session id"),("it is not an agent session the attempt or its role names","it is not an agent the attempt or its role names"),("answers no accepted command of its own session,","answers no accepted command of its own,"),("The session is not in the direct conversation and did not replace","The agent is not in the direct conversation and did not replace")],
"packages/envoy-client/src/dispatch-commands/render-graph.ts":[('    ["blocked_by", DISPATCH_NAMES.needed_by.toLowerCase()],\n','    ["blocked_by", DISPATCH_NAMES.needed_by.toLowerCase()],\n    ["needs", DISPATCH_NAMES.needed_by.toLowerCase()],\n')],
"packages/envoy-client/src/__tests__/dispatch-execute.test.ts":[('      ["blocked_by", "needed by", "needs"],\n','      ["blocked_by", "needed by", "needs"],\n      ["needs", "needed by", "needs"],\n')],
"packages/dispatch/web/src/features/issue-threads/ThreadsTab.tsx":[("No unread reply is waiting on you.","Nothing on this issue is waiting on you.")],
"docs/site/generators/dispatch-api.ts":[('label: "Human or agent"','label: "Person or agent"'),("a signed-in human (browser session)","a signed-in person (browser session)"),("a signed-in human's browser session","a signed-in person's browser session"),("a human's current sign-in","a person's current sign-in")],
}
bad=0
for f,p in E.items():
    t=open(W+f).read(); 
    for a,b in p:
        if a not in t: print("MISSING",f,repr(a[:110])); bad=1
        t=t.replace(a,b)
    E[f]=t
if bad: sys.exit(1)
if len(sys.argv)>1:
    for f,t in E.items(): open(W+f,"w").write(t)
    n=0
    for d,ds,fs in os.walk(W):
        ds[:]=[x for x in ds if x not in("node_modules",".jj",".git","dist",".codegraph")]
        for x in fs:
            if x.endswith((".go",".ts",".tsx",".json",".md",".har",".txt",".jsonl")):
                q=os.path.join(d,x)
                try: t=open(q,encoding="utf8").read()
                except Exception: continue
                if "Do not open this ask again unless the facts change" in t:
                    open(q,"w").write(t.replace("Do not open this ask again unless the facts change","Do not ask this question again unless the facts change")); n+=1; print("F3",q[len(W):])
    print(n,"files of F3")
print("ok")
