import sys
n=sys.argv[1]; H="packages/envoy-client/src/host/session-mail-host.ts"
def sub(a,b):
    s=open(H).read(); assert s.count(a)==1,(s.count(a),a[:80]); open(H,"w").write(s.replace(a,b))
if n=="one-fails-all": sub("""          end.catch((error: unknown) => {
            failed(`a Stop could not take back ${person.resource} ${person.id}`, error);
            return notKnown;
          }),
""","          end,\n")
elif n=="placed-holds-up": sub("Promise.allSettled(ends.map(({ end }) => end));","Promise.all(ends.map(({ end }) => end));\n    before.catch(() => undefined);")
elif n=="waiting-holds-up": sub("      before = end.catch(() => undefined);\n","      before = end;\n")
else: sys.exit("no control "+n)
