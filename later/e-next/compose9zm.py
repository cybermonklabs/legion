
f = "host-records-model.ts"
t = one(g(f), """  readonly keepsLines = new Set<string>();
""", """  readonly keepsLines = new Set<string>();
  /** The second plugin throws in this many steps of the agent. */
  failsSteps: { readonly name: string; readonly times: number } | null = null;
""")
t = one(t, """      keepsLines: [...this.keepsLines],
""", """      keepsLines: [...this.keepsLines],
      failsSteps: this.failsSteps,
""")
n9[LB + f] = t
f = "host-records-second-plugin.ts"
t = one(g(f), """let state = { refusesLines: [], keepsPrompts: [], keepsLines: [] };
""", """let state = { refusesLines: [], keepsPrompts: [], keepsLines: [], failsSteps: null };
const failed = new Map();
""")
t = one(t, """  on("prompt.submit", async (_, e, next) => {
""", """  on("turn.step", async function* (_, e, next) {
    const asked = state.failsSteps;
    const before = failed.get(asked?.name) ?? 0;
    if (asked !== null && before < asked.times) {
      failed.set(asked.name, before + 1);
      said.push({ kind: "failed-step", name: asked.name, turnId: e.turnId, index: e.index });
      throw new Error("another plugin failed this step");
    }
    return yield* next(e);
  });
  on("prompt.submit", async (_, e, next) => {
""")
t = one(t, """ * it refuses each line that holds a named text, and keeps each prompt or line that holds one until the name is gone.
""", """ * it refuses each line that holds a named text, keeps each prompt or line that holds one until the name is gone, and throws in
 * as many steps of the agent as it is told.
""")
n9[LB + f] = t
f = "host-records-claude-early-end.ts"
t = one(g(f), """/**
 * Each request to the model fails for a while, as with an overloaded provider or a request that it refuses for good.
""", """/**
 * Another plugin throws in a step before the model is asked, so the turn ends without a request. A message must not start turn
 * after turn while that lasts, and the agent gets it once the steps work again. Where only one step fails, it comes by itself.
 */
async function stepsFail(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  when: "at-its-own-turn" | "after-a-turn" | "once"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `steps-fail-${when}-${from}`), true);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const busy = tag("a-long-answer");
  const name = randomUUID();
  const failed = (): Json[] =>
    model.toldByThePlugin.filter((each) => each.kind === "failed-step" && each.name === name);
  const fail = async (times: number): Promise<void> => {
    model.failsSteps = { name, times };
    await orRefuse("The second plugin does not hear that steps fail", () => model.isPluginReady());
  };
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    let sent: Sent;
    if (when === "after-a-turn") {
      model.hold(busy);
      await host.prompt(busy);
      await orRefuse("The turn did not begin", () =>
        model.requests.some((each) => reads(each, busy))
      );
      sent = await send(scenarios, host, from, words);
      await orRefuse("The message has no line during the turn", async () =>
        (await rows()).length > 0
      );
      await fail(Number.MAX_SAFE_INTEGER);
      model.release(busy);
    } else {
      await fail(when === "once" ? 1 : Number.MAX_SAFE_INTEGER);
      sent = await send(scenarios, host, from, words);
    }
    await orRefuse("No step failed", () => failed().length > 0);
    const failedFrom = Date.now();
    if (when !== "once") await Bun.sleep(FAILS_MS);
    await host.capture("while-it-fails");
    const wentOn = when !== "once" && isRead();
    const turns = new Set(failed().map(({ turnId }) => turnId)).size;
    const doneWhileItFails = when !== "once" && doneAt(scenarios, host, words) !== undefined;
    model.failsSteps = null;
    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
    if (!cameByItself) await typedOn(scenarios, host, "the-steps-work-again", words);
    const cameWithTheNextPrompt = !cameByItself && (await soon(isRead, 60_000));
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    const raw = await host.stored("transcript");
    const seen = {
      from,
      when,
      turns,
      steps: failed().length,
      stepsAtMs: failed().map(({ at }) => at - failedFrom).slice(0, 20),
      cameByItself,
      cameWithTheNextPrompt,
      isDone,
      doneWhileItFails,
      told: sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId),
      final: standingOf(raw, host, words),
    };
    record(join(host.dir, "steps-fail.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("the-steps-work-again");
    if (wentOn)
      throw new Refusal(`Claude Code asked the model although a step threw: ${JSON.stringify(seen)}`);
    assert(
      turns <= MOST_FAILED_TURNS,
      `The same message started turn after turn while the steps failed: ${JSON.stringify(seen)}`
    );
    assert(
      when !== "once" || cameByItself,
      `After one failed step the message waited for the person: ${JSON.stringify(seen)}`
    );
    assert(
      (cameByItself || cameWithTheNextPrompt) && isDone && !doneWhileItFails,
      `The agent did not get the message, or it counted before that: ${JSON.stringify(seen)}`
    );
    assert.equal(
      seen.final.inTheConversation,
      1,
      `The message does not stand in the conversation once: ${JSON.stringify(seen)}`
    );
  } finally {
    model.failsSteps = null;
    model.release(busy);
  }
}

/**
 * Each request to the model fails for a while, as with an overloaded provider or a request that it refuses for good.
""")
t = one(t, """export async function claudeEscapedBeforeASwitch(
""", """export async function claudeStepsFail(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["at-its-own-turn", "after-a-turn", "once"] as const).flatMap((when) =>
      SENDERS.map((from) => () => stepsFail(scenarios, dir, from, when))
    ),
    1
  );
}

export async function claudeEscapedBeforeASwitch(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "handled", name: "escaped-before-a-switch", placement: ["local"] },
""", """  { case: "handled", name: "escaped-before-a-switch", placement: ["local"] },
  { case: "handled", name: "steps-fail", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "escaped-before-a-switch": claudeEscapedBeforeASwitch,
""", """      "escaped-before-a-switch": claudeEscapedBeforeASwitch,
      "steps-fail": claudeStepsFail,
""")
t = one(t, """  claudeEscapedBeforeASwitch,
  claudeWaitsBehindALine,
""", """  claudeEscapedBeforeASwitch,
  claudeStepsFail,
  claudeWaitsBehindALine,
""")
n9[LB + f] = t
