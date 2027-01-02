import sys
H="packages/envoy-client/src/host/"; C="packages/claude-envoy/src/"; P="packages/pi-envoy/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-word": sub(H+"session-mail-news.ts","news.knewList === true && writer.isRecordNew","news.knewList === true && !writer")
elif n=="no-list-gap": sub(H+"session-mail-host.ts","if (missed !== undefined) await noteLostRecord(","if (missed === undefined && saved.gap !== undefined) await noteLostRecord(")
elif n=="no-omp": sub(P+"src/session-way.ts","isRecordNew: openedView.initialization === undefined","isRecordNew: false")
elif n=="no-drop": sub(H+"saved-cards.ts","return isLost ? setup.drop(identity) : undefined;","return;")
elif n=="two-answers": sub(H+"saved-cards.ts","    if (isAnswered || entry.told !== undefined) return [];\n","    void isAnswered;\n")
elif n=="one-note": sub(H+"saved-cards.ts","        if (!beforeRecord) throw new Error(\"the line was not shown\");\n","        if (beforeRecord) return;\n")
elif n=="any-view": sub(P+"extensions/envoy.ts"," || !isInView()","")
elif n=="late-line": sub(H+"session-mail-host.ts","const shown = show(notice, placing);","const shown = new Promise((done) => setTimeout(done, 700)).then(() => show(notice, placing));")
elif n=="no-file": sub(C+"host-file-records.ts",'current.kind === "absent" || current.lost === true','current.kind !== "absent" && current.lost === true')
elif n=="swallowed": sub(H+"saved-cards.ts","tellUnless(card.from !== undefined)","tellUnless(card !== undefined)")
elif n=="unread-view": sub(P+"src/card-wake.ts","readableBranch(context) ?? branch","readableBranch(context) ?? []")
else: sys.exit("no control "+n)
