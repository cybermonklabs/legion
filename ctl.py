import sys
H="packages/envoy-client/src/host/"; S="packages/claude-envoy/src/codex/codex-server.ts"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]; K="const isWordKept = knewList === true ? writer.isRecordNew : writer.hasNoPast;"
if n=="no-false": sub(H+"session-mail-news.ts",K,"const isWordKept = knewList === true && writer.isRecordNew;")
elif n=="any-false": sub(H+"session-mail-news.ts",K,"const isWordKept = writer.isRecordNew;")
elif n=="loss-hidden": sub(H+"session-mail-news.ts","!isWordKept ? {} : { knewList }","!isWordKept ? {} : { knewList: knewList && !writer.hasNoPast }")
elif n=="no-pod": sub(S,'const hasNoPast = !isKnown','const hasNoPast = podSession === undefined && !isKnown')
elif n=="any-source": sub(S,' && target.source === "startup"\n      const isFirst =\n        hasNoPast &&','\n      const isFirst =\n        hasNoPast && target.source === "startup" &&')
else: sys.exit("no control "+n)
