
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, """type InPlay = "during-the-compaction\"""", """/**
 * A person's typed prompt still runs its hooks while two messages of other agents come. The model then says nothing,
 * and an Esc takes the prompt back into the composer. A row below the prompt could go with it.
 */
async function twoCardsInTheHook(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, "two-agents"), true);
  addSlowHook(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const mark = randomUUID();
  const typed = `${tag("typed-second")}-HOOK-WAIT:${mark}`;
  const both = [tag("first-of-another-agent"), tag("second-of-another-agent")];
  model.holdShell(mark);
  for (const each of [typed, ...both]) model.holdSilently(each);
  try {
    await host.prompt(typed);
    await orRefuse(
      "Claude Code ran no UserPromptSubmit hook for the typed prompt",
      () => model.ran(mark) > 0
    );
    for (const words of both) {
      await send(scenarios, host, "agent", words);
      await Bun.sleep(SETTLE_MS);
    }
    await host.capture("in-the-hook");
    const asked = (): Json | undefined => model.requests.find((each) => reads(each, typed));
    if (asked() !== undefined)
      throw new Refusal("The typed prompt's request went out before its hook had ended");
    model.release(mark);
    await orRefuse("The typed prompt reached no request", () => asked() !== undefined);
    const request = asked()!;
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const raw = await host.stored("transcript");
    const beforeTheEsc = both.map((words) => ({
      carries: readsItself(request, words),
      wasDone: relay.answered(host.id, words) !== undefined,
      ...standingOf(raw, host, words),
    }));
    await host.press("Escape");
    await Bun.sleep(2 * SETTLE_MS);
    const wasCutOff = request.abortedAt !== undefined;
    for (const each of [typed, ...both]) model.release(each);
    await host.capture("after-the-esc");
    const wasTakenBack = await composerHolds(host, typed);
    await soon(async () => !(await isBusy(host)), 30_000);
    await emptyComposer(host);
    const inTheNewestOf = (after: string): boolean[] =>
      both.map((words) =>
        readsItself(model.requests.findLast((each) => reads(each, after))!, words)
      );
    const prompt = await goOn(scenarios, host, "the-session-goes-on");
    await Bun.sleep(QUIET_MS);
    const wentOn = inTheNewestOf(prompt);
    await host.capture("went-on");
    await restart(host);
    const last = await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    const afterTheRestart = inTheNewestOf(last);
    const stored = await host.stored("transcript");
    const seen = {
      wasCutOff,
      wasTakenBack,
      beforeTheEsc,
      wentOn,
      afterTheRestart,
      mostInOneRequest: both.map((words) => mostInOneRequest(model.requests, words)),
      final: both.map((words) => standingOf(stored, host, words)),
    };
    record(join(host.dir, "two-cards-in-the-hook.jsonl"), { at: Date.now(), both, ...seen });
    await host.capture("restarted");
    assert(
      afterTheRestart.every(Boolean),
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest.every((most) => most <= 1),
      `One request shows a message more than once: ${JSON.stringify(seen)}`
    );
    if (!wasCutOff || !wasTakenBack)
      throw new Refusal(`The Esc did not take the typed prompt back: ${JSON.stringify(seen)}`);
  } finally {
    for (const each of [mark, typed, ...both]) model.release(each);
  }
}

type InPlay = "during-the-compaction\"""")
t = t.rstrip("\n") + """

export async function claudeTwoCardsInTheHook(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await twoCardsInTheHook(scenarios, dir);
}
"""
n9[LB + f] = t
f = "host-records-options.ts"
t = g(f)
t = one(t, """  { case: "handled", name: "stopped-in-a-pane-by-bridge", placement: ["local"] },
""", """  { case: "handled", name: "stopped-in-a-pane-by-bridge", placement: ["local"] },
  { case: "handled", name: "two-cards-in-the-hook", placement: ["local"] },
""")
n9[LB + f] = t
f = "host-records-scenarios.ts"
t = g(f)
t = one(t, """  claudeThinksFirst,
""", """  claudeThinksFirst,
  claudeTwoCardsInTheHook,
""")
t = one(t, """      "stopped-in-a-pane": claudeStoppedInAPane,
""", """      "stopped-in-a-pane": claudeStoppedInAPane,
      "two-cards-in-the-hook": claudeTwoCardsInTheHook,
""")
n9[LB + f] = t
