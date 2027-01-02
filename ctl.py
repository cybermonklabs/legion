import sys
n=sys.argv[1]; H="packages/envoy-client/src/host/session-mail-host.ts"
def sub(a,b):
    s=open(H).read(); assert s.count(a)==1,(s.count(a),a[:80]); open(H,"w").write(s.replace(a,b))
if n=="one-fails-all": sub("""          end.catch((error: unknown) => {
            closing.signal.throwIfAborted();
            failed(`a Stop could not take back ${person.resource} ${person.id}`, error);
            return notKnown;
          }),
""","          end,\n")
elif n=="placed-holds-up": sub("Promise.allSettled(ends.map(({ end }) => end));","Promise.all(ends.map(({ end }) => end));\n    before.catch(() => undefined);")
elif n=="waiting-holds-up": sub("      before = end.catch(() => undefined);\n","      before = end;\n")
elif n=="debug":
    sub("    const word = (await entry.waiting?.takeBack(true)) ?? \"taken\";\n","    console.log(`DBG ${person.id} by=${standing?.by} fate=${standing?.fate} seen=${standing?.mayHaveBeenSeen} none=${standing === undefined}`);\n    const word = (await entry.waiting?.takeBack(true)) ?? \"taken\";\n")
    sub("            closing.signal.throwIfAborted();\n","            console.log(`DBG failed ${person.id} ${String(error)}`);\n            closing.signal.throwIfAborted();\n")
else: sys.exit("no control "+n)
