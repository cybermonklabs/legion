import sys
P="packages/pi-envoy/"
R="src/host-records.ts"
def sub(p,a,b):
    s=open(P+p).read(); assert s.count(a)==1,(p,s.count(a),a); open(P+p,"w").write(s.replace(a,b))
n=sys.argv[1]; W="src/card-wake.ts"; E="extensions/envoy.ts"
if n=="no-start": sub(E,"        later.cardWake.resumed(context, session);\n","        void session;\n")
elif n=="no-resume": sub(E,'    if (reason === "resume") cardWake.resumed(context, host);\n',"")
elif n=="killed-counts": sub(W,'(error !== PROGRAM_STOPPED && !isProgramStopping(branch.slice(0, index)))','!isProgramStopping(branch.slice(0, index))')
elif n=="quit-counts": sub(W,'(error !== PROGRAM_STOPPED && !isProgramStopping(branch.slice(0, index)))','error !== PROGRAM_STOPPED')
elif n=="print-wakes": sub(W,"    if (isPromptRun(context)) return;\n","")
elif n=="print-card-turns": sub(W,"idle === true && this.#run === 0 && isPromptRun(context)","idle === true && this.#run < 0 && isPromptRun(context)")
elif n=="label-ignored": sub(W,'      error === PERSON_INTERRUPTED ||\n','      PERSON_INTERRUPTED === "" ||\n')
elif n=="reset-ignored": sub(W,'    if (stringField(entry, "type") === "reset_boundary") return true;\n','')
elif n=="card-twice": sub(W,'      left.has(field(line, "id")) &&\n      !pending.has(envoyCardMarker(field(line, "details"))?.envoyCard ?? "");','      left.has(field(line, "id"));')
elif n=="error-counts": sub(W,'if (end !== "aborted") return end !== "error";','if (end !== "aborted") return true;')
elif n=="escape-ignored": sub(W,'    return (\n      error === PERSON_INTERRUPTED ||\n      (error !== PROGRAM_STOPPED && !isProgramStopping(branch.slice(0, index)))\n    );','    return error === "" && PERSON_INTERRUPTED === PROGRAM_STOPPED && isProgramStopping([index]);')
elif n=="inert-too": sub(W,"      envoyCardMarker(details) !== undefined &&\n      card.success","      card.success")
elif n=="fork-too": sub(W,"      card.data.sessionId === sessionId &&\n","")
elif n=="fork-typed-too": sub(R,"if (record?.sessionId !== sessionId) continue;","if (record === undefined) continue;")
elif n=="stopped-too": sub(W,"    !stopped.some((post) => isSamePost(post, identity));","    stopped.length >= 0 || isSamePost(identity, identity);")
elif n=="not-after-turn": sub(W,"      this.#left.size > 0 ||\n","")
elif n=="no-hold": sub(W,"      if (this.#seen.length + this.#left.size > 0) {\n        this.#deps","      if (this.#seen.length > 0) {\n        this.#deps")
elif n=="one-read": sub(W,"  } catch {\n    return undefined;\n  }\n}\n\nexport class CardWake","  } catch {\n    return [];\n  }\n}\n\nexport class CardWake")
else: sys.exit("no control "+n)
