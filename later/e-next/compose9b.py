f = "host-records-claude-early-end.ts"
t = g(f)

t = one(t, '''import { randomUUID } from "node:crypto";
import { join } from "node:path";
''', '''import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
''')
t = one(t, '''import {
  type Json,
  jsonl,''', '''import {
  hostRecords,
  type Json,
  jsonl,''')
t = one(t, '''const holds = (request: Json, words: string): boolean =>
  isTurn(request) && JSON.stringify(request.input.messages).includes(words);
''', '''const holds = (request: Json, words: string): boolean =>
  isTurn(request) && JSON.stringify(request.input.messages).includes(words);
/** Whether the agent itself gets the words, and not only the request for a summary of its conversation. */
const reads = (request: Json, words: string): boolean =>
  holds(request, words) && !isCompaction(request);
''')
t = one(t, '''async function goOn({ model }: Scenarios, host: Host, name: string): Promise<void> {
  const words = tag(name);
  await host.prompt(words);
  await until(`the agent's turn for ${name}`, () =>
    model.requests.some((request) => holds(request, words)) ? true : undefined
  );
}
''', '''async function goOn({ model }: Scenarios, host: Host, name: string): Promise<string> {
  const words = tag(name);
  await host.prompt(words);
  await until(`the agent's turn for ${name}`, () =>
    model.requests.some((request) => reads(request, words)) ? true : undefined
  );
  return words;
}

/** What Dispatch shows the person of their message beside its state: each attempt's error, and each reply. */
async function toldOf({ relay }: Scenarios, messageId: string): Promise<string[]> {
  const { message, replies = [] } = await relay.messageThread(messageId);
  return [
    ...(message.deliveries as Json[]).map(({ error }) => error),
    ...(replies as Json[]).map(({ body }) => body),
  ].filter((each): each is string => typeof each === "string" && each !== "");
}

/** The composer still held the message, so the person's own prompt carried it. */
function refuseIfCarried(raw: string, host: Host, words: string, typed: string): void {
  if (matching(raw, host.id, typed).some((row) => JSON.stringify(row).includes(words)))
    throw new Refusal("The next prompt held the message's words, so it says nothing of the message");
}
''')

