import sys
H="packages/envoy-client/src/host/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-relay": sub(H+"saved-cards.ts","  showAll().catch(failed);\n","  void showAll;\n")
elif n=="no-waiting": sub(H+"saved-cards.ts","card !== undefined && !setup.isWaiting(card.identity)","card !== undefined")
elif n=="no-mark": sub(H+"saved-cards.ts","lines: [HANDLED_ELSEWHERE],","lines: [],")
else: sys.exit("no control "+n)
