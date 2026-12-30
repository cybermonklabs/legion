
f = "host-records-claude-early-end.ts"
t = g(f)
i = t.index("async function stoppedInAPane("); head_, body = t[:i], t[i:]
body = one(body, """    const sent = early ?? (await send(scenarios, host, from, words));
    if (compacts) {
      await Bun.sleep(SETTLE_MS);
      await host.capture("in-the-compaction");
""", """    const sent = early ?? (await send(scenarios, host, from, words));
    let wasStillCompacting: boolean | undefined;
    if (compacts) {
      await Bun.sleep(SETTLE_MS);
      await host.capture("in-the-compaction");
      const compaction = model.requests.slice(since).findLast(isCompaction);
      wasStillCompacting =
        compaction?.abortedAt === undefined && model.requests.at(-1) === compaction;
""")
body = one(body, """    await Bun.sleep(SETTLE_MS);
    for (const mark of [typed, words]) model.release(mark);
""", """    await Bun.sleep(SETTLE_MS);
    const wasCutOff = request.abortedAt !== undefined;
    for (const mark of [typed, words]) model.release(mark);
""")
body = one(body, """    const isInTheNextRequest = readsItself(
      model.requests.find((each) => reads(each, prompt))!,
      words
    );
    const isLostUntilARestart = read === undefined;
    const told = sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId);
    await host.capture("went-on");
    await restart(host);
    await goOn(scenarios, host, "after-the-restart");
    await soon(isRead, 30_000);
    if (read === undefined && isRead()) read = "after the resume";
""", """    const nextRequest = model.requests.find((each) => reads(each, prompt))!;
    const isInTheNextRequest = readsItself(nextRequest, words);
    const isLostUntilARestart = read === undefined;
    const isNotKnown =
      sent.messageId !== undefined &&
      /not known/i.test(JSON.stringify(await relay.messageThread(sent.messageId)));
    const told = sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId);
    await host.capture("went-on");
    const newestHolds = (after: string): boolean =>
      readsItself(model.requests.findLast((each) => reads(each, after))!, words);
    const isKept = newestHolds(prompt);
    await restart(host);
    const later = await goOn(scenarios, host, "after-the-restart");
    await soon(isRead, 30_000);
    if (read === undefined && isRead()) read = "after the resume";
    const isKeptAfterTheRestart = newestHolds(later);
    const tookItIn = model.requests
      .slice(atTheStop)
      .some((each) => isCompaction(each) && holds(each, words));
""")
body = one(body, """      wasCutOff: request.abortedAt !== undefined,
      isTakenBack,
      told,
""", """      wasCutOff,
      wasStillCompacting,
      isTakenBack,
      isNotKnown,
      told,
""")
body = one(body, """      isInTheNextRequest,
      isLostUntilARestart,
""", """      isInTheNextRequest,
      isKept,
      isKeptAfterTheRestart,
      isLostUntilARestart,
      isOnlyInTheSummary: reads(request, words) && !readsItself(request, words),
      tookItIn,
""")
body = one(body, """    if (stopped.outcome !== "stopped" || !seen.wasCutOff)
      throw new Refusal(`The Stop did not end the silent request: ${JSON.stringify(seen)}`);
    assert(
      !isLostUntilARestart || isTakenBack || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
""", """    if (seen.isOnlyInTheSummary || tookItIn)
      throw new Refusal(`A summary holds the message, and not a row: ${JSON.stringify(seen)}`);
    assert(
      (isKept && isKeptAfterTheRestart) || isTakenBack || isNotKnown,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      !wasDone || seen.carries,
      `The message counted as handled, and no request held it: ${JSON.stringify(seen)}`
    );
""")
body = one(body, """      `One request shows the message more than once: ${JSON.stringify(seen)}`
    );
  } finally {
""", """      `One request shows the message more than once: ${JSON.stringify(seen)}`
    );
    assert.equal(stopped.outcome, "stopped", `The Stop ended no turn: ${JSON.stringify(seen)}`);
    if (!wasCutOff || !seen.holdsWhatStartedTheTurn || wasStillCompacting === false)
      throw new Refusal(`The run did not reach the state that it names: ${JSON.stringify(seen)}`);
  } finally {
""")
n9[LB + f] = head_ + body