start = t.index("/** The turn that a message starts ends by Esc before its first request to the model. */")
end = t.index("/** Cards of one conversation wait and a side question of it still runs while the person opens another conversation. */")
t = t[:start] + '''/** The turn that a message starts ends by Esc before its first request to the model. */
async function endedBeforeItsRequest(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  window: Window
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${window}-${from}`), true);
  if (window === "hook") addSlowHook(host, model.url);
  else model.namesInItsSummary = true;
  await host.start();
  const before = `before-it-${randomUUID()}`;
  if (window === "compaction") model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);

  const mark = randomUUID();
  const plain = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const words = window === "hook" ? `${plain}-HOOK-WAIT:${mark}` : plain;
  const held = window === "hook" ? mark : COMPACTING;
  if (window === "hook") model.holdShell(mark);
  else model.holdSilently(COMPACTING);
  try {
    const asked = model.requests.length;
    const { delivery, messageId } = await send(scenarios, host, from, words);
    const isInTheWindow = (): boolean =>
      window === "hook" ? model.ran(mark) > 0 : model.requests.slice(asked).some(isCompaction);
    if (!(await soon(isInTheWindow, 90_000))) {
      const raw = await host.stored("transcript");
      const isSomewhere =
        matching(raw, host.id, words).length > 0 ||
        model.requests.slice(asked).some((each) => holds(each, words));
      assert(isSomewhere, "The message is in no row and in no request, 90 s after it came");
      throw new Refusal(
        window === "hook"
          ? "Claude Code ran no UserPromptSubmit hook for this message, so there is no moment before its request to end the turn in"
          : "Claude Code did not compact at the start of this message's turn, so there is no moment before its request to end the turn in"
      );
    }
    model.fillsTheWindow.delete(before);
    await Bun.sleep(SETTLE_MS);
    const wasBusy = await isBusy(host);
    const wasDone = relay.answered(host.id, words) !== undefined;
    await host.capture("before-its-request");
    if (model.requests.slice(asked).some((each) => reads(each, words)))
      throw new Refusal("The turn's request went to the model before the Esc");
    const compactionHeldIt = model.requests.slice(asked).some((each) => holds(each, words));
    const since = model.requests.length;
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    await host.press("Escape");
    await Bun.sleep(SETTLE_MS);
    const didTheEscEndIt = !(await isBusy(host));
    model.release(held);
    await Bun.sleep(QUIET_MS);
    await until("the session to be idle after the Esc", async () =>
      (await isBusy(host)) ? undefined : true
    );
    await host.capture("after-the-esc");
    const wasDoneAfter = relay.answered(host.id, words) !== undefined;
    let read = isRead() ? "before the next prompt" : undefined;
    const wasInComposer = await emptyComposer(host);

    const typed = await goOn(scenarios, host, "the-session-goes-on");
    if (read === undefined && (await soon(isRead, 30_000))) read = "in the next turn";
    await host.capture("went-on");
    refuseIfCarried(await host.stored("transcript"), host, words, typed);
    await restart(host);
    await goOn(scenarios, host, "after-the-restart");
    if (read === undefined && (await soon(isRead, 120_000))) read = "after the resume";
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    if (read !== undefined) await relay.done(await relay.redeliver(delivery));
    const raw = await host.stored("transcript");
    const seen = {
      from,
      window,
      wasBusy,
      didTheEscEndIt,
      wasDone,
      wasDoneAfter,
      compactionHeldIt,
      wasInComposer,
      read: read ?? "never",
      told,
      rowsInTheFile: matching(raw, host.id, words).length,
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "ended-before-its-request.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    if (!wasBusy || !didTheEscEndIt)
      throw new Refusal(
        `The Esc ended no turn that waited before its request: ${JSON.stringify(seen)}`
      );
    assert(
      read !== undefined || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
    assert(
      !wasDone && (told.length > 0 || !wasDoneAfter || read === "before the next prompt"),
      `The message counted as handled before a request carried it: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(held);
    model.namesInItsSummary = false;
  }
}

/** The menu line that Claude Code marks as chosen. The menu stands at the screen's end, below the conversation. */
async function chosen(host: Host): Promise<string> {
  const lines = (await host.file("output")).split("\\n");
  return lines.findLast((line) => line.includes("\\u276f")) ?? "";
}

/** Goes back in the conversation to before the newest prompt that `isIt` names, as a person does in the `/rewind` menu. */
async function rewound(host: Host, isIt: (line: string) => boolean): Promise<void> {
  await host.prompt("/rewind");
  await orRefuse("Claude Code opened no list of prompts to go back to", async () =>
    (await host.file("output")).includes("(current)")
  );
  await host.capture("rewind-list");
  let isFound = false;
  for (let step = 0; step < 4 && !isFound; step += 1) {
    await host.press("Up");
    await Bun.sleep(500);
    isFound = isIt(await chosen(host));
  }
  await host.capture("rewind-chosen");
  if (!isFound) throw new Refusal("Claude Code offers no way back to before this message");
  await host.press("Enter");
  await orRefuse("Claude Code did not offer to restore the conversation", async () =>
    /restore conversation/i.test(await host.file("output"))
  );
  await host.capture("rewind-ways");
  for (let step = 0; step < 5; step += 1) {
    const line = await chosen(host);
    if (/restore conversation/i.test(line)) break;
    await host.press("Down");
    await Bun.sleep(500);
  }
  if (!/restore conversation/i.test(await chosen(host)))
    throw new Refusal("The driver could not choose to restore the conversation alone");
  await host.press("Enter");
  await Bun.sleep(SETTLE_MS);
  await host.capture("rewound");
}

/** The row that stands directly above the message, which is what `holds` in the plugin looks at. */
function above(raw: string, host: Host, words: string): string | undefined {
  const [row] = matching(raw, host.id, words);
  const parent = jsonl(raw).find(({ uuid }) => uuid !== undefined && uuid === row?.parentUuid);
  return parent === undefined ? undefined : `${parent.type} ${parent.subtype ?? ""}`.trim();
}

/**
 * The model gets the message and has not answered when the person presses Esc, goes back to the answer before it
 * and on from there, and the process dies before the record of the message is saved.
 */
async function leftBehind(scenarios: Scenarios, dir: string, from: Sender): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, from), true);
  await host.start();
  host.requireProofHook();
  await answered(scenarios, host, "before-it");
  await host.control("confirmRow");
  const words = tag(`left-by-the-conversation-${from}`);
  model.holdSilently(words);
  try {
    const { delivery } = await send(scenarios, host, from, words);
    await until("the message's request to reach the model", () =>
      model.requests.some((request) => reads(request, words)) ? true : undefined
    );
    await Bun.sleep(SETTLE_MS);
    await host.capture("its-request-waits");
    const [row] = matching(await host.stored("transcript"), host.id, words);
    assert(row !== undefined, "The message has no row while its request waits");
    await host.escapeTurn();
    model.release(words);
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-esc");
    const wasInComposer = await emptyComposer(host);
    const stands = async (): Promise<boolean> =>
      inConversation(await host.stored("transcript"), host.id, words).some(
        ({ uuid }) => uuid === row.uuid
      );
    const isKeptAtTheEsc = await stands();
    if (isKeptAtTheEsc) {
      await rewound(host, (line) =>
        from === "person" ? line.includes(words) : /claude-envoy plugin|envoy:/.test(line)
      );
      await emptyComposer(host);
    }
    const typed = await goOn(scenarios, host, "the-session-goes-on");
    await Bun.sleep(SETTLE_MS);
    await host.capture("went-on");
    const raw = await host.stored("transcript");
    refuseIfCarried(raw, host, words, typed);
    const { event_id: eventId } = JSON.parse(delivery.data) as Json;
    const wasRecorded = jsonl(await host.stored("records")).some(
      ({ kind, payload }) => kind === "completion" && payload.identity.eventId === eventId
    );
    const before = {
      from,
      wasInComposer,
      isKeptAtTheEsc,
      wasRecorded,
      above: above(raw, host, words),
      rowsBefore: matching(raw, host.id, words).length,
      inTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "left-by-the-conversation.jsonl"), { at: Date.now(), words, ...before });
    if (await stands())
      throw new Refusal(
        "Claude Code kept the interrupted message in the conversation, so this run says nothing of one that it left"
      );
    if (wasRecorded)
      throw new Refusal(
        "The record of the message was saved before the kill, so the restart decides nothing"
      );

    await restart(host);
    const since = model.requests.length;
    await relay.done(await relay.redeliver(delivery));
    await goOn(scenarios, host, "after-the-restart");
    const isRead = await soon(
      () => model.requests.slice(since).some((request) => reads(request, words)),
      120_000
    );
    const after = await host.stored("transcript");
    const seen = {
      ...before,
      isRead,
      rowsAfter: matching(after, host.id, words).length,
      inTheConversationAfter: inConversation(after, host.id, words).length,
    };
    record(join(host.dir, "left-by-the-conversation.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    assert(
      isRead,
      `A message was saved as handled, and no request after the restart held it: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(words);
  }
}

''' + t[end:]

