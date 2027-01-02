import os,sys
W=os.environ["TMPDIR"]+"/ow/videos-ws/"
P=[("session absent, silent or returned an invalid stop answer","agent absent, silent or returned an invalid stop answer"),
("session did not answer with a valid history page, on a page read or on a probe without the probe header","agent did not answer with a valid history page, on a page read or on a probe without the probe header"),
("session not subscribed","agent not subscribed"),
("unsubscribe request read or report from a cookie or another session","unsubscribe request read or report from a cookie or another agent"),
("mark on an agent session the credential does not read","mark on an agent the credential does not read"),
("session not following","agent not following"),
("follow of another session without the person scope","follow of another agent without the person scope"),
("a reminder from a session the check-in does not name","a reminder from an agent the check-in does not name"),
("check-in read from a cookie or another session","check-in read from a cookie or another agent"),
("carry by the session whose report delivered the earlier commit","carry by the agent whose report delivered the earlier commit"),
("requirement or check missing","statement or check missing"),("requirement or check gone","statement or check gone"),
("requirement or check not proposed","statement or check not proposed"),("requirement or check not settled","statement or check not accepted"),
("requirement or check not gone","statement or check not gone"),
("settle, unsettle or settled restore without approve","accept, take back or restore as accepted without approve"),
("checks left serving no requirement","checks left serving no statement"),
("settled node not at proposed","accepted node not at proposed"),
("settle by neither a person nor the node's author","acceptance by neither a person nor the node's author"),
("issue priority 0 written without the p0 scope","issue priority level 0 written without the p0 scope"),
("priority invalid","priority level invalid"),
("the session has no open launch that is ready","the agent has no open launch that is ready"),
("the session's newest launch was taken from it","the agent's newest launch was taken from it"),
("accept of a message not sent directly to the session","accept of a message not sent directly to the agent"),
("broadcast reaches no session","broadcast reaches no agent")]
n={a:[] for a,_ in P}
for top in ("packages/envoy","packages/contracts","docs","packages/envoy-client","packages/dispatch/e2e","bazel"):
    for d,ds,fs in os.walk(W+top):
        ds[:]=[x for x in ds if x not in("node_modules","dist","__screenshots__","__recordings__")]
        for x in fs:
            if not x.endswith((".go",".json",".tsv",".txt",".md",".ts",".bzl",".yaml")): continue
            q=os.path.join(d,x); s=open(q,encoding="utf8",errors="surrogateescape").read(); t=s
            for a,b in P:
                for l,r in (('"','"'),("`","`")):
                    if l+a+r in t: n[a].append(q[len(W):]+f"x{t.count(l+a+r)}"); t=t.replace(l+a+r,l+b+r)
            if t!=s and len(sys.argv)>1: open(q,"w",encoding="utf8",errors="surrogateescape").write(t)
for a,v in n.items(): print(len(v),a[:50],"|",", ".join(y.split("/")[-1] for y in v)[:150])
