
f = "host-records-claude-early-end.ts"
t = one(g(f), """/** The project's own `UserPromptSubmit` hook, which waits while the model stand-in holds the mark that a prompt names. */
function addSlowHook(host: Host, url: string): void {
  const command = `mark=$(grep -oE 'HOOK-WAIT:[0-9a-f-]{36}' | head -n 1 | cut -d: -f2); if [ -n "$mark" ]; then curl -fsS ${url}/shell/$mark >/dev/null; fi; exit 0`;
""", """/**
 * The project's own `UserPromptSubmit` hook, which waits while the model stand-in holds the mark that a prompt names.
 * One that outlives its turn takes no signal, and its call runs in a session of its own and keeps the hook's output open.
 */
function addSlowHook(host: Host, url: string, outlivesItsTurn = false): void {
  const wait = `curl -fsS ${url}/shell/$mark`;
  const command = `${outlivesItsTurn ? "trap '' TERM INT HUP; " : ""}mark=$(grep -oE 'HOOK-WAIT:[0-9a-f-]{36}' | head -n 1 | cut -d: -f2); if [ -n "$mark" ]; then ${outlivesItsTurn ? `setsid ${wait} -o /dev/null` : `${wait} >/dev/null`}; fi; exit 0`;
""")
t = one(t, """/**
 * A person's typed prompt still runs its hooks while two messages of other agents come. The model then says nothing,
""", """/**
 * A person's message enters a running turn as a prompt, and the project's own hook still checks it when a Stop ends the turn.
 * Claude Code answers for that prompt only after the Stop's deadline. Dispatch has told the person "not known" by then,
 * so the message may not come back by itself.
 */
async function droppedAfterAStop(
  scenarios: Scenarios,
  dir: string,
  answers: "before-the-next-prompt" | "in-the-next-turn"
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, answers), true);
  addSlowHook(host, model.url, true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const call = randomUUID();
  const mark = randomUUID();
  const nextTurn = tag("the-next-turn");
  model.holdShell(call);
  model.holdShell(mark);
  try {
    await host.prompt(`HOST-RECORDS-SHELL:${call}`);
    await until("the agent's tool call to run", () => (model.ran(call) > 0 ? true : undefined));
    const words = `${tag("of-a-person")}-HOOK-WAIT:${mark}`;
    const asked = model.requests.length;
    const isRead = (): boolean => model.requests.slice(asked).some((each) => holds(each, words));
    const rows = async (): Promise<string[]> =>
      jsonl(await host.stored("transcript"))
        .filter((row) => eligible(row, host.id) && rowText(row).includes(words))
        .map(({ uuid }) => uuid as string);
    const { delivery, messageId } = await send(scenarios, host, "person", words);
    await orRefuse(
      "Claude Code ran no UserPromptSubmit hook for the message in the running turn",
      () => model.ran(mark) > 0
    );
    await Bun.sleep(SETTLE_MS);
    if (isRead() || (await rows()).length > 0)
      throw new Refusal("The agent had the message before the Stop");
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the hook runs: ${error}`);
    });
    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    model.release(call);
    const isTakenBack = stopped.withdrawn?.includes(messageId) === true;
    const isNotKnown = await soon(
      async () => (await toldOf(scenarios, messageId!)).some((each) => /not known/i.test(each)),
      isTakenBack ? SETTLE_MS : 30_000
    );
    await host.capture("after-the-stop");
    const wasReadBefore = isRead();
    if (answers === "in-the-next-turn") {
      model.hold(nextTurn);
      await host.prompt(nextTurn);
      await until("the agent's next turn", () =>
        model.requests.some((each) => reads(each, nextTurn)) ? true : undefined
      );
      await Bun.sleep(SETTLE_MS);
    }
    const letGoAt = Date.now();
    model.release(mark);
    await Bun.sleep(QUIET_MS);
    await host.capture("claude-code-has-answered");
    model.release(nextTurn);
    await Bun.sleep(QUIET_MS);
    let read = isRead() ? "by itself" : undefined;
    const readIs = (when: string): void => {
      if (read === undefined && isRead()) read = when;
    };
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(isRead, 15_000);
    readIs("in or after the next turn");
    const rowsBeforeTheRestart = await rows();
    await host.capture("went-on");
    await restart(host);
    await goOn(scenarios, host, "after-the-restart");
    await soon(isRead, 15_000);
    readIs("after the resume");
    await relay.done(await relay.redeliver(delivery));
    await Bun.sleep(QUIET_MS);
    readIs("after a repeat of the event");
    const seen = {
      answers,
      stopped,
      isTakenBack,
      isNotKnown,
      wasReadBefore,
      letGoAfterTheStopMs: letGoAt - stoppedAt,
      rowsBeforeTheRestart,
      rowsAfter: await rows(),
      read: read ?? "never",
      told: await toldOf(scenarios, messageId!),
      next,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "dropped-after-a-stop.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    if (stopped.outcome !== "stopped" || isTakenBack || !isNotKnown || wasReadBefore)
      throw new Refusal(
        `Claude Code answered for the prompt before the Stop's deadline: ${JSON.stringify(seen)}`
      );
    if (next.didThePromptCarryIt || next.wasInComposer)
      throw new Refusal(`The composer or the next prompt held the message: ${JSON.stringify(seen)}`);
    assert(
      read === undefined && seen.rowsAfter.length === 0,
      `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
    );
  } finally {
    for (const each of [call, mark, nextTurn]) model.release(each);
    unwatch();
  }
}

/**
 * A person's typed prompt still runs its hooks while two messages of other agents come. The model then says nothing,
""")
t = one(t, """export async function claudeStoppedInAPane(
""", """export async function claudeDroppedAfterAStop(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["before-the-next-prompt", "in-the-next-turn"] as const).map(
      (answers) => () => droppedAfterAStop(scenarios, dir, answers)
    ),
    1
  );
}

export async function claudeStoppedInAPane(
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "stop", name: "stopped-on-its-line", placement: ["local"] },
""", """  { case: "stop", name: "stopped-on-its-line", placement: ["local"] },
  { case: "stop", name: "dropped-after-a-stop", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "stopped-on-its-line": claudeStoppedOnItsLine,
""", """      "stopped-on-its-line": claudeStoppedOnItsLine,
      "dropped-after-a-stop": claudeDroppedAfterAStop,
""")
t = one(t, """  claudeEndedBeforeAnyAnswer,
""", """  claudeDroppedAfterAStop,
  claudeEndedBeforeAnyAnswer,
""")
n9[LB + f] = t
