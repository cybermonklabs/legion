import os,sys
W=os.environ["TMPDIR"]+"/ow/videos-ws/"; A="packages/envoy/internal/dispatch/api/"
AR=A+"documents/route_api_v1_artifacts_{id}_approval-requests+post.go"
G="docs/site/generators/dispatch-api.ts"
NL='" +\n\t\t\t"'; N2='"+\n\t\t\t"'
E={
AR:[("A document a human approved","A document a person approved"),("returned to the human notifies","returned to the person notifies"),("returns the request to the human.","returns the request to the person."),("another call returns it to the human.","another call returns it to the person."),("If the human already has the turn","If the person already has the turn"),("while the human has the turn","while the person has the turn"),("presents to the human.","presents to the person.")],
A+"issues/route_api_v1_issues_{key}_claim+post.go":[("calling session (or human)","calling agent (or person)"),("or a human, whose claim","or a person, whose claim")],
A+"issues/route_api_v2_issues+post.go":[("that would make the new issue wait on "+N2+"itself through","that would make the new issue need "+N2+"itself through"),("name the issue keys it waits on;","name the keys of the issues it needs;")],
A+"issues/route_api_v2_issues_{key}+patch.go":[("whose blocked-by links "+N2,"whose needs links "+N2),("would make the issue wait "+N2+"on itself is","would make the issue need "+N2+"itself is"),("make it wait on itself","make it need itself")],
A+"issues/route_api_v1_issues_{key}+patch.go":[("whose blocked-by links","whose needs links"),("make the issue wait on itself","make the issue need itself")],
A+"issues/lists/v2_issues.go":[("list only the blockers the reader may","list only the needed issues the reader may")],
A+"usecases/route_api_v2_issues_{key}+get.go":[("lists the issues that block it in","lists the issues that it needs in"),("not blocker "+NL+"links","not needs "+NL+"links")],
A+"legion/route_api_v2_projects_{key}_legion_board+get.go":[("The card gives blockers, under","The card gives the issues that it needs, under"),("and the blocking issues, under","and the issues it needs, under"),("not blocker links","not needs links")],
A+"going/going_catalogue.go":[("whole list of blocked-by links","whole list of needs links"),("an issue's blocked-by links","an issue's needs links")],
A+"issues/nodes/route_api_v2_issues_{key}_map+get.go":[("outside issues the cards wait on","outside issues the cards need"),("Blocked-by links and the stored qualified needs","Needs links and the stored qualified needs"),("the cards whose plan needs wait on it","the cards whose plan tasks need it")],
A+"access/route_api_v1_whoami+get.go":[("approve settles what a person settles","approve accepts what a person accepts")],
A+"access/route_api_v2_me+get.go":[("approve settles what a person settles","approve accepts what a person accepts")],
A+"issues/nodes/route_api_v2_issues_{key}_node-operations+post.go":[("its edit of a settled node","its edit of an accepted node"),("An edit of a settled node by","An edit of an accepted node by"),("approve keeps it settled and","approve keeps it accepted and"),("and settle is a person's \" +\n\t\t\t\"agreement","and settle is a person's \" +\n\t\t\t\"acceptance"),("without an agreement, and with one the statements wait","without an acceptance, and with one the statements wait")],
A+"graph/route_api_v1_references_questions+get.go":[("A block no ask is settled for yet","A block no ask is made for yet"),("the ask settlement made for it","the ask made for it")],
A+"asks/route_api_v2_asks+get.go":[("with the ask settlement made for it","with the ask made for it")],
G:[("settle decision blocks","accept decision blocks"),("A priority of 0 on","A priority level of 0 on"),("issue's own priority 0","issue's own priority level 0"),("An issue with no priority of its own takes the priority of","An issue with no priority level of its own takes the level of"),("clear of the issue's own priority (","clear of the issue's own priority level ("),("that takes its priority from it","that takes its level from it"),("A new issue with no priority of its own","A new issue with no priority level of its own"),("lowering it, priorities 1 to 3 and a move that leaves every priority as it was","lowering it, priority levels 1 to 3 and a move that leaves every level as it was")],
}
bad=0;T={}
for f,p in E.items():
    t=open(W+f,encoding="utf8").read()
    for a,b in p:
        if a not in t: print("MISSING",f.split("/")[-1],repr(a)); bad+=1
        t=t.replace(a,b)
    T[f]=t
print("missing",bad)
if len(sys.argv)>1 and not bad:
    for f,t in T.items(): open(W+f,"w",encoding="utf8").write(t)
    print("written",len(T))
