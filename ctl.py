import sys
def sub(p,a,b):
    s=open("packages/"+p).read(); assert s.count(a)==1,(p,s.count(a),a); open("packages/"+p,"w").write(s.replace(a,b))
n=sys.argv[1]; E="pi-envoy/extensions/envoy.ts"; D="claude-envoy/src/claude-record-delivery.ts"; C="claude-envoy/src/envoy-channel-server.ts"
if n=="omp-by-id": sub(E,"const named = new Set(attempts.filter(isNewest).map(({ id }) => id));","const named = new Set([...attempts.filter(isNewest), ...withdrawnNatively(onNative).attempts].map(({ id }) => id));")
elif n=="omp-no-set": sub(E,"            unnamedStops?.add(","            if (nativeOf(vars) !== undefined) unnamedStops?.add(")
elif n=="claude-by-id": sub(D,"(isNewest(view, id, attempt) ? [id] : []))\n    },","(attempt > 0 || isNewest(view, id, attempt) ? [id] : []))\n    },")
elif n=="claude-counted":
    sub(D,"if (ownEntry !== undefined && onNative === undefined) people.add(ownEntry)","if (ownEntry !== undefined) people.add(ownEntry)\n      if (ownEntry !== undefined && onNative !== undefined) copies.add(ownEntry)\n      void onNative?.then(() => ownEntry !== undefined && copies.delete(ownEntry))")
    sub(D,"  const people = new Set<PersonEntry>()\n","  const people = new Set<PersonEntry>()\n  const copies = new Set<PersonEntry>()\n")
    sub(D,"(entry) => entry.recipient === input.identity.id && entry.open(),","(entry) => entry.recipient === input.identity.id && entry.open() && !copies.has(entry),")
elif n=="claude-dropped": sub(C,"  stopping: () => boolean,\n  comesAgain = isNotSent,","  stopping: () => boolean,\n  comesAgain = isDeferred,")
else: sys.exit("no control "+n)
