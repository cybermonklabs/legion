# A turn that ends before the model has said anything, in every way that can lose the message that it carried.
# Rewritten after two independent readers, the first runs and the architect's pass condition (comments 9e11bd9a, b337f4b4).
f = "host-records-model.ts"
t = g(f)
t = one(t, '''          const seen = { at, input };
''', '''          const seen: Json = { at, input };
          request.signal.addEventListener("abort", () => {
            seen.abortedAt = Date.now();
          });
''')
n9[LB + f] = t

f = "host-records-claude-early-end.ts"
t = g(f)
a = t.index("/** Where the newest prompt stands by Claude Code's own `last-prompt` row")
b = t.index("/** The menu line that Claude Code marks as chosen.")
t = t[:a] + '''/** What the transcript says of the message: whether it stands in the conversation, and what the newest rows are. */
function standingOf(raw: string, host: Host, words: string): Json {
  const rows = jsonl(raw);
  return {
    inTheFile: matching(raw, host.id, words).length,
    inTheConversation: inConversation(raw, host.id, words).length,
    lastPromptLeaf: rows.findLast(({ type }) => type === "last-prompt")?.leafUuid ?? null,
    newestRow: rows.findLast(({ type }) => type === "user" || type === "assistant")?.uuid ?? null,
    lastRows: rows.slice(-6).map(({ type, subtype, uuid }) => ({ type, subtype, uuid })),
  };
}

async function composerHolds(host: Host, words: string): Promise<boolean> {
  return unspaced(await host.file("output"))
    .split("\\u276f")
    .at(-1)!
    .includes(unspaced(words));
}

/** Types on, and waits until the prompt stands in the transcript. */
async function typedOn(
  scenarios: Scenarios,
  host: Host,
  name: string,
  words: string
): Promise<Json> {
  const wasInComposer = await composerHolds(host, words);
  await emptyComposer(host);
  const typed = await goOn(scenarios, host, name);
  await until(`${name} to stand in the transcript`, async () =>
    matching(await host.stored("transcript"), host.id, typed).length > 0 ? true : undefined
  );
  const raw = await host.stored("transcript");
  const request = scenarios.model.requests.find((each) => reads(each, typed));
  return {
    wasInComposer,
    didThePromptCarryIt: matching(raw, host.id, typed).some((row) =>
      JSON.stringify(row).includes(words)
    ),
    isInTheSameRequest: request !== undefined && readsItself(request, words),
    ...standingOf(raw, host, words),
  };
}

/** What carries the message when the turn ends: a turn that it started, a prompt that a person typed, or nothing yet. */
type Carrier = "own-turn" | "typed-prompt" | "compaction";
type Next = "types-on" | "copy-comes" | "dies" | "dies-while-it-thinks" | "clears";

interface Silent extends Sent {
  /** The request that the model does not answer. */
  readonly request: Json;
  /** The words by which the stand-in holds that request. */
  readonly held: string;
}

/** Brings the message to the moment in which the model has said nothing, and the turn can still be taken back. */
async function whileTheModelIsSilent(
  scenarios: Scenarios,
  host: Host,
  from: Sender,
  carrier: Carrier,
  before: string
): Promise<Silent> {
  const { model } = scenarios;
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const carried = (): Json | undefined => model.requests.find((each) => reads(each, words));
  if (carrier === "own-turn") {
    model.holdSilently(words);
    const sent = await send(scenarios, host, from, words);
    return { ...sent, held: words, request: await until("the message's request", carried) };
  }
  if (carrier === "compaction") {
    const asked = model.requests.length;
    model.holdSilently(COMPACTING);
    const sent = await send(scenarios, host, from, words);
    const compaction = (): Json | undefined => model.requests.slice(asked).find(isCompaction);
    await orRefuse(
      "Claude Code did not compact at the start of this message's turn",
      () => compaction() !== undefined
    );
    model.fillsTheWindow.delete(before);
    return { ...sent, held: COMPACTING, request: compaction()! };
  }
  const first = tag("typed-first");
  model.holdSilently(first);
  await host.prompt(first);
  const isAsked = (): boolean => model.requests.some((each) => reads(each, first));
  await orRefuse("The first typed prompt reached no request", isAsked);
  const sent = await send(scenarios, host, from, words);
  await Bun.sleep(SETTLE_MS);
  await host.press("Escape");
  await Bun.sleep(SETTLE_MS);
  model.release(first);
  await host.capture("waits-for-a-prompt");
  if (carried() !== undefined)
    throw new Refusal("The message was in a request before the typed prompt that shall carry it");
  if (await composerHolds(host, sent.words))
    throw new Refusal("Claude Code put the message itself into the composer");
  await emptyComposer(host);
  const second = tag("typed-second");
  model.holdSilently(second);
  await host.prompt(second);
  await orRefuse("The typed prompt did not carry the message", () => carried() !== undefined);
  const request = carried()!;
  if (!reads(request, second))
    throw new Refusal("The message came in a turn of its own, and not with the typed prompt");
  return { ...sent, held: second, request };
}

/** What the stand-in answers names each marked text after a compaction. The message itself stands outside of that. */
const ANSWERS = /HOST-RECORDS-MODEL-ACK(?: HOST-RECORDS-[a-z0-9-]+)+/g;
const readsItself = (request: Json, words: string): boolean =>
  reads(request, words) &&
  JSON.stringify(request.input.messages)
    .replaceAll(REMINDER, "")
    .replaceAll(ANSWERS, "")
    .includes(words);

/** Fails unless the message's text was saved as still owed before the relay got `done`. */
async function assertOwedFirst({ relay }: Scenarios, host: Host, { words, delivery }: Sent) {
  const { event_id: eventId } = JSON.parse(delivery.data) as Json;
  const owed = hostRecords(await host.stored("records")).find(
    ({ kind, payload }) => kind === "owed" && payload.identity.eventId === eventId
  );
  assert(owed, `${words} counted before a request carried it, and its text is not saved as owed`);
  relay.assertRecordedFirst(delivery, owed.id);
}

/**
 * The turn that carries a message ends before the model has said anything, by Esc or because the process dies.
 * The message then comes with the next prompt, at the next start or in the session after a `/clear`, and shows once.
 */
async function endedBeforeAnyAnswer(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  carrier: Carrier,
  next: Next
): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `${next}-${from}`), true);
  if (next === "clears") host.pluginData = PLUGIN_DIR_DATA;
  await host.start();
  const before = `before-it-${randomUUID()}`;
  model.namesInItsSummary = carrier === "compaction";
  if (carrier === "compaction") model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);
  let held: string | undefined;
  try {
    const silent = await whileTheModelIsSilent(scenarios, host, from, carrier, before);
    const { words, delivery, messageId, request } = silent;
    held = silent.held;
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const beforeTheEnd = standingOf(await host.stored("transcript"), host, words);
    let since = model.requests.length;
    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => readsItself(each, words));
    const isRead = (): boolean => firstRead() !== undefined;
    let wasTakenBack: boolean | undefined;
    const endsAt = Date.now();
    if (next === "dies-while-it-thinks") {
      await host.kill();
      model.release(held);
    } else {
      await host.press("Escape");
      await Bun.sleep(2 * SETTLE_MS);
      model.release(held);
      await host.capture("after-the-esc");
      wasTakenBack = await composerHolds(host, held);
    }
    const hasEnded = request.abortedAt !== undefined;
    const afterTheEnd = standingOf(await host.stored("transcript"), host, words);
    const doneThen = doneAt(scenarios, host, words);

    let read: string | undefined;
    let readAt: number | undefined;
    const readIs = (when: string): void => {
      if (read !== undefined || !isRead()) return;
      read = when;
      readAt = firstRead()?.at;
    };
    const told = async (): Promise<string[]> =>
      messageId === undefined ? [] : await toldOf(scenarios, messageId);
    let at = host;
    let typed: Json | undefined;
    let copyWasDone: boolean | undefined;
    let toldInTime: string[] | undefined;
    if (next === "types-on" || next === "copy-comes") {
      await Bun.sleep(QUIET_MS);
      readIs("by itself after the Esc");
      if (next === "copy-comes") {
        const copy = await relay.redeliver(delivery);
        copyWasDone = await soon(
          () => relay.answers(copy).some(({ data }) => data === "done"),
          QUIET_MS
        );
      }
      typed = await typedOn(scenarios, host, "the-session-goes-on", words);
      await soon(isRead, 120_000);
      readIs("in or after the next turn");
      await Bun.sleep(QUIET_MS);
      await host.capture("went-on");
      toldInTime = await told();
      await restart(host);
    } else if (next === "clears") {
      await emptyComposer(host);
      since = model.requests.length;
      at = await sessionAfterClear(scenarios, host);
      await soon(isRead, 60_000);
      readIs("in the session after the /clear");
      await Bun.sleep(QUIET_MS);
      await host.capture("after-the-clear");
      writeFileSync(
        join(host.dir, "session-after-the-clear-transcript.jsonl"),
        await at.stored("transcript")
      );
      toldInTime = await told();
      await host.kill();
      await at.start(true);
    } else {
      if (next === "dies") await host.kill();
      since = model.requests.length;
      await host.start(true, rig.plugin, false);
      await Bun.sleep(COMES_BY_ITSELF_MS);
      readIs("by itself after the resume");
      await host.capture("resumed");
    }
    const isLostUntilARestart = toldInTime !== undefined && read === undefined;
    const after = await typedOn(scenarios, at, "after-the-restart", words);
    await soon(isRead, 120_000);
    readIs("in a turn after the resume");
    await Bun.sleep(QUIET_MS);
    const afterTheRestart = standingOf(await at.stored("transcript"), at, words);
    await restart(at);
    const last = await typedOn(scenarios, at, "after-the-second-restart", words);
    await Bun.sleep(QUIET_MS);
    await at.capture("restarted-twice");
    const final = standingOf(await at.stored("transcript"), at, words);
    const firstCarriedAt: number | undefined = model.requests.find((each) => reads(each, words))?.at;
    const seen = {
      from,
      carrier,
      next,
      hasEnded,
      wasTakenBack,
      doneBeforeTheEnd: doneThen === undefined ? null : doneThen - endsAt,
      doneAfterItsRequestMs:
        doneThen === undefined || firstCarriedAt === undefined ? null : doneThen - firstCarriedAt,
      read: read ?? "never",
      readAfterTheEndMs: readAt === undefined ? null : readAt - endsAt,
      isLostUntilARestart,
      toldInTime,
      told: await told(),
      copyWasDone,
      beforeTheEnd,
      afterTheEnd,
      typed,
      after,
      afterTheRestart,
      isInTheLastRequest: last.isInTheSameRequest,
      final,
    };
    record(join(host.dir, "ended-before-any-answer.jsonl"), { at: Date.now(), words, ...seen });
    if (!hasEnded)
      throw new Refusal(`Nothing ended the request of the silent model: ${JSON.stringify(seen)}`);
    if (carrier === "typed-prompt" && wasTakenBack !== true)
      throw new Refusal(`Claude Code did not take the typed prompt back: ${JSON.stringify(seen)}`);
    if ((typed ?? after).wasInComposer && read === undefined)
      throw new Refusal(
        `The composer held the message, and the driver emptied it: ${JSON.stringify(seen)}`
      );
    if ((typed ?? after).didThePromptCarryIt && !/by itself|clear/.test(seen.read))
      throw new Refusal(
        `The next prompt held the message's words, so it says nothing of the message: ${JSON.stringify(seen)}`
      );
    const wasTold = (toldInTime ?? seen.told).length > 0;
    assert(
      (read !== undefined && !isLostUntilARestart) || wasTold,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    // Above a later compaction the message no longer stands in the chain of rows, and the agent has it all the same.
    assert(
      final.inTheConversation === 1 ||
        (final.inTheConversation === 0 && (last.isInTheSameRequest || wasTold || carrier === "compaction")),
      `The message shows ${final.inTheConversation} times, and not once: ${JSON.stringify(seen)}`
    );
    const firstDone = doneAt(scenarios, host, words);
    if (
      firstDone !== undefined &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
      await assertOwedFirst(scenarios, host, silent);
  } finally {
    if (held !== undefined) model.release(held);
    model.release(COMPACTING);
    model.fillsTheWindow.delete(before);
    model.namesInItsSummary = false;
  }
}

''' + t[b:]
a = t.index("export async function claudeEndedBeforeAnyAnswer(")
t = t[:a].rstrip("\n") + '''

const endsEarly =
  (carrier: Carrier, nexts: readonly Next[], atOnce: number) =>
  async (scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> => {
    onlyInATerminal(isTerminal);
    await sideBySide(
      nexts.flatMap((next) =>
        SENDERS.map((from) => () => endedBeforeAnyAnswer(scenarios, dir, from, carrier, next))
      ),
      atOnce
    );
  };

export const claudeEndedBeforeAnyAnswer = endsEarly(
  "own-turn",
  ["types-on", "dies", "dies-while-it-thinks", "clears"],
  2
);

/** Claude Code takes a prompt that a person typed back into the composer, and with it what the plugin put beside it. */
export const claudeTakenBackWithAPrompt = endsEarly(
  "typed-prompt",
  ["types-on", "copy-comes", "dies", "clears"],
  2
);

export const claudeEndedInTheCompaction = endsEarly("compaction", ["types-on", "dies"], 1);
'''
a = t.index("export async function claudeEndedInTheCompaction(")
b = t.index("export async function claudeLeftByTheConversation(")
t = t[:a] + t[b:]
n9[LB + f] = t

f = "host-records-options.ts"
t = g(f)
t = one(t, '''  { case: "handled", name: "ended-before-any-answer", placement: ["local"] },
''', '''  { case: "handled", name: "ended-before-any-answer", placement: ["local"] },
  { case: "handled", name: "taken-back-with-a-prompt", placement: ["local"] },
''')
n9[LB + f] = t

f = "host-records-scenarios.ts"
t = g(f)
t = one(t, '''      "ended-before-any-answer": claudeEndedBeforeAnyAnswer,
''', '''      "ended-before-any-answer": claudeEndedBeforeAnyAnswer,
      "taken-back-with-a-prompt": claudeTakenBackWithAPrompt,
''')
t = one(t, '''  claudeRequestFails,
  claudeThinksFirst,
''', '''  claudeRequestFails,
  claudeTakenBackWithAPrompt,
  claudeThinksFirst,
''')
n9[LB + f] = t