start = t.index("/** Cards of one conversation wait and a side question of it still runs while the person opens another conversation. */")
end = t.index("function onlyInATerminal(")
t = t[:start] + '''/** The state of each saved card in its own conversation, before the person leaves it. */
async function waits(
  { model }: Scenarios,
  own: Host,
  cards: readonly { readonly words: string; readonly delivery: Json }[]
): Promise<Json[]> {
  const records = hostRecords(await own.stored("records"));
  const raw = await own.stored("transcript");
  return cards.map(({ words, delivery }) => {
    const { event_id: eventId } = JSON.parse(delivery.data) as Json;
    return {
      words,
      isCompleted: records.some(
        ({ kind, payload }) => kind === "completion" && payload.identity.eventId === eventId
      ),
      isRead: model.requests.some((request) => reads(request, words)),
      rows: matching(raw, own.id, words).length,
    };
  });
}

/**
 * Cards of one conversation wait and a side question of it still runs while the person opens another conversation.
 * `at-its-start`: another process saved two cards, which start a turn at the resume. The project's hook keeps that turn
 * from its request, and the person presses Esc, so the cards wait for the person's next input.
 */
async function besideASideQuestion(
  scenarios: Scenarios,
  dir: string,
  when: "in-the-call" | "at-its-start"
): Promise<void> {
  const { model, relay } = scenarios;
  const other = scenarios.host(join(dir, when), true);
  other.pluginData = PLUGIN_DIR_DATA;
  addSlowHook(other, model.url);
  await other.start();
  await handled(scenarios, other, "of-the-other-conversation");
  const own = await sessionAfterClear(scenarios, other);
  const mark = randomUUID();
  const isAtItsStart = when === "at-its-start";
  const cards = await tenInACall(
    scenarios,
    { by: other, at: own },
    isAtItsStart ? `-HOOK-WAIT:${mark}` : ""
  );
  const question = tag("a-side-question");
  const save = async (label: string): Promise<void> => {
    await other.capture(label);
    for (const name of ["transcript", "records"] as const)
      writeFileSync(join(other.dir, `${label}-own-${name}.jsonl`), await own.stored(name), {
        mode: 0o600,
      });
  };
  try {
    if (isAtItsStart) {
      await other.kill();
      cards.release();
      model.holdShell(mark);
      await other.start(true);
      await other.prompt(`/resume ${own.id}`);
      await orRefuse(
        "No UserPromptSubmit hook ran for the saved cards after the /resume",
        () => model.ran(mark) > 0
      );
    }
    model.hold(question);
    await relay.offers(own.id, "btw");
    const { id: questionId } = await relay.person(own.id, question, "btw");
    const isAsked = ({ input }: Json): boolean => lastWords({ input }).includes(question);
    await until("the side question to reach the model", () =>
      model.requests.some(isAsked) ? true : undefined
    );
    await save("both-wait");
    await other.escapeTurn();
    model.release(mark);
    cards.release();
    await Bun.sleep(SETTLE_MS);
    await emptyComposer(other);
    await save("before-the-switch");
    const waiting = await waits(scenarios, own, cards.saved);
    const isAnswered = (await relay.repliesTo(questionId)).length > 0;
    record(join(other.dir, "beside-a-side-question.jsonl"), {
      at: Date.now(),
      when,
      waiting,
      isAnswered,
    });
    if (isAnswered)
      throw new Refusal("The side question was answered before the person left the conversation");
    if (!waiting.some(({ isCompleted, isRead }) => !isCompleted && !isRead))
      throw new Refusal(
        `No saved card waited when the person left the conversation: ${JSON.stringify(waiting)}`
      );
    const since = model.requests.length;
    const open = async (at: Host): Promise<string> => {
      await other.prompt(`/resume ${at.id}`);
      const typed = tag("typed-after-the-resume");
      await other.prompt(typed);
      await scenarios.shown(at, typed);
      return typed;
    };
    const typed = await open(other);
    const strays = async (): Promise<string[]> => {
      const raw = await other.stored("transcript");
      return cards.all
        .map(({ words }) => words)
        .filter(
          (words) =>
            matching(raw, other.id, words).length > 0 ||
            model.requests.some((request) => holds(request, words) && holds(request, typed))
        );
    };
    await Bun.sleep(5 * QUIET_MS);
    const whileItRan = await strays();
    await save("in-the-other-conversation");
    model.release(question);
    await Bun.sleep(5 * QUIET_MS);
    const afterIt = await strays();
    await save("after-the-side-question");
    const answers = (await relay.repliesTo(questionId)).length;
    await open(own);
    const isRead = (words: string): boolean =>
      model.requests.slice(since).some((request) => reads(request, words) && !holds(request, typed));
    await soon(() => cards.all.every(({ words }) => isRead(words)), 150_000);
    const unread = cards.all.map(({ words }) => words).filter((words) => !isRead(words));
    const seen = { when, whileItRan, afterIt, unread, answers };
    record(join(other.dir, "beside-a-side-question.jsonl"), { at: Date.now(), ...seen });
    await save("back");
    assert.deepEqual(
      [...whileItRan, ...afterIt],
      [],
      `Cards of one conversation showed in another: ${JSON.stringify(seen)}`
    );
    assert.deepEqual(
      unread,
      [],
      `Cards did not come back in their own conversation: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(question);
    model.release(mark);
    cards.release();
  }
}

''' + t[end:]

