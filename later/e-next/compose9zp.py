
def failing_steps(tree, D8):
    """A step fails before its request where the window is full and the model refuses the compaction. A hook that throws ends no step."""
    m=LB+"host-records-model.ts"
    t=tree.get(m) or G("show",f"{D8}:{m}")
    t=one(t,"  refusesCompactions = false;","  refusesCompactions: boolean | number = false;")
    t=one(t,"""        if (this.refusesCompactions && words.includes(COMPACTING))
          return Response.json(""","""        if (this.refusesCompactions && words.includes(COMPACTING)) {
          if (typeof this.refusesCompactions === "number") this.refusesCompactions -= 1;
          return Response.json(""")
    a=t.index("""          if (typeof this.refusesCompactions === "number")"""); b=t.index("""            { status: 400 }
          );
""",a)+len("""            { status: 400 }
          );
""")
    t=t[:b]+"        }\n"+t[b:]
    tree[m]=t
    p=LB+"host-records-claude-early-end.ts"
    x=tree[p]
    i=x.index("/**\n * Another plugin throws in a step"); j=x.index("/**\n * Each request to the model fails for a while")
    x=x[:i]+"""/** The tries of one turn of Claude Code to compact a full window before it gives up. */
const TRIES_OF_A_TURN = 4;

/**
 * The window is full and the model refuses to summarize, so each turn ends before its request. A message must not start turn
 * after turn while that lasts, and the agent gets it once a summary works again. Where only one turn fails, it comes by itself.
 */
async function stepsFail(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  when: "at-its-own-turn" | "in-a-turn" | "once"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `steps-fail-${when}-${from}`), true);
  await host.start();
  const call = randomUUID();
  const before = when === "in-a-turn" ? call : `before-it-${randomUUID()}`;
  model.namesInItsSummary = true;
  try {
    if (when === "in-a-turn") {
      await answered(scenarios, host, `before-it-${randomUUID()}`);
      model.fillsTheWindow.add(before);
      model.holdShell(call);
      await host.prompt(`HOST-RECORDS-SHELL:${call}`);
      await until("the agent's tool call to run", () => (model.ran(call) > 0 ? true : undefined));
    } else {
      model.fillsTheWindow.add(before);
      await answered(scenarios, host, before);
    }
    const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
    const asked = model.requests.length;
    const later = (): Json[] => model.requests.slice(asked);
    const isRead = (): boolean => later().some((each) => reads(each, words));
    const failures = async (): Promise<Json[]> =>
      jsonl(await host.stored("transcript")).filter(({ isApiErrorMessage: is }) => is === true);
    if ((await failures()).length > 0) throw new Refusal("A turn failed before the message came");
    model.refusesCompactions = when === "once" ? TRIES_OF_A_TURN : true;
    const sent = await send(scenarios, host, from, words);
    if (when === "in-a-turn") {
      await Bun.sleep(SETTLE_MS);
      model.release(call);
    }
    await orRefuse("No turn ended before its request", async () => (await failures()).length > 0);
    if (when !== "once") await Bun.sleep(FAILS_MS);
    await host.capture("while-it-fails");
    const failed = await failures();
    const wentOn = when !== "once" && later().some((each) => isTurn(each) && !isCompaction(each));
    const doneWhileItFails = when !== "once" && doneAt(scenarios, host, words) !== undefined;
    const standing = standingOf(await host.stored("transcript"), host, words);
    if (when !== "once") model.refusesCompactions = false;
    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
    if (!cameByItself) await typedOn(scenarios, host, "a-summary-works-again", words);
    const cameWithTheNextPrompt = !cameByItself && (await soon(isRead, 60_000));
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    const allFailed = (await failures()).length;
    const seen = {
      from,
      when,
      failedTurns: failed.length,
      failedAt: failed.map(({ timestamp }) => timestamp).slice(0, 20),
      allFailed,
      compactions: later().filter(isCompaction).length,
      cameByItself,
      cameWithTheNextPrompt,
      isDone,
      doneWhileItFails,
      mostInOneRequest: mostInOneRequest(later(), words),
      told: sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId),
      standing,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "steps-fail.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("a-summary-works-again");
    if (wentOn)
      throw new Refusal(`A turn went on without a summary: ${JSON.stringify(seen)}`);
    if (when === "once" && allFailed > 1)
      throw new Refusal(`More than one turn failed: ${JSON.stringify(seen)}`);
    assert(
      failed.length <= MOST_FAILED_TURNS,
      `The same message started turn after turn while each turn failed: ${JSON.stringify(seen)}`
    );
    assert(
      when !== "once" || cameByItself,
      `After one failed turn the message waited for the person: ${JSON.stringify(seen)}`
    );
    assert(
      (cameByItself || cameWithTheNextPrompt) && isDone && !doneWhileItFails,
      `The agent did not get the message, or it counted before that: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1,
      `One request holds the message more than once: ${JSON.stringify(seen)}`
    );
  } finally {
    model.refusesCompactions = false;
    model.fillsTheWindow.delete(before);
    model.release(call);
    model.namesInItsSummary = false;
  }
}

/** A step hook of another plugin throws. Claude Code skips that hook and asks the model, so the message is read as any other. */
async function stepHookThrows(scenarios: Scenarios, dir: string, from: Sender): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `hook-throws-${from}`), true);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const name = randomUUID();
  const thrown = (): number =>
    model.toldByThePlugin.filter((each) => each.kind === "failed-step" && each.name === name)
      .length;
  try {
    model.failsSteps = { name, times: Number.MAX_SAFE_INTEGER };
    await orRefuse("The second plugin does not hear that its hook throws", () =>
      model.isPluginReady()
    );
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    await send(scenarios, host, from, words);
    await orRefuse("The hook did not throw", () => thrown() > 0);
    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    const seen = { from, thrown: thrown(), cameByItself, isDone, rows: await rows() };
    record(join(host.dir, "hook-throws.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("the-hook-threw");
    assert(
      cameByItself && isDone && seen.rows.length === 1,
      `The agent did not read the message once although the host skips the hook: ${JSON.stringify(seen)}`
    );
  } finally {
    model.failsSteps = null;
  }
}

"""+x[j:]
    x=one(x,"""    (["at-its-own-turn", "after-a-turn", "once"] as const).flatMap((when) =>
      SENDERS.map((from) => () => stepsFail(scenarios, dir, from, when))
    ),
    1
""","""    [
      ...(["at-its-own-turn", "in-a-turn", "once"] as const).flatMap((when) =>
        SENDERS.map((from) => () => stepsFail(scenarios, dir, from, when))
      ),
      ...SENDERS.map((from) => () => stepHookThrows(scenarios, dir, from)),
    ],
    1
""")
    tree[p]=x
