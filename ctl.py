import sys
n=sys.argv[1]; H="packages/pi-envoy/test/confirmed-host.ts"; L="packages/envoy-client/test/native/stand-in-library.ts"
def sub(f,a,b):
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a),a[:80]); open(f,"w").write(s.replace(a,b))
def slow(): sub(L,"    const signedIn = await this.options.signIn(this.life.signal)","    for (let round = 0; round < 90; round += 1)\n      await new Promise<void>((resolve) => void setImmediate(resolve));\n    const signedIn = await this.options.signIn(this.life.signal)")
def once():
    sub(H,"      await settleUntil(() => published(frames).length > 0, watch);\n","      void frames;\n")
if n=="slow": slow()
elif n=="slow-once": slow(); once()
elif n=="slow-once-waits":
    slow(); once()
    sub(H,"    pressStop: async (): Promise<() => readonly string[]> => {\n","""    pressStop: async (): Promise<() => readonly string[]> => {
      await settleUntil(
        () =>
          published(agentStreamFramesSubject(journal.sessionId))
            .map((packet): unknown => JSON.parse(packet))
            .filter(isAgentStreamTurnFrame)
            .at(-1)?.running === true
      );
""")
else: sys.exit("no control "+n)