start = t.index("export async function claudeLeftByTheConversation(")
end = t.index("export async function claudeCardsBesideASideQuestion(")
t = t[:start] + '''export async function claudeLeftByTheConversation(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => leftBehind(scenarios, dir, from)),
    1
  );
}

''' + t[end:]
n9[LB + f] = t

f = "host-records-claude-saved-cards.ts"
t = g(f)
t = one(t, '''export async function tenInACall(scenarios: Scenarios, { by, at }: Terminal): Promise<InACall> {''', '''export async function tenInACall(
  scenarios: Scenarios,
  { by, at }: Terminal,
  suffix = ""
): Promise<InACall> {''')
t = one(t, '''    const words = tag(`in-one-call-${n}`);
''', '''    const words = `${tag(`in-one-call-${n}`)}${suffix}`;
''')
n9[LB + f] = t

f = "host-records-model.ts"
t = g(f)
t = one(t, '''  readonly requests: Json[] = [];
''', '''  /** Whether the summary of a compaction names each marked text that the conversation held, as a real one would. */
  namesInItsSummary = false;
  readonly requests: Json[] = [];
''')
t = one(t, '''        const reply =
          side === undefined ? "HOST-RECORDS-MODEL-ACK" : `HOST-RECORDS-SIDE-ANSWER-${side}`;
''', '''        const named =
          this.namesInItsSummary && words.includes(COMPACTING)
            ? new Set(JSON.stringify(messages).match(MARKED) ?? [])
            : [];
        const reply =
          side === undefined
            ? ["HOST-RECORDS-MODEL-ACK", ...named].join(" ")
            : `HOST-RECORDS-SIDE-ANSWER-${side}`;
''')
t = one(t, '''const WINDOW_TOKENS = 180_000;
''', '''const WINDOW_TOKENS = 180_000;
const MARKED = /HOST-RECORDS-[a-z0-9-]*?[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/g;
''')
n9[LB + f] = t

f = "host-records-runtime.ts"
t = g(f)
t = one(t, '''  if (failures.length === 1) throw failures[0];
''', '''  if (failures.length === 1) throw failures[0];
  const refusals = failures.filter((failure): failure is Refusal => failure instanceof Refusal);
  if (refusals.length > 1 && refusals.length === failures.length)
    throw new Refusal(refusals.map(({ message }) => message).join(" ## "));
''')
n9[LB + f] = t
print(sorted(k.split("/")[-1] for k in n9))
print([line for line in n9[LB + "host-records-runtime.ts"].splitlines() if "class Refusal" in line or "function hostRecords" in line])
