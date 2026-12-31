
n9[LB + "host-records-second-plugin.ts"] = open("/legion/scratch/tmp/tester/later/e-next/second-plugin.ts.txt").read()

f = "host-records-agent.ts"
t = one(g(f), """  "--plugin-dir",
  plugin,
""", """  "--plugin-dir",
  plugin,
  ...(existsSync(`${root}/second-plugin`) ? ["--plugin-dir", `${root}/second-plugin`] : []),
""")
n9[LB + f] = t

f = "host-records-model.ts"
t = one(g(f), """  readonly requests: Json[] = [];
""", """  /** Texts whose lines another plugin of the session refuses, and texts whose prompts it keeps. */
  readonly refusesLines = new Set<string>();
  readonly keepsPrompts = new Set<string>();
  /** What that plugin has told of the lines and prompts that passed it. */
  readonly toldByThePlugin: Json[] = [];
  private knownByThePlugin?: string;
  readonly requests: Json[] = [];
""")
t = one(t, """        if (request.method !== "POST" || !pathname.endsWith("/messages"))
""", """        if (pathname === "/second-plugin") {
          const { known, said } = (await request.json()) as Json;
          this.knownByThePlugin = known;
          for (const each of said as Json[]) {
            const told = { at: Date.now(), ...each };
            this.toldByThePlugin.push(told);
            record(evidence, { ...told, kind: `second-plugin-${each.kind}` });
          }
          return new Response(this.wordForThePlugin());
        }
        if (request.method !== "POST" || !pathname.endsWith("/messages"))
""")
t = one(t, """  ran(mark: string): number {
""", """  private wordForThePlugin(): string {
    return JSON.stringify({
      refusesLines: [...this.refusesLines],
      keepsPrompts: [...this.keepsPrompts],
    });
  }
  /** Whether the other plugin runs, and acts on what it refuses and keeps now. */
  isPluginReady(): boolean {
    return this.knownByThePlugin === this.wordForThePlugin();
  }
  ran(mark: string): number {
""")
n9[LB + f] = t

