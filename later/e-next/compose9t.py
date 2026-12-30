
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, """/** The menu line that Claude Code marks as chosen.""", """type InPlay = "during-the-compaction" | "own-turn-overflows" | "own-turn";

/**
 * In a Legion pane, a Stop ends a turn in which the model has said nothing. The message came while that turn compacted
 * after a refused request, or it started the turn itself. The agent gets it later, or its sender hears of it.
 */
async function stoppedInAPane(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  inPlay: InPlay
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${inPlay}-${from}`));
  const compacts = inPlay !== "own-turn";
  model.namesInItsSummary = compacts;
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const typed = tag("typed-second");
  const starts = inPlay === "during-the-compaction" ? typed : words;
  try {
    let since = model.requests.length;
    if (compacts) {
      model.overflows.add(starts);
      model.holdSilently(COMPACTING);
    } else model.holdSilently(words);
    let early: Sent | undefined;
    if (starts === typed) await host.prompt(typed);
    else early = await send(scenarios, host, from, words);
    if (compacts) {
      const asked = since;
      const compaction = await soon(() => model.requests.slice(asked).some(isCompaction), 90_000);
      if (!compaction) await host.capture("no-compaction");
      const wasRefused = model.requests.slice(asked).some((each) => reads(each, starts));
      if (!compaction || !wasRefused)
        throw new Refusal(
          `The turn did not compact after a refused request: ${JSON.stringify({ compaction, wasRefused })}`
        );
      model.overflows.delete(starts);
    }
    const sent = early ?? (await send(scenarios, host, from, words));
    if (compacts) {
      await Bun.sleep(SETTLE_MS);
      await host.capture("in-the-compaction");
      model.holdSilently(typed);
      model.holdSilently(words);
      since = model.requests.length;
      model.release(COMPACTING);
    }
    const first = since;
    const next = (): Json | undefined =>
      model.requests.slice(first).find((each) => reads(each, typed) || reads(each, words));
    await orRefuse("No request came for the model to be silent on", () => next() !== undefined);
    const request = next()!;
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const beforeTheStop = standingOf(await host.stored("transcript"), host, words);
    const wasDone = relay.answered(host.id, words) !== undefined;
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the model is silent: ${error}`);
    });
    const atTheStop = model.requests.length;
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    await Bun.sleep(SETTLE_MS);
    for (const mark of [typed, words]) model.release(mark);
    const isRead = (): boolean =>
      model.requests.slice(atTheStop).some((each) => readsItself(each, words));
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    const afterTheStop = standingOf(await host.stored("transcript"), host, words);
    let read = isRead() ? "by itself after the Stop" : undefined;
    const prompt = await goOn(scenarios, host, "the-session-goes-on");
    await soon(isRead, 30_000);
    if (read === undefined && isRead()) read = "in or after the next turn";
    const isInTheNextRequest = readsItself(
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
    const isTakenBack =
      sent.messageId !== undefined && stopped.withdrawn?.includes(sent.messageId) === true;
    const seen = {
      from,
      inPlay,
      carries: readsItself(request, words),
      holdsWhatStartedTheTurn: readsItself(request, starts),
      wasDone,
      stopped,
      wasCutOff: request.abortedAt !== undefined,
      isTakenBack,
      told,
      read: read ?? "never",
      isInTheNextRequest,
      isLostUntilARestart,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      beforeTheStop,
      afterTheStop,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "stopped-in-a-pane.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    if (stopped.outcome !== "stopped" || !seen.wasCutOff)
      throw new Refusal(`The Stop did not end the silent request: ${JSON.stringify(seen)}`);
    assert(
      !isLostUntilARestart || isTakenBack || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      !isTakenBack || read === undefined,
      `The Stop took the person's message back, and the agent got it: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1,
      `One request shows the message more than once: ${JSON.stringify(seen)}`
    );
  } finally {
    for (const mark of [COMPACTING, typed, words]) model.release(mark);
    model.overflows.delete(starts);
    model.namesInItsSummary = false;
    unwatch();
  }
}

/** The menu line that Claude Code marks as chosen.""")
t = t.rstrip("\n") + """

export async function claudeStoppedInAPane(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(!isTerminal, "Only a Legion pane has the bridge");
  await sideBySide(
    (["during-the-compaction", "own-turn-overflows", "own-turn"] as const).flatMap((inPlay) =>
      SENDERS.map((from) => () => stoppedInAPane(scenarios, dir, from, inPlay))
    ),
    1
  );
}
"""
n9[LB + f] = t
f = "host-records-options.ts"
t = g(f)
t = one(t, """  { case: "handled", name: "request-fails", placement: ["local"] },
""", """  { case: "handled", name: "request-fails", placement: ["local"] },
  { case: "handled", name: "stopped-in-a-pane-by-bridge", placement: ["local"] },
""")
n9[LB + f] = t
f = "host-records-scenarios.ts"
t = g(f)
t = one(t, """  claudeStoppedBeforeItsRequest,
""", """  claudeStoppedBeforeItsRequest,
  claudeStoppedInAPane,
""")
t = one(t, """      "request-fails": claudeRequestFails,
""", """      "request-fails": claudeRequestFails,
      "stopped-in-a-pane": claudeStoppedInAPane,
""")
n9[LB + f] = t
