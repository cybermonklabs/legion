
f = "host-records-model.ts"
t = one(g(f), """  /** The status that each request gets in place of an answer, as from an overloaded provider. */
""", """  /** Whether a request for the summary of a compaction is refused, while every other request is answered. */
  refusesCompactions = false;
  /** The status that each request gets in place of an answer, as from an overloaded provider. */
""")
t = one(t, """        if (!words.includes(COMPACTING) && [...this.overflows]""", """        if (this.refusesCompactions && words.includes(COMPACTING))
          return Response.json(
            {
              type: "error",
              error: { type: "invalid_request_error", message: "The stand-in refuses to summarize" },
            },
            { status: 400 }
          );
        if (!words.includes(COMPACTING) && [...this.overflows]""")
n9[LB + f] = t
f = "host-records-claude-early-end.ts"
t = one(g(f), """/** The host waits 30 s for the mod's word on a message, and a real compaction often takes longer. */
""", """/**
 * The model has answered in the turn, by a tool call that fills the window, and a message comes while the tool runs.
 * Claude Code compacts before the turn's next request. The compaction fails, or the person ends it, and no request held the message.
 */
async function endedInALaterCompaction(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  ends: "fails" | "by-esc",
  next: "types-on" | "dies"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `${ends}-${next}-${from}`), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const call = randomUUID();
  model.namesInItsSummary = true;
  model.fillsTheWindow.add(call);
  model.holdShell(call);
  if (ends === "fails") model.refusesCompactions = true;
  else model.holdSilently(COMPACTING);
  try {
    await host.prompt(`HOST-RECORDS-SHELL:${call}`);
    await until("the agent's tool call to run", () => (model.ran(call) > 0 ? true : undefined));
    const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
    const asked = model.requests.length;
    const later = (): Json[] => model.requests.slice(asked);
    const carried = (): Json | undefined => later().find((each) => reads(each, words));
    const sent = await send(scenarios, host, from, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-call");
    const inTheCall = standingOf(await host.stored("transcript"), host, words);
    model.fillsTheWindow.delete(call);
    model.release(call);
    await orRefuse("The turn did not compact before its next request", () =>
      later().some(isCompaction)
    );
    const compactedAt: number = later().find(isCompaction)!.at;
    if (carried() !== undefined)
      throw new Refusal("A request held the message before the turn compacted");
    if (ends === "by-esc") {
      await Bun.sleep(SETTLE_MS);
      await host.capture("compacts");
      await host.press("Escape");
      await Bun.sleep(2 * SETTLE_MS);
      model.release(COMPACTING);
    }
    await soon(async () => !(await isBusy(host)), 60_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("the-step-ended");
    const didTheTurnGoOn = carried() !== undefined;
    const doneInTheTurn = doneAt(scenarios, host, words);
    const atTheEnd = standingOf(await host.stored("transcript"), host, words);
    const compactions = later().filter(isCompaction).length;
    model.refusesCompactions = false;
    let startsAgainAt: number | undefined;
    if (next === "dies") {
      startsAgainAt = Date.now();
      await restart(host);
      await Bun.sleep(COMES_BY_ITSELF_MS);
    }
    const after = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(() => carried() !== undefined, 120_000);
    await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("went-on");
    const firstCarriedAt: number | undefined = carried()?.at;
    const firstDone = doneAt(scenarios, host, words);
    const told = sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId);
    const seen = {
      from,
      ends,
      next,
      compactions,
      didTheTurnGoOn,
      doneInTheTurnMs: doneInTheTurn === undefined ? null : doneInTheTurn - compactedAt,
      carriedMs: firstCarriedAt === undefined ? null : firstCarriedAt - compactedAt,
      doneMs: firstDone === undefined ? null : firstDone - compactedAt,
      mostInOneRequest: mostInOneRequest(later(), words),
      told,
      inTheCall,
      atTheEnd,
      after,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "ended-in-a-later-compaction.jsonl"), { at: Date.now(), words, ...seen });
    if (didTheTurnGoOn)
      throw new Refusal(`The turn went on after the compaction: ${JSON.stringify(seen)}`);
    if (after.didThePromptCarryIt)
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    assert(
      firstCarriedAt !== undefined || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1,
      `One request holds the message more than once: ${JSON.stringify(seen)}`
    );
    const wasFoundAtAStart =
      firstDone !== undefined &&
      startsAgainAt !== undefined &&
      firstDone >= startsAgainAt &&
      atTheEnd.inTheConversation === 1;
    if (
      firstDone !== undefined &&
      !wasFoundAtAStart &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
      await assertOwedFirst(scenarios, host, sent);
  } finally {
    model.refusesCompactions = false;
    model.fillsTheWindow.delete(call);
    model.release(call);
    model.release(COMPACTING);
    model.namesInItsSummary = false;
  }
}

/** The host waits 30 s for the mod's word on a message, and a real compaction often takes longer. */
""")
t = one(t, """export async function claudeServerComesBack(
""", """export async function claudeEndedInALaterCompaction(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["fails", "by-esc"] as const).flatMap((ends) =>
      (["types-on", "dies"] as const).flatMap((next) =>
        SENDERS.map((from) => () => endedInALaterCompaction(scenarios, dir, from, ends, next))
      )
    ),
    1
  );
}

export async function claudeServerComesBack(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "handled", name: "server-comes-back", placement: ["local"] },
""", """  { case: "handled", name: "server-comes-back", placement: ["local"] },
  { case: "handled", name: "ended-in-a-later-compaction", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "server-comes-back": claudeServerComesBack,
""", """      "server-comes-back": claudeServerComesBack,
      "ended-in-a-later-compaction": claudeEndedInALaterCompaction,
""")
n9[LB + f] = one(t, """  claudeServerComesBack,
""", """  claudeServerComesBack,
  claudeEndedInALaterCompaction,
""")
