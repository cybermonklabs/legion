
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, """    const final = standingOf(await at.stored("transcript"), at, words);
""", """    const final = standingOf(await at.stored("transcript"), at, words);
    // A message that a request carried stays with the conversation in which its line stands, also after a `/clear`.
    let isInTheOldConversation = false;
    if (next === "clears") {
      await at.kill();
      await host.start(true);
      const old = await typedOn(scenarios, host, "back-in-the-old-conversation", words);
      isInTheOldConversation = old.isInTheSameRequest;
      await host.capture("back-in-the-old-conversation");
    }
    const staysHandled = carries && isInTheOldConversation;
""")
t = one(t, """      isInTheLastRequest: last.isInTheSameRequest,
""", """      isInTheLastRequest: last.isInTheSameRequest,
      isInTheOldConversation,
""")
t = one(t, """      (read !== undefined && !isLostUntilARestart) || wasTold,
""", """      (read !== undefined && !isLostUntilARestart) || wasTold || staysHandled,
""")
t = one(t, """        (final.inTheConversation === 0 && (last.isInTheSameRequest || wasTold || carrier === "compaction")),
""", """        (final.inTheConversation === 0 &&
          (last.isInTheSameRequest || wasTold || staysHandled || carrier === "compaction")),
""")
t = one(t, """    if (!carries && carrier !== "compaction" && beforeTheEnd.inTheConversation !== 1)
""", """    if (
      carrier !== "compaction" &&
      model.requests.slice(since).some((each) => isCompaction(each) && holds(each, words))
    )
      throw new Refusal(`A later compaction took the message in: ${JSON.stringify(seen)}`);
    if (!carries && carrier !== "compaction" && beforeTheEnd.inTheConversation !== 1)
""")
n9[LB + f] = t
