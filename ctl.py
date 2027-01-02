import sys
E="packages/claude-envoy/src/envoy-channel-server.ts"; T="packages/envoy-client/src/host/session-transport.ts"
C={
 "note-decides":[(E,'const isResumed = vars.sessionEnd !== undefined && vars.sessionEnd !== "clear"','const isResumed = vars.sessionEnd === "logout"')],
 "names-after-resume":[(E,"vars.resumed === sessionID ? [] : await","await")],
 "keeps-notes":[("packages/claude-envoy/hooks/session-hook.ts",'    if (input.source === "resume") await forgetNotesOf(pluginData, input.session_id)\n',"    void forgetNotesOf\n")],
 "start-needs-note":[(E,"      return undefined\n    }\n  }\n","      throw error\n    }\n  }\n")],
 "names-need-note":[(T,'''    const before = await replacedBefore().catch((error: unknown) => {
      warn("the sessions that this one replaces were not read", error);
      return undefined;
    });
    if (before === undefined) return;
''',"    const before = await replacedBefore();\n")],
 "named-in-part":[(T,"    if (isWhole) named.resolve();","    void isWhole;\n    named.resolve();")],
 "reads-once":[(T,' && known.get(session) !== "not-known"',"")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
