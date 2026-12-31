
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, """    let copyWasDone: boolean | undefined;
    let wasInComposerBeforeTheClear = false;
""", """    let copyWasDone: boolean | undefined;
    let wasInComposerBeforeTheClear = false;
    // A start that finds the message's line in the conversation may count it before a request has carried it.
    let startsAgainAt: number | undefined;
""")
t = one(t, """      if (next === "dies") await host.kill();
      since = model.requests.length;
      await host.start(true, rig.plugin, false);
""", """      if (next === "dies") await host.kill();
      since = model.requests.length;
      startsAgainAt = Date.now();
      await host.start(true, rig.plugin, false);
""")
t = one(t, """    let isInTheOldConversation = false;
    let inTheOldConversation: number | null = null;
    if (next === "clears") {
      await at.kill();
      await host.start(true);
""", """    let isInTheOldConversation = false;
    let inTheOldConversation: number | null = null;
    // Without a role, mail that never counted waits at Envoy for the old conversation, and shows when somebody returns to it.
    let waitedForTheReturn = false;
    if (next === "clears") {
      await at.kill();
      const asked = model.requests.length;
      startsAgainAt = Date.now();
      const doneBefore = doneAt(scenarios, host, words);
      await host.start(true);
""")
t = one(t, """      await host.capture("back-in-the-old-conversation");
    }
    const staysHandled = carries && isInTheOldConversation;
""", """      await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
      waitedForTheReturn =
        !carries &&
        doneBefore === undefined &&
        doneAt(scenarios, host, words) !== undefined &&
        model.requests.slice(asked).some((each) => holds(each, words));
      await host.capture("back-in-the-old-conversation");
    }
    const staysHandled = (carries && isInTheOldConversation) || waitedForTheReturn;
""")
t = one(t, """      isInTheOldConversation,
      inTheOldConversation,
      mostInOneRequest: mostInOneRequest(model.requests, words),
""", """      isInTheOldConversation,
      inTheOldConversation,
      waitedForTheReturn,
      mostInOneRequest: mostInOneRequest(model.requests, words),
""")
t = one(t, """    const firstDone = doneAt(scenarios, host, words);
    if (
      firstDone !== undefined &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
      await assertOwedFirst(scenarios, host, silent);
""", """    const firstDone = doneAt(scenarios, host, words);
    const wasFoundAtAStart =
      firstDone !== undefined &&
      startsAgainAt !== undefined &&
      firstDone >= startsAgainAt &&
      afterTheEnd.inTheConversation === 1;
    if (
      firstDone !== undefined &&
      !wasFoundAtAStart &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
      await assertOwedFirst(scenarios, host, silent);
""")
n9[LB + f] = t
