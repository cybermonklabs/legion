
f = "host-records-claude-early-end.ts"
t = one(g(f), """  hostRecords,
  type Json,
""", """  heldNotes,
  hostRecords,
  type Json,
""")
t = one(t, """    if (!wasACard || !beforeTheEsc[1]!.carries || !beforeTheEsc[1]!.wasDone)
      throw new Refusal(`The second message was no card that counted: ${JSON.stringify(seen)}`);
""", "")
t = one(t, """/**
 * A person's typed prompt still runs its hooks while two messages of other agents come. The model then says nothing,
""", """/** Another plugin refuses the line of a message in an idle session, for a while. The message then comes again, and nobody types. */
async function refusedInAnIdleSession(
  scenarios: Scenarios,
  dir: string,
  from: Sender
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `idle-${from}`), true);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  model.refusesLines.add(words);
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    const asked = model.requests.length;
    const { messageId } = await send(scenarios, host, from, words);
    const lines = (): Json[] =>
      model.toldByThePlugin.filter(({ kind, text: line }) => kind === "line" && line.includes(words));
    await orRefuse("No line of the message came for the second plugin to refuse", () =>
      lines().some(({ isRefused }) => isRefused)
    );
    await Bun.sleep(QUIET_MS);
    await host.capture("refused");
    const later = (): Json[] => model.requests.slice(asked);
    const doneWhileRefused = doneAt(scenarios, host, words);
    const wasRead = later().some((each) => reads(each, words));
    model.refusesLines.delete(words);
    await orRefuse("The second plugin still refuses the line", () => model.isPluginReady());
    const allowedAt = Date.now();
    const isBack = await soon(() => later().some((each) => reads(each, words)), 120_000);
    await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("came-again");
    const readAt: number | undefined = later().find((each) => reads(each, words))?.at;
    const keptBack = heldNotes(await host.stored("transcript")).filter((each) =>
      each.includes(words)
    ).length;
    const firstDone = doneAt(scenarios, host, words);
    await goOn(scenarios, host, "after-it-came-again");
    await host.capture("typed-after-it");
    const seen = {
      from,
      wasRead,
      doneWhileRefused: doneWhileRefused ?? null,
      lines: lines().map(({ at, door, isRefused }) => ({
        afterItWasAllowedMs: at - allowedAt,
        door,
        isRefused,
      })),
      readAfterItWasAllowedMs: readAt === undefined ? null : readAt - allowedAt,
      doneAfterItsRequestMs:
        readAt === undefined || firstDone === undefined ? null : firstDone - readAt,
      keptBack,
      mostInOneRequest: mostInOneRequest(later(), words),
      told: messageId === undefined ? [] : await toldOf(scenarios, messageId),
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "refused-in-an-idle-session.jsonl"), { at: Date.now(), words, ...seen });
    if (wasRead)
      throw new Refusal(`A request held the message although its line was refused: ${JSON.stringify(seen)}`);
    assert(isBack, `The message waits until a person types: ${JSON.stringify(seen)}`);
    assert(
      seen.mostInOneRequest === 1 && seen.final.inTheConversation === 1,
      `The message does not show exactly once: ${JSON.stringify(seen)}`
    );
    assert(
      doneWhileRefused === undefined &&
        seen.doneAfterItsRequestMs !== null &&
        seen.doneAfterItsRequestMs >= -SAME_MOMENT_MS,
      `The message counted before a request carried it, or never: ${JSON.stringify(seen)}`
    );
  } finally {
    model.refusesLines.delete(words);
  }
}

/**
 * A person's card comes during a turn, since Dispatch did not answer the host in time. A Stop begins just as the host hands it to
 * the plugin. The card is not written after the Stop, and the person reads that its outcome is not known.
 */
async function stoppedInTheHandOver(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay, rig, selection } = scenarios;
  const own = join(dir, "hand-over");
  const gate = await openDispatchGate(rig, selection.placement, own);
  const host = scenarios.host(own, true);
  host.reachDispatchBy(gate);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const busy = tag("a-long-answer");
  const words = tag("of-a-person");
  model.hold(busy);
  try {
    await host.prompt(busy);
    await orRefuse("The first turn did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const from = jsonl(await host.file("events")).length;
    await host.control("hand-over", "hold");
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
    const isCard = (await handOver())?.identity?.person?.mode;
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop during the hand-over: ${error}`);
    });
    const isKeptBack = heldNotes(await host.stored("transcript")).some((each) =>
      each.includes(words)
    );
    if (isRead() || isKeptBack || (await rows()).length > 0)
      throw new Refusal("The card was written before the Stop");
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    model.release(busy);
    await host.capture("after-the-stop");
    await host.clearControl();
    const end = await endOf(scenarios, sent, stopped);
    await Bun.sleep(QUIET_MS);
    await host.capture("handed-over");
    await staysAway(scenarios, "stopped-in-the-hand-over.jsonl", end, {
      host,
      sent,
      asked,
      stopped,
      typed: busy,
      more: () => ({ mode: isCard ?? null }),
      missed: () => undefined,
    });
  } finally {
    model.release(busy);
    gate.close();
    unwatch();
  }
}

/**
 * A person's typed prompt still runs its hooks while two messages of other agents come. The model then says nothing,
""")
t = one(t, """export async function claudeRefusedBeforeAStop(
""", """export async function claudeRefusedInAnIdleSession(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => refusedInAnIdleSession(scenarios, dir, from)),
    1
  );
}

export async function claudeStoppedInTheHandOver(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await stoppedInTheHandOver(scenarios, dir);
}

export async function claudeRefusedBeforeAStop(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "stop", name: "refused-before-a-stop", placement: ["local"] },
""", """  { case: "stop", name: "refused-before-a-stop", placement: ["local"] },
  { case: "stop", name: "stopped-in-the-hand-over", placement: ["local"] },
  { case: "handled", name: "refused-in-an-idle-session", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "refused-before-a-stop": claudeRefusedBeforeAStop,
""", """      "refused-before-a-stop": claudeRefusedBeforeAStop,
      "stopped-in-the-hand-over": claudeStoppedInTheHandOver,
      "refused-in-an-idle-session": claudeRefusedInAnIdleSession,
""")
t = one(t, """  claudeRefusedBeforeAStop,
  claudeRequestFails,
""", """  claudeRefusedBeforeAStop,
  claudeRefusedInAnIdleSession,
  claudeRequestFails,
  claudeStoppedInTheHandOver,
""")
n9[LB + f] = t
