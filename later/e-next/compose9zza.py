
def refused_until_the_turn_ends(tree, D8):
    p=LB+"host-records-claude-early-end.ts"; x=tree[p]
    a=x.index("/** Another plugin refuses the line of a message in an idle session, for a while.")
    b=x.index("async function refusedInAnIdleSession(",a); e=x.index("\n}\n",b)+3
    x=x[:a]+"""/**
 * An agent's card comes after an Esc, so the plugin holds it until the person types. The next prompt writes its line, and another
 * plugin refuses that until the turn has ended by itself. The card goes back to Envoy, comes again, and starts a turn, and nobody
 * types. A card that comes during a turn is no case: its refused line goes back at once.
 */
async function refusedUntilTheTurnEnds(scenarios: Scenarios, dir: string): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, "refused-after-an-esc"), true);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const byEsc = tag("ended-by-esc");
  const busy = tag("a-long-answer");
  const words = tag("of-another-agent");
  model.refusesLines.add(words);
  for (const each of [byEsc, busy]) model.hold(each);
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await host.prompt(byEsc);
    await orRefuse("The first turn did not begin", () =>
      model.requests.some((each) => reads(each, byEsc))
    );
    await Bun.sleep(SETTLE_MS);
    await host.press("Escape");
    await orRefuse("The Esc ended no turn", async () => !(await isBusy(host)));
    model.release(byEsc);
    await emptyComposer(host);
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    await send(scenarios, host, "agent", words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("waits-after-the-esc");
    await host.prompt(busy);
    await orRefuse("The turn after the Esc did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    const lines = (): Json[] =>
      model.toldByThePlugin.filter(({ kind, text: line }) => kind === "line" && line.includes(words));
    await orRefuse("No line of the card came for the second plugin to refuse", () =>
      lines().some(({ isRefused }) => isRefused)
    );
    await Bun.sleep(SETTLE_MS);
    if (isRead()) throw new Refusal("A request held the card although its line was refused");
    model.release(busy);
    await orRefuse("The turn did not end", async () => !(await isBusy(host)));
    const endedAt = Date.now();
    model.refusesLines.delete(words);
    await orRefuse("The second plugin still refuses the line", () => model.isPluginReady());
    const allowedAt = Date.now();
    const copies = (): number[] =>
      scenarios.relay.deliveries
        .filter(({ data }) => data.includes(words))
        .map(({ at }): number => at);
    while (!isRead() && Date.now() < Math.max(allowedAt, ...copies()) + COMES_AGAIN_MS)
      await Bun.sleep(250);
    const cameByItself = isRead();
    const readAt: number | undefined = model.requests
      .slice(asked)
      .find((each) => reads(each, words))?.at;
    await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("the-turn-ended");
    const requests = model.requests.slice(asked).filter((each) => reads(each, words)).length;
    if (cameByItself) await goOn(scenarios, host, "after-it-came-again");
    else await typedOn(scenarios, host, "the-session-goes-on", words);
    const cameWithTheNextPrompt = !cameByItself && (await soon(isRead, COMES_BY_ITSELF_MS));
    await Bun.sleep(QUIET_MS);
    const firstDone = doneAt(scenarios, host, words);
    const seen = {
      cameByItself,
      cameWithTheNextPrompt,
      readAfterTheTurnMs: readAt === undefined ? null : readAt - endedAt,
      doneAfterItsRequestMs:
        readAt === undefined || firstDone === undefined ? null : firstDone - readAt,
      requests,
      mostInOneRequest: mostInOneRequest(model.requests.slice(asked), words),
      copiesAfterTheTurnMs: copies().map((at) => at - endedAt),
      lines: lines().map(({ at, door, isRefused }) => ({
        afterTheTurnMs: at - endedAt,
        door,
        isRefused,
      })),
      rows: await rows(),
    };
    await host.capture("final");
    record(join(dir, "refused-until-the-turn-ends.jsonl"), { at: Date.now(), words, ...seen });
    assert(cameByItself || cameWithTheNextPrompt, `The card never came: ${JSON.stringify(seen)}`);
    assert(cameByItself, `The card waited until a person typed: ${JSON.stringify(seen)}`);
    assert(
      seen.rows.length === 1 &&
        requests === 1 &&
        seen.mostInOneRequest === 1 &&
        seen.doneAfterItsRequestMs !== null &&
        seen.doneAfterItsRequestMs >= -SAME_MOMENT_MS,
      `The card does not stand once, started a second turn, or counted as read too early: ${JSON.stringify(seen)}`
    );
    if (copies().filter((at) => at < readAt!).length < 2)
      throw new Refusal(`The card came without a second copy from Envoy: ${JSON.stringify(seen)}`);
  } finally {
    for (const each of [byEsc, busy]) model.release(each);
    model.refusesLines.delete(words);
  }
}
"""+x[e:]
    i=x.index("export async function claudeRefusedInAnIdleSession("); j=x.index("\n}\n",i)+3
    x=x[:i]+"""export async function claudeRefusedUntilTheTurnEnds(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await refusedUntilTheTurnEnds(scenarios, dir);
}
"""+x[j:]
    tree[p]=x
    p=LB+"host-records-options.ts"; tree[p]=one(tree[p],'name: "refused-in-an-idle-session"','name: "refused-until-the-turn-ends"')
    p=LB+"host-records-scenarios.ts"; s=tree[p]
    s=one(s,'"refused-in-an-idle-session": claudeRefusedInAnIdleSession','"refused-until-the-turn-ends": claudeRefusedUntilTheTurnEnds')
    s=one(s,"  claudeRefusedInAnIdleSession,\n","  claudeRefusedUntilTheTurnEnds,\n")
    tree[p]=s
