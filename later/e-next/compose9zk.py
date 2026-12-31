
f = "host-records-claude-early-end.ts"
t = one(g(f), """/** Another plugin refuses the line of a message in an idle session, for a while.""", """/**
 * A person presses Esc during a turn, and then resumes another conversation in the same terminal. The first message that comes
 * there cannot be saved once, so its prompt does not run, and Envoy sends it again. It shows and starts its turn by itself: the
 * Esc was for the conversation before. The build tells when the host hands the message over, and refuses the save after that.
 */
async function escapedBeforeASwitch(
  scenarios: Scenarios,
  dir: string,
  from: Sender
): Promise<void> {
  const { model } = scenarios;
  const own = join(dir, `escaped-${from}`);
  const host = scenarios.host(own, true);
  await host.start();
  await answered(scenarios, host, `of-the-resumed-conversation-${randomUUID()}`);
  await sessionAfterClear(scenarios, host);
  await orRefuse("The session after the /clear stays busy", async () => !(await isBusy(host)));
  const busy = tag("a-long-answer");
  model.hold(busy);
  const control = join(host.root, "proof", "control.json");
  const steer = (operation: string, action: string): void =>
    writeFileSync(control, JSON.stringify({ operation, action }));
  try {
    await host.prompt(busy);
    await orRefuse("The turn did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    await host.press("Escape");
    await orRefuse("The Esc did not end the turn", () =>
      model.requests.some((each) => reads(each, busy) && each.abortedAt !== undefined)
    );
    model.release(busy);
    await Bun.sleep(SETTLE_MS);
    await emptyComposer(host);
    await host.prompt(`/resume ${host.id}`);
    await Bun.sleep(QUIET_MS);
    await host.capture("resumed");

    const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const start = jsonl(await host.file("events")).length;
    const events = async (operation: string): Promise<Json[]> =>
      jsonl(await host.file("events"))
        .slice(start)
        .filter((event) => event.operation === operation);
    steer("hand-over", "hold");
    const sent = await send(scenarios, host, from, words);
    await orRefuse("The host handed no message over", async () =>
      (await events("hand-over")).length > 0
    );
    const savesBefore = (await events("append")).length;
    steer("append", "unavailable");
    await orRefuse("The host saved nothing after the hand-over", async () =>
      (await events("append")).length > savesBefore
    );
    await Bun.sleep(SETTLE_MS);
    if (isRead()) throw new Refusal("A request held the message although its save had failed");
    rmSync(control, { force: true });
    const canSaveAgainAt = Date.now();
    const cameByItself = await soon(isRead, COMES_AGAIN_MS);
    const cameAfterMs = cameByItself ? Date.now() - canSaveAgainAt : null;
    await Bun.sleep(QUIET_MS);
    await host.capture("the-records-work-again");
    if (!cameByItself) await typedOn(scenarios, host, "the-session-goes-on", words);
    const cameWithTheNextPrompt = !cameByItself && (await soon(isRead, COMES_BY_ITSELF_MS));
    const seen = {
      from,
      cameAfterMs,
      cameWithTheNextPrompt,
      failedSaves: (await events("append")).length - savesBefore,
      copies: scenarios.relay.deliveries.filter(({ data }) => data.includes(words)).length,
      rows: await rows(),
      wasDone: doneAt(scenarios, host, words) !== undefined,
      messageId: sent.messageId ?? null,
    };
    await host.capture("final");
    record(join(dir, "escaped-before-a-switch.jsonl"), { at: Date.now(), words, ...seen });
    assert(
      cameByItself,
      `The message waited for the person after an Esc in another conversation: ${JSON.stringify(seen)}`
    );
    assert(
      seen.wasDone && seen.rows.length === 1,
      `The message does not stand in the conversation once: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(busy);
    rmSync(control, { force: true });
  }
}

/** Another plugin refuses the line of a message in an idle session, for a while.""")
t = one(t, """export async function claudeWaitsBehindALine(
""", """export async function claudeEscapedBeforeASwitch(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => escapedBeforeASwitch(scenarios, dir, from)),
    1
  );
}

export async function claudeWaitsBehindALine(
""")
t = one(t, 'import { writeFileSync } from "node:fs";', 'import { rmSync, writeFileSync } from "node:fs";')
t = one(t, """/** The turn of the message itself, and one more that the plugin may start for it. */
""", """/** Envoy sends a message again that the host gave back. */
const COMES_AGAIN_MS = 120_000;
/** The turn of the message itself, and one more that the plugin may start for it. */
""")
n9[LB + f] = t
f = "host-records-options.ts"
n9[LB + f] = one(g(f), """  { case: "stop", name: "waits-behind-a-line", placement: ["local"] },
""", """  { case: "stop", name: "waits-behind-a-line", placement: ["local"] },
  { case: "handled", name: "escaped-before-a-switch", placement: ["local"] },
""")
f = "host-records-scenarios.ts"
t = one(g(f), """      "refused-in-an-idle-session": claudeRefusedInAnIdleSession,
""", """      "refused-in-an-idle-session": claudeRefusedInAnIdleSession,
      "escaped-before-a-switch": claudeEscapedBeforeASwitch,
""")
t = one(t, """  claudeTwoCardsInTheHook,
  claudeWaitsBehindALine,
""", """  claudeTwoCardsInTheHook,
  claudeEscapedBeforeASwitch,
  claudeWaitsBehindALine,
""")
n9[LB + f] = t
