import sys
H="packages/envoy-client/src/host/"; C="packages/claude-envoy/src/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-word": sub(H+"session-mail-news.ts","news.knewList === true && writer.isRecordNew","news.knewList === true && !writer")
elif n=="any-record": sub(H+"session-mail-host.ts","const isRecordNew = setup.isRecordNew === true && before.native.connectedAt === undefined;","const isRecordNew = before !== undefined;")
elif n=="no-wait": sub(H+"session-mail-host.ts",'void check("a gap of the mailbox", ','void inOrder(')
elif n=="handled-too": sub(H+"session-mail-news.ts","  view.native.recordLostAt === undefined &&\n  !hasHandledMail(view);","  view.native.recordLostAt === undefined;")
elif n=="no-list-gap": sub(H+"session-mail-host.ts","if (missed !== undefined)\n","if (missed === undefined && knewList === false && saved.gap !== undefined)\n")
elif n=="relay-too": sub(H+"session-transport.ts"," && !wasOnRelay","")
elif n=="no-codex": sub(C+"codex/codex-server.ts","isNew: !isKnown","isNew: false")
elif n=="no-claude": sub(C+"envoy-channel-server.ts","isNew: restored.isNew === true","isNew: false")
elif n=="no-omp": sub("packages/pi-envoy/src/session-way.ts","isRecordNew: openedView.initialization === undefined","isRecordNew: false")
else: sys.exit("no control "+n)
