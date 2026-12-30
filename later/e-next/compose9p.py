
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, """    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => readsItself(each, words));
""", """    // This session's window stays full after the Esc, so the next prompt compacts again and takes the message in.
    const isTakenIn = (each: Json): boolean =>
      carrier === "compaction" && isCompaction(each) && holds(each, words);
    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => readsItself(each, words) || isTakenIn(each));
""")
t = one(t, """    const hasEnded = request.abortedAt !== undefined;
""", """    const hasEnded = next === "dies-while-it-thinks" || request.abortedAt !== undefined;
""")
n9[LB + f] = t
