import sys
P="packages/pi-envoy/"
def sub(p,a,b):
    s=open(P+p).read(); assert s.count(a)==1,(p,s.count(a),a); open(P+p,"w").write(s.replace(a,b))
n=sys.argv[1]; W="src/card-wake.ts"
if n=="not-wired": sub("extensions/envoy.ts","    later.cardWake.resumed(context);\n","")
elif n=="no-stop-cards": sub(W,"return { unanswered, writtenAtStop: beforeCutOff };","return { unanswered, writtenAtStop: [] };")
elif n=="no-activation": sub(W,"      if (entry.customType === SESSION_ACTIVATION) break;\n","")
elif n=="wakes-again": sub(W,'      else if (!("handOver" in details)) break;\n',"")
elif n=="not-owed": sub(W,"    for (const id of writtenAtStop) this.#owed.add(id);\n","")
elif n=="answered-too": sub(W,'message.stopReason !== "aborted") break;\n      isCutOff = true;','message.stopReason === "") break;\n      isCutOff = true;')
else: sys.exit("no control "+n)
