import sys
H="packages/envoy-client/src/host/"; C="packages/claude-envoy/src/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-word": sub(H+"session-mail-news.ts","news.knewList === true && writer.isRecordNew","news.knewList === true && !writer")
elif n=="any-record": sub(H+"session-mail-host.ts","const isRecordNew = setup.isRecordNew === true && before.native.connectedAt === undefined;","const isRecordNew = before !== undefined;")
elif n=="no-wait": sub(H+"session-mail-host.ts",'void check("a gap of the mailbox", ','void inOrder(')
elif n=="handled-too": sub(H+"session-mail-news.ts","  view.native.recordLostAt === undefined &&\n  !hasHandledMail(view);","  view.native.recordLostAt === undefined;")
elif n=="no-list-gap": sub(H+"session-mail-host.ts","if (missed !== undefined) await noteLostRecord(","if (missed === undefined && saved.gap !== undefined) await noteLostRecord(")
elif n=="relay-too": sub(H+"session-transport.ts"," && !wasOnRelay","")
elif n=="no-file": sub(C+"host-file-records.ts","isNew: () => wasNew === true","isNew: () => wasNew === false && !recordSeen")
elif n=="no-omp": sub("packages/pi-envoy/src/session-way.ts","isRecordNew: openedView.initialization === undefined","isRecordNew: false")
else: sys.exit("no control "+n)