f = "host-records-claude-early-end.ts"
t = g(f)
i = t.index("""/**
 * A person's message enters a running turn as a prompt, and the project's own hook still checks it when a Stop ends the turn.
""")
j = t.index("""/**
 * A person's typed prompt still runs its hooks while two messages of other agents come. The model then says nothing,
""")
rows = """/** A person's message that a Stop has ended, while the plugin or Claude Code still holds something of it. */
interface EndedByAStop {
  readonly host: Host;
  readonly sent: Sent;
  /** How many requests the model had before the message. */
  readonly asked: number;
  readonly stopped: Json;
  /** Another prompt of the driver that came after the Stop. */
  readonly typed?: string;
  readonly more: () => Json;
  /** Why the order of events that the row is about did not occur, if it did not. */
  readonly missed: () => string | undefined;
}

/** What says a person's message to the agent: its requests, and the rows of the conversation. */
function shows(scenarios: Scenarios, host: Host, words: string, asked: number) {
  return {
    isRead: (): boolean =>
      scenarios.model.requests.slice(asked).some((each) => holds(each, words)),
    rows: async (): Promise<string[]> =>
      matching(await host.stored("transcript"), host.id, words).map(
        (row) => `${row.uuid} ${row.type} ${rowText(row).slice(0, 60)}`
      ),
  };
}

/** Whether the Stop took the message back, or the person reads that its outcome is not known. */
async function endOf(
  scenarios: Scenarios,
  { messageId }: Sent,
  stopped: Json
): Promise<{ isTakenBack: boolean; isNotKnown: boolean }> {
  const isTakenBack = stopped.withdrawn?.includes(messageId) === true;
  const isNotKnown = await soon(
    async () => (await toldOf(scenarios, messageId!)).some((each) => /not known/i.test(each)),
    isTakenBack ? SETTLE_MS : 30_000
  );
  return { isTakenBack, isNotKnown };
}

/** Goes on in the session, starts it again and repeats the event. A message that a Stop has ended stays away through all of it. */
async function staysAway(
  scenarios: Scenarios,
  file: string,
  end: { isTakenBack: boolean; isNotKnown: boolean },
  { host, sent, asked, stopped, typed, more, missed }: EndedByAStop
): Promise<void> {
  const { relay } = scenarios;
  const { words, delivery, messageId } = sent;
  const { isRead, rows } = shows(scenarios, host, words, asked);
  let back: string | undefined;
  const look = async (when: string): Promise<void> => {
    const now = { isRead: isRead(), rows: await rows() };
    if (back === undefined && (now.isRead || now.rows.length > 0))
      back = `${when}: ${JSON.stringify(now)}`;
  };
  await look("before the person typed on");
  const wasBackByItself = back !== undefined;
  const next = await typedOn(scenarios, host, "the-session-goes-on", words);
  await soon(isRead, 15_000);
  await look("with the person's next prompt");
  await host.capture("went-on");
  await restart(host);
  await goOn(scenarios, host, "after-the-restart");
  await soon(isRead, 15_000);
  await look("after the resume");
  await relay.done(await relay.redeliver(delivery));
  await Bun.sleep(QUIET_MS);
  await look("after a repeat of the event");
  const raw = await host.stored("transcript");
  const seen = {
    ...end,
    stopped,
    back: back ?? "never",
    told: await toldOf(scenarios, messageId!),
    next,
    ...more(),
    final: standingOf(raw, host, words),
  };
  record(join(host.dir, file), { at: Date.now(), words, ...seen });
  await host.capture("restarted");
  if (stopped.outcome !== "stopped")
    throw new Refusal(`The Stop ended no turn: ${JSON.stringify(seen)}`);
  const cameBack = `The message came back by itself after the Stop: ${JSON.stringify(seen)}`;
  const isInAPrompt =
    typed !== undefined &&
    matching(raw, host.id, typed).some((row) => JSON.stringify(row).includes(words));
  const inThePrompt = `The composer or the driver's prompt held the message: ${JSON.stringify(seen)}`;
  if (isInAPrompt) throw new Refusal(inThePrompt);
  assert(!wasBackByItself, cameBack);
  if (next.didThePromptCarryIt || next.wasInComposer) throw new Refusal(inThePrompt);
  assert(back === undefined, cameBack);
  assert(
    end.isTakenBack || end.isNotKnown,
    `The person's message was lost and the person was not told: ${JSON.stringify(seen)}`
  );
  const why = end.isNotKnown ? missed() : "The Stop took the message back in time";
  if (why !== undefined) throw new Refusal(`${why}: ${JSON.stringify(seen)}`);
}

/**
 * A person's message enters a running turn as a prompt, and a hook still checks it when a Stop ends the turn:
 * the project's own hook, or one of another plugin. Claude Code answers for that prompt only after the Stop's deadline.
 */
async function droppedAfterAStop(
  scenarios: Scenarios,
  dir: string,
  by: "project-hook" | "second-plugin",
  answers: "before-the-next-prompt" | "in-the-next-turn"
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${by}-${answers}`), true);
  addSecondPlugin(host, model.url);
  if (by === "project-hook") addSlowHook(host, model.url, true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const call = randomUUID();
  const mark = randomUUID();
  const nextTurn = tag("the-next-turn");
  const plain = tag("of-a-person");
  const words = by === "project-hook" ? `${plain}-HOOK-WAIT:${mark}` : plain;
  model.holdShell(call);
  if (by === "project-hook") model.holdShell(mark);
  else model.keepsPrompts.add(words);
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await host.prompt(`HOST-RECORDS-SHELL:${call}`);
    await until("the agent's tool call to run", () => (model.ran(call) > 0 ? true : undefined));
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const sent = await send(scenarios, host, "person", words);
    const ofThePlugin = (kind: string): Json[] =>
      model.toldByThePlugin.filter((each) => each.kind === kind && each.text.includes(words));
    const isChecked = (): boolean =>
      by === "project-hook" ? model.ran(mark) > 0 : ofThePlugin("kept").length > 0;
    if (by === "project-hook" && !(await soon(isChecked, SETTLE_MS))) model.release(call);
    if (!(await soon(isChecked, 90_000))) {
      assert(
        isRead() || (await rows()).length > 0,
        "The message is in no row and in no request, 90 s after it came"
      );
      throw new Refusal("No hook checked the message in the running turn");
    }
    await Bun.sleep(SETTLE_MS);
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the hook runs: ${error}`);
    });
    if (isRead() || (await rows()).length > 0)
      throw new Refusal("The agent had the message before the Stop");
    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    model.release(call);
    const end = await endOf(scenarios, sent, stopped);
    await host.capture("after-the-stop");
    if (answers === "in-the-next-turn") {
      await emptyComposer(host);
      model.hold(nextTurn);
      await host.prompt(nextTurn);
      await orRefuse("No next turn began while the hook still ran", () =>
        model.requests.some((each) => reads(each, nextTurn))
      );
      await Bun.sleep(SETTLE_MS);
    }
    const letGoAt = Date.now();
    model.keepsPrompts.delete(words);
    model.release(mark);
    await Bun.sleep(QUIET_MS);
    await host.capture("claude-code-has-answered");
    model.release(nextTurn);
    await Bun.sleep(QUIET_MS);
    await staysAway(scenarios, "dropped-after-a-stop.jsonl", end, {
      host,
      sent,
      asked,
      stopped,
      typed: nextTurn,
      more: () => ({
        by,
        answers,
        letGoAfterTheStopMs: letGoAt - stoppedAt,
        claudeCodeAnswered: ofThePlugin("prompt").map(({ at, drop }) => ({
          afterTheStopMs: at - stoppedAt,
          drop,
        })),
        lines: ofThePlugin("line").map(({ at }) => at - stoppedAt),
      }),
      missed: () =>
        ofThePlugin("prompt").some(({ at }) => at >= letGoAt)
          ? undefined
          : "Claude Code never answered for the prompt after the Stop",
    });
  } finally {
    for (const each of [call, mark, nextTurn]) model.release(each);
    model.keepsPrompts.delete(words);
    unwatch();
  }
}

/** How long the host tries to take a message from a Dispatch that does not answer, with some to spare. It then shows a card. */
const SHOWS_A_CARD_MS = 20_000;

/**
 * After an Esc, Claude Code takes nothing from a plugin until the person types, so a person's card waits in the plugin.
 * The next prompt lets it in, and another plugin refuses its line. A Stop then ends that turn, and the person reads "not known".
 * The permission to write the card is from before that Stop.
 */
async function refusedBeforeAStop(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay, rig, selection } = scenarios;
  const own = join(dir, "refused-line");
  const gate = await openDispatchGate(rig, selection.placement, own);
  const host = scenarios.host(own, true);
  host.reachDispatchBy(gate);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const byEsc = tag("ended-by-esc");
  const byDispatch = tag("ended-by-dispatch");
  const words = tag("of-a-person");
  model.refusesLines.add(words);
  for (const each of [byEsc, byDispatch]) model.hold(each);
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
    gate.become("unavailable");
    const sent = await send(scenarios, host, "person", words);
    await Bun.sleep(SHOWS_A_CARD_MS);
    gate.become("open");
    await host.capture("waits-after-the-esc");
    await host.prompt(byDispatch);
    await orRefuse("The turn after the Esc did not begin", () =>
      model.requests.some((each) => reads(each, byDispatch))
    );
    const refused = (): Json[] =>
      model.toldByThePlugin.filter(({ kind, text: line, isRefused }) =>
        kind === "line" && isRefused && line.includes(words)
      );
    if (!(await soon(() => refused().length > 0, 30_000)))
      throw new Refusal("The plugin wrote no line of the message for the second plugin to refuse");
    const isCard = refused().every(({ text: line }) => /mark: [0-9a-f]{24}/.test(line));
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop after the refused line: ${error}`);
    });
    if (isRead() || (await rows()).length > 0)
      throw new Refusal("The agent had the message before the Stop");
    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    model.release(byDispatch);
    const end = await endOf(scenarios, sent, stopped);
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    model.refusesLines.delete(words);
    await orRefuse("The second plugin still refuses the line", () => model.isPluginReady());
    await staysAway(scenarios, "refused-before-a-stop.jsonl", end, {
      host,
      sent,
      asked,
      stopped,
      typed: byDispatch,
      more: () => ({
        isCard,
        lines: model.toldByThePlugin
          .filter(({ kind, text: line }) => kind === "line" && line.includes(words))
          .map(({ at, isRefused }) => ({ afterTheStopMs: at - stoppedAt, isRefused })),
      }),
      missed: () => (isCard ? undefined : "The refused line was no card"),
    });
  } finally {
    for (const each of [byEsc, byDispatch]) model.release(each);
    model.refusesLines.delete(words);
    gate.close();
    unwatch();
  }
}

"""
t = t[:i] + rows + t[j:]
t = one(t, """  await sideBySide(
    (["before-the-next-prompt", "in-the-next-turn"] as const).map(
      (answers) => () => droppedAfterAStop(scenarios, dir, answers)
    ),
    1
  );
}
""", """  await sideBySide(
    (["project-hook", "second-plugin"] as const).flatMap((by) =>
      (["before-the-next-prompt", "in-the-next-turn"] as const).map(
        (answers) => () => droppedAfterAStop(scenarios, dir, by, answers)
      )
    ),
    1
  );
}

export async function claudeRefusedBeforeAStop(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await refusedBeforeAStop(scenarios, dir);
}
""")
t = one(t, """} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
""", """} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { addSecondPlugin } from "./host-records-second-plugin";
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "stop", name: "dropped-after-a-stop", placement: ["local"] },
""", """  { case: "stop", name: "dropped-after-a-stop", placement: ["local"] },
  { case: "stop", name: "refused-before-a-stop", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "dropped-after-a-stop": claudeDroppedAfterAStop,
""", """      "dropped-after-a-stop": claudeDroppedAfterAStop,
      "refused-before-a-stop": claudeRefusedBeforeAStop,
""")
t = one(t, """  claudeRequestFails,
""", """  claudeRefusedBeforeAStop,
  claudeRequestFails,
""")
n9[LB + f] = t
