import sys
def sub(p,a,b):
    s=open("packages/"+p).read(); assert s.count(a)==1,(p,s.count(a),a); open("packages/"+p,"w").write(s.replace(a,b))
n=sys.argv[1]; W="pi-envoy/src/session-way.ts"; T="envoy-client/src/host/session-transport.ts"
if n=="not-held": sub(W,"      lastView.catch(() => undefined);\n","")
elif n=="no-file":
    sub(W,"lastView = first.catch(savedView);","void savedView;\n      lastView = first;"); sub(W,"        .catch(savedView)\n","")
elif n=="no-first": sub(W,"        .catch(() => first);","        .catch((error: unknown) => {\n          throw error;\n        });")
elif n=="no-chain": sub(T,"return view === undefined","if (view === undefined) throw new Error(\"no view\");\n      return view === undefined")
elif n=="as-before":
    sub(W,"      const first = records.view();\n      lastView = first.catch(savedView);\n      lastView.catch(() => undefined);\n","      void savedView;\n      lastView = records.view();\n")
    sub(W,"      lastView = records\n        .view()\n        .catch(savedView)\n        .catch(() => first);\n","      lastView = records.view();\n")
else: sys.exit("no control "+n)
