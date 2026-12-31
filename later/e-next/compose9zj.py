
f = "host-records-model.ts"
t = one(g(f), """  readonly keepsPrompts = new Set<string>();
""", """  readonly keepsPrompts = new Set<string>();
  readonly keepsLines = new Set<string>();
""")
t = one(t, """      keepsPrompts: [...this.keepsPrompts],
""", """      keepsPrompts: [...this.keepsPrompts],
      keepsLines: [...this.keepsLines],
""")
n9[LB + f] = t
f = "host-records-claude-early-end.ts"
t = one(g(f), """/** Another plugin refuses the line of a message in an idle session, for a while.""", """/**
 * Another agent's card is being written during a turn, and another plugin takes its time with that line. A person's card waits
 * behind it, with its permission to be written. A Stop ends the turn, and only then does the first line come through.
 * The person's card is not written any more. The build tells when the host hands the card over.
 */
async function waitsBehindALine(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay, rig, selection } = scenarios;
  const own = join(dir, "behind-a-line");
  const gate = await openDispatchGate(rig, selection.placement, own);
  const host = scenarios.host(own, true);
  host.reachDispatchBy(gate);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const busy = tag("a-long-answer");
  const ahead = tag("of-another-agent");
  const words = tag("of-a-person");
  model.hold(busy);
  model.keepsLines.add(ahead);
  const told = (kind: string, text: string): Json[] =>
    model.toldByThePlugin.filter((each) => each.kind === kind && each.text.includes(text));
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await host.prompt(busy);
    await orRefuse("The turn did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const from = jsonl(await host.file("events")).length;
    await send(scenarios, host, "agent", ahead);
    await orRefuse("The second plugin keeps no line of the other agent", () =>
      told("kept-line", ahead).length > 0
    );
    gate.become("unavailable");
    const sent = await send(scenarios, host, "person", words);
    const handOver = async (): Promise<Json | undefined> =>
      jsonl(await host.file("events"))
        .slice(from)
        .find(
          ({ operation, identity }) =>
            operation === "hand-over" && identity?.person?.id === sent.messageId
        );
    await orRefuse("The host handed no card of the message over", async () =>
      (await handOver()) !== undefined
    );
    gate.become("open");
    await Bun.sleep(SETTLE_MS);
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the card waits: ${error}`);
    });
    if (isRead() || told("line", words).length > 0 || (await rows()).length > 0)
      throw new Refusal("The card did not wait behind the other line");
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    const stoppedAt = Date.now();
    model.release(busy);
    const end = await endOf(scenarios, sent, stopped);
    await host.capture("after-the-stop");
    if (told("line", ahead).length > 0)
      throw new Refusal("The other line came through before the Stop had ended");
    model.keepsLines.delete(ahead);
    await orRefuse("The second plugin still keeps the other line", () =>
      told("line", ahead).length > 0
    );
    await Bun.sleep(QUIET_MS);
    await host.capture("the-first-line-is-through");
    await staysAway(scenarios, "waits-behind-a-line.jsonl", end, {
      host,
      sent,
      asked,
      stopped,
      typed: busy,
      more: () => ({
        lines: [...told("kept-line", ahead), ...told("line", ahead), ...told("line", words)].map(
          ({ at, kind, text }) => ({
            afterTheStopMs: at - stoppedAt,
            kind,
            of: text.includes(words) ? "the person" : "the other agent",
          })
        ),
      }),
      missed: () => undefined,
    });
  } finally {
    model.release(busy);
    model.keepsLines.delete(ahead);
    gate.close();
    unwatch();
  }
}

/** Another plugin refuses the line of a message in an idle session, for a while.""")
t = one(t, """export async function claudeStoppedInTheHandOver(
""", """export async function claudeWaitsBehindALine(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await waitsBehindALine(scenarios, dir);
}

export async function claudeStoppedInTheHandOver(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "stop", name: "stopped-in-the-hand-over", placement: ["local"] },
""", """  { case: "stop", name: "stopped-in-the-hand-over", placement: ["local"] },
  { case: "stop", name: "waits-behind-a-line", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "stopped-in-the-hand-over": claudeStoppedInTheHandOver,
""", """      "stopped-in-the-hand-over": claudeStoppedInTheHandOver,
      "waits-behind-a-line": claudeWaitsBehindALine,
""")
t = one(t, """  claudeTwoCardsInTheHook,
""", """  claudeTwoCardsInTheHook,
  claudeWaitsBehindALine,
""")
n9[LB + f] = t
