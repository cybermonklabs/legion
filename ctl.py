import sys
P="packages/pi-envoy/"
def sub(p,a,b):
    s=open(P+p).read(); assert s.count(a)==1,(p,s.count(a),a); open(P+p,"w").write(s.replace(a,b))
n=sys.argv[1]; W="src/card-wake.ts"; E="extensions/envoy.ts"
if n=="no-start": sub(E,"      later.cardWake.resumed(context, context.sessionManager.getSessionId());\n","")
elif n=="no-resume": sub(E,'    if (reason === "resume") cardWake.resumed(context, host);\n',"")
elif n=="killed-counts": sub(W,'      stringField(message, "errorMessage") !== PROGRAM_STOPPED &&\n      !','      !')
elif n=="quit-counts": sub(W,' &&\n      !isProgramStopping(branch.slice(0, index))','')
elif n=="error-counts": sub(W,'if (end !== "aborted") return end !== "error";','if (end !== "aborted") return true;')
elif n=="escape-ignored": sub(W,'    return (\n      stringField(message, "errorMessage") !== PROGRAM_STOPPED &&\n      !isProgramStopping(branch.slice(0, index))\n    );','    return false;')
elif n=="inert-too": sub(W,"      envoyCardMarker(details) !== undefined &&\n      card.success","      card.success")
elif n=="fork-too": sub(W,"      card.data.sessionId === sessionId &&\n","")
elif n=="fork-typed-too": sub(W,"if (record?.sessionId !== sessionId) continue;","if (record === undefined) continue;")
elif n=="stopped-too": sub(W,"    !stopped.some((post) => isSamePost(post, identity));","    stopped.length >= 0 || isSamePost(identity, identity);")
elif n=="not-after-turn": sub(W,"      this.#left.size > 0 ||\n","")
elif n=="no-hold": sub(W,"      if (this.#seen.length + this.#left.size > 0) {\n        this.#deps","      if (this.#seen.length > 0) {\n        this.#deps")
elif n=="one-read": sub(W,"  } catch {\n    return undefined;\n  }\n}\n\nexport class CardWake","  } catch {\n    return [];\n  }\n}\n\nexport class CardWake")
else: sys.exit("no control "+n)
