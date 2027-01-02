import os,sys,re
W=os.environ["TMPDIR"]+"/ow/videos-ws/"
A="packages/envoy/internal/dispatch/api/"; D="packages/envoy/internal/dispatch/"
E={
A+"conversations/direct_post_take.go":[('"session may accept only its own delivery"','"an agent may accept only its own delivery"')],
A+"conversations/comment_delivery_reply.go":[("requires the original session of an accepted","requires the original agent of an accepted"),("under the session's first reply","under the agent's first reply"),("first reply by the original session","first reply by the original agent")],
A+"conversations/role_route_reply.go":[('"session may reply only to its own delivery','"an agent may reply only to its own delivery'),("handed it from a session it replaced","handed it from an agent it replaced")],
A+"conversations/direct_posts.go":[("is read as a session in it: name yours in ?session=","is read as an agent in it: name your session in ?session="),("is not in this direct conversation and did not replace its session","is not in this direct conversation and did not replace its agent")],
A+"conversations/comment_delivery.go":[("is not the session of this direct conversation","is not the agent of this direct conversation")],
A+"conversations/definitions.go":[("only the session a definition's","only the agent a definition's"),("whose side question the session was asked","whose side question the agent was asked"),("To another session than the one asked","To another agent than the one asked")],
A+"conversations/agent_interrupts.go":[('"the session did not answer the stop','"the agent did not answer the stop'),('"the session returned an invalid','"the agent returned an invalid'),('"no session is listening for the stop request"','"no agent is listening for the stop request"')],
A+"core/role_route_reply.go":[("whether this session may answer","whether this agent may answer"),("cannot tell whether","cannot tell whether"),("did not say which sessions replaced the one this","did not say which agents replaced the one this"),("cannot yet read which sessions replaced the one","cannot yet read which agents replaced the one")],
A+"core/conversationkit/direct_posts.go":[("a direct post goes to its session alone","a direct post goes to its agent alone")],
A+"core/direct_posts.go":[("is a direct post to your session, not","is a direct post to you, not")],
A+"core/result_role_refusal.go":[("the role that the session holds on the issue","the role that the agent holds on the issue")],
A+"issues/results/route_api_v1_issues_{key}_results+post.go":[("records the role that the session holds","records the role that the agent holds")],
A+"issues/parent_approval.go":[('"Only the session that holds','"Only the agent that holds')],
A+"issues/issuekit/issue_managing_park.go":[("Another session parked this child.","Another agent parked this child.")],
D+"legion/issue.go":[("Another session parked this child.","Another agent parked this child.")],
D+"usecases/asking/followers.go":[('"session does not follow this ask"','"the agent does not follow this ask"')],
A+"issues/issuekit/issue_write_apply.go":[('"the issues that wait for %s changed','"the issues that need %s changed')],
A+"asks/ask_rewrite.go":[('"Dispatch could not read the question"','"Dispatch could not read the ask"'),('"Dispatch could not read the record of the question"','"Dispatch could not read the record of the ask"')],
A+"issues/nodes/node_state.go":[("an ask holds the question's state, not the block: no ask holds this question yet","an ask holds its state, not the block: no ask stands for this block yet"),("the ask %s holds the question's state","the ask %s holds its state")],
A+"apicode/graph_codes.go":[("the ask holds the question's state","the ask holds its state")],
A+"apicode/posts_codes.go":[("is read as a session in it, and the request names no session","is read as an agent in it, and the request names no session")],
A+"issues/lists/check_ins.go":[("check-in goes to another session","check-in goes to another agent")],
A+"issues/agent_task.go":[('"a session reads its own task alone, and the credential proves another session"','"an agent reads its own task alone, and the credential proves another agent"'),("no task is ready for this session","no task is ready for this agent")],
"packages/daemon/internal/taskway/report_section.go":[("Both requirements are met","Both statements are met")],
D+"outbox/role_expiry.go":[('"no session holds this role, and its name','"no agent holds this role, and its name')],
D+"outbox/role_undelivered_comment.go":[('", and no session took it"','", and no agent took it"')],
D+"outbox/role_undelivered_notes.go":[("and no session took the role","and no agent took the role"),("find the session that should hold role","find the agent that should hold role"),("and no session took it","and no agent took it")],
D+"rolesend/undelivered.go":[("find the session that should hold this role","find the agent that should hold this role")],
"skills/thermonuclear-deep-review/SKILL.md":[("that no statement, caller, state or attack path needs","that no requirement, caller, state or attack path needs")],
"skills/dispatch-first/SKILL.md":[("if Dispatch gives its author as `session <id>`.","if Dispatch gives its author as `session <id>`, or says `acting through agent <id>` or `acting through session <id>`.")],
"docs/site/src/content/docs/index.mdx":[("answer the questions agents raise","answer the asks that agents open")],
"packages/dispatch/web/src/features/issue-page/details-more.test.tsx":[("Dispatch could not read the question","Dispatch could not read the ask")],
A+"tests/access/direct_posts_privacy_test.go":[("is a direct post to your session","is a direct post to you")],
A+"tests/rest/direct_post_answer_gate_test.go":[("is a direct post to your session, not","is a direct post to you, not")],
A+"tests/rest/direct_post_answers_test.go":[("is a direct post to your session, not","is a direct post to you, not")],
A+"tests/checks/result_role_test.go":[("the role that the session holds on","the role that the agent holds on")],
A+"tests/closes/issue_stop_lock_order_test.go":[("the issues that wait for ","the issues that need ")],
A+"tests/conversations/reply_blocks_test.go":[("under the session's first reply","under the agent's first reply")],
A+"tests/issues/check_in_forms_test.go":[("goes to another session","goes to another agent")],
A+"testdata/refusal-bytes.json":[("no session is listening for the stop request","no agent is listening for the stop request"),("cannot tell whether this session may answer","cannot tell whether this agent may answer"),("did not say which sessions replaced the one this","did not say which agents replaced the one this")],
"packages/dispatch/web/src/features/issue-page/threads/ThreadRecord.test.tsx":[],
}
SA=[("find the session that should hold this role","find the agent that should hold this role"),("find the session that should hold role","find the agent that should hold role")]
for f in ("role_send_end_test.go","undelivered_event_test.go","undelivered_post_test.go"): E[A+"tests/delivery/"+f]=SA
E[D+"outbox/role_undelivered_comment_test.go"]=SA
bad=0;T={}
for f,p in E.items():
    t=open(W+f).read(); o=t
    n=sum(a in o for a,_ in p)
    for a,b in p:
        if a not in o and p is not SA: print("MISSING",f,repr(a)); bad+=1
        t=t.replace(a,b)
    if p is SA and not n: print("NONE",f)
    T[f]=t
print("missing",bad)
if len(sys.argv)>1 and not bad:
    for f,t in T.items(): open(W+f,"w").write(t)
    print("written",len(T))
