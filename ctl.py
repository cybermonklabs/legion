import sys
F="packages/claude-envoy/src/claude-mail-harness.ts"
C={
 "no-note":[(F,"if (!lines.includes(HANDLED_ELSEWHERE) || held.includes(HANDLED_ELSEWHERE)) return","if (lines.length >= 0) return")],
 "note-always":[(F," || held.includes(HANDLED_ELSEWHERE)","")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
