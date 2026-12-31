
def readers_repairs(tree, D8):
    p_=LB+"host-records-scenarios.ts"; s_=tree[p_]
    s_=one(s_,"""    if (first !== operation) {
      await host.control(operation, "hold", eventId);
""","""    if (first !== operation) {
      assert.equal(
        completions(await host.stored("records"), delivery).length,
        0,
        "The message was recorded as handled before its line was confirmed"
      );
      await host.control(operation, "hold", eventId);
""")
    tree[p_]=s_
    p_=LB+"host-records-claude-early-end.ts"; x_=tree[p_]
    # side question
    x_=one(x_,"""      .filter((each) => holds(each, side(mark)) && each.abortedAt !== undefined)
""","""      .filter(
        ({ input, abortedAt }) =>
          abortedAt !== undefined && JSON.stringify(input.messages).includes(side(mark))
      )
""")
    a_=x_.index("    // Claude Code drops a request that stays silent for five minutes"); b_=x_.index("      throw new Refusal(`Claude Code itself gave the question up",a_)
    x_=x_[:a_]+"""    // Claude Code drops a request that stays silent for five minutes and asks the model again, so one of them is still open.
    if (why === "a-silent-model" && endedByTheHostMs.length >= askedBefore)
"""+x_[b_:]
    # refused until the turn ends
    whole=x_; fa=whole.index('async function refusedUntilTheTurnEnds('); fb=whole.index('\n}\n',fa)+3; x_=whole[fa:fb]
    x_=one(x_,"""    await orRefuse("The Esc ended no turn", async () => !(await isBusy(host)));
    model.release(byEsc);
    await emptyComposer(host);
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
""","""    await orRefuse("The Esc ended no turn", async () => !(await isBusy(host)));
    await orRefuse("The Esc did not end the turn's request", () =>
      model.requests.some((each) => reads(each, byEsc) && each.abortedAt !== undefined)
    );
    model.release(byEsc);
    await emptyComposer(host);
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
""")
    x_=one(x_,"""    await host.capture("waits-after-the-esc");
    await host.prompt(busy);
""","""    await host.capture("waits-after-the-esc");
    if (model.toldByThePlugin.some(({ kind, text: line }) => kind === "line" && line.includes(words)))
      throw new Refusal("The card's line came before the next prompt, so the plugin did not hold it");
    await host.prompt(busy);
""")
    x_=one(x_,"""    while (!isRead() && Date.now() < Math.max(allowedAt, ...copies()) + COMES_AGAIN_MS)
      await Bun.sleep(250);
    const cameByItself = isRead();
    const readAt""","""    while (
      !isRead() &&
      Date.now() < Math.min(Math.max(allowedAt, ...copies()), allowedAt + 2 * COMES_AGAIN_MS) + COMES_AGAIN_MS
    )
      await Bun.sleep(250);
    const cameByItself = isRead();
    const readAt""")
    x_=whole[:fa]+x_+whole[fb:]
    # the quoted card
    a_=x_.index("/** How often one request holds the message, with the prompt that quotes it."); b_=x_.index("/** Fails where a message counted before a request carried it, and its text was not saved as owed first. */")
    x_=x_[:a_]+"""/** How often one request holds the message, and how often in the plugin's prompt that quotes it. A summary's own mention is none. */
function copiesIn({ input }: Json, words: string): { lines: number; quotes: number } {
  const parts = (input.messages as Json[])
    .flatMap(({ content }) =>
      typeof content === "string" ? [content] : content.map((part: Json) => text([part]))
    )
    .map((each: string) => each.replaceAll(REMINDER, "").replaceAll(ANSWERS, ""));
  const count = (each: readonly string[]): number =>
    each.reduce((sum, part) => sum + part.split(words).length - 1, 0);
  return {
    lines: count(parts.filter((each: string) => !quotesNotes(each))),
    quotes: count(parts.filter(quotesNotes)),
  };
}

/**
 * An agent's card comes while the last request of a turn runs, and the turn ends by itself. The plugin's own turn quotes the card
 * and compacts: before its first request, or after the model refused that as too long. The model says nothing to the request that
 * follows, and the person presses Esc and types on. Each later request holds the card, and no more often than that one did.
 */
async function quotedThenCompacted(
  scenarios: Scenarios,
  dir: string,
  compacts: "at-the-start" | "after-a-refusal"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, compacts), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const first = tag("the-turn-before");
  const words = tag("of-another-agent");
  model.namesInItsSummary = true;
  if (compacts === "at-the-start") model.fillsTheWindow.add(first);
  else model.overflows.add(words);
  model.hold(first);
  model.holdSilently(COMPACTING);
  try {
    await host.prompt(first);
    await orRefuse("The first turn reached no request", () =>
      model.requests.some((each) => reads(each, first))
    );
    await Bun.sleep(SETTLE_MS);
    const asked = model.requests.length;
    const sent = await send(scenarios, host, "agent", words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-turn");
    model.release(first);
    const later = (): Json[] => model.requests.slice(asked).filter(isTurn);
    await orRefuse("No turn with a compaction followed", () => later().some(isCompaction));
    model.fillsTheWindow.delete(first);
    model.overflows.delete(words);
    const compacted = later().findIndex(isCompaction);
    const beforeIt = later()
      .slice(0, compacted + 1)
      .map((each) => ({ isCompaction: isCompaction(each), ...copiesIn(each, words) }));
    model.holdSilently(words);
    model.release(COMPACTING);
    const following = (): Json | undefined =>
      later()
        .slice(compacted + 1)
        .find((each) => !isCompaction(each));
    await orRefuse("No request followed the compaction", () => following() !== undefined);
    const request = following()!;
    const inTheRequest = copiesIn(request, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const doneBeforeTheEsc = doneAt(scenarios, host, words);
    const since = model.requests.length;
    await host.press("Escape");
    await Bun.sleep(2 * SETTLE_MS);
    model.release(words);
    await host.capture("after-the-esc");
    const hasEnded = request.abortedAt !== undefined;
    const afterTheEsc = standingOf(await host.stored("transcript"), host, words);
    await Bun.sleep(QUIET_MS);
    const cameByItself = model.requests.slice(since).some((each) => readsItself(each, words));
    const typed = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(() => model.requests.slice(since).some((each) => readsItself(each, words)), 120_000);
    await Bun.sleep(QUIET_MS);
    const next = await typedOn(scenarios, host, "one-more-turn", words);
    await Bun.sleep(QUIET_MS);
    await host.capture("went-on");
    const untilTheRestart = model.requests.length;
    await restart(host);
    await typedOn(scenarios, host, "after-the-restart", words);
    await Bun.sleep(QUIET_MS);
    await host.capture("final");
    const didCompactAgain = model.requests.slice(since).some(isCompaction);
    const inRequests = (from: number, to?: number) =>
      model.requests
        .slice(from, to)
        .filter((each) => isTurn(each) && !isCompaction(each))
        .map((each) => copiesIn(each, words));
    const seen = {
      compacts,
      hasEnded,
      cameByItself,
      didCompactAgain,
      beforeIt,
      inTheRequest,
      doneBeforeTheEscMs: doneBeforeTheEsc === undefined ? null : doneBeforeTheEsc - request.at,
      afterTheEsc,
      requests: inRequests(since, untilTheRestart),
      afterTheRestart: inRequests(untilTheRestart),
      typed,
      next,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(dir, "quoted-then-compacted.jsonl"), { at: Date.now(), words, ...seen });
    if (inTheRequest.lines + inTheRequest.quotes > 0 && !hasEnded)
      throw new Refusal(`The Esc did not end the silent request: ${JSON.stringify(seen)}`);
    const wasRefused = beforeIt.some((each) => !each.isCompaction && each.quotes === 1);
    if (wasRefused !== (compacts === "after-a-refusal"))
      throw new Refusal(`The compaction came at another moment: ${JSON.stringify(seen)}`);
    if (didCompactAgain)
      throw new Refusal(`A later turn compacted too: ${JSON.stringify(seen)}`);
    const totals = [...seen.requests, ...seen.afterTheRestart].map(
      ({ lines, quotes }) => lines + quotes
    );
    const isRead = totals.some((total) => total > 0);
    if (!isRead && [typed, next].some((each) => each.wasInComposer))
      throw new Refusal(`The driver emptied a composer with the message: ${JSON.stringify(seen)}`);
    if ([typed, next].some((each) => each.didThePromptCarryIt))
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    const inTheTurnBeforeTheRestart = seen.requests.at(-1)!;
    assert(
      inTheTurnBeforeTheRestart.lines + inTheTurnBeforeTheRestart.quotes > 0 &&
        totals.slice(totals.findIndex((total) => total > 0)).every((total) => total > 0),
      `The agent no longer has the card: ${JSON.stringify(seen)}`
    );
    const most = Math.max(1, inTheRequest.lines + inTheRequest.quotes);
    assert(
      totals.every((total) => total <= most) &&
        [...seen.requests, ...seen.afterTheRestart].every(
          ({ lines, quotes }) => lines <= 1 && quotes <= 1
        ),
      `The agent has the card again after the Esc: ${JSON.stringify(seen)}`
    );
    assert(
      doneAt(scenarios, host, words) !== undefined,
      `The card never counted as read: ${JSON.stringify(seen)}`
    );
    await assertOwedUnlessCarried(scenarios, host, sent, request.at);
  } finally {
    for (const mark of [first, words, COMPACTING]) model.release(mark);
    model.fillsTheWindow.delete(first);
    model.overflows.delete(words);
    model.namesInItsSummary = false;
  }
}

"""+x_[b_:]
    x_=one(x_,"  await quotedThenCompacted(scenarios, dir);\n","""  await sideBySide(
    (["at-the-start", "after-a-refusal"] as const).map(
      (compacts) => () => quotedThenCompacted(scenarios, dir, compacts)
    ),
    1
  );
""")
    tree[p_]=x_
