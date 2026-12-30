
f = "host-records-claude-early-end.ts"
t = one(g(f), """/**
 * A card starts a turn that compacts first, and a Stop ends that turn before its first request.
""", """/** The host waits this long for the mod's word on a message, and a real compaction often takes longer. */
const LONG_COMPACTION_MS = 45_000;

/** A message starts a turn that compacts for longer than the host waits for the mod, and nobody presses Esc. */
async function inALongCompaction(scenarios: Scenarios, dir: string, from: Sender): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `long-${from}`), true);
  await host.start();
  const before = `before-it-${randomUUID()}`;
  model.namesInItsSummary = true;
  model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);
  try {
    const silent = await whileTheModelIsSilent(scenarios, host, from, "compaction", before);
    const { words, request } = silent;
    const compactedAt: number = request.at;
    const carried = (): Json | undefined => model.requests.find((each) => reads(each, words));
    await Bun.sleep(LONG_COMPACTION_MS);
    const wasStillOpen = request.abortedAt === undefined && carried() === undefined;
    const doneInTheCompaction = doneAt(scenarios, host, words);
    await host.capture("still-compacts");
    const releasedAt = Date.now();
    model.release(COMPACTING);
    await soon(() => carried() !== undefined, 120_000);
    await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("compacted");
    const firstDone = doneAt(scenarios, host, words);
    const firstCarriedAt: number | undefined = carried()?.at;
    const seen = {
      from,
      wasStillOpen,
      doneInTheCompactionMs:
        doneInTheCompaction === undefined ? null : doneInTheCompaction - compactedAt,
      compactedForMs: releasedAt - compactedAt,
      doneMs: firstDone === undefined ? null : firstDone - compactedAt,
      carriedMs: firstCarriedAt === undefined ? null : firstCarriedAt - compactedAt,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "in-a-long-compaction.jsonl"), { at: Date.now(), words, ...seen });
    if (!wasStillOpen)
      throw new Refusal(`The compaction ended before the driver let it: ${JSON.stringify(seen)}`);
    assert(firstCarriedAt !== undefined, `No request carried the message: ${JSON.stringify(seen)}`);
    assert(firstDone !== undefined, `The message never counted: ${JSON.stringify(seen)}`);
    assert(
      seen.mostInOneRequest <= 1,
      `One request holds the message more than once: ${JSON.stringify(seen)}`
    );
    if (firstDone < firstCarriedAt - SAME_MOMENT_MS) await assertOwedFirst(scenarios, host, silent);
  } finally {
    model.release(COMPACTING);
    model.fillsTheWindow.delete(before);
    model.namesInItsSummary = false;
  }
}

/**
 * A card starts a turn that compacts first, and a Stop ends that turn before its first request.
""")
t = one(t, """export async function claudeStoppedBeforeItsRequest(
""", """export async function claudeInALongCompaction(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => inALongCompaction(scenarios, dir, from)),
    1
  );
}

export async function claudeStoppedBeforeItsRequest(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "handled", name: "cleared-in-a-compaction", placement: ["local"] },
""", """  { case: "handled", name: "cleared-in-a-compaction", placement: ["local"] },
  { case: "handled", name: "long-compaction", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "cleared-in-a-compaction": claudeClearedInTheCompaction,
""", """      "cleared-in-a-compaction": claudeClearedInTheCompaction,
      "long-compaction": claudeInALongCompaction,
""")
n9[LB + f] = one(t, """  claudeEndedInTheHook,
""", """  claudeEndedInTheHook,
  claudeInALongCompaction,
""")
