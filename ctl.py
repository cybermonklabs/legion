import sys
P="packages/claude-envoy/"
def sub(p,a,b):
    s=open(P+p).read(); assert s.count(a)==1,(p,s.count(a),a); open(P+p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-stay": sub("hooks/mod.ts","(await engine.sessionId()) === sessionId) return","(await engine.sessionId()) !== \"\") return")
elif n=="late-poll": sub("hooks/mod-protocol.ts","MOD_POLL_HOLD_MS * 2","MOD_POLL_HOLD_MS * 3")
elif n=="no-other": sub("src/mod-session.ts"," || isOfOther(message)) continue",") continue")
elif n=="no-await": sub("src/agent-stream-runner.ts","awaitsSessionEvent = namedSession !== undefined && namedSession !== next","awaitsSessionEvent = false")
elif n=="ask-once": sub("src/mod-link.ts","open.timer = limit()","clearTimeout(open.timer)")
else: sys.exit("no control "+n)
