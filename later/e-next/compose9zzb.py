
def quoted_card_after_a_compaction(tree, D8):
    p=LB+"host-records-scenarios.ts"; s=tree[p] if p in tree else G("show",f"{D8}:{p}")
    s=one(s,'const afterRow = operation === "after-append" && (person || this.selection.host === "pi");','const afterRow = operation === "after-append";')
    s=one(s,"  claudeRefusedUntilTheTurnEnds,\n","  claudeQuotedThenCompacted,\n  claudeRefusedUntilTheTurnEnds,\n")
    s=one(s,'      "refused-until-the-turn-ends": claudeRefusedUntilTheTurnEnds,','      "quoted-then-compacted": claudeQuotedThenCompacted,\n      "refused-until-the-turn-ends": claudeRefusedUntilTheTurnEnds,')
    tree[p]=s
    p=LB+"host-records-options.ts"; s=tree[p]
    l='  { case: "handled", name: "refused-until-the-turn-ends", placement: ["local"] },\n'
    tree[p]=one(s,l,'  { case: "handled", name: "quoted-then-compacted", placement: ["local"] },\n'+l)
    p=LB+"host-records-claude-early-end.ts"; x=tree[p]
    x=one(x,"""    if (endedByTheHostMs.some((ms) => ms < QUESTION_LIMIT_MS - SAME_MOMENT_MS))
""","""    // Claude Code drops a request that stays silent for five minutes and asks the model again, so one of them stays open.
    const droppedEarly = endedByTheHostMs.filter((ms) => ms < QUESTION_LIMIT_MS - SAME_MOMENT_MS);
    if (why === "a-silent-model" && droppedEarly.length >= askedBefore)
""")
    i=x.index("/** The host waits 30 s for the mod's word on a message, and a real compaction often takes longer. */")
    x=x[:i]+"""/** How often one request holds the message, with the prompt that quotes it. A summary's own mention is none. */
function copiesIn({ input }: Json, words: string): Json {
  const parts = (input.messages as Json[])
    .flatMap(({ content }) =>
      typeof content === "string" ? [content] : content.map((part: Json) => text([part]))
    )
    .map((each: string) => each.replaceAll(REMINDER, "").replaceAll(ANSWERS, ""))
    .filter((each: string) => each.includes(words));
  const quotes = parts.filter(quotesNotes).length;
  return { lines: parts.length - quotes, quotes };
}

/**
 * An agent's card comes while the last request of a turn runs, and the turn ends by itself. The plugin's own turn quotes the card,
 * and compacts first, which removes the card's line. The model says nothing to the turn's request, and the person presses Esc.
 * The next request holds the card once.
 */
async function quotedThenCompacted(scenarios: Scenarios, dir: string): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, "quoted-then-compacted"), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const first = tag("fills-the-window");
  const words = tag("of-another-agent");
  model.namesInItsSummary = true;
  model.fillsTheWindow.add(first);
  model.hold(first);
  model.holdSilently(COMPACTING);
  try {
    await host.prompt(first);
    await orRefuse("The first turn reached no request", () =>
      model.requests.some((each) => reads(each, first))
    );
    await Bun.sleep(SETTLE_MS);
    const asked = model.requests.length;
    const later = (): Json[] => model.requests.slice(asked).filter(isTurn);
    const sent = await send(scenarios, host, "agent", words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-turn");
    const inTheTurn = standingOf(await host.stored("transcript"), host, words);
    model.release(first);
    await orRefuse("No turn with a compaction followed", () => later().some(isCompaction));
    model.fillsTheWindow.delete(first);
    const inTheCompaction = copiesIn(later().find(isCompaction)!, words);
    model.holdSilently(words);
    model.release(COMPACTING);
    const carried = (): Json | undefined => later().find((each) => readsItself(each, words));
    await orRefuse("No request followed the compaction", () => carried() !== undefined);
    const request = carried()!;
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const inTheRequest = copiesIn(request, words);
    const beforeTheEsc = standingOf(await host.stored("transcript"), host, words);
    const doneBeforeTheEsc = doneAt(scenarios, host, words);
    const since = model.requests.length;
    await host.press("Escape");
    await Bun.sleep(2 * SETTLE_MS);
    model.release(words);
    await host.capture("after-the-esc");
    const hasEnded = request.abortedAt !== undefined;
    const wasInComposer = await composerHolds(host, words);
    const afterTheEsc = standingOf(await host.stored("transcript"), host, words);
    await Bun.sleep(QUIET_MS);
    const cameByItself = model.requests.slice(since).some((each) => readsItself(each, words));
    const typed = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(() => model.requests.slice(since).some((each) => readsItself(each, words)), 120_000);
    await Bun.sleep(QUIET_MS);
    const next = await typedOn(scenarios, host, "one-more-turn", words);
    await Bun.sleep(QUIET_MS);
    await host.capture("went-on");
    await restart(host);
    const last = await typedOn(scenarios, host, "after-the-restart", words);
    await Bun.sleep(QUIET_MS);
    await host.capture("final");
    const requests = model.requests
      .slice(since)
      .filter((each) => isTurn(each) && !isCompaction(each))
      .map((each) => copiesIn(each, words));
    const seen = {
      hasEnded,
      wasInComposer,
      cameByItself,
      inTheTurn,
      inTheCompaction,
      inTheRequest,
      beforeTheEsc,
      doneBeforeTheEscMs: doneBeforeTheEsc === undefined ? null : doneBeforeTheEsc - request.at,
      doneMs: (doneAt(scenarios, host, words) ?? Number.NaN) - request.at,
      afterTheEsc,
      requests,
      typed,
      next,
      last,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(dir, "quoted-then-compacted.jsonl"), { at: Date.now(), words, ...seen });
    if (!hasEnded)
      throw new Refusal(`The Esc did not end the silent request: ${JSON.stringify(seen)}`);
    if (inTheRequest.quotes !== 1 || inTheRequest.lines !== 0)
      throw new Refusal(
        `The request after the compaction does not hold the quote alone: ${JSON.stringify(seen)}`
      );
    if ([typed, next].some((each) => each.didThePromptCarryIt || each.wasInComposer))
      throw new Refusal(`The composer held the message's words: ${JSON.stringify(seen)}`);
    const counts = requests.map(({ lines, quotes }) => lines + quotes);
    assert(
      counts.some((count) => count > 0),
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      Math.max(...counts) === 1 && counts.at(-1) === 1,
      `The agent's requests do not hold the card once: ${JSON.stringify(seen)}`
    );
    await assertOwedUnlessCarried(scenarios, host, sent, request.at);
  } finally {
    for (const mark of [first, words, COMPACTING]) model.release(mark);
    model.fillsTheWindow.delete(first);
    model.namesInItsSummary = false;
  }
}

/** Fails where a message counted before a request carried it, and its text was not saved as owed first. */
async function assertOwedUnlessCarried(
  scenarios: Scenarios,
  host: Host,
  sent: Sent,
  carriedAt: number
): Promise<void> {
  const firstDone = doneAt(scenarios, host, sent.words);
  if (firstDone !== undefined && firstDone < carriedAt - SAME_MOMENT_MS)
    await assertOwedFirst(scenarios, host, sent);
}

"""+x[i:]
    j=x.index("export async function claudeRefusedUntilTheTurnEnds(")
    x=x[:j]+"""export async function claudeQuotedThenCompacted(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await quotedThenCompacted(scenarios, dir);
}

"""+x[j:]
    tree[p]=x
