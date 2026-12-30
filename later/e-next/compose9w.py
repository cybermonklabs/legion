
f = "host-records-claude-early-end.ts"
t = g(f)
i = t.index("async function twoCardsInTheHook("); j = t.index("type InPlay = "); head_, body, tail_ = t[:i], t[i:j], t[j:]
body = one(body, """    for (const words of both) {
      await send(scenarios, host, "agent", words);
      await Bun.sleep(SETTLE_MS);
    }
    await host.capture("in-the-hook");
""", """    for (const words of both) {
      await send(scenarios, host, "agent", words);
      await Bun.sleep(BETWEEN_TWO_MS);
    }
    const rowsOf = (raw: string, words: string): Json[] =>
      jsonl(raw)
        .filter((row) => JSON.stringify(row).includes(words))
        .map(({ type, operation, attachment, uuid, parentUuid }) => ({
          type,
          operation,
          attachment: attachment?.type,
          uuid,
          parentUuid,
        }));
    const inTheHook = await host.stored("transcript");
    const rowsInTheHook = [typed, ...both].map((words) => rowsOf(inTheHook, words));
    const wasACard = matching(inTheHook, host.id, both[1]!).length > 0;
""")
body = one(body, """    const beforeTheEsc = both.map((words) => ({
      carries: readsItself(request, words),
""", """    const beforeTheEsc = both.map((words) => ({
      rows: rowsOf(raw, words),
      carries: readsItself(request, words),
""")
body = one(body, """    await emptyComposer(host);
    const inTheNewestOf""", """    const composer = await Promise.all(both.map((words) => composerHolds(host, words)));
    await emptyComposer(host);
    const inTheNewestOf""")
body = one(body, """    const prompt = await goOn(scenarios, host, "the-session-goes-on");
    await Bun.sleep(QUIET_MS);
    const wentOn = inTheNewestOf(prompt);
    await host.capture("went-on");
""", """    const prompt = await goOn(scenarios, host, "the-session-goes-on");
    await soon(() => inTheNewestOf(prompt).every(Boolean), FAILS_MS);
    const wentOn = inTheNewestOf(prompt);
    await host.capture("went-on");
    for (const words of both)
      refuseIfCarried(await host.stored("transcript"), host, words, prompt);
""")
body = one(body, """    await Bun.sleep(QUIET_MS);
    const afterTheRestart = inTheNewestOf(last);
""", """    await soon(() => inTheNewestOf(last).every(Boolean), FAILS_MS);
    const afterTheRestart = inTheNewestOf(last);
""")
body = one(body, """      wasTakenBack,
      beforeTheEsc,
""", """      wasTakenBack,
      wasACard,
      rowsInTheHook,
      beforeTheEsc,
      composer,
""")
body = one(body, """    assert(
      afterTheRestart.every(Boolean),
""", """    if (both.some((_, index) => composer[index] === true && afterTheRestart[index] !== true))
      throw new Refusal(`The driver took a message out of the composer: ${JSON.stringify(seen)}`);
    assert(
      wentOn.every(Boolean) && afterTheRestart.every(Boolean),
""")
body = one(body, """      throw new Refusal(`The Esc did not take the typed prompt back: ${JSON.stringify(seen)}`);
""", """      throw new Refusal(`The Esc did not take the typed prompt back: ${JSON.stringify(seen)}`);
    if (!wasACard || !beforeTheEsc[1]!.carries || !beforeTheEsc[1]!.wasDone)
      throw new Refusal(`The second message was no card that counted: ${JSON.stringify(seen)}`);
""")
head_ = one(head_, """const SETTLE_MS = 3_000;
""", """const SETTLE_MS = 3_000;
/** Two messages this close together come while the plugin still waits for the turn of the first. */
const BETWEEN_TWO_MS = 500;
""")
n9[LB + f] = head_ + body + tail_
