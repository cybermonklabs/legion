# A Stop ends the turn that a card started, before its first request. A person's message stays away then, another agent's comes again.
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
''', '''import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import { openDispatchGate } from "./host-records-dispatch-gate";
''')
t = one(t, '''/** The menu line that Claude Code marks as chosen.''', '''/**
 * A card starts a turn that compacts first, and a Stop ends that turn before its first request.
 * Dispatch does not answer the host while the message comes, so a person's message is a card too.
 * What the Stop took back or called "not known" stays away. Another agent's message comes again.
 */
async function stoppedBeforeItsRequest(
  scenarios: Scenarios,
  dir: string,
  from: Sender
): Promise<void> {
  const { model, relay, rig, selection } = scenarios;
  const own = join(dir, from);
  const gate = await openDispatchGate(rig, selection.placement, own);
  const host = scenarios.host(own, true);
  host.reachDispatchBy(gate);
  const before = `before-it-${randomUUID()}`;
  model.namesInItsSummary = true;
  model.fillsTheWindow.add(before);
  await host.start();
  await answered(scenarios, host, before);
  const unwatch = relay.watchTurns(host.id);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const asked = model.requests.length;
  model.holdSilently(COMPACTING);
  try {
    if (from === "person") gate.become("unavailable");
    const { messageId, delivery } = await send(scenarios, host, from, words);
    await orRefuse("The message started no turn that compacts first", () =>
      model.requests.slice(asked).some(isCompaction)
    );
    model.fillsTheWindow.delete(before);
    gate.become("open");
    await Bun.sleep(SETTLE_MS);
    await host.capture("before-its-request");
    const screen = await host.file("output");
    const isCard =
      /envoy:|claude-envoy plugin sent/.test(
        screen.slice(screen.lastIndexOf("HOST-RECORDS-MODEL-ACK"))
      ) ||
      matching(await host.stored("transcript"), host.id, words).some((row) =>
        /envoy:/.test(JSON.stringify(row))
      );
    if (model.requests.some((each) => readsItself(each, words)))
      throw new Refusal("The turn's request went to the model before the Stop");
    const wasDone = relay.answered(host.id, words) !== undefined;
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while it compacts: ${error}`);
    });
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    await Bun.sleep(SETTLE_MS);
    model.release(COMPACTING);
    const since = model.requests.length;
    const isRead = (): boolean => model.requests.slice(since).some((each) => readsItself(each, words));
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    let read = isRead() ? "by itself after the Stop" : undefined;
    const readIs = (when: string): void => {
      if (read === undefined && isRead()) read = when;
    };
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(isRead, 30_000);
    readIs("in or after the next turn");
    const toldBeforeTheRestart = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    await host.capture("went-on");
    await restart(host);
    await goOn(scenarios, host, "after-the-restart");
    await soon(isRead, 30_000);
    readIs("after the resume");
    const wasSettled = doneAt(scenarios, host, words) !== undefined;
    await relay.done(await relay.redeliver(delivery));
    await Bun.sleep(QUIET_MS);
    if (!wasSettled) readIs("after a repeat of the event");
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    const isTakenBack = messageId !== undefined && stopped.withdrawn?.includes(messageId) === true;
    const isNotKnown = told.length > 0;
    const seen = {
      from,
      isCard,
      wasDone,
      stopped,
      isTakenBack,
      isNotKnown,
      toldBeforeTheRestart,
      told,
      read: read ?? "never",
      next,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "stopped-before-its-request.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    if (!isCard) throw new Refusal(`The message came as no card: ${JSON.stringify(seen)}`);
    if (next.didThePromptCarryIt)
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    assert.equal(stopped.outcome, "stopped", `The Stop ended no turn: ${JSON.stringify(seen)}`);
    if (from === "agent") {
      assert(read !== undefined, `Another agent's message was lost: ${JSON.stringify(seen)}`);
      assert(
        seen.final.inTheConversation <= MOST_ROWS,
        `The message shows ${seen.final.inTheConversation} times: ${JSON.stringify(seen)}`
      );
      return;
    }
    if (isTakenBack || isNotKnown)
      assert(
        read === undefined,
        `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
      );
    else
      assert(
        read !== undefined,
        `The person's message was lost and the person was not told: ${JSON.stringify(seen)}`
      );
  } finally {
    model.release(COMPACTING);
    model.fillsTheWindow.delete(before);
    model.namesInItsSummary = false;
    gate.close();
    unwatch();
  }
}

/** The menu line that Claude Code marks as chosen.''')
t = t.rstrip("\n") + '''

export async function claudeStoppedBeforeItsRequest(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => stoppedBeforeItsRequest(scenarios, dir, from)),
    1
  );
}
'''
n9[LB + f] = t

f = "host-records-options.ts"
t = g(f)
t = one(t, '''  { case: "handled", name: "model-thinks-first", placement: ["local"] },
''', '''  { case: "handled", name: "model-thinks-first", placement: ["local"] },
  { case: "handled", name: "stopped-before-its-request", placement: ["local"] },
''')
n9[LB + f] = t

f = "host-records-scenarios.ts"
t = g(f)
t = one(t, '''      "model-thinks-first": claudeThinksFirst,
''', '''      "model-thinks-first": claudeThinksFirst,
      "stopped-before-its-request": claudeStoppedBeforeItsRequest,
''')
t = one(t, '''  claudeRequestFails,
  claudeTakenBackWithAPrompt,
''', '''  claudeRequestFails,
  claudeStoppedBeforeItsRequest,
  claudeTakenBackWithAPrompt,
''')
n9[LB + f] = t
