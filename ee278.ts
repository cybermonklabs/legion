import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { appendFileSync, cpSync, existsSync, mkdtempSync, readdirSync, readFileSync, readlinkSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { inConversation } from "./host-records-claude-cut-off";
import { follow, handled, interests, restart, tag } from "./host-records-claude-handled";
import { askToEnd, confirmedAfterMs, listed, topicOf } from "./host-records-unsubscribe";
import { tenInACall } from "./host-records-claude-saved-cards";
import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import { inspect, owned, type ProcessInfo, signal } from "./host-records-codex-process";
import { openDispatchGate } from "./host-records-dispatch-gate";
import type { Host } from "./host-records-host";
import { COMPACTING } from "./host-records-model";
import {
  cleanEnvironment,
  eligible,
  heldNotes,
  hostRecords,
  type Json,
  jsonl,
  matching,
  quotesNotes,
  Refusal,
  record,
  rowText,
  sideBySide,
  text,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { addSecondPlugin } from "./host-records-second-plugin";

const QUIET_MS = 8_000;
const CARD_AFTER_MS = 65_000;
const SETTLE_MS = 3_000;
/** Two messages this close together come while the plugin still waits for the turn of the first. */
const BETWEEN_TWO_MS = 500;
/** The request reaches the stand-in in one process, and the answer reaches the relay from another. */
const SAME_MOMENT_MS = 1_000;
const MOST_ROWS = 2;
/** A model that thinks first: its request stands open this long without one piece of an answer. */
const THINKS_MS = 10_000;
/** The spec's limit from the storage of a message to its receipt. */
const RECEIPT_MS = 2_000;
/** Longer than two of the plugin's longest waits between two tries of a message that it still owes. */
const FAILS_MS = 75_000;
/** How long a resumed session without a prompt gets to bring a message by itself. */
const COMES_BY_ITSELF_MS = 30_000;
/** Envoy sends a message again that the host gave back. */
const COMES_AGAIN_MS = 120_000;
/** Two terminals of one session register in turn. Until the one with a plugin is the last, Dispatch refuses a person's message: 180 s were seen. */
const BOTH_REGISTER_MS = 240_000;
/** The turn of the message itself, and one more that the plugin may start for it. */
const MOST_FAILED_TURNS = 2;
/** Claude Code sends the request of one turn two times after a 529 and four times after a 400. */
const MOST_TRIES = 4;
const SENDERS = ["agent", "person"] as const;

type Sender = (typeof SENDERS)[number];
type Window = "hook" | "compaction";

interface Sent {
  readonly words: string;
  readonly delivery: Json;
  readonly messageId?: string;
}

const lastWords = ({ input }: Json): string =>
  text((input.messages as Json[]).findLast(({ role }) => role === "user")?.content);
const isCompaction = (request: Json): boolean => lastWords(request).includes(COMPACTING);
/** A request without tools only asks for the conversation's title. */
const isTurn = (request: Json): boolean =>
  (request.input.tools ?? []).length > 0 || isCompaction(request);
/** A person's handled messages, which the plugin quotes after a resume and a compaction. The agent may not act on them. */
const REMINDER = /\[Dispatch: what people wrote to this session.*?<\/system-reminder>/gs;
const holds = (request: Json, words: string): boolean =>
  isTurn(request) &&
  JSON.stringify(request.input.messages).replaceAll(REMINDER, "").includes(words);
/** Whether the agent itself gets the words, and not only the request for a summary of its conversation. */
const reads = (request: Json, words: string): boolean =>
  holds(request, words) && !isCompaction(request);

const unspaced = (value: string): string => value.replaceAll(/\s/g, "");
const isBusy = async (host: Host): Promise<boolean> =>
  (await host.file("output")).includes("esc to interrupt");

async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(250))
    if (await read()) return true;
  return read();
}

async function orRefuse(what: string, read: () => boolean | Promise<boolean>): Promise<void> {
  if (!(await soon(read, 90_000))) throw new Refusal(what);
}

/** The project's own `UserPromptSubmit` hook, which waits while the model stand-in holds the mark that a prompt names. */
function addSlowHook(host: Host, url: string): void {
  const command = `mark=$(grep -oE 'HOOK-WAIT:[0-9a-f-]{36}' | head -n 1 | cut -d: -f2); if [ -n "$mark" ]; then curl -fsS ${url}/shell/$mark >/dev/null; fi; exit 0`;
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: { UserPromptSubmit: [{ hooks: [{ type: "command", command, timeout: 600 }] }] },
  });
}

async function send(
  { relay }: Scenarios,
  host: Host,
  from: Sender,
  words: string
): Promise<Sent> {
  if (from === "agent") {
    await relay.publish(host.id, words);
    return { words, delivery: await relay.delivery(host.id, words) };
  }
  const { id } = await relay.person(host.id, words, "steer");
  return { words, delivery: await relay.delivery(host.id, words), messageId: id };
}

/** One message that is handled and answered, in a session that is idle after it. `name` is part of its words. */
async function answered(scenarios: Scenarios, host: Host, name: string): Promise<void> {
  const { words } = await handled(scenarios, host, name);
  await until("the answer to stand in the conversation, and the session to be idle", async () => {
    const rows = jsonl(await host.stored("transcript"));
    const asked = rows.findIndex((row) => JSON.stringify(row).includes(words));
    const isAnswered = rows.slice(asked + 1).some(({ type }) => type === "assistant");
    return asked >= 0 && isAnswered && !(await isBusy(host)) ? true : undefined;
  });
}

/** Claude Code puts the words of a turn that it takes back into the composer, where the next prompt would send them. */
async function emptyComposer(host: Host): Promise<boolean> {
  const screen = await host.file("output");
  const composer = unspaced(screen.slice(Math.max(0, screen.lastIndexOf("\u276f"))));
  if (!composer.includes("HOST-RECORDS-") || (await isBusy(host))) return false;
  await host.press("C-c");
  await Bun.sleep(SETTLE_MS);
  return true;
}

async function goOn({ model }: Scenarios, host: Host, name: string): Promise<string> {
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

/** When the relay first got `done` for a copy of the message. */
function doneAt({ relay }: Scenarios, host: Host, words: string): number | undefined {
  return relay.deliveries
    .filter(({ session, data }) => session === host.id && data.includes(words))
    .flatMap((copy) => relay.answers(copy))
    .filter(({ data }) => data === "done")
    .map(({ at }): number => at)
    .sort((a, b) => a - b)[0];
}

/** The composer still held the message, so the person's own prompt carried it. */
function refuseIfCarried(raw: string, host: Host, words: string, typed: string): void {
  if (matching(raw, host.id, typed).some((row) => JSON.stringify(row).includes(words)))
    throw new Refusal("The next prompt held the message's words, so it says nothing of the message");
}

/** The turn that a message starts ends by Esc before its first request to the model. */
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
    const didTheEscEndIt = await soon(async () => !(await isBusy(host)), SETTLE_MS);
    await Bun.sleep(SETTLE_MS);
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
    const readAt: number | undefined = model.requests.find((each) => reads(each, words))?.at;
    const doneAt: number | undefined = relay.deliveries
      .filter(({ session, data }) => session === host.id && data.includes(words))
      .flatMap((copy) => relay.answers(copy))
      .filter(({ data }) => data === "done")
      .map(({ at }): number => at)
      .sort((a, b) => a - b)[0];
    const seen = {
      from,
      window,
      readAt,
      doneAt,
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
      !wasDone &&
        (told.length > 0 ||
          doneAt === undefined ||
          (readAt !== undefined && readAt <= doneAt + SAME_MOMENT_MS)),
      `The message counted as handled before a request carried it: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(held);
    model.namesInItsSummary = false;
  }
}

/** What the transcript says of the message: whether it stands in the conversation, and what the newest rows are. */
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
    .split("\u276f")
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

/**
 * What carries the message when the turn ends: a turn that it started, a prompt that a person typed, or nothing yet.
 * Or a typed prompt whose turn compacts while the message comes: at its start, or once the model refused it as too long.
 */
type Carrier =
  | "own-turn"
  | "typed-prompt"
  | "typed-and-compacts"
  | "typed-and-overflows"
  | "compaction";
type Next = "types-on" | "copy-comes" | "dies" | "dies-while-it-thinks" | "clears";

interface Silent extends Sent {
  /** The request that the model does not answer. */
  readonly request: Json;
  /** The words by which the stand-in holds that request. */
  readonly held: string;
  /** Whether the model gets the message in that request. */
  readonly carries: boolean;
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
    const request = await until("the message's request", carried);
    return { ...sent, held: words, request, carries: true };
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
    return { ...sent, held: COMPACTING, request: compaction()!, carries: false };
  }
  if (carrier === "typed-and-compacts" || carrier === "typed-and-overflows") {
    const typed = tag("typed-second");
    const asked = model.requests.length;
    model.holdSilently(COMPACTING);
    if (carrier === "typed-and-overflows") model.overflows.add(typed);
    await host.prompt(typed);
    await orRefuse("The typed prompt did not start with a compaction", () =>
      model.requests.slice(asked).some(isCompaction)
    );
    model.fillsTheWindow.delete(before);
    model.overflows.delete(typed);
    const wasRefused = model.requests.slice(asked).some((each) => reads(each, typed));
    if (wasRefused !== (carrier === "typed-and-overflows"))
      throw new Refusal("The compaction came at another moment of the typed prompt's turn");
    const since = model.requests.length;
    const sent = await send(scenarios, host, from, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-compaction");
    if (carried() !== undefined)
      throw new Refusal("The message was in a request before the compaction was over");
    model.holdSilently(typed);
    model.holdSilently(words);
    model.release(COMPACTING);
    const next = (): Json | undefined =>
      model.requests.slice(since).find((each) => reads(each, typed) || reads(each, words));
    await orRefuse("No request followed the compaction", () => next() !== undefined);
    const request = next()!;
    if (!readsItself(request, typed))
      throw new Refusal("The request after the compaction does not hold the typed prompt");
    return { ...sent, held: typed, request, carries: readsItself(request, words) };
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
  return { ...sent, held: second, request, carries: true };
}

/** What the stand-in answers names each marked text after a compaction. The message itself stands outside of that. */
const ANSWERS = /HOST-RECORDS-MODEL-ACK(?: HOST-RECORDS-[a-z0-9-]+)+/g;
const readsItself = (request: Json, words: string): boolean =>
  reads(request, words) &&
  JSON.stringify(request.input.messages)
    .replaceAll(REMINDER, "")
    .replaceAll(ANSWERS, "")
    .includes(words);

/** How many times the fullest of the requests holds the message itself, without the prompt that quotes an unread note. */
const mostInOneRequest = (requests: readonly Json[], words: string): number =>
  Math.max(
    0,
    ...requests.filter(isTurn).map(
      ({ input }) =>
        (input.messages as Json[])
          .flatMap(({ content }) =>
            typeof content === "string" ? [content] : content.map((part: Json) => text([part]))
          )
          .map((each) => each.replaceAll(REMINDER, "").replaceAll(ANSWERS, ""))
          .filter((each) => each.includes(words) && !quotesNotes(each)).length
    )
  );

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
  model.namesInItsSummary = carrier !== "own-turn" && carrier !== "typed-prompt";
  if (carrier === "compaction" || carrier === "typed-and-compacts") model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);
  const marks: string[] = [];
  try {
    const silent = await whileTheModelIsSilent(scenarios, host, from, carrier, before);
    const { words, delivery, messageId, request, held, carries } = silent;
    marks.push(held, words);
    const answer = (): void => {
      for (const mark of marks) model.release(mark);
    };
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const beforeTheEnd = standingOf(await host.stored("transcript"), host, words);
    let since = model.requests.length;
    // With "compaction" the window stays full after the Esc, so the next prompt compacts again and takes the message in.
    const isIn = carrier === "compaction" ? reads : readsItself;
    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => isIn(each, words));
    const isRead = (): boolean => firstRead() !== undefined;
    let wasTakenBack: boolean | undefined;
    const endsAt = Date.now();
    if (next === "dies-while-it-thinks") {
      await host.kill();
      answer();
    } else {
      await host.press("Escape");
      await Bun.sleep(2 * SETTLE_MS);
      answer();
      await host.capture("after-the-esc");
      wasTakenBack = await composerHolds(host, held);
    }
    const hasEnded = next === "dies-while-it-thinks" || request.abortedAt !== undefined;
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
    let wasInComposerBeforeTheClear = false;
    // A start that finds the message's line in the conversation may count it before a request has carried it.
    let startsAgainAt: number | undefined;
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
      readIs("by itself after the Esc");
      wasInComposerBeforeTheClear = await composerHolds(host, words);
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
      startsAgainAt = Date.now();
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
    // A message that a request carried stays with the conversation in which its line stands, also after a `/clear`.
    let isInTheOldConversation = false;
    let inTheOldConversation: number | null = null;
    // Without a role, mail that never counted waits at Envoy for the old conversation, and shows when somebody returns to it.
    let waitedForTheReturn = false;
    if (next === "clears") {
      await at.kill();
      const asked = model.requests.length;
      startsAgainAt = Date.now();
      const doneBefore = doneAt(scenarios, host, words);
      await host.start(true);
      const old = await typedOn(scenarios, host, "back-in-the-old-conversation", words);
      inTheOldConversation = old.inTheConversation;
      isInTheOldConversation =
        old.isInTheSameRequest &&
        old.inTheConversation === 1 &&
        old.inTheFile === afterTheEnd.inTheFile;
      await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
      waitedForTheReturn =
        !carries &&
        doneBefore === undefined &&
        doneAt(scenarios, host, words) !== undefined &&
        model.requests.slice(asked).some((each) => holds(each, words));
      await host.capture("back-in-the-old-conversation");
    }
    const staysHandled = (carries && isInTheOldConversation) || waitedForTheReturn;
    const firstCarriedAt: number | undefined = model.requests.find((each) => reads(each, words))?.at;
    const seen = {
      from,
      carrier,
      next,
      hasEnded,
      carries,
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
      wasInComposerBeforeTheClear,
      beforeTheEnd,
      afterTheEnd,
      typed,
      after,
      afterTheRestart,
      isInTheLastRequest: last.isInTheSameRequest,
      isInTheOldConversation,
      inTheOldConversation,
      waitedForTheReturn,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      final,
    };
    record(join(host.dir, "ended-before-any-answer.jsonl"), { at: Date.now(), words, ...seen });
    if (!hasEnded)
      throw new Refusal(`Nothing ended the request of the silent model: ${JSON.stringify(seen)}`);
    if (carrier === "typed-prompt" && wasTakenBack !== true)
      throw new Refusal(`Claude Code did not take the typed prompt back: ${JSON.stringify(seen)}`);
    if (
      carrier !== "compaction" &&
      model.requests.slice(since).some((each) => isCompaction(each) && holds(each, words))
    )
      throw new Refusal(`A later compaction took the message in: ${JSON.stringify(seen)}`);
    if ((wasInComposerBeforeTheClear || (typed ?? after).wasInComposer) && read === undefined)
      throw new Refusal(
        `The composer held the message, and the driver emptied it: ${JSON.stringify(seen)}`
      );
    if ((typed ?? after).didThePromptCarryIt && !/by itself|clear/.test(seen.read))
      throw new Refusal(
        `The next prompt held the message's words, so it says nothing of the message: ${JSON.stringify(seen)}`
      );
    const wasTold = (toldInTime ?? seen.told).length > 0;
    assert(
      (read !== undefined && !isLostUntilARestart) || wasTold || staysHandled,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    // Above a later compaction the message no longer stands in the chain of rows, and the agent has it all the same.
    assert(
      final.inTheConversation === 1 ||
        (final.inTheConversation === 0 &&
          (last.isInTheSameRequest || wasTold || staysHandled || carrier === "compaction")),
      `The message shows ${final.inTheConversation} times, and not once: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1 && (inTheOldConversation ?? 0) <= 1,
      `One conversation shows the message more than once: ${JSON.stringify(seen)}`
    );
    // Claude Code keeps a person's message in its own queue while a turn compacts, and the turn's request leaves it there.
    if (!carries && from === "agent" && carrier !== "compaction" && beforeTheEnd.inTheFile === 0)
      throw new Refusal(`The message was not in the turn that ended: ${JSON.stringify(seen)}`);
    const firstDone = doneAt(scenarios, host, words);
    const wasFoundAtAStart =
      firstDone !== undefined &&
      startsAgainAt !== undefined &&
      firstDone >= startsAgainAt &&
      afterTheEnd.inTheConversation === 1;
    if (
      firstDone !== undefined &&
      !wasFoundAtAStart &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
      await assertOwedFirst(scenarios, host, silent);
  } finally {
    for (const mark of [...marks, COMPACTING]) model.release(mark);
    model.overflows.clear();
    model.fillsTheWindow.delete(before);
    model.namesInItsSummary = false;
  }
}

const serversOf = (host: Host): ProcessInfo[] =>
  owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`)).filter(({ argv }) =>
    argv.some((part) => part.endsWith("/envoy-channel.js"))
  );

/**
 * The plugin's server dies in a running session, and the person starts it again from `/mcp`.
 * The mod lives on, so it has to find the new server by its own tries. One message comes while no server runs.
 */
async function serverComesBack(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, "server-comes-back"), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const old = serversOf(host).map(({ pid }) => pid);
  if (old.length === 0) throw new Refusal("The session has no server to kill");
  const killedAt = Date.now();
  for (const pid of old) signal(pid, "SIGKILL");
  await until("the killed server to be gone", () =>
    serversOf(host).some(({ pid }) => old.includes(pid)) ? undefined : true
  );
  const meanwhile = tag("while-no-server-runs");
  await relay.publish(host.id, meanwhile);
  await Bun.sleep(SETTLE_MS);
  const cameByItself = serversOf(host).length > 0;
  await host.prompt("/mcp reconnect all");
  await orRefuse("Claude Code started no new server", () => serversOf(host).length > 0);
  const backAt = Date.now();
  await soon(() => doneAt(scenarios, host, meanwhile) !== undefined, 120_000);
  const doneMeanwhile = doneAt(scenarios, host, meanwhile);
  await host.capture("server-is-back");
  const afterwards: { from: Sender; words: string; doneAfterMs: number | null }[] = [];
  for (const from of SENDERS) {
    const { words } = await send(scenarios, host, from, tag(`after-it-from-${from}`));
    const sentAt = Date.now();
    await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
    const done = doneAt(scenarios, host, words);
    afterwards.push({ from, words, doneAfterMs: done === undefined ? null : done - sentAt });
    await Bun.sleep(SETTLE_MS);
  }
  await Bun.sleep(QUIET_MS);
  await host.capture("messages-after-it");
  const raw = await host.stored("transcript");
  const all = [meanwhile, ...afterwards.map(({ words }) => words)];
  const receipts = all.map((words) => {
    const carriedAt: number | undefined = model.requests.find((each) => readsItself(each, words))?.at;
    const firstDone = doneAt(scenarios, host, words);
    return {
      mostInOneRequest: mostInOneRequest(model.requests, words),
      doneAfterItsRequestMs:
        carriedAt === undefined || firstDone === undefined ? null : firstDone - carriedAt,
    };
  });
  const ofThePerson = afterwards.find(({ from }) => from === "person")!.words;
  const seen = {
    killed: old.length,
    cameByItself,
    backAfterMs: backAt - killedAt,
    meanwhileDoneMs: doneMeanwhile === undefined ? null : doneMeanwhile - killedAt,
    afterwards,
    receipts,
    isInThePersonsOwnWords: matching(raw, host.id, ofThePerson).every(
      (row) => !rowText(row).startsWith("envoy:\n")
    ),
    standing: all.map((words) => standingOf(raw, host, words).inTheConversation),
  };
  record(join(host.dir, "server-comes-back.jsonl"), { at: Date.now(), ...seen });
  if (cameByItself)
    throw new Refusal(`A server came back by itself: ${JSON.stringify(seen)}`);
  assert(
    receipts.every(({ mostInOneRequest: times }) => times === 1) &&
      seen.standing.every((times) => times === 1),
    `Not each message shows once after the server came back: ${JSON.stringify(seen)}`
  );
  assert(
    doneMeanwhile !== undefined && afterwards.every(({ doneAfterMs }) => doneAfterMs !== null),
    `A message never counted after the server came back: ${JSON.stringify(seen)}`
  );
  assert(
    receipts.every(
      ({ doneAfterItsRequestMs: after }) => after !== null && after >= -SAME_MOMENT_MS
    ),
    `A message counted before a request carried it: ${JSON.stringify(seen)}`
  );
  assert(
    seen.isInThePersonsOwnWords,
    `The person's message came as a card, so the mod did not find the new server: ${JSON.stringify(seen)}`
  );
}

/**
 * The model has answered in the turn, by a tool call that fills the window, and a message comes while the tool runs.
 * Claude Code compacts before the turn's next request. The compaction fails, or the person ends it, and no request held the message.
 */
async function endedInALaterCompaction(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  ends: "fails" | "by-esc",
  next: "types-on" | "dies"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `${ends}-${next}-${from}`), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const call = randomUUID();
  model.namesInItsSummary = true;
  model.fillsTheWindow.add(call);
  model.holdShell(call);
  if (ends === "fails") model.refusesCompactions = true;
  else model.holdSilently(COMPACTING);
  try {
    await host.prompt(`HOST-RECORDS-SHELL:${call}`);
    await until("the agent's tool call to run", () => (model.ran(call) > 0 ? true : undefined));
    const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
    const asked = model.requests.length;
    const later = (): Json[] => model.requests.slice(asked);
    const carried = (): Json | undefined => later().find((each) => reads(each, words));
    const sent = await send(scenarios, host, from, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-call");
    const inTheCall = standingOf(await host.stored("transcript"), host, words);
    model.fillsTheWindow.delete(call);
    model.release(call);
    await orRefuse("The turn did not compact before its next request", () =>
      later().some(isCompaction)
    );
    const compactedAt: number = later().find(isCompaction)!.at;
    if (carried() !== undefined)
      throw new Refusal("A request held the message before the turn compacted");
    if (ends === "by-esc") {
      await Bun.sleep(SETTLE_MS);
      await host.capture("compacts");
      await host.press("Escape");
      await Bun.sleep(2 * SETTLE_MS);
      model.release(COMPACTING);
    }
    await soon(async () => !(await isBusy(host)), 60_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("the-step-ended");
    const didTheTurnGoOn = carried() !== undefined;
    const doneInTheTurn = doneAt(scenarios, host, words);
    const atTheEnd = standingOf(await host.stored("transcript"), host, words);
    const compactions = later().filter(isCompaction).length;
    model.refusesCompactions = false;
    let startsAgainAt: number | undefined;
    if (next === "dies") {
      startsAgainAt = Date.now();
      await restart(host);
      await Bun.sleep(COMES_BY_ITSELF_MS);
    }
    const after = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(() => carried() !== undefined, 120_000);
    await soon(() => doneAt(scenarios, host, words) !== undefined, 60_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("went-on");
    const firstCarriedAt: number | undefined = carried()?.at;
    const firstDone = doneAt(scenarios, host, words);
    const told = sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId);
    const seen = {
      from,
      ends,
      next,
      compactions,
      didTheTurnGoOn,
      doneInTheTurnMs: doneInTheTurn === undefined ? null : doneInTheTurn - compactedAt,
      carriedMs: firstCarriedAt === undefined ? null : firstCarriedAt - compactedAt,
      doneMs: firstDone === undefined ? null : firstDone - compactedAt,
      mostInOneRequest: mostInOneRequest(later(), words),
      told,
      inTheCall,
      atTheEnd,
      after,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "ended-in-a-later-compaction.jsonl"), { at: Date.now(), words, ...seen });
    if (didTheTurnGoOn)
      throw new Refusal(`The turn went on after the compaction: ${JSON.stringify(seen)}`);
    if (after.didThePromptCarryIt)
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    assert(
      firstCarriedAt !== undefined || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1,
      `One request holds the message more than once: ${JSON.stringify(seen)}`
    );
    const wasFoundAtAStart =
      firstDone !== undefined &&
      startsAgainAt !== undefined &&
      firstDone >= startsAgainAt &&
      atTheEnd.inTheConversation === 1;
    if (
      firstDone !== undefined &&
      !wasFoundAtAStart &&
      (firstCarriedAt === undefined || firstDone < firstCarriedAt - SAME_MOMENT_MS)
    )
      await assertOwedFirst(scenarios, host, sent);
  } finally {
    model.refusesCompactions = false;
    model.fillsTheWindow.delete(call);
    model.release(call);
    model.release(COMPACTING);
    model.namesInItsSummary = false;
  }
}

/** How often one request holds the message, and how often in the plugin's prompt that quotes it. A summary's own mention is none. */
function copiesIn({ input }: Json, words: string): { lines: number; quotes: number } {
  const parts = (input.messages as Json[])
    .flatMap(({ content }) =>
      typeof content === "string" ? [content] : content.map((part: Json) => text([part]))
    )
    .map((each: string) => each.replaceAll(REMINDER, "").replaceAll(ANSWERS, ""));
  const count = (each: readonly string[]): number =>
    each.reduce((sum, part) => sum + part.split(words).length - 1, 0);
  return {
    lines: count(parts.filter((each: string) => !quotesNotes(each))),
    quotes: count(parts.filter(quotesNotes)),
  };
}

/**
 * An agent's card comes while the last request of a turn runs, and the turn ends by itself. The plugin's own turn quotes the card
 * and compacts: before its first request, or after the model refused that as too long. The model says nothing to the request that
 * follows, and the person presses Esc and types on. Each later request holds the card, and no more often than that one did.
 */
async function quotedThenCompacted(
  scenarios: Scenarios,
  dir: string,
  compacts: "at-the-start" | "after-a-refusal"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, compacts), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const first = tag("the-turn-before");
  const words = tag("of-another-agent");
  model.namesInItsSummary = true;
  if (compacts === "at-the-start") model.fillsTheWindow.add(first);
  else model.overflows.add(words);
  model.hold(first);
  model.holdSilently(COMPACTING);
  try {
    await host.prompt(first);
    await orRefuse("The first turn reached no request", () =>
      model.requests.some((each) => reads(each, first))
    );
    await Bun.sleep(SETTLE_MS);
    const asked = model.requests.length;
    const sent = await send(scenarios, host, "agent", words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-turn");
    model.release(first);
    const later = (): Json[] => model.requests.slice(asked).filter(isTurn);
    await orRefuse("No turn with a compaction followed", () => later().some(isCompaction));
    model.fillsTheWindow.delete(first);
    model.overflows.delete(words);
    const compacted = later().findIndex(isCompaction);
    const beforeIt = later()
      .slice(0, compacted + 1)
      .map((each) => ({ isCompaction: isCompaction(each), ...copiesIn(each, words) }));
    model.holdSilently(words);
    model.release(COMPACTING);
    const following = (): Json | undefined =>
      later()
        .slice(compacted + 1)
        .find((each) => !isCompaction(each));
    await orRefuse("No request followed the compaction", () => following() !== undefined);
    const request = following()!;
    const inTheRequest = copiesIn(request, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const doneBeforeTheEsc = doneAt(scenarios, host, words);
    const since = model.requests.length;
    await host.press("Escape");
    await Bun.sleep(2 * SETTLE_MS);
    model.release(words);
    await host.capture("after-the-esc");
    const hasEnded = request.abortedAt !== undefined;
    const afterTheEsc = standingOf(await host.stored("transcript"), host, words);
    await Bun.sleep(QUIET_MS);
    const cameByItself = model.requests.slice(since).some((each) => readsItself(each, words));
    const typed = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(() => model.requests.slice(since).some((each) => readsItself(each, words)), 120_000);
    await Bun.sleep(QUIET_MS);
    const untilTheNext = model.requests.length;
    const next = await typedOn(scenarios, host, "one-more-turn", words);
    await Bun.sleep(QUIET_MS);
    await host.capture("went-on");
    const untilTheRestart = model.requests.length;
    await restart(host);
    await typedOn(scenarios, host, "after-the-restart", words);
    await Bun.sleep(QUIET_MS);
    await host.capture("final");
    const didCompactAgain = model.requests.slice(since).some(isCompaction);
    const inRequests = (from: number, to?: number) =>
      model.requests
        .slice(from, to)
        .filter((each) => isTurn(each) && !isCompaction(each))
        .map((each) => copiesIn(each, words));
    const seen = {
      compacts,
      hasEnded,
      cameByItself,
      didCompactAgain,
      beforeIt,
      inTheRequest,
      doneBeforeTheEscMs: doneBeforeTheEsc === undefined ? null : doneBeforeTheEsc - request.at,
      afterTheEsc,
      afterTheTyped: inRequests(since, untilTheNext),
      afterTheNext: inRequests(untilTheNext, untilTheRestart),
      afterTheRestart: inRequests(untilTheRestart),
      typed,
      next,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(dir, "quoted-then-compacted.jsonl"), { at: Date.now(), words, ...seen });
    await host.kill();
    if (inTheRequest.lines + inTheRequest.quotes > 0 && !hasEnded)
      throw new Refusal(`The Esc did not end the silent request: ${JSON.stringify(seen)}`);
    const wasRefused = beforeIt.some((each) => !each.isCompaction && each.quotes === 1);
    if (wasRefused !== (compacts === "after-a-refusal"))
      throw new Refusal(`The compaction came at another moment: ${JSON.stringify(seen)}`);
    if ([typed, next].some((each) => each.didThePromptCarryIt))
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    const sum = ({ lines, quotes }: { lines: number; quotes: number }): number => lines + quotes;
    const all = [...seen.afterTheTyped, ...seen.afterTheNext, ...seen.afterTheRestart];
    // A card that the Esc took back may come again once. One that a request holds is not quoted or written again.
    let before = inTheRequest;
    for (const each of all) {
      assert(
        each.lines <= 1 && each.quotes <= 1 && (sum(before) === 0 || sum(each) <= sum(before)),
        `The agent has the card again after the Esc: ${JSON.stringify(seen)}`
      );
      before = each;
    }
    const isMissing =
      !seen.afterTheTyped.some((each) => sum(each) > 0) ||
      [...seen.afterTheNext, ...seen.afterTheRestart].some((each) => sum(each) === 0);
    if (isMissing && didCompactAgain)
      throw new Refusal(`A later compaction can have taken the card in: ${JSON.stringify(seen)}`);
    if (isMissing && [typed, next].some((each) => each.wasInComposer))
      throw new Refusal(`The driver emptied a composer with the message: ${JSON.stringify(seen)}`);
    assert(!isMissing, `The agent no longer has the card: ${JSON.stringify(seen)}`);
    if (
      inTheRequest.quotes !== 1 ||
      (compacts === "at-the-start" && beforeIt.some((each) => sum(each) > 0))
    )
      throw new Refusal(`The silent request is not the first that quotes: ${JSON.stringify(seen)}`);
    assert(
      doneAt(scenarios, host, words) !== undefined,
      `The card never counted as read: ${JSON.stringify(seen)}`
    );
    await assertOwedUnlessCarried(scenarios, host, sent, request.at);
  } finally {
    for (const mark of [first, words, COMPACTING]) model.release(mark);
    model.fillsTheWindow.delete(first);
    model.overflows.delete(words);
    model.namesInItsSummary = false;
  }
}

/** Fails where a message counted before a request carried it, and its text was not saved as owed first. */
async function assertOwedUnlessCarried(
  scenarios: Scenarios,
  host: Host,
  sent: Sent,
  carriedAt: number
): Promise<void> {
  const firstDone = doneAt(scenarios, host, sent.words);
  if (firstDone !== undefined && firstDone < carriedAt - SAME_MOMENT_MS)
    await assertOwedFirst(scenarios, host, sent);
}

/** The host waits 30 s for the mod's word on a message, and a real compaction often takes longer. */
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
    const carried = (): Json | undefined =>
      model.requests.find((each) => readsItself(each, words));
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
      seen.mostInOneRequest === 1,
      `No request holds the message itself exactly once: ${JSON.stringify(seen)}`
    );
    assert(
      doneInTheCompaction === undefined && firstDone >= firstCarriedAt - SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(COMPACTING);
    model.fillsTheWindow.delete(before);
    model.namesInItsSummary = false;
  }
}

/**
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
    // Every row that says the words to the agent. For a person's message, also a prompt of the plugin that quotes it.
    const rowsOf = async (): Promise<string[]> => [
      ...new Set(
        jsonl(await host.stored("transcript"))
          .filter(
            (row) =>
              rowText(row).includes(words) &&
              (eligible(row, host.id) || (from === "person" && quotesNotes(rowText(row))))
          )
          .map(({ uuid }) => uuid as string)
      ),
    ];
    const standing = await rowsOf();
    if (standing.length === 0) throw new Refusal("The message had no row before the Stop");
    const wasDone = relay.answered(host.id, words) !== undefined;
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while it compacts: ${error}`);
    });
    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    await Bun.sleep(SETTLE_MS);
    model.release(COMPACTING);
    const since = model.requests.length;
    const isRead = (): boolean =>
      model.requests
        .slice(since)
        .some((each) => readsItself(each, words) || (isCompaction(each) && holds(each, words)));
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    const doneAfterTheStopMs = (doneAt(scenarios, host, words) ?? Number.NaN) - stoppedAt;
    let read = isRead() ? "by itself after the Stop" : undefined;
    const readIs = (when: string): void => {
      if (read === undefined && isRead()) read = when;
    };
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await soon(isRead, 30_000);
    readIs("in or after the next turn");
    const isLostUntilARestart = read === undefined;
    const writtenAgain = (await rowsOf()).filter((uuid) => !standing.includes(uuid));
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
    const isNotKnown = toldBeforeTheRestart.length > 0;
    const writtenLater = (await rowsOf()).filter(
      (uuid) => !standing.includes(uuid) && !writtenAgain.includes(uuid)
    );
    const seen = {
      from,
      isCard,
      wasDone,
      doneAfterTheStopMs,
      stopped,
      standing,
      writtenAgain,
      writtenLater,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      isLostUntilARestart,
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
    if (next.didThePromptCarryIt || next.wasInComposer)
      throw new Refusal(`The composer or the next prompt held the message: ${JSON.stringify(seen)}`);
    assert.equal(stopped.outcome, "stopped", `The Stop ended no turn: ${JSON.stringify(seen)}`);
    assert.deepEqual(
      writtenLater,
      [],
      `A restart or a second copy wrote the message again: ${JSON.stringify(seen)}`
    );
    assert(
      writtenAgain.length <= 1 && seen.mostInOneRequest <= 1,
      `The message was written again where it still stood: ${JSON.stringify(seen)}`
    );
    if (from === "agent") {
      assert(!isLostUntilARestart, `Another agent's message was lost: ${JSON.stringify(seen)}`);
      return;
    }
    assert(
      isTakenBack || isNotKnown || !isLostUntilARestart,
      `The person's message was lost and the person was not told: ${JSON.stringify(seen)}`
    );
    assert(
      !isTakenBack || read === undefined,
      `The Stop took the person's message back, and the agent got it: ${JSON.stringify(seen)}`
    );
    // The row that stood at the Stop may stay in the conversation. "Not known" allows that, and no second row.
    if (isTakenBack || isNotKnown)
      assert.deepEqual(
        writtenAgain,
        [],
        `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
      );
  } finally {
    model.release(COMPACTING);
    model.fillsTheWindow.delete(before);
    model.namesInItsSummary = false;
    gate.close();
    unwatch();
  }
}

/** A person's message that a Stop has ended, while the plugin or Claude Code still holds something of it. */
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
 * Another plugin still checks a prompt when a person's message comes, and it checks that message too, beside the turn that the
 * prompt then starts. A Stop ends this turn. Claude Code answers for the message only after the Stop's deadline.
 */
async function droppedAfterAStop(
  scenarios: Scenarios,
  dir: string,
  startedBy: "a-typed-prompt" | "another-agent",
  answers: "before-the-next-prompt" | "in-the-next-turn"
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${startedBy}-${answers}`), true);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const first = tag("starts-the-turn");
  const nextTurn = tag("the-next-turn");
  const words = tag("of-a-person");
  model.hold(first);
  for (const each of [first, words]) model.keepsPrompts.add(each);
  const ofThePlugin = (kind: string, text: string): Json[] =>
    model.toldByThePlugin.filter((each) => each.kind === kind && each.text.includes(text));
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    if (startedBy === "a-typed-prompt") await host.prompt(first);
    else await relay.publish(host.id, first);
    await orRefuse("The second plugin did not check the first prompt", () =>
      ofThePlugin("kept", first).length > 0
    );
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const sent = await send(scenarios, host, "person", words);
    const isCheckedBesideIt = await soon(() => ofThePlugin("kept", words).length > 0, 15_000);
    model.keepsPrompts.delete(first);
    await orRefuse("The first prompt started no turn", () =>
      model.requests.some((each) => reads(each, first))
    );
    if (!isCheckedBesideIt)
      throw new Refusal("Claude Code checks the message only after the first prompt");
    await Bun.sleep(SETTLE_MS);
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop beside the check: ${error}`);
    });
    if (isRead() || (await rows()).length > 0)
      throw new Refusal("The agent had the message before the Stop");
    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    const stopAnsweredAfterMs = Date.now() - stoppedAt;
    model.release(first);
    const end = await endOf(scenarios, sent, stopped);
    await host.capture("after-the-stop");
    if (answers === "in-the-next-turn") {
      await emptyComposer(host);
      model.hold(nextTurn);
      await host.prompt(nextTurn);
      await orRefuse("No next turn began while the message was still checked", () =>
        model.requests.some((each) => reads(each, nextTurn))
      );
      await Bun.sleep(SETTLE_MS);
    }
    const letGoAt = Date.now();
    model.keepsPrompts.delete(words);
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
        startedBy,
        answers,
        stopAnsweredAfterMs,
        letGoAfterTheStopMs: letGoAt - stoppedAt,
        claudeCodeAnswered: ofThePlugin("prompt", words).map(({ at, drop, error }) => ({
          afterTheStopMs: at - stoppedAt,
          drop,
          error,
        })),
        lines: ofThePlugin("line", words).map(({ at }) => at - stoppedAt),
      }),
      missed: () =>
        ofThePlugin("prompt", words).some(({ at }) => at >= letGoAt)
          ? undefined
          : "Claude Code never answered for the prompt after the Stop",
    });
  } finally {
    for (const each of [first, nextTurn]) model.release(each);
    for (const each of [first, words]) model.keepsPrompts.delete(each);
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

/**
 * Another agent's card is being written during a turn, and another plugin takes its time with that line. A person's card waits
 * behind it, with its permission to be written. A Stop ends the turn, and only then does the first line come through.
 * The person's card is not written any more. The build tells when the host hands the card over, and when Claude Code comes to
 * write it and asks whether it may.
 */
async function waitsBehindALine(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay, rig, selection } = scenarios;
  const own = join(dir, "behind-a-line");
  const gate = await openDispatchGate(rig, selection.placement, own);
  const host = scenarios.host(own, true);
  host.reachDispatchBy(gate);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const busy = tag("a-long-answer");
  const ahead = tag("of-another-agent");
  const words = tag("of-a-person");
  model.hold(busy);
  model.keepsLines.add(ahead);
  const told = (kind: string, text: string): Json[] =>
    model.toldByThePlugin.filter((each) => each.kind === kind && each.text.includes(text));
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await host.prompt(busy);
    await orRefuse("The turn did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const from = jsonl(await host.file("events")).length;
    await send(scenarios, host, "agent", ahead);
    await orRefuse("The second plugin keeps no line of the other agent", () =>
      told("kept-line", ahead).length > 0
    );
    gate.become("unavailable");
    const sent = await send(scenarios, host, "person", words);
    const handOver = async (): Promise<Json | undefined> =>
      jsonl(await host.file("events"))
        .slice(from)
        .find(
          ({ operation, identity }) =>
            operation === "hand-over" && identity?.person?.id === sent.messageId
        );
    await orRefuse("The host handed no card of the message over", async () =>
      (await handOver()) !== undefined
    );
    gate.become("open");
    await Bun.sleep(SETTLE_MS);
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the card waits: ${error}`);
    });
    if (isRead() || told("line", words).length > 0 || (await rows()).length > 0)
      throw new Refusal("The card did not wait behind the other line");
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    const stoppedAt = Date.now();
    model.release(busy);
    const end = await endOf(scenarios, sent, stopped);
    await host.capture("after-the-stop");
    if (told("line", ahead).length > 0)
      throw new Refusal("The other line came through before the Stop had ended");
    model.keepsLines.delete(ahead);
    await orRefuse("The second plugin still keeps the other line", () =>
      told("line", ahead).length > 0
    );
    await Bun.sleep(QUIET_MS);
    await host.capture("the-first-line-is-through");
    const questions = jsonl(await host.file("events"))
      .slice(from)
      .filter(
        (event) =>
          event.operation === "before-write" && event.dispatchMessageId === sent.messageId
      );
    await staysAway(scenarios, "waits-behind-a-line.jsonl", end, {
      host,
      sent,
      asked,
      stopped,
      typed: busy,
      more: () => ({
        lines: [...told("kept-line", ahead), ...told("line", ahead), ...told("line", words)].map(
          ({ at, kind, text }) => ({
            afterTheStopMs: at - stoppedAt,
            kind,
            of: text.includes(words) ? "the person" : "the other agent",
          })
        ),
        questionsAfterTheStopMs: questions.map(({ at }) => at - stoppedAt),
      }),
      missed: () =>
        questions.length === 0
          ? "Claude Code never came to write the card, so it did not wait behind the other line"
          : undefined,
    });
    assert.equal(
      told("line", words).length,
      0,
      "The line of the person's message was written after the Stop"
    );
  } finally {
    model.release(busy);
    model.keepsLines.delete(ahead);
    gate.close();
    unwatch();
  }
}

/** The plugin gives a message back once the store has kept it for a minute. */
const STORE_IS_AWAY_MS = 70_000;

/**
 * A person presses Esc during a turn, and then resumes another conversation in the same terminal. The first message of a person
 * that comes there cannot be saved once, so its prompt does not run, and Envoy sends it again. It shows and starts its turn by itself: the
 * Esc was for the conversation before. The build tells when the host hands the message over, and refuses the save after that.
 * An agent's card cannot be shown here: Claude Code asks the model with it before that save.
 */
async function escapedBeforeASwitch(
  scenarios: Scenarios,
  dir: string,
  from: Sender
): Promise<void> {
  const { model } = scenarios;
  const own = join(dir, `escaped-${from}`);
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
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
    await orRefuse("The listener does not list the resumed session", async () =>
      (await fetch(`${scenarios.rig.listener}/v1/registry/${host.id}`)).ok
    );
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
    assert(
      await soon(async () => (await events("hand-over")).length > 0, 90_000),
      "The message was not handed over in the resumed session"
    );
    const savesBefore = (await events("append")).length;
    steer("append", "unavailable");
    await orRefuse("The host saved nothing after the hand-over", async () =>
      (await events("append")).length > savesBefore
    );
    await Bun.sleep(STORE_IS_AWAY_MS);
    if (isRead()) throw new Refusal("A request held the message although its save had failed");
    rmSync(control, { force: true });
    const canSaveAgainAt = Date.now();
    const copies = (): Json[] =>
      scenarios.relay.deliveries.filter(({ data }) => data.includes(words));
    await soon(() => isRead() || copies().length > 1, COMES_AGAIN_MS);
    const wentOnWithTheFirst = isRead() && copies().length < 2;
    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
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
      wentOnWithTheFirst,
      copiesAfterMs: copies().map(({ at }) => at - canSaveAgainAt),
      rows: await rows(),
      wasDone: doneAt(scenarios, host, words) !== undefined,
      messageId: sent.messageId ?? null,
    };
    await host.capture("final");
    record(join(dir, "escaped-before-a-switch.jsonl"), { at: Date.now(), words, ...seen });
    if (wentOnWithTheFirst)
      throw new Refusal(`The first copy went on, and Envoy sent no second one: ${JSON.stringify(seen)}`);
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

/**
 * An agent's card comes after an Esc, so the plugin holds it until the person types. The next prompt writes its line, and another
 * plugin refuses that until the turn has ended by itself. The card goes back to Envoy, comes again, and starts a turn, and nobody
 * types. A card that comes during a turn is no case: its refused line goes back at once.
 */
async function refusedUntilTheTurnEnds(scenarios: Scenarios, dir: string): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, "refused-after-an-esc"), true);
  addSecondPlugin(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const byEsc = tag("ended-by-esc");
  const busy = tag("a-long-answer");
  const words = tag("of-another-agent");
  model.refusesLines.add(words);
  for (const each of [byEsc, busy]) model.hold(each);
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await host.prompt(byEsc);
    await orRefuse("The first turn did not begin", () =>
      model.requests.some((each) => reads(each, byEsc))
    );
    await Bun.sleep(SETTLE_MS);
    await host.press("Escape");
    await orRefuse("The Esc ended no turn", async () => !(await isBusy(host)));
    await orRefuse("The Esc did not end the turn's request", () =>
      model.requests.some((each) => reads(each, byEsc) && each.abortedAt !== undefined)
    );
    model.release(byEsc);
    await emptyComposer(host);
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    await send(scenarios, host, "agent", words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("waits-after-the-esc");
    if (model.toldByThePlugin.some(({ kind, text: line }) => kind === "line" && line.includes(words)))
      throw new Refusal("The card's line came before the next prompt, so the plugin did not hold it");
    await host.prompt(busy);
    await orRefuse("The turn after the Esc did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    const lines = (): Json[] =>
      model.toldByThePlugin.filter(({ kind, text: line }) => kind === "line" && line.includes(words));
    await orRefuse("No line of the card came for the second plugin to refuse", () =>
      lines().some(({ isRefused }) => isRefused)
    );
    await Bun.sleep(SETTLE_MS);
    if (isRead()) throw new Refusal("A request held the card although its line was refused");
    model.release(busy);
    await orRefuse("The turn did not end", async () => !(await isBusy(host)));
    const endedAt = Date.now();
    model.refusesLines.delete(words);
    await orRefuse("The second plugin still refuses the line", () => model.isPluginReady());
    const allowedAt = Date.now();
    const copies = (): number[] =>
      scenarios.relay.deliveries
        .filter(({ data }) => data.includes(words))
        .map(({ at }): number => at);
    while (
      !isRead() &&
      Date.now() < Math.min(Math.max(allowedAt, ...copies()), allowedAt + 2 * COMES_AGAIN_MS) + COMES_AGAIN_MS
    )
      await Bun.sleep(250);
    const cameByItself = isRead();
    const readAt: number | undefined = model.requests
      .slice(asked)
      .find((each) => reads(each, words))?.at;
    await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    await host.capture("the-turn-ended");
    const requests = model.requests.slice(asked).filter((each) => reads(each, words)).length;
    if (cameByItself) await goOn(scenarios, host, "after-it-came-again");
    else await typedOn(scenarios, host, "the-session-goes-on", words);
    const cameWithTheNextPrompt = !cameByItself && (await soon(isRead, COMES_BY_ITSELF_MS));
    await Bun.sleep(QUIET_MS);
    const firstDone = doneAt(scenarios, host, words);
    const seen = {
      cameByItself,
      cameWithTheNextPrompt,
      readAfterTheTurnMs: readAt === undefined ? null : readAt - endedAt,
      doneAfterItsRequestMs:
        readAt === undefined || firstDone === undefined ? null : firstDone - readAt,
      requests,
      mostInOneRequest: mostInOneRequest(model.requests.slice(asked), words),
      copiesAfterTheTurnMs: copies().map((at) => at - endedAt),
      lines: lines().map(({ at, door, isRefused }) => ({
        afterTheTurnMs: at - endedAt,
        door,
        isRefused,
      })),
      rows: await rows(),
    };
    await host.capture("final");
    record(join(dir, "refused-until-the-turn-ends.jsonl"), { at: Date.now(), words, ...seen });
    assert(cameByItself || cameWithTheNextPrompt, `The card never came: ${JSON.stringify(seen)}`);
    assert(cameByItself, `The card waited until a person typed: ${JSON.stringify(seen)}`);
    assert(
      seen.rows.length === 1 &&
        requests === 1 &&
        seen.mostInOneRequest === 1 &&
        seen.doneAfterItsRequestMs !== null &&
        seen.doneAfterItsRequestMs >= -SAME_MOMENT_MS,
      `The card does not stand once, started a second turn, or counted as read too early: ${JSON.stringify(seen)}`
    );
    if (copies().filter((at) => at < readAt!).length < 2)
      throw new Refusal(`The card came without a second copy from Envoy: ${JSON.stringify(seen)}`);
  } finally {
    for (const each of [byEsc, busy]) model.release(each);
    model.refusesLines.delete(words);
  }
}

/**
 * A person's card comes during a turn, since Dispatch did not answer the host in time. A Stop begins just as the host hands it to
 * the plugin. The card is not written after the Stop, and the person reads that its outcome is not known.
 */
async function stoppedInTheHandOver(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay, rig, selection } = scenarios;
  const own = join(dir, "hand-over");
  const gate = await openDispatchGate(rig, selection.placement, own);
  const host = scenarios.host(own, true);
  host.reachDispatchBy(gate);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const busy = tag("a-long-answer");
  const words = tag("of-a-person");
  model.hold(busy);
  try {
    await host.prompt(busy);
    await orRefuse("The first turn did not begin", () =>
      model.requests.some((each) => reads(each, busy))
    );
    const asked = model.requests.length;
    const { isRead, rows } = shows(scenarios, host, words, asked);
    const from = jsonl(await host.file("events")).length;
    await host.control("hand-over", "hold");
    gate.become("unavailable");
    const sent = await send(scenarios, host, "person", words);
    const handOver = async (): Promise<Json | undefined> =>
      jsonl(await host.file("events"))
        .slice(from)
        .find(
          ({ operation, identity }) =>
            operation === "hand-over" && identity?.person?.id === sent.messageId
        );
    await orRefuse("The host handed no card of the message over", async () =>
      (await handOver()) !== undefined
    );
    gate.become("open");
    const isCard = (await handOver())?.identity?.person?.mode;
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop during the hand-over: ${error}`);
    });
    const isKeptBack = heldNotes(await host.stored("transcript")).some((each) =>
      each.includes(words)
    );
    if (isRead() || isKeptBack || (await rows()).length > 0)
      throw new Refusal("The card was written before the Stop");
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    model.release(busy);
    await host.capture("after-the-stop");
    await host.clearControl();
    const end = await endOf(scenarios, sent, stopped);
    await Bun.sleep(QUIET_MS);
    await host.capture("handed-over");
    await staysAway(scenarios, "stopped-in-the-hand-over.jsonl", end, {
      host,
      sent,
      asked,
      stopped,
      typed: busy,
      more: () => ({ mode: isCard ?? null }),
      missed: () => undefined,
    });
  } finally {
    model.release(busy);
    gate.close();
    unwatch();
  }
}

/**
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
      await Bun.sleep(BETWEEN_TWO_MS);
    }
    const rowsOf = (raw: string, words: string): Json[] =>
      jsonl(raw)
        .filter((row) => JSON.stringify(row).includes(words))
        .map(({ type, operation, attachment, uuid, parentUuid }) => ({
          type,
          operation,
          attachment: attachment?.type,
          uuid,
          parentUuid,
        }));
    const inTheHook = await host.stored("transcript");
    const rowsInTheHook = [typed, ...both].map((words) => rowsOf(inTheHook, words));
    const wasACard = matching(inTheHook, host.id, both[1]!).length > 0;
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
      rows: rowsOf(raw, words),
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
    const composer = await Promise.all(both.map((words) => composerHolds(host, words)));
    await emptyComposer(host);
    const inTheNewestOf = (after: string): boolean[] =>
      both.map((words) =>
        readsItself(model.requests.findLast((each) => reads(each, after))!, words)
      );
    const prompt = await goOn(scenarios, host, "the-session-goes-on");
    await soon(() => inTheNewestOf(prompt).every(Boolean), FAILS_MS);
    const wentOn = inTheNewestOf(prompt);
    await host.capture("went-on");
    for (const words of both)
      refuseIfCarried(await host.stored("transcript"), host, words, prompt);
    await restart(host);
    const last = await goOn(scenarios, host, "after-the-restart");
    await soon(() => inTheNewestOf(last).every(Boolean), FAILS_MS);
    const afterTheRestart = inTheNewestOf(last);
    const stored = await host.stored("transcript");
    const seen = {
      wasCutOff,
      wasTakenBack,
      wasACard,
      rowsInTheHook,
      beforeTheEsc,
      composer,
      wentOn,
      afterTheRestart,
      mostInOneRequest: both.map((words) => mostInOneRequest(model.requests, words)),
      final: both.map((words) => standingOf(stored, host, words)),
    };
    record(join(host.dir, "two-cards-in-the-hook.jsonl"), { at: Date.now(), both, ...seen });
    await host.capture("restarted");
    if (both.some((_, index) => composer[index] === true && afterTheRestart[index] !== true))
      throw new Refusal(`The driver took a message out of the composer: ${JSON.stringify(seen)}`);
    assert(
      wentOn.every(Boolean) && afterTheRestart.every(Boolean),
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

type InPlay = "during-the-compaction" | "own-turn-overflows" | "own-turn";

/**
 * In a Legion pane, a Stop ends a turn in which the model has said nothing. The message came while that turn compacted
 * after a refused request, or it started the turn itself. The agent gets it later, or its sender hears of it.
 */
async function stoppedInAPane(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  inPlay: InPlay
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${inPlay}-${from}`));
  const compacts = inPlay !== "own-turn";
  model.namesInItsSummary = compacts;
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const typed = tag("typed-second");
  const starts = inPlay === "during-the-compaction" ? typed : words;
  try {
    let since = model.requests.length;
    if (compacts) {
      model.overflows.add(starts);
      model.holdSilently(COMPACTING);
    } else model.holdSilently(words);
    let early: Sent | undefined;
    if (starts === typed) await host.prompt(typed);
    else early = await send(scenarios, host, from, words);
    if (compacts) {
      const asked = since;
      const compaction = await soon(() => model.requests.slice(asked).some(isCompaction), 90_000);
      if (!compaction) await host.capture("no-compaction");
      const wasRefused = model.requests.slice(asked).some((each) => reads(each, starts));
      if (!compaction || !wasRefused)
        throw new Refusal(
          `The turn did not compact after a refused request: ${JSON.stringify({ compaction, wasRefused })}`
        );
      model.overflows.delete(starts);
    }
    const sent = early ?? (await send(scenarios, host, from, words));
    let wasStillCompacting: boolean | undefined;
    if (compacts) {
      await Bun.sleep(SETTLE_MS);
      await host.capture("in-the-compaction");
      const compaction = model.requests.slice(since).findLast(isCompaction);
      wasStillCompacting =
        compaction?.abortedAt === undefined && model.requests.at(-1) === compaction;
      model.holdSilently(typed);
      model.holdSilently(words);
      since = model.requests.length;
      model.release(COMPACTING);
    }
    const first = since;
    const next = (): Json | undefined =>
      model.requests.slice(first).find((each) => reads(each, typed) || reads(each, words));
    await orRefuse("No request came for the model to be silent on", () => next() !== undefined);
    const request = next()!;
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const beforeTheStop = standingOf(await host.stored("transcript"), host, words);
    const wasDone = relay.answered(host.id, words) !== undefined;
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the model is silent: ${error}`);
    });
    const atTheStop = model.requests.length;
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    await Bun.sleep(SETTLE_MS);
    const wasCutOff = request.abortedAt !== undefined;
    for (const mark of [typed, words]) model.release(mark);
    const isRead = (): boolean =>
      model.requests.slice(atTheStop).some((each) => readsItself(each, words));
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    const afterTheStop = standingOf(await host.stored("transcript"), host, words);
    let read = isRead() ? "by itself after the Stop" : undefined;
    const prompt = await goOn(scenarios, host, "the-session-goes-on");
    await soon(isRead, 30_000);
    if (read === undefined && isRead()) read = "in or after the next turn";
    const nextRequest = model.requests.find((each) => reads(each, prompt))!;
    const isInTheNextRequest = readsItself(nextRequest, words);
    const isLostUntilARestart = read === undefined;
    const isNotKnown =
      sent.messageId !== undefined &&
      /not known/i.test(JSON.stringify(await relay.messageThread(sent.messageId)));
    const told = sent.messageId === undefined ? [] : await toldOf(scenarios, sent.messageId);
    await host.capture("went-on");
    const newestHolds = (after: string): boolean =>
      readsItself(model.requests.findLast((each) => reads(each, after))!, words);
    const isKept = newestHolds(prompt);
    await restart(host);
    const later = await goOn(scenarios, host, "after-the-restart");
    await soon(isRead, 30_000);
    if (read === undefined && isRead()) read = "after the resume";
    const isKeptAfterTheRestart = newestHolds(later);
    const tookItIn = model.requests
      .slice(atTheStop)
      .some((each) => isCompaction(each) && holds(each, words));
    const isTakenBack =
      sent.messageId !== undefined && stopped.withdrawn?.includes(sent.messageId) === true;
    const seen = {
      from,
      inPlay,
      carries: readsItself(request, words),
      holdsWhatStartedTheTurn: readsItself(request, starts),
      wasDone,
      stopped,
      wasCutOff,
      wasStillCompacting,
      isTakenBack,
      isNotKnown,
      told,
      read: read ?? "never",
      isInTheNextRequest,
      isKept,
      isKeptAfterTheRestart,
      isLostUntilARestart,
      isOnlyInTheSummary: reads(request, words) && !readsItself(request, words),
      tookItIn,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      beforeTheStop,
      afterTheStop,
      final: standingOf(await host.stored("transcript"), host, words),
    };
    record(join(host.dir, "stopped-in-a-pane.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("restarted");
    if (seen.isOnlyInTheSummary || tookItIn)
      throw new Refusal(`A summary holds the message, and not a row: ${JSON.stringify(seen)}`);
    assert(
      (isKept && isKeptAfterTheRestart) || isTakenBack || isNotKnown,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      !wasDone || seen.carries,
      `The message counted as handled, and no request held it: ${JSON.stringify(seen)}`
    );
    assert(
      !isTakenBack || read === undefined,
      `The Stop took the person's message back, and the agent got it: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1,
      `One request shows the message more than once: ${JSON.stringify(seen)}`
    );
    assert.equal(stopped.outcome, "stopped", `The Stop ended no turn: ${JSON.stringify(seen)}`);
    if (!wasCutOff || !seen.holdsWhatStartedTheTurn || wasStillCompacting === false)
      throw new Refusal(`The run did not reach the state that it names: ${JSON.stringify(seen)}`);
  } finally {
    for (const mark of [COMPACTING, typed, words]) model.release(mark);
    model.overflows.delete(starts);
    model.namesInItsSummary = false;
    unwatch();
  }
}

/** The menu line that Claude Code marks as chosen. The menu stands at the screen's end, below the conversation. */
async function chosen(host: Host): Promise<string> {
  const lines = (await host.file("output")).split("\n");
  return lines.findLast((line) => line.includes("\u276f")) ?? "";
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
  if (!isFound) {
    // The list can leave the message out. The newest prompt in it then stands before the message, or is the message.
    await host.capture("rewind-not-named");
    await host.press("Escape");
    await Bun.sleep(SETTLE_MS);
    await host.prompt("/rewind");
    await orRefuse("Claude Code opened no second list of prompts to go back to", async () =>
      (await host.file("output")).includes("(current)")
    );
    await host.press("Up");
    await Bun.sleep(500);
  }
  await host.capture("rewind-chosen");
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

/** The state of each saved card in its own conversation, before the person leaves it. */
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
 * from its request, and the person presses Esc, so the cards wait for the person's next input. Where Claude Code can run no
 * side question before the conversation's first request, the row keeps what the person was told and goes on without one.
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
    const isAsked = ({ input }: Json): boolean => lastWords({ input }).includes(question);
    const ask = async (): Promise<{ readonly id: string; readonly told: readonly string[] }> => {
      const { id } = await relay.person(own.id, question, "btw");
      const told = await until(
        "the side question to reach the model, or the person to be told that it did not",
        async () => {
          if (model.requests.some(isAsked)) return [];
          const { message } = await relay.messageThread(id);
          const words = [
            ...(message.deliveries as Json[]).flatMap(({ error }) => (error == null ? [] : [String(error)])),
            ...(await relay.repliesTo(id)),
          ];
          return words.length > 0 && !model.requests.some(isAsked) ? words : undefined;
        }
      );
      return { id, told };
    };
    // Claude Code forks no conversation while a prompt waits in a hook.
    const askedInTheTurn = isAtItsStart ? undefined : await ask();
    await save("both-wait");
    await other.escapeTurn();
    model.release(mark);
    cards.release();
    await Bun.sleep(SETTLE_MS);
    await emptyComposer(other);
    const { id: questionId, told } = askedInTheTurn ?? (await ask());
    const runs = told.length === 0;
    if (!runs && !isAtItsStart)
      throw new Refusal(`The side question did not run, and the person was told: ${JSON.stringify(told)}`);
    await save("before-the-switch");
    const waiting = await waits(scenarios, own, cards.saved);
    const isAnswered = runs && (await relay.repliesTo(questionId)).length > 0;
    record(join(other.dir, "beside-a-side-question.jsonl"), {
      at: Date.now(),
      when,
      waiting,
      isAnswered,
      told,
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
    if (runs && answers === 0)
      throw new Refusal(
        "The side question got no answer after the switch, so it did not keep the first conversation's records open"
      );
  } finally {
    model.release(question);
    model.release(mark);
    cards.release();
  }
}

/**
 * The request with a message went out, and the model says nothing for ten seconds. The message counts within the spec's limit.
 * Another message comes while that request runs, so the request does not hold it. It counts only with the next one.
 */
async function thinksFirst(scenarios: Scenarios, dir: string, from: Sender): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `thinks-first-${from}`), true);
  addSlowHook(host, model.url);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const mark = randomUUID();
  const later = `${tag("while-the-request-runs")}-HOOK-WAIT:${mark}`;
  model.holdShell(mark);
  model.holdSilently(words);
  try {
    const first = await send(scenarios, host, from, words);
    const storedAt = Date.parse([first.delivery.headers["Envoy-Stored-At"]].flat()[0]);
    const request = await until("the request with the message", () =>
      model.requests.find((each) => reads(each, words))
    );
    await soon(() => doneAt(scenarios, host, words) !== undefined, RECEIPT_MS);
    const { delivery } = await send(scenarios, host, from, later);
    await Bun.sleep(THINKS_MS);
    await host.capture("while-the-model-thinks");
    const done = doneAt(scenarios, host, words);
    const seen = {
      from,
      doneAfterStorageMs: done === undefined ? null : done - storedAt,
      doneAfterRequestMs: done === undefined ? null : done - request.at,
      wasLaterDoneWhileItThinks: doneAt(scenarios, host, later) !== undefined,
      wasLaterRead: model.requests.some((each) => reads(each, later)),
    };
    record(join(host.dir, "thinks-first.jsonl"), { at: Date.now(), words, later, ...seen });
    if (seen.wasLaterRead)
      throw new Refusal(`The first request did not stand open: ${JSON.stringify(seen)}`);
    assert(
      seen.doneAfterStorageMs !== null && seen.doneAfterStorageMs <= RECEIPT_MS,
      `The model thinks, and the message of the running request does not count within ${RECEIPT_MS} ms: ${JSON.stringify(seen)}`
    );
    assert(
      seen.doneAfterRequestMs! >= -SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
    );
    assert(
      !seen.wasLaterDoneWhileItThinks,
      `A message that came after the request began counted with that request: ${JSON.stringify(seen)}`
    );
    await scenarios.committed(host, first.delivery);
    model.release(words);
    // The hook holds a prompt that names its mark. A card's own words are not in the prompt that points at it.
    const wasInTheHook = await soon(() => model.ran(mark) > 0, QUIET_MS);
    const wasDoneInTheHook = wasInTheHook && doneAt(scenarios, host, later) !== undefined;
    model.release(mark);
    const next = await until("the request with the later message", () =>
      model.requests.find((each) => reads(each, later))
    );
    await relay.done(delivery);
    const laterDoneAfterMs = doneAt(scenarios, host, later)! - next.at;
    record(join(host.dir, "thinks-first.jsonl"), {
      at: Date.now(),
      later,
      laterDoneAfterMs,
      wasInTheHook,
      wasDoneInTheHook,
    });
    assert(!wasDoneInTheHook, `${later} counted at the end of a request that did not hold it`);
    assert(
      laterDoneAfterMs >= -SAME_MOMENT_MS && laterDoneAfterMs <= RECEIPT_MS,
      `The later message counted ${laterDoneAfterMs} ms after the request that carried it`
    );
    await host.capture("answered");
    const rowsOf = async (each: string): Promise<number> =>
      inConversation(await host.stored("transcript"), host.id, each).length;
    for (const each of [words, later])
      await until(`${each} to show in the conversation`, async () =>
        (await rowsOf(each)) > 0 ? true : undefined
      );
    await restart(host);
    for (const copy of [first.delivery, delivery]) await relay.done(await relay.redeliver(copy));
    await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    for (const each of [words, later])
      assert.equal(await rowsOf(each), 1, `${each} shows not once after a kill and a second copy`);
  } finally {
    model.release(mark);
    model.release(words);
  }
}

/** The tries of one turn of Claude Code to compact a full window before it gives up. */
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
    if (!(await soon(async () => (await failures()).length > 0, 60_000))) {
      if (later().some((each) => holds(each, words)))
        throw new Refusal("A request held the message, and no turn failed");
      assert.fail(`The message of ${from} started no turn`);
    }
    if (when !== "once") await Bun.sleep(FAILS_MS);
    await host.capture("while-it-fails");
    const failed = await failures();
    const compactions = later().filter(isCompaction);
    const isOwnTurnFirst = compactions[0] !== undefined && !holds(compactions[0], words);
    const failedTurns = failed.length - (isOwnTurnFirst ? 1 : 0);
    const wentOn = when !== "once" && later().some((each) => isTurn(each) && !isCompaction(each));
    const doneWhileItFails = when !== "once" && doneAt(scenarios, host, words) !== undefined;
    const standing = standingOf(await host.stored("transcript"), host, words);
    if (when !== "once") model.refusesCompactions = false;
    const worksAgainAt = Date.now();
    const cameByItself = await soon(isRead, when === "once" ? COMES_AGAIN_MS : COMES_BY_ITSELF_MS);
    const typed = cameByItself
      ? undefined
      : await typedOn(scenarios, host, "a-summary-works-again", words);
    const cameWithTheNextPrompt = !cameByItself && (await soon(isRead, 60_000));
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    const allFailed = (await failures()).length;
    const readAt: number | undefined = later().find((each) => reads(each, words))?.at;
    const firstDone = doneAt(scenarios, host, words);
    const seen = {
      from,
      when,
      failedTurns,
      isOwnTurnFirst,
      failedAt: failed.map(({ timestamp }) => timestamp).slice(0, 20),
      allFailed,
      compactions: compactions.length,
      readsItself: later().filter((each) => readsItself(each, words)).length,
      readMs: readAt === undefined ? null : readAt - worksAgainAt,
      doneAfterReadMs:
        readAt === undefined || firstDone === undefined ? null : firstDone - readAt,
      typed: typed ?? null,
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
    assert(
      failedTurns <= MOST_FAILED_TURNS &&
        compactions.length <= (MOST_FAILED_TURNS + 1) * TRIES_OF_A_TURN,
      `The same message started turn after turn while each turn failed: ${JSON.stringify(seen)}`
    );
    if (when === "once" && allFailed > 1)
      throw new Refusal(`More than one turn failed: ${JSON.stringify(seen)}`);
    if (wentOn)
      throw new Refusal(`A turn went on without a summary: ${JSON.stringify(seen)}`);
    if (typed?.didThePromptCarryIt || typed?.wasInComposer)
      throw new Refusal(`The composer held the message's words: ${JSON.stringify(seen)}`);
    assert(
      when !== "once" || cameByItself,
      `After one failed turn the message waited for the person: ${JSON.stringify(seen)}`
    );
    assert(
      (cameByItself || cameWithTheNextPrompt) && isDone && !doneWhileItFails,
      `The agent did not get the message, or it counted before that: ${JSON.stringify(seen)}`
    );
    assert(
      firstDone! >= readAt! - SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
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

/** The plugin waits ten minutes for the answer of a side question. */
const QUESTION_LIMIT_MS = 10 * 60_000;
const QUESTION_WAITS_MS = QUESTION_LIMIT_MS + 60_000;

/**
 * A person asks a side question that gets no answer: before the session's first answer, or from a model that stays silent.
 * The person reads once that it did not run or got no answer, and why. A later question is answered.
 */
async function sideQuestionUnanswered(
  scenarios: Scenarios,
  dir: string,
  why: "too-early" | "a-silent-model"
): Promise<string> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `question-${why}`), true);
  const mark = randomUUID();
  const side = (mark: string): string => `HOST-RECORDS-SIDE:${mark}`;
  await host.start(false, rig.plugin, why === "a-silent-model");
  try {
    if (why === "a-silent-model") {
      await answered(scenarios, host, `before-it-${randomUUID()}`);
      model.holdSilently(side(mark));
    }
    await orRefuse("The session is not registered", async () =>
      (await fetch(`${rig.listener}/v1/registry/${host.id}`)).ok
    );
    await relay.offers(host.id, "btw");
    const askedAt = Date.now();
    const { id } = await relay.person(host.id, side(mark), "btw");
    let told: string[] = [];
    await soon(async () => (told = await toldOf(scenarios, id)).length > 0, QUESTION_WAITS_MS);
    const toldAfterMs = Date.now() - askedAt;
    const askedBefore = model.asked(mark);
    const endedByTheHostMs = model.requests
      .filter(
        ({ input, abortedAt }) =>
          abortedAt !== undefined && JSON.stringify(input.messages).includes(side(mark))
      )
      .map(({ abortedAt }): number => abortedAt - askedAt);
    if (why === "a-silent-model") model.release(side(mark));
    else await goOn(scenarios, host, "the-first-prompt");
    await soon(async () => !(await isBusy(host)), 60_000);
    await Bun.sleep(QUIET_MS);
    const again = randomUUID();
    const { id: next } = await relay.person(host.id, side(again), "btw");
    const isAnsweredLater = await soon(
      async () =>
        (await relay.repliesTo(next)).some((reply) =>
          reply.includes(`HOST-RECORDS-SIDE-ANSWER-${again}`)
        ),
      60_000
    );
    const seen = {
      why,
      told,
      toldAfterMs,
      askedBefore,
      endedByTheHostMs,
      asked: model.asked(mark),
      isAnsweredLater,
      toldInTheEnd: await toldOf(scenarios, id),
    };
    record(join(dir, "side-question-unanswered.jsonl"), { at: Date.now(), ...seen });
    await host.capture("asked-again");
    if (told.some((each) => each.includes(`HOST-RECORDS-SIDE-ANSWER-${mark}`)))
      throw new Refusal(`Claude Code answered the question: ${JSON.stringify(seen)}`);
    if (why === "a-silent-model" && askedBefore === 0)
      throw new Refusal(`The question did not reach the model: ${JSON.stringify(seen)}`);
    // Claude Code drops a request that stays silent for five minutes and asks the model again, so one of them is still open.
    if (why === "a-silent-model" && endedByTheHostMs.length >= askedBefore)
      throw new Refusal(`Claude Code itself gave the question up: ${JSON.stringify(seen)}`);
    const plain =
      why === "too-early"
        ? /did not run: this session has not answered anything/
        : /got no answer within 10 minutes/;
    assert(
      seen.toldInTheEnd.length === 1 && plain.test(seen.toldInTheEnd[0]!),
      `The person did not read once, in plain words, why the question got no answer: ${JSON.stringify(seen)}`
    );
    assert(
      why === "too-early" ? askedBefore === 0 : toldAfterMs >= QUESTION_LIMIT_MS - SAME_MOMENT_MS,
      `The person was told something else than what happened: ${JSON.stringify(seen)}`
    );
    assert(isAnsweredLater, `A question asked later got no answer: ${JSON.stringify(seen)}`);
    return id;
  } finally {
    model.release(side(mark));
  }
}

export async function claudeSideQuestionUnanswered(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  let early: string | undefined;
  await sideBySide(
    [
      async () => {
        early = await sideQuestionUnanswered(scenarios, dir, "too-early");
      },
      async () => {
        await sideQuestionUnanswered(scenarios, dir, "a-silent-model");
      },
    ],
    1
  );
  const told = await toldOf(scenarios, early!);
  assert.equal(told.length, 1, `The person was told again later: ${JSON.stringify(told)}`);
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
    if (!(await soon(() => thrown() > 0, 60_000))) {
      if (isRead()) throw new Refusal("The hook did not throw");
      assert.fail(`The message of ${from} started no turn`);
    }
    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    await Bun.sleep(QUIET_MS);
    const readers = model.requests.slice(asked).filter((each) => reads(each, words));
    const seen = {
      from,
      thrown: thrown(),
      cameByItself,
      isDone,
      rows: await rows(),
      requests: readers.length,
      doneAfterReadMs: (doneAt(scenarios, host, words) ?? Number.NaN) - (readers[0]?.at ?? Number.NaN),
    };
    record(join(host.dir, "hook-throws.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("the-hook-threw");
    assert(
      cameByItself &&
        isDone &&
        seen.rows.length === 1 &&
        seen.requests === 1 &&
        seen.doneAfterReadMs >= -SAME_MOMENT_MS,
      `The agent did not read the message once although the host skips the hook: ${JSON.stringify(seen)}`
    );
  } finally {
    model.failsSteps = null;
  }
}

/**
 * Each request to the model fails for a while, as with an overloaded provider or a request that it refuses for good.
 * The message must not start turn after turn meanwhile, and the agent gets it once the model answers again.
 */
async function requestFails(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  status: 400 | 529,
  dies: boolean
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `fails-${status}-${from}${dies ? "-dies" : ""}`), true);
  host.environment = { ...host.environment, CLAUDE_CODE_MAX_RETRIES: "1" };
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const rowsIn = (raw: string): number =>
    new Set(matching(raw, host.id, words).map(({ uuid }) => uuid)).size;
  const failedTurns = async (): Promise<number> =>
    jsonl(await host.stored("transcript")).filter(({ isApiErrorMessage: is }) => is === true).length;
  model.refusal = status;
  try {
    const { messageId, delivery } = await send(scenarios, host, from, words);
    const first = await until("a request with the message, which fails", () =>
      model.requests.find((each) => reads(each, words))
    );
    await Bun.sleep(FAILS_MS);
    await host.capture("while-it-fails");
    const errorRows = await failedTurns();
    if (errorRows === 0) throw new Refusal("No turn ended with the model's refusal");
    const requests = model.requests.filter((each) => reads(each, words)).length;
    const done = doneAt(scenarios, host, words);
    const failing = {
      from,
      status,
      errorRows,
      requests,
      doneAfterRequestMs: done === undefined ? null : done - first.at,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...failing });
    assert(
      requests <= MOST_FAILED_TURNS * MOST_TRIES && errorRows <= MOST_FAILED_TURNS,
      `The same message started turn after turn while the model failed: ${JSON.stringify(failing)}`
    );
    assert(
      done === undefined || done - first.at >= -SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(failing)}`
    );
    if (dies) await host.kill();
    const since = model.requests.length;
    model.refusal = undefined;
    if (dies) await host.start(true);
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    const isReadUnasked = await soon(isRead, QUIET_MS);
    const wasInComposer = await emptyComposer(host);
    const typed = await goOn(scenarios, host, "the-model-answers-again");
    const read = await soon(isRead, 60_000);
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    await Bun.sleep(QUIET_MS);
    const raw = await host.stored("transcript");
    const seen = {
      ...failing,
      isReadUnasked,
      wasInComposer,
      read,
      isDone,
      told,
      dies,
      rowsInTheFile: rowsIn(raw),
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("answers-again");
    if (!isReadUnasked) refuseIfCarried(raw, host, words, typed);
    if (wasInComposer && !read)
      throw new Refusal(`The driver emptied a composer that held words: ${JSON.stringify(seen)}`);
    assert(
      read,
      `The agent never got the message after its request failed: ${JSON.stringify(seen)}`
    );
    assert(isDone, `The message never counts as handled: ${JSON.stringify(seen)}`);
    assert.equal(
      seen.rowsInTheConversation,
      1,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
    await restart(host);
    await scenarios.relay.done(await scenarios.relay.redeliver(delivery));
    const again = await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    assert(
      model.requests.some((each) => reads(each, again) && reads(each, words)),
      `The agent no longer has the message after a kill: ${JSON.stringify(seen)}`
    );
    const rowsAfterTheKill = rowsIn(await host.stored("transcript"));
    assert.equal(
      rowsAfterTheKill,
      seen.rowsInTheFile,
      `The message was written again after a kill and a second copy: ${JSON.stringify(seen)}`
    );
  } finally {
    model.refusal = undefined;
  }
}

const IN_THE_STOP_MS = 1_000;
const OUTAGE_MS = 3_000;
/** What the plugin puts in the place of a line that it can't take. */
const REPLACED = "A message from Dispatch stood here";
const TAKEN_BACK = "A person took back the message that stood here";
const IGNORED_REFUSAL = unspaced("a deny of a row the engine appends");

/** A card starts its turn with a prompt that quotes it, so a request with both holds the message once. */
const QUOTES_A_CARD = /The claude-envoy plugin is quoting (?:it|them) here in full/;
/** How a request holds a message: the message itself, the plugin's prompt that quotes its card, and the note that a person withdrew it. */
function howItStandsIn(request: Json, words: string): { itself: number; quotes: number; withdrawals: number } {
  const seen = { itself: 0, quotes: 0, withdrawals: 0 };
  const texts = (request.input.messages as Json[]).flatMap(({ content }) =>
    typeof content === "string" ? [content] : content.map((part: Json) => String(part.text ?? JSON.stringify(part)))
  );
  for (const each of texts)
    for (const before of each.replaceAll(REMINDER, "").split(words).slice(0, -1))
      if (/the person's own words:\s*$/.test(before) || QUOTES_A_CARD.test(before)) seen.quotes += 1;
      else if (/The person withdrew \d+ messages? before you acted on it:[^"]*"$/.test(before)) seen.withdrawals += 1;
      else seen.itself += 1;
  return seen;
}
/** The most that one of the agent's requests since `asked` holds of a message. The note of a withdrawal does not count as the message. */
function whatTheAgentHad({ model }: Scenarios, words: string, asked: number) {
  const had = model.requests
    .slice(asked)
    .filter((each) => reads(each, words))
    .map((each) => howItStandsIn(each, words));
  const most = (of: keyof (typeof had)[number]): number => Math.max(0, ...had.map((each) => each[of]));
  return { itself: most("itself"), quotes: most("quotes"), withdrawals: most("withdrawals") };
}
/** What Dispatch shows the person at the end: whether an attempt counts as taken back, and each text beside it. */
async function toldAtTheEnd(scenarios: Scenarios, messageId: string): Promise<{ told: string[]; isWithdrawn: boolean }> {
  const { message } = await scenarios.relay.messageThread(messageId);
  return {
    told: await toldOf(scenarios, messageId),
    isWithdrawn: (message.deliveries as Json[]).some(({ withdrawn_at: at }) => at != null),
  };
}
/** The listener sends an event again that got no answer in time. The session answers the copy, and has time to show it. */
async function comesOnceMore({ relay }: Scenarios, { delivery }: Sent): Promise<void> {
  const copy = await relay.redeliver(delivery);
  await orRefuse("The session gave the message's last copy no answer", () => relay.answers(copy).length > 0);
  await Bun.sleep(QUIET_MS * 2);
}
const saysNotRun = (each: string): boolean => /did not run|not run|withdr[ae]w|taken back|took back/i.test(each);

/** The build's own word on what a held host does next, and what it did since `start`. */
/** Whether the packed plugin under test holds at a proof point. */
const holdsAt = (plugin: string, operation: string): boolean =>
  readdirSync(plugin, { recursive: true })
    .map(String)
    .filter((name) => /\.[cm]?js$/.test(name) && !name.includes("node_modules"))
    .some((name) => readFileSync(join(plugin, name), "utf8").includes(`"${operation}"`));

function heldBuild(host: Host, start: number) {
  const control = join(host.root, "proof", "control.json");
  return {
    steer: (operation: string | readonly string[], action: string): void => writeFileSync(control, JSON.stringify({ operation, action })),
    letGo: (): void => rmSync(control, { force: true }),
    events: async (operation: string): Promise<Json[]> =>
      jsonl(await host.file("events"))
        .slice(start)
        .filter((event) => event.operation === operation),
  };
}

/** What Claude Code and the plugins did with the lines of a message. The second plugin loads first, so it sees each refusal of the plugin under test. */
const linesOf = ({ model }: Scenarios, words: string, since: number): Json[] =>
  model.toldByThePlugin
    .filter(({ kind, text: line }) => (kind === "line" || kind === "denied-line") && line.includes(words))
    .map(({ at, kind, door, deny }) => ({ afterMs: at - since, kind, door, ...(deny === undefined ? {} : { deny }) }));

/**
 * A person's message waits in Claude Code's queue while the agent's tool runs. The plugin's server dies meanwhile, the tool ends, and
 * the person starts the server again. The new server does not know the name that the message's line asks it to save, so the plugin refuses that line.
 * The agent reads the message once. If a Stop ends the turn while its next request is open, the person hears that the message did not run
 * only where no request had it. Where only the store is down for a moment, the plugin repeats the save, and refuses no line.
 */
async function unsavedOnItsLine(
  scenarios: Scenarios,
  dir: string,
  how: "a-new-server" | "a-short-outage",
  then: "goes-on" | "goes-on-with-its-request-open" | "a-stop" | "comes-again-while-its-line-waits"
): Promise<void> {
  const { model, relay } = scenarios;
  const isRequestHeld = then === "goes-on-with-its-request-open" || then === "a-stop";
  const comesAgain = then === "comes-again-while-its-line-waits";
  if (comesAgain && !holdsAt(scenarios.rig.plugin, "unknown-line")) throw new Refusal("This build has no hold where a new server does not know a line");
  const host = scenarios.host(join(dir, `${how}-${then}`), true);
  addSecondPlugin(host, model.url, "first");
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  await orRefuse("The second plugin does not run", () => model.isPluginReady());
  const unwatch = relay.watchTurns(host.id);
  const call = randomUUID();
  const typed = tag("typed-first");
  const words = tag("of-a-person");
  model.holdShell(call);
  const { steer, letGo, events } = heldBuild(host, jsonl(await host.file("events")).length);
  try {
    await host.prompt(`${typed} HOST-RECORDS-SHELL:${call}`);
    await orRefuse("The agent ran no tool", () => model.ran(call) > 0);
    const asked = model.requests.length;
    const toldBefore = model.toldByThePlugin.length;
    const copies = (): number => relay.deliveries.filter(({ data }) => data.includes(words)).length;
    const { rows } = shows(scenarios, host, words, asked);
    const isRead = (): boolean => {
      const { itself, quotes } = whatTheAgentHad(scenarios, words, asked);
      return itself + quotes > 0;
    };
    if (how === "a-short-outage") steer("mod-before-next", "hold");
    const sent = await send(scenarios, host, "person", words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-queue");
    const waitsInTheQueue = async (): Promise<void> => {
      if (isRead() || (await rows()).length > 0 || linesOf(scenarios, words, 0).length > 0)
        throw new Refusal("The message did not wait in the queue");
    };
    await waitsInTheQueue();
    const handOvers = async (): Promise<Json[]> => (await events("hand-over")).filter(({ identity }) => identity?.person?.id === sent.messageId);
    // A server hands a message over as a card only once it was taken CARD_AFTER_MS ago. Before that the message comes as the person's own turn.
    if (comesAgain) {
      await Bun.sleep(CARD_AFTER_MS);
      await waitsInTheQueue();
    }
    if (how === "a-new-server") {
      const old = serversOf(host).map(({ pid }) => pid);
      if (old.length === 0) throw new Refusal("The session has no server to kill");
      for (const pid of old) signal(pid, "SIGKILL");
      await orRefuse("The killed server stays", () => !serversOf(host).some(({ pid }) => old.includes(pid)));
    }
    const isStopped = then === "a-stop";
    const running = !isStopped ? undefined : await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop before the server came back: ${error}`);
    });
    if (isRequestHeld) model.holdAfterWork(typed);
    const letGoAt = Date.now();
    model.release(call);
    let cameBeforeTheServer: number | null = null;
    let refusedSaves: number | null = null;
    let waitedForItsLine: { copies: number; wasRead: boolean; handedOverAgainAfterMs: number | null; isByTheNewServer: boolean } | null = null;
    if (how === "a-new-server") {
      // The line comes in while no server runs, so its save waits for the next server, which does not know the line's name yet.
      await Bun.sleep(SETTLE_MS);
      cameBeforeTheServer = linesOf(scenarios, words, letGoAt).length;
      const askedBefore = (await events("unknown-line")).length;
      const handedOver = await handOvers();
      if (comesAgain) steer("unknown-line", "hold");
      await host.press("-l", "/mcp reconnect all");
      await Bun.sleep(1_000);
      await host.press("Enter");
      await orRefuse("Claude Code started no new server during the turn", () => serversOf(host).length > 0);
      if (comesAgain) {
        // The new server hands the message over again before it answers that it does not know the line.
        await orRefuse("The new server was not asked to save the line", async () => (await events("unknown-line")).length > askedBefore);
        await orRefuse("The new server did not hand the message over again", async () => (await handOvers()).length > handedOver.length);
        await Bun.sleep(SETTLE_MS);
        const [first] = handedOver;
        const again = (await handOvers()).at(-1);
        waitedForItsLine = {
          copies: copies(),
          wasRead: isRead(),
          handedOverAgainAfterMs: first === undefined || again === undefined ? null : again.at - first.at,
          isByTheNewServer: first !== undefined && again !== undefined && first.pid !== again.pid,
        };
        letGo();
      }
    } else {
      await orRefuse("The plugin did not ask for the record of the prompt's line", async () =>
        (await events("mod-before-next")).some(({ dispatchMessageId }) => dispatchMessageId === sent.messageId)
      );
      const savesBefore = (await events("append")).length;
      steer("append", "unavailable");
      await Bun.sleep(OUTAGE_MS);
      refusedSaves = (await events("append")).length - savesBefore;
      letGo();
    }
    const backAfterMs = Date.now() - letGoAt;
    const isReplaced = (): boolean =>
      [...model.requests.slice(asked).map(({ input }) => input.messages), ...model.toldByThePlugin.slice(toldBefore)].some((each) =>
        JSON.stringify(each).includes(REPLACED)
      );
    let wasRefused = false;
    // Claude Code gives no plugin the refusal of a line that it appends itself. It says on the screen that it did not follow it.
    const isRefused = async (): Promise<boolean> =>
      (wasRefused ||= unspaced(await host.file("output")).includes(IGNORED_REFUSAL));
    // A session that goes on is judged to its end, also where the plugin did nothing with the line.
    const comes = !isStopped ? (_: string, read: () => boolean | Promise<boolean>) => soon(read, COMES_AGAIN_MS) : orRefuse;
    if (how === "a-new-server")
      await comes("The plugin refused and replaced no line of the message", async () => (await isRefused()) || isReplaced() || (comesAgain && isRead()));
    await comes("The turn asked the model nothing after its call", () =>
      model.requests.slice(asked).some((each) => reads(each, typed))
    );
    if (isRequestHeld) await orRefuse("The request after the call was not held", () => model.hasWorked(typed));
    await Bun.sleep(SETTLE_MS);
    await isRefused();
    await host.capture("the-save-is-over");
    let copiesWhileItWasOpen: number | null = null;
    if (then === "goes-on-with-its-request-open") {
      if (how === "a-new-server") await soon(() => copies() > 1, COMES_AGAIN_MS);
      await Bun.sleep(QUIET_MS * 2);
      copiesWhileItWasOpen = copies();
      await host.capture("the-request-is-still-open");
      model.release(typed);
    }
    const wasReadBeforeTheStop = isRead();
    const stoppedAfterMs = Date.now() - letGoAt;
    let stopped: Json | undefined;
    let end: { isTakenBack: boolean; isNotKnown: boolean } | undefined;
    if (running !== undefined) {
      stopped = await relay.interrupt(host.id, running.frame.turnId);
      for (const each of [typed, words]) model.release(each);
      end = await endOf(scenarios, sent, stopped);
    } else await soon(isRead, COMES_AGAIN_MS);
    await Bun.sleep(QUIET_MS * 2);
    await host.capture("after-it");
    const isReadByItself = isRead();
    if (running === undefined) await soon(() => doneAt(scenarios, host, words) !== undefined, COMES_AGAIN_MS);
    const isDoneByItself = doneAt(scenarios, host, words) !== undefined;
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await Bun.sleep(QUIET_MS);
    if (isStopped || comesAgain) {
      await comesOnceMore(scenarios, sent);
    }
    const last = model.requests.filter(({ input }) => (input.tools ?? []).length > 0).at(-1)!;
    const atTheEnd = await toldAtTheEnd(scenarios, sent.messageId!);
    const seen = {
      how,
      then,
      copies: copies(),
      copiesWhileItWasOpen,
      cameBeforeTheServer,
      refusedSaves,
      waitedForItsLine,
      backAfterMs,
      lines: linesOf(scenarios, words, letGoAt),
      wasReadBeforeTheStop,
      stoppedAfterMs: running === undefined ? null : stoppedAfterMs,
      isReadByItself,
      isDoneByItself,
      isRead: isRead(),
      requests: model.requests.slice(asked).filter((each) => holds(each, words)).map(({ at }) => at - letGoAt),
      inTheLastRequest: howItStandsIn(last, words),
      mostInOneRequest: whatTheAgentHad(scenarios, words, asked),
      wasRefused,
      isReplaced: isReplaced(),
      rows: await rows(),
      stopped: stopped ?? null,
      ...end,
      ...atTheEnd,
      next,
      doneAfterMs: (doneAt(scenarios, host, words) ?? Number.NaN) - letGoAt,
    };
    record(join(host.dir, "unsaved-line.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final");
    const isToldNotRun = end?.isTakenBack === true || seen.isWithdrawn || seen.told.some(saysNotRun);
    assert(
      !isToldNotRun || !isReadByItself,
      `The person reads that the message did not run, and the agent had it: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest.itself <= 1 &&
        seen.mostInOneRequest.quotes <= 1 &&
        seen.mostInOneRequest.withdrawals <= (isStopped ? 1 : 0),
      `The agent reads the person's message twice: ${JSON.stringify(seen)}`
    );
    if (waitedForItsLine !== null) {
      const { wasRead, handedOverAgainAfterMs, isByTheNewServer } = waitedForItsLine;
      if (waitedForItsLine.copies < 2 || wasRead || !isByTheNewServer || (handedOverAgainAfterMs ?? 0) < CARD_AFTER_MS)
        throw new Refusal(`The message did not come again as a card while its line waited: ${JSON.stringify(seen)}`);
    }
    if (next.didThePromptCarryIt || next.wasInComposer)
      throw new Refusal(`The composer or the driver's prompt held the message: ${JSON.stringify(seen)}`);
    assert(
      !isToldNotRun || !seen.isRead,
      `The person reads that the message did not run, and the agent had it later: ${JSON.stringify(seen)}`
    );
    assert(
      isStopped ? seen.isRead || isToldNotRun || end?.isNotKnown === true : seen.mostInOneRequest.itself === 1,
      `The person's message is lost: ${JSON.stringify(seen)}`
    );
    assert(
      running !== undefined || Number.isFinite(seen.doneAfterMs),
      `The agent read the message, and it does not count as done: ${JSON.stringify(seen)}`
    );
    assert(
      !comesAgain || (isReadByItself && isDoneByItself),
      `The agent had the message, or it counted as done, only after the next prompt: ${JSON.stringify(seen)}`
    );
    assert(
      !comesAgain || Math.min(...seen.requests) - backAfterMs <= SOON_AFTER_MS,
      `The agent got the person's message late: ${JSON.stringify(seen)}`
    );
    assert(
      !comesAgain || seen.doneAfterMs >= Math.min(...seen.requests) - SAME_MOMENT_MS,
      `The message counted as done before the agent read it: ${JSON.stringify(seen)}`
    );
    if (stopped !== undefined && stopped.outcome !== "stopped")
      throw new Refusal(`The Stop ended no turn: ${JSON.stringify(seen)}`);
    if (then === "a-stop" && !wasReadBeforeTheStop && !seen.isReplaced)
      throw new Refusal(`The agent did not have the message before the Stop: ${JSON.stringify(seen)}`);
    if (how === "a-new-server" && copiesWhileItWasOpen !== null && copiesWhileItWasOpen < 2)
      throw new Refusal(`The message did not come again while the request was open: ${JSON.stringify(seen)}`);
    if (cameBeforeTheServer === 0)
      throw new Refusal(`The line came in only after the new server: ${JSON.stringify(seen)}`);
    if (how === "a-new-server") {
      // A plugin that asks again with the newer name keeps the line. That the copy came meanwhile is judged above.
      if (!wasRefused && !seen.isReplaced && !comesAgain)
        throw new Refusal(`The plugin refused and replaced no line of the message: ${JSON.stringify(seen)}`);
    } else {
      assert(!wasRefused && !seen.isReplaced, `The plugin gave the line up in a short outage: ${JSON.stringify(seen)}`);
      if (refusedSaves === null || refusedSaves < 2)
        throw new Refusal(`The plugin repeated no save while the store was down: ${JSON.stringify(seen)}`);
    }
  } finally {
    letGo();
    for (const each of [call, typed, words]) model.release(each);
    unwatch();
  }
}

/**
 * A person's message starts a turn in an idle session. The plugin's server dies while the message's line waits for its record, and the person
 * starts the server again. The message was taken more than a minute ago, so the new server hands it over again as a card, unless the plugin in
 * Claude Code still names it as not read. Then the line is refused. The agent reads the message once, and it counts as handled.
 */
async function savedByNoServerWhenIdle(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  if (!holdsAt(scenarios.rig.plugin, "unknown-line") || !holdsAt(scenarios.rig.plugin, "a-card"))
    throw new Refusal("This build does not say in which form a message is handed over");
  const host = scenarios.host(join(dir, "an-idle-session"), true);
  addSecondPlugin(host, model.url, "first");
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  await orRefuse("The second plugin does not run", () => model.isPluginReady());
  const words = tag("of-a-person");
  const { steer, letGo, events } = heldBuild(host, jsonl(await host.file("events")).length);
  try {
    await orRefuse("The session does not become idle", async () => !(await isBusy(host)));
    const asked = model.requests.length;
    const copies = (): number => relay.deliveries.filter(({ data }) => data.includes(words)).length;
    const { rows } = shows(scenarios, host, words, asked);
    const isRead = (): boolean => {
      const { itself, quotes } = whatTheAgentHad(scenarios, words, asked);
      return itself + quotes > 0;
    };
    // The server has taken the message, and hands it to Claude Code only once the message is old enough for a card.
    steer("hand-over", "hold");
    const sent = await send(scenarios, host, "person", words);
    const handOvers = async (): Promise<Json[]> => (await events("hand-over")).filter(({ identity }) => identity?.person?.id === sent.messageId);
    await orRefuse("The server does not hand the message over", async () => (await handOvers()).length > 0);
    await Bun.sleep(CARD_AFTER_MS);
    if (isRead() || linesOf(scenarios, words, 0).length > 0) throw new Refusal("Claude Code had the message before it was handed over");
    // In a running turn the message would go another way into Claude Code.
    if (await isBusy(host)) throw new Refusal("The session is not idle when the message is handed over");
    steer("mod-before-next", "hold");
    await orRefuse("The plugin did not ask for the record of the prompt's line", async () =>
      (await events("mod-before-next")).some(({ dispatchMessageId }) => dispatchMessageId === sent.messageId)
    );
    const killedAt = Date.now();
    await killServers(host);
    const before = await handOvers();
    steer("unknown-line", "hold");
    await host.press("-l", "/mcp reconnect all");
    await Bun.sleep(1_000);
    await host.press("Enter");
    await orRefuse("Claude Code started no new server while the line waited", () => serversOf(host).length > 0);
    const awayMs = Date.now() - killedAt;
    await orRefuse("The new server was not asked to save the line", async () => (await events("unknown-line")).length > 0);
    const foundAfterMs = (await events("unknown-line"))[0]!.at - killedAt;
    await orRefuse("The new server did not hand the message over again", async () => (await handOvers()).length > before.length);
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-line-waits");
    const [first] = before;
    const again = (await handOvers()).at(-1)!;
    const whileItWaited = {
      copies: copies(),
      wasRead: isRead(),
      forms: (await handOvers()).map(({ recordIds }) => String(recordIds)),
      handedOverAgainAfterMs: again.at - first!.at,
      isByTheNewServer: again.pid !== first!.pid,
    };
    const letGoAt = Date.now();
    letGo();
    await soon(isRead, COMES_AGAIN_MS);
    await Bun.sleep(QUIET_MS * 2);
    const isReadByItself = isRead();
    await soon(() => doneAt(scenarios, host, words) !== undefined, COMES_AGAIN_MS);
    const isDoneByItself = doneAt(scenarios, host, words) !== undefined;
    await host.capture("after-it");
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await Bun.sleep(QUIET_MS);
    const seen = {
      awayMs,
      foundAfterMs,
      whileItWaited,
      formsAtTheEnd: (await handOvers()).map(({ recordIds }) => String(recordIds)),
      copies: copies(),
      isReadByItself,
      isDoneByItself,
      isRead: isRead(),
      mostInOneRequest: whatTheAgentHad(scenarios, words, asked),
      requests: model.requests.slice(asked).filter((each) => holds(each, words)).map(({ at }) => at - letGoAt),
      lines: linesOf(scenarios, words, letGoAt),
      rows: await rows(),
      ...(await toldAtTheEnd(scenarios, sent.messageId!)),
      next,
      doneAfterMs: (doneAt(scenarios, host, words) ?? Number.NaN) - letGoAt,
    };
    record(join(host.dir, "unsaved-line.jsonl"), { at: Date.now(), how: "a-new-server", then: "comes-again-in-an-idle-session", words, ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    if (whileItWaited.wasRead || !whileItWaited.isByTheNewServer || whileItWaited.copies < 2 || whileItWaited.handedOverAgainAfterMs < CARD_AFTER_MS)
      throw new Refusal(`The message did not come again while its line waited: ${said}`);
    // The plugin in Claude Code gives a line up by itself once it has looked for its server this long.
    if (foundAfterMs > 30_000) throw new Refusal(`The new server came too late for the line: ${said}`);
    if (next.didThePromptCarryIt || next.wasInComposer) throw new Refusal(`The composer or the driver's prompt held the message: ${said}`);
    assert(seen.mostInOneRequest.itself <= 1 && seen.mostInOneRequest.quotes <= 1, `The agent reads the person's message twice: ${said}`);
    assert(isReadByItself, `The agent does not get the person's message by itself: ${said}`);
    assert(isDoneByItself, `The agent read the message, and it does not count as done: ${said}`);
    assert(seen.doneAfterMs >= Math.min(...seen.requests) - SAME_MOMENT_MS, `The message counted as done before the agent read it: ${said}`);
    assert.equal(whileItWaited.forms.at(-1), "a-turn", `The person's message comes again as a card, not as their own turn: ${said}`);
  } finally {
    letGo();
    model.release(words);
  }
}

/**
 * A person's message waits in Claude Code's queue while the agent's tool runs. The turn takes it, and a Stop ends that turn while the
 * plugin still waits for the record of its line. The person hears that the message did not run only where the agent never reads it.
 * The save is only slow, or the store is down for a part of the Stop, or it stays down until the Stop has its answer.
 */
async function stoppedOnTheWayIn(
  scenarios: Scenarios,
  dir: string,
  save: "slow" | "down-in-the-stop" | "down-past-the-stop"
): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `a-stop-on-the-way-${save}`), true);
  addSecondPlugin(host, model.url, "first");
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  await orRefuse("The second plugin does not run", () => model.isPluginReady());
  const unwatch = relay.watchTurns(host.id);
  const call = randomUUID();
  const words = tag("of-a-person");
  model.holdShell(call);
  const { steer, letGo, events } = heldBuild(host, jsonl(await host.file("events")).length);
  try {
    await host.prompt(`HOST-RECORDS-SHELL:${call}`);
    await orRefuse("The agent ran no tool", () => model.ran(call) > 0);
    const asked = model.requests.length;
    const { rows } = shows(scenarios, host, words, asked);
    const isRead = (): boolean => {
      const { itself, quotes } = whatTheAgentHad(scenarios, words, asked);
      return itself + quotes > 0;
    };
    steer("mod-before-next", "hold");
    const sent = await send(scenarios, host, "person", words);
    await Bun.sleep(SETTLE_MS);
    const isAsked = async (): Promise<boolean> =>
      (await events("mod-before-next")).some(({ dispatchMessageId }) => dispatchMessageId === sent.messageId);
    const wasAskedInTheCall = await isAsked();
    model.release(call);
    await orRefuse("The plugin did not ask for the record of the prompt's line", isAsked);
    await Bun.sleep(SETTLE_MS);
    const wasReadBefore = isRead();
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the line is on its way: ${error}`);
    });
    const savesBefore = (await events("append")).length;
    if (save !== "slow") {
      steer("append", "unavailable");
      await orRefuse("The plugin did not repeat the save", async () => (await events("append")).length > savesBefore + 1);
    }
    const stoppedAt = Date.now();
    let stopAnsweredAfterMs = Number.NaN;
    // A Stop that Dispatch answers with an error says nothing of the message, which is judged all the same.
    const stopping = relay
      .interrupt(host.id, turn.frame.turnId)
      .catch((error: unknown): Json => ({ outcome: "failed", error: String(error) }))
      .finally(() => {
        stopAnsweredAfterMs = Date.now() - stoppedAt;
      });
    // Claude Code ends no turn while a hook of the plugin still works, and the Stop's answer says so after 3 seconds.
    if (save === "down-past-the-stop") {
      await stopping;
      await Bun.sleep(SETTLE_MS);
    } else await Bun.sleep(IN_THE_STOP_MS);
    const refusedSaves = save === "slow" ? null : (await events("append")).length - savesBefore;
    const letGoAt = Date.now();
    letGo();
    const stopped = await stopping;
    const isEnded = stopped.outcome === "stopped";
    const end = await endOf(scenarios, sent, stopped);
    await host.capture("after-the-stop");
    await Bun.sleep(QUIET_MS);
    await host.capture("the-line-has-its-answer");
    if (wasReadBefore) throw new Refusal("The agent had the message before the Stop");
    const isReadByItself = isRead();
    const startedByItself = model.requests
      .slice(asked)
      .some((each) => holds(each, words) && each.at > Math.max(stoppedAt + stopAnsweredAfterMs, letGoAt) + SETTLE_MS);
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await Bun.sleep(QUIET_MS);
    await comesOnceMore(scenarios, sent);
    const last = model.requests.filter(({ input }) => (input.tools ?? []).length > 0).at(-1)!;
    const seen = {
      save,
      ...end,
      stopped,
      ...(await toldAtTheEnd(scenarios, sent.messageId!)),
      wasAskedInTheCall,
      refusedSaves,
      isReplaced: JSON.stringify([model.requests.slice(asked).map(({ input }) => input.messages)]).includes(REPLACED),
      wasRefused: unspaced(await host.file("output")).includes(IGNORED_REFUSAL),
      doneAfterMs: (doneAt(scenarios, host, words) ?? Number.NaN) - stoppedAt,
      stopAnsweredAfterMs,
      letGoAfterTheStopMs: letGoAt - stoppedAt,
      isReadByItself,
      startedByItself,
      isRead: isRead(),
      inTheLastRequest: howItStandsIn(last, words),
      mostInOneRequest: whatTheAgentHad(scenarios, words, asked),
      rows: await rows(),
      next,
      lines: linesOf(scenarios, words, stoppedAt),
      requests: model.requests.slice(asked).filter((each) => holds(each, words)).map(({ at }) => at - stoppedAt),
    };
    record(join(host.dir, "stopped-on-the-way-in.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final");
    const isToldNotRun = end.isTakenBack || seen.isWithdrawn || seen.told.some(saysNotRun);
    assert(
      !isToldNotRun || !isReadByItself,
      `The person reads that the message did not run, and the agent had it: ${JSON.stringify(seen)}`
    );
    assert(!isEnded || !startedByItself, `The message started a turn by itself after the Stop: ${JSON.stringify(seen)}`);
    if (next.didThePromptCarryIt || next.wasInComposer)
      throw new Refusal(`The composer or the driver's prompt held the message: ${JSON.stringify(seen)}`);
    assert(
      !isToldNotRun || !seen.isRead,
      `The person reads that the message did not run, and the agent had it later: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest.itself <= 1 && seen.mostInOneRequest.quotes <= 1 && seen.mostInOneRequest.withdrawals <= 1,
      `The agent reads the message twice after the Stop: ${JSON.stringify(seen)}`
    );
    assert(
      isToldNotRun || end.isNotKnown || (seen.isRead && Number.isFinite(seen.doneAfterMs)),
      `The person is told nothing of the message: ${JSON.stringify(seen)}`
    );
    if (!isEnded && save !== "down-past-the-stop")
      throw new Refusal(`The Stop ended no turn: ${JSON.stringify(seen)}`);
  } finally {
    letGo();
    model.release(call);
    unwatch();
  }
}

/** The plugin in Claude Code looks for its server fast for about 31 seconds. */
const FIRST_SEARCH_MS = 45_000;
const FAILS_WITHIN_MS = 1_500;
const HEARS_MS = 60_000;
/** How long a person waits at most for a message once the server is back: about half a minute. */
const COMES_WITHIN_MS = 40_000;

async function killServers(host: Host): Promise<void> {
  const old = serversOf(host).map(({ pid }) => pid);
  if (old.length === 0) throw new Refusal("The session has no server to kill");
  for (const pid of old) signal(pid, "SIGKILL");
  await orRefuse("The killed server stays", () => !serversOf(host).some(({ pid }) => old.includes(pid)));
}

/**
 * The plugin's server dies while a person's message waits, and the person starts it again only after the plugin's first search for it.
 * A second message comes while no server runs, and a third one after it. The agent has each of them once, soon after the server is back,
 * or the person hears of it.
 */
async function serverCameBackLate(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, "a-late-server"), true);
  addSecondPlugin(host, model.url, "first");
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  await orRefuse("The second plugin does not run", () => model.isPluginReady());
  const call = randomUUID();
  const words = { waits: tag("waits-for-the-turn"), meanwhile: tag("while-no-server-runs"), after: tag("after-it") };
  model.holdShell(call);
  try {
    await host.prompt(`HOST-RECORDS-SHELL:${call}`);
    await orRefuse("The agent ran no tool", () => model.ran(call) > 0);
    const asked = model.requests.length;
    const hasIt = (which: string): boolean => {
      const { itself, quotes } = whatTheAgentHad(scenarios, which, asked);
      return itself + quotes > 0;
    };
    const ids: Partial<Record<keyof typeof words, string>> = {};
    ids.waits = (await send(scenarios, host, "person", words.waits)).messageId!;
    await Bun.sleep(SETTLE_MS);
    await killServers(host);
    const killedAt = Date.now();
    model.release(call);
    await Bun.sleep(SETTLE_MS);
    // Dispatch can refuse a message to a session whose server is away. Then the person knows it at once.
    const notSent: Partial<Record<keyof typeof words, string>> = {};
    const posts = async (name: keyof typeof words): Promise<void> => {
      await relay
        .post(relay.rig.dispatch, `/api/v1/agents/${host.id}/messages`, { body: words[name], delivery: "steer" }, true)
        .then(
          ({ id }) => (ids[name] = id),
          (error: unknown) => (notSent[name] = String(error).slice(0, 300))
        );
    };
    await posts("meanwhile");
    await Bun.sleep(Math.max(0, killedAt + FIRST_SEARCH_MS - Date.now()));
    const cameByItself = serversOf(host).length > 0;
    const look = async (): Promise<Json> => {
      const seen: Json = {};
      for (const name of Object.keys(ids) as (keyof typeof words)[]) {
        const { message } = await relay.messageThread(ids[name]!);
        seen[name] = {
          isRead: hasIt(words[name]),
          most: whatTheAgentHad(scenarios, words[name], asked),
          isDone: doneAt(scenarios, host, words[name]) !== undefined,
          ...(await toldAtTheEnd(scenarios, ids[name]!)),
          attempts: (message.deliveries as Json[]).map(({ attempt, state, error, accepted_at, delivered_at }) => ({
            attempt,
            state,
            error,
            accepted_at,
            delivered_at,
          })),
        };
      }
      return seen;
    };
    const whileItWasAway = await look();
    const gaveUp = {
      wasRefused: unspaced(await host.file("output")).includes(IGNORED_REFUSAL),
      isReplaced: model.requests.slice(asked).some(({ input }) => JSON.stringify(input.messages).includes(REPLACED)),
    };
    await host.capture("no-server");
    await host.press("-l", "/mcp reconnect all");
    await Bun.sleep(1_000);
    await host.press("Enter");
    await orRefuse("Claude Code started no new server", () => serversOf(host).length > 0);
    const backAt = Date.now();
    const cameAfterMs: Json = {};
    const comes = async (name: keyof typeof words, since: number): Promise<void> => {
      cameAfterMs[name] = (await soon(() => hasIt(words[name]), COMES_AGAIN_MS)) ? Date.now() - since : null;
    };
    await Promise.all([comes("waits", backAt), ...(ids.meanwhile === undefined ? [] : [comes("meanwhile", backAt)])]);
    await host.capture("the-server-is-back");
    const sentAt = Date.now();
    await posts("after");
    if (ids.after !== undefined) await comes("after", sentAt);
    await Bun.sleep(QUIET_MS * 2);
    await host.capture("after-the-third-message");
    const inTheSession = await look();
    await restart(host);
    await soon(() => (Object.keys(ids) as (keyof typeof words)[]).every((name) => hasIt(words[name])), HEARS_MS);
    await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    const afterARestart = await look();
    const seen = {
      cameByItself,
      notSent,
      awayMs: backAt - killedAt,
      ...gaveUp,
      cameAfterMs,
      whileItWasAway,
      inTheSession,
      afterARestart,
      lines: linesOf(scenarios, words.waits, killedAt),
    };
    record(join(host.dir, "server-came-back-late.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final");
    const isLost = ({ isRead, told, isWithdrawn }: Json): boolean => !isRead && told.length === 0 && !isWithdrawn;
    const lost = (at: Json): string[] => Object.keys(at).filter((name) => isLost(at[name]));
    if (cameByItself) throw new Refusal(`Claude Code started the server by itself: ${JSON.stringify(seen)}`);
    for (const [name, each] of Object.entries(afterARestart) as [string, Json][])
      assert(each.most.itself <= 1 && each.most.quotes <= 1, `The agent reads "${name}" twice: ${JSON.stringify(seen)}`);
    for (const at of [inTheSession, afterARestart])
      for (const [name, each] of Object.entries(at) as [string, Json][])
        assert(
          !each.isRead || !(each.isWithdrawn || each.told.some(saysNotRun)),
          `The person reads that "${name}" did not run, and the agent had it: ${JSON.stringify(seen)}`
        );
    assert.deepEqual(lost(afterARestart), [], `A message is lost, also after a restart: ${JSON.stringify(seen)}`);
    assert.deepEqual(
      lost(inTheSession),
      [],
      `The person hears nothing of a message that waits for the session's next start: ${JSON.stringify(seen)}`
    );
    for (const [name, ms] of Object.entries(cameAfterMs))
      assert(
        (ms !== null && ms <= COMES_WITHIN_MS) || inTheSession[name].told.length > 0,
        `"${name}" took too long once the server was back: ${JSON.stringify(seen)}`
      );
    assert(ids.after !== undefined, `The session takes no message after its server is back: ${JSON.stringify(seen)}`);
    if (!gaveUp.wasRefused && !gaveUp.isReplaced)
      throw new Refusal(`The plugin's first search for its server did not end: ${JSON.stringify(seen)}`);
  } finally {
    for (const each of [call, ...Object.values(words)]) model.release(each);
  }
}

/** The person ends the session while the plugin still looks for its server. No process of the session stays. */
async function endedWithoutAServer(scenarios: Scenarios, dir: string): Promise<void> {
  const host = scenarios.host(join(dir, "ended-without-a-server"), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const running = (): string[] =>
    owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`))
      .map(({ argv }) => argv.join(" ").slice(0, 200))
      // The row's own driver holds the terminal and lives on.
      .filter((each) => /^\S*(claude|bun|node)\b/.test(each) && !/\/host-records-agent\.ts\b/.test(each));
  await killServers(host);
  const killedAt = Date.now();
  await Bun.sleep(FIRST_SEARCH_MS);
  const before = running();
  if (before.length === 0) throw new Refusal("The row does not see the session's own process");
  await host.press("-l", "/exit");
  await Bun.sleep(1_000);
  await host.press("Enter");
  const leftAt = Date.now();
  const isGone = await soon(() => running().length === 0, HEARS_MS);
  const seen = { awayMs: leftAt - killedAt, before, isGone, goneAfterMs: isGone ? Date.now() - leftAt : null, after: running() };
  record(join(host.dir, "ended-without-a-server.jsonl"), { at: Date.now(), ...seen });
  assert(isGone, `A process stays after the session's end: ${JSON.stringify(seen)}`);
  assert(seen.goneAfterMs! < 15_000, `The session ends late without its server: ${JSON.stringify(seen)}`);
}

type Standing = { pid: number; sessionId: string | null; listens: string[]; connected: string[] };

/** The session that Claude Code named to a server of the plugin, and that server's sockets for the plugin's part inside Claude Code. */
function serverStanding(pid: number): Standing | null {
  try {
    const sessionId =
      readFileSync(`/proc/${pid}/environ`, "utf8")
        .split("\0")
        .find((each) => each.startsWith("CLAUDE_CODE_SESSION_ID="))
        ?.slice("CLAUDE_CODE_SESSION_ID=".length) ?? null;
    const inodes = new Set(
      readdirSync(`/proc/${pid}/fd`).flatMap((fd) => {
        try {
          return /^socket:\[(\d+)\]$/.exec(readlinkSync(`/proc/${pid}/fd/${fd}`))?.[1] ?? [];
        } catch {
          return [];
        }
      })
    );
    const own = readFileSync("/proc/net/unix", "utf8")
      .split("\n")
      .map((line) => line.trim().split(/\s+/))
      .filter((parts) => inodes.has(parts[6] ?? "") && /\/ce-[0-9a-f]+\.sock$/.test(parts[7] ?? ""));
    const names = (of: string[][]): string[] => [...new Set(of.map((parts) => parts[7]!.split("/").at(-1)!))];
    return {
      pid,
      sessionId,
      listens: names(own.filter((parts) => parts[3] === "00010000")),
      connected: names(own.filter((parts) => parts[5] === "03")),
    };
  } catch (error) {
    if (["ENOENT", "ESRCH", "EACCES", "EPERM"].includes((error as NodeJS.ErrnoException).code ?? "")) return null;
    throw error;
  }
}
const serverStandings = (host: Host): Standing[] => serversOf(host).flatMap(({ pid }) => serverStanding(pid) ?? []);

type Moved = "a-clear" | "a-resume" | "two-clears" | "a-branch" | "a-clear-without-a-server" | "a-resume-without-a-server" | "a-resume-into-a-turn";
const SWITCHES = "session-switches.jsonl";
const SLOW_HOOK_ENDS = "slow-hook-ends.txt";
const PARTS_MEET_LATER_MS = 1_500;

/** The person asks Claude Code for its MCP servers again, unless it has started the plugin's by itself. */
async function serverStartedAgain(host: Host): Promise<{ cameByItself: boolean; isStarted: boolean }> {
  const cameByItself = serversOf(host).length > 0;
  if (!cameByItself) {
    await host.press("-l", "/mcp reconnect all");
    await Bun.sleep(1_000);
    await host.press("Enter");
    await soon(() => serversOf(host).length > 0, HEARS_MS);
  }
  return { cameByItself, isStarted: serversOf(host).length > 0 };
}

async function registered({ rig }: Scenarios, session: string): Promise<Json | null> {
  const answer = await fetch(`${rig.listener}/v1/registry/${session}`, { signal: AbortSignal.timeout(10_000) });
  return answer.ok ? ((await answer.json()) as Json) : null;
}

interface Terminal {
  /** The host with the process. */
  readonly host: Host;
  /** The session that the process has now. */
  readonly next: Host;
  readonly first: Standing[];
  readonly tookMailBetween: boolean | null;
  /** The server died before the session changed, and Claude Code can have started a new one by itself since. */
  readonly died?: { readonly at: number; readonly switchedAt: number; readonly server: NewServer | null };
  /** The person started a turn right after the change of session, and its command runs since then. */
  readonly turnRanAt?: number;
}

interface NewServer {
  readonly cameAt: number;
  readonly pids: readonly number[];
}

/** Kills the server, and gives the time. None has run for `awayMs` when it returns, so the plugin's other part looks for one only now and then. */
async function serverDies(host: Host, awayMs: number): Promise<number> {
  await killServers(host);
  const at = Date.now();
  await Bun.sleep(awayMs);
  if (serversOf(host).length > 0) throw new Refusal("Claude Code started the server by itself before the session changed");
  return at;
}

/** The first server of the plugin that runs again. */
async function serverComes(host: Host): Promise<NewServer | null> {
  for (const end = Date.now() + HEARS_MS; Date.now() < end; await Bun.sleep(100)) {
    const pids = serversOf(host).map(({ pid }) => pid);
    if (pids.length > 0) return { cameAt: Date.now(), pids };
  }
  return null;
}

/** The session that Claude Code's own word names as the one after a `/clear`. */
async function sessionNamedAtTheClear(dir: string): Promise<string> {
  for (const end = Date.now() + HEARS_MS; Date.now() < end; await Bun.sleep(50)) {
    const named = jsonl(readFileSync(join(dir, SWITCHES), "utf8")).find(
      ({ hook_event_name, source }) => hook_event_name === "SessionStart" && source === "clear"
    );
    if (named !== undefined) return named.session_id as string;
  }
  throw new Refusal("Claude Code named no session after the /clear");
}

/** Claude Code's own word on each start and each end of a session goes into a file of `dir`. */
function reportsItsSessions(host: Host, dir: string, slowSeconds = 0): void {
  const report = `input=$(cat); printf '%s\\n' "$input" >> '${join(dir, SWITCHES)}'`;
  const hooks = [{ hooks: [{ type: "command", command: "sh", args: ["-c", report], timeout: 20 }] }];
  const slow = `sleep ${slowSeconds}; date +%s%3N >> '${join(dir, SLOW_HOOK_ENDS)}'`;
  const starts = slowSeconds === 0 ? hooks : [...hooks, { hooks: [{ type: "command", command: "sh", args: ["-c", slow], timeout: slowSeconds + 20 }] }];
  host.files["cwd/.claude/settings.json"] = JSON.stringify({ hooks: { SessionStart: starts, SessionEnd: hooks } });
}

/** A terminal whose session is another one than that in which its process began. `writes` has the person write to the session that comes. */
async function terminalThatMoved(
  scenarios: Scenarios,
  dir: string,
  moved: Moved,
  awayMs: number,
  call: string,
  writes: (session: string) => Promise<void>
): Promise<Terminal> {
  const host = scenarios.host(dir, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, dir);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const first = serverStandings(host);
  if (moved === "a-clear-without-a-server") {
    const at = await serverDies(host, awayMs);
    const switchedAt = Date.now();
    const came = serverComes(host);
    // The person's message goes out as soon as the new session has a name, so before a new server can speak for it.
    const [next, named] = await Promise.all([
      sessionAfterClear(scenarios, host, "/clear", false),
      sessionNamedAtTheClear(dir).then(async (session) => {
        await writes(session);
        return session;
      }),
    ]);
    if (named !== next.id) throw new Refusal(`Claude Code names ${named} after the /clear, and the session is ${next.id}`);
    return { host, next, first, tookMailBetween: null, died: { at, switchedAt, server: await came } };
  }
  const next = await sessionAfterClear(
    scenarios,
    host,
    moved === "a-branch" ? `/branch host-records-${randomUUID().slice(0, 8)}` : "/clear"
  );
  await orRefuse("The session after the /clear stays busy", async () => !(await isBusy(host)));
  if (moved === "a-clear" || moved === "a-branch") return { host, next, first, tookMailBetween: null };
  if (moved === "two-clears") {
    const killed = (await registered(scenarios, next.id))?.client_instance_id;
    await killServers(host);
    if ((await serverStartedAgain(host)).cameByItself) throw new Refusal("Claude Code started the server by itself");
    // The killed server's entry stays for a while, so only an entry of the new one counts.
    const tookMailBetween = await soon(async () => {
      const entry = await registered(scenarios, next.id);
      return entry !== null && entry.client_instance_id !== killed && (entry.capabilities ?? []).includes("steer");
    }, COMES_WITHIN_MS);
    const last = await sessionAfterClear(scenarios, host);
    await orRefuse("The session after the second /clear stays busy", async () => !(await isBusy(host)));
    return { host, next: last, first, tookMailBetween };
  }
  await host.kill();
  await next.start(true);
  await answered(scenarios, next, `before-the-resume-${randomUUID()}`);
  const ofTheNext = serverStandings(next);
  if ((await registered(scenarios, host.id)) !== null)
    throw new Refusal("The listener still lists the session that the /resume opens");
  if (moved === "a-resume-without-a-server" || moved === "a-resume-into-a-turn") {
    await writes(host.id);
    const at = await serverDies(next, awayMs);
    const switchedAt = Date.now();
    const came = serverComes(next);
    await next.prompt(`/resume ${host.id}`);
    await orRefuse("The terminal did not open the session of the /resume", () =>
      jsonl(readFileSync(join(dir, SWITCHES), "utf8")).some(
        ({ hook_event_name, source, session_id }) =>
          hook_event_name === "SessionStart" && source === "resume" && session_id === host.id
      )
    );
    const server = await came;
    const terminal = { host: next, next: host, first: ofTheNext, tookMailBetween: null, died: { at, switchedAt, server } };
    if (moved === "a-resume-without-a-server") return terminal;
    if (server === null) throw new Refusal("Claude Code started no server by itself after the /resume");
    scenarios.model.holdShell(call);
    await next.prompt(`HOST-RECORDS-SHELL:${call}`).catch((error: unknown) => {
      throw new Refusal(`The terminal took no prompt after the /resume: ${error}`);
    });
    await orRefuse("The agent ran no tool after the /resume", () => scenarios.model.ran(call) > 0);
    return { ...terminal, turnRanAt: Date.now() };
  }
  await next.prompt(`/resume ${host.id}`);
  await Bun.sleep(QUIET_MS);
  await orRefuse("The listener does not list the resumed session", async () => (await registered(scenarios, host.id)) !== null);
  await orRefuse("The resumed session stays busy", async () => !(await isBusy(next)));
  return { host: next, next: host, first: ofTheNext, tookMailBetween: null };
}

/** The new session's own notes that a person's message is handled. */
const completionsOf = async (host: Host, messageId: string): Promise<string[]> =>
  hostRecords(await host.stored("records"))
    .filter(({ kind, payload }) => kind === "completion" && payload.identity.person?.id === messageId)
    .map(({ payload }) => String(payload.outcome.kind));

/**
 * The terminal's session changes, by `/clear` or `/resume`, and later the plugin's server dies, or it is dead already at the `/clear`. The
 * person starts it again from `/mcp`, so Claude Code itself starts the new server. The part of the plugin inside Claude Code has lived on
 * since before the change. A message that comes while no server runs and one that comes after it reach the agent once, and the session
 * notes each as handled.
 */
async function serverAwayAfterAMove(scenarios: Scenarios, dir: string, moved: Moved, awayMs: number): Promise<void> {
  const call = randomUUID();
  try {
    await awayAfterAMove(scenarios, dir, moved, awayMs, call);
  } finally {
    scenarios.model.release(call);
  }
}

/** `call` marks the command of a turn that the row holds. */
async function awayAfterAMove(scenarios: Scenarios, dir: string, moved: Moved, awayMs: number, call: string): Promise<void> {
  const { model, relay } = scenarios;
  const own = join(dir, `${moved}-away-for-${awayMs / 1_000}-seconds`);
  const asked = model.requests.length;
  const hasIt = (which: string): boolean => {
    const { itself, quotes } = whatTheAgentHad(scenarios, which, asked);
    return itself + quotes > 0;
  };
  const words = { before: tag("before-the-server-dies"), meanwhile: tag("while-no-server-runs"), after: tag("after-it") };
  type Name = keyof typeof words;
  const ids: Partial<Record<Name, string>> = {};
  const notSent: Partial<Record<Name, string>> = {};
  const states: Partial<Record<Name, string[]>> = {};
  const take = async (name: Name, session: string): Promise<boolean> => {
    await relay
      .post(relay.rig.dispatch, `/api/v1/agents/${session}/messages`, { body: words[name], delivery: "steer" }, true)
      .then(
        async ({ id }) => {
          // Dispatch stores a message to a session without the plugin's part in Claude Code, and marks its delivery as failed.
          await Bun.sleep(FAILS_WITHIN_MS);
          const { message } = await relay.messageThread(id as string);
          const deliveries = message.deliveries as Json[];
          states[name] = deliveries.map(({ state }) => String(state));
          if (deliveries.length > 0 && deliveries.every(({ state }) => state === "failed"))
            notSent[name] = String(deliveries.at(-1)!.error).slice(0, 300);
          else ids[name] = id as string;
        },
        (error: unknown) => (notSent[name] = String(error).slice(0, 300))
      );
    return ids[name] !== undefined;
  };
  // The plugin's two parts have met once the session's new server offers "steer".
  const partsMet: { at: number | null } = { at: null };
  const watched: Promise<unknown>[] = [];
  const watchTheMeeting = (session: string, killed?: string): void => {
    const isMet = async (): Promise<boolean> => {
      const entry = await registered(scenarios, session).catch(() => null);
      return entry !== null && entry.client_instance_id !== killed && (entry.capabilities ?? []).includes("steer");
    };
    watched.push(soon(isMet, COMES_AGAIN_MS).then((hasMet) => (partsMet.at = hasMet ? Date.now() : null)));
  };
  const meanwhileRead: { at: number | null } = { at: null };
  const { host, next, first, tookMailBetween, died, turnRanAt } = await terminalThatMoved(scenarios, own, moved, awayMs, call, async (session) => {
    watchTheMeeting(session);
    watched.push(
      soon(() => hasIt(words.meanwhile), COMES_AGAIN_MS).then((isRead) => (meanwhileRead.at = isRead ? Date.now() : null))
    );
    await take("meanwhile", session);
  });
  const isTaken = (name: Name): Promise<boolean> => take(name, next.id);
  const cameAfterMs: Json = {};
  const comes = async (name: Name, since: number): Promise<void> => {
    cameAfterMs[name] = (await soon(() => hasIt(words[name]), COMES_AGAIN_MS)) ? Date.now() - since : null;
  };
  const isTakenBefore = died === undefined ? await soon(() => isTaken("before"), COMES_WITHIN_MS) : null;
  const isNoted = async (name: Name): Promise<boolean> => (await completionsOf(next, ids[name]!)).length > 0;
  if (isTakenBefore) {
    await comes("before", Date.now());
    await soon(() => isNoted("before"), COMES_WITHIN_MS);
  }
  if (turnRanAt === undefined) await orRefuse("The session stays busy before its server dies", async () => !(await isBusy(host)));
  const afterTheClear = serverStandings(host);
  const killed = (await registered(scenarios, next.id).catch(() => null))?.client_instance_id;
  if (died === undefined) await killServers(host);
  const killedAt = died?.at ?? Date.now();
  if (died === undefined) {
    await isTaken("meanwhile");
    await Bun.sleep(Math.max(0, killedAt + awayMs - Date.now()));
  }
  const { cameByItself, isStarted } = await serverStartedAgain(host);
  const backAt = died?.server?.cameAt ?? Date.now();
  const isTheSameServer = (): boolean =>
    died === undefined || died.server === null || serversOf(host).some(({ pid }) => died.server!.pids.includes(pid));
  const wasTheSameServer = isTheSameServer();
  if (died === undefined) watchTheMeeting(next.id, killed);
  await Bun.sleep(SETTLE_MS);
  const second = serverStandings(host);
  await host.capture("the-server-is-back");
  let inTheTurn: Json | null = null;
  if (turnRanAt !== undefined) {
    await soon(() => partsMet.at !== null, COMES_WITHIN_MS);
    await Bun.sleep(QUIET_MS);
    await host.capture("the-message-waits-for-the-turn");
    inTheTurn = {
      partsMetAfterTheTurnRanMs: partsMet.at === null ? null : partsMet.at - turnRanAt,
      isReadBefore: hasIt(words.meanwhile),
      isNotedBefore: ids.meanwhile !== undefined && (await isNoted("meanwhile")),
      releasedAt: Date.now(),
    };
    model.release(call);
  }
  const meanwhileComes = ids.meanwhile === undefined || died !== undefined ? undefined : comes("meanwhile", backAt);
  // A session that the listener lists can take mail again only once the plugin's two parts have met.
  const takesMailAfterMs = (await soon(() => isTaken("after"), COMES_WITHIN_MS)) ? Date.now() - backAt : null;
  const sentAt = Date.now() - FAILS_WITHIN_MS;
  if (ids.after !== undefined) await comes("after", sentAt);
  await meanwhileComes;
  await Promise.all(watched);
  if (died !== undefined && ids.meanwhile !== undefined)
    cameAfterMs.meanwhile = meanwhileRead.at === null ? null : meanwhileRead.at - (inTheTurn?.releasedAt ?? backAt);
  const isOneServer = wasTheSameServer && isTheSameServer();
  // A server has the message once it answers the listener.
  const answers = relay.deliveries
    .filter((each) => each.session === next.id && String(each.data).includes(words.meanwhile))
    .flatMap((each) => relay.answers(each).map(({ at }) => at as number));
  const serverHasItAfterMs = answers.length === 0 ? null : Math.min(...answers) - backAt;
  const partsMetAfterMs = partsMet.at === null ? null : partsMet.at - backAt;
  await soon(async () => {
    for (const name of Object.keys(ids) as Name[]) if (hasIt(words[name]) && !(await isNoted(name))) return false;
    return true;
  }, COMES_WITHIN_MS);
  await Bun.sleep(QUIET_MS);
  await host.capture("after-the-last-message");
  if (inTheTurn !== null) {
    const goesOn = model.requests.slice(asked).find((each) => reads(each, `HOST-RECORDS-SHELL-RAN ${call}`));
    const inIt = goesOn === undefined ? null : howItStandsIn(goesOn, words.meanwhile);
    inTheTurn.withTheCommandsResult = inIt === null ? null : inIt.itself + inIt.quotes;
    const accepted = hostRecords(await next.stored("records")).find(
      ({ kind, payload }) => kind === "acceptance-attempt" && payload.identity.person?.id === ids.meanwhile
    );
    inTheTurn.acceptedAfterThePartsMetMs = accepted === undefined || partsMet.at === null ? null : accepted.recordedAt - partsMet.at;
  }
  const atTheEnd = serverStandings(host);
  const look = async (): Promise<Json> => {
    const seen: Json = {};
    for (const name of Object.keys(ids) as Name[])
      seen[name] = {
        isRead: hasIt(words[name]),
        most: whatTheAgentHad(scenarios, words[name], asked),
        completions: await completionsOf(next, ids[name]!),
        ...(await toldAtTheEnd(scenarios, ids[name]!)),
      };
    return seen;
  };
  const inTheSession = await look();
  const seen: Json = {
    moved,
    serverCameAfterTheSwitchMs: died === undefined || died.server === null ? null : died.server.cameAt - died.switchedAt,
    isOneServer,
    states,
    switches: jsonl(readFileSync(join(own, SWITCHES), "utf8")).map(({ hook_event_name, source, reason, session_id }) => ({
      event: hook_event_name,
      why: source ?? reason,
      session: session_id,
    })),
    tookMailBetween,
    awayMs: backAt - killedAt,
    cameByItself,
    isStarted,
    sessions: { before: host.id, next: next.id },
    servers: { first, afterTheClear, second, atTheEnd },
    registry: { before: await registered(scenarios, host.id), next: await registered(scenarios, next.id) },
    notSent,
    serverHasItAfterMs,
    partsMetAfterMs,
    takesMailAfterMs,
    cameAfterMs,
    inTheTurn,
    inTheSession,
  };
  const evidence = join(dir, "server-away-after-a-clear.jsonl");
  record(evidence, { at: Date.now(), words, ...seen });
  await host.kill();
  await next.start(true);
  await soon(() => (Object.keys(ids) as Name[]).every((name) => hasIt(words[name])), HEARS_MS);
  await goOn(scenarios, next, "after-the-restart");
  await Bun.sleep(QUIET_MS);
  seen.afterARestart = await look();
  record(evidence, { at: Date.now(), words, ...seen });
  await next.capture("final");
  const { registry: _, ...rest } = seen;
  const said = `${moved}: ${JSON.stringify(rest)}`;
  const refuseWhatNeverHappened = (): void => {
    if (first.length === 0 || first.some(({ sessionId, listens }) => sessionId === null || listens.length === 0))
      throw new Refusal(`The row cannot read a server's session and socket: ${said}`);
    if (died === undefined && cameByItself) throw new Refusal(`Claude Code started the server by itself: ${said}`);
    if (ids.meanwhile === undefined) throw new Refusal(`Dispatch took no message while no server ran: ${said}`);
  };
  if (died !== undefined) {
    refuseWhatNeverHappened();
    if (!isOneServer) throw new Refusal(`More than one server came after the change of session: ${said}`);
    // The new server must have the message well before it hears what the plugin's other part kept from the time without a server.
    if (inTheSession.meanwhile.isRead && serverHasItAfterMs === null)
      throw new Refusal(`The row did not see when the server had the message: ${said}`);
    if (serverHasItAfterMs !== null && partsMetAfterMs !== null && partsMetAfterMs - serverHasItAfterMs < PARTS_MEET_LATER_MS)
      throw new Refusal(`The plugin's two parts met too soon after the server had the message: ${said}`);
    if (inTheTurn !== null) {
      const { partsMetAfterTheTurnRanMs: metAfterMs, isReadBefore } = inTheTurn;
      if (isReadBefore || (metAfterMs !== null && metAfterMs <= 0))
        throw new Refusal(`The message did not wait for a turn that ran before the plugin's two parts met: ${said}`);
      assert(!inTheTurn.isNotedBefore, `The message is noted as handled before the agent had it: ${said}`);
    }
  }
  assert(isStarted && second.length > 0 && atTheEnd.length > 0, `The session has no server again: ${said}`);
  if (isTakenBefore !== null)
    assert(isTakenBefore && cameAfterMs.before !== null, `The session gets no message before its server dies: ${said}`);
  assert(ids.after !== undefined, `The session takes no message after its server is back: ${said}`);
  assert(inTheSession.after.isRead, `A message does not reach the session whose server is back: ${said}`);
  if (ids.meanwhile !== undefined)
    assert(
      inTheSession.meanwhile.isRead || inTheSession.meanwhile.told.length > 0,
      `The person hears nothing of the message that came while no server ran: ${said}`
    );
  if (died !== undefined)
    assert(inTheSession.meanwhile.isRead, `The agent does not read the message that waited for the session's server: ${said}`);
  for (const [name, each] of Object.entries(inTheSession) as [string, Json][])
    if (each.isRead)
      assert.deepEqual(each.completions, ["conversation"], `The session does not note once that "${name}" is handled: ${said}`);
  if (inTheTurn !== null)
    assert.equal(
      inTheTurn.withTheCommandsResult,
      1,
      `The message does not stand once in the request that goes on with the running turn: ${said}`
    );
  for (const at of [inTheSession, seen.afterARestart])
    for (const [name, each] of Object.entries(at) as [string, Json][])
      assert(each.most.itself <= 1 && each.most.quotes <= 1, `The agent reads "${name}" twice: ${said}`);
  for (const [name, ms] of Object.entries(cameAfterMs))
    assert(
      (ms !== null && ms <= COMES_WITHIN_MS) || (!inTheSession[name].isRead && inTheSession[name].told.length > 0),
      `"${name}" took too long once the server was back: ${said}`
    );
  refuseWhatNeverHappened();
}

function onlyInATerminal(isTerminal: boolean): void {
  assert(isTerminal, "Only a terminal has an Esc and a /resume");
}

export async function claudeEndedInTheHook(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => endedBeforeItsRequest(scenarios, dir, from, "hook")),
    1
  );
}

export async function claudeLeftByTheConversation(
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

export async function claudeCardsBesideASideQuestion(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["in-the-call", "at-its-start"] as const).map(
      (when) => () => besideASideQuestion(scenarios, dir, when)
    ),
    1
  );
}

export async function claudeThinksFirst(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => thinksFirst(scenarios, dir, from)),
    1
  );
}

export async function claudeRequestFails(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    ([529, 400] as const).flatMap((status) =>
      SENDERS.flatMap((from) =>
        [false, true].map((dies) => () => requestFails(scenarios, dir, from, status, dies))
      )
    ),
    1
  );
}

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

/** The card can stand below a typed prompt whose turn compacts, so what takes that prompt back could take the card too. */
export const claudeTakenBackAfterACompaction = endsEarly(
  "typed-and-compacts",
  ["types-on", "dies"],
  1
);

export const claudeTakenBackAfterAnOverflow = endsEarly(
  "typed-and-overflows",
  ["types-on", "dies"],
  1
);

export const claudeEndedInTheCompaction = endsEarly("compaction", ["types-on", "dies"], 1);

export const claudeClearedInTheCompaction = endsEarly("compaction", ["clears"], 1);

export async function claudeEndedInALaterCompaction(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["fails", "by-esc"] as const).flatMap((ends) =>
      (["types-on", "dies"] as const).flatMap((next) =>
        SENDERS.map((from) => () => endedInALaterCompaction(scenarios, dir, from, ends, next))
      )
    ),
    1
  );
}

export async function claudeServerComesBack(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await serverComesBack(scenarios, dir);
}

export async function claudeInALongCompaction(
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

export async function claudeDroppedAfterAStop(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["a-typed-prompt", "another-agent"] as const).flatMap((startedBy) =>
      (["before-the-next-prompt", "in-the-next-turn"] as const).map(
        (answers) => () => droppedAfterAStop(scenarios, dir, startedBy, answers)
      )
    ),
    1
  );
}

export async function claudeQuotedThenCompacted(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["at-the-start", "after-a-refusal"] as const).map(
      (compacts) => () => quotedThenCompacted(scenarios, dir, compacts)
    ),
    1
  );
}

export async function claudeRefusedUntilTheTurnEnds(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await refusedUntilTheTurnEnds(scenarios, dir);
}

export async function claudeStepsFail(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    [
      ...(["at-its-own-turn", "in-a-turn", "once"] as const).flatMap((when) =>
        SENDERS.map((from) => () => stepsFail(scenarios, dir, from, when))
      ),
      ...SENDERS.map((from) => () => stepHookThrows(scenarios, dir, from)),
    ],
    1
  );
}

export async function claudeEscapedBeforeASwitch(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    [() => escapedBeforeASwitch(scenarios, dir, "person")],
    1
  );
}

export async function claudeWaitsBehindALine(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await waitsBehindALine(scenarios, dir);
}

const SOON_AFTER_MS = 20_000;

/**
 * A person's message waits while the agent's tool runs, and the plugin's server dies. The next server does not know the message's line, so the plugin
 * refuses it and writes the message anew. Before that it asks the server for the older write, and the server's own copy of the message comes in
 * that moment. The agent reads the message once: in the turn that still runs, or soon after a turn that has ended meanwhile. Or a person stops the
 * turn in that moment. Then the agent never reads a message that the person was told did not run.
 */
async function comesAgainWhileItsRowWaits(scenarios: Scenarios, dir: string, where: "in-the-running-turn" | "after-the-turn" | "stopped-in-that-moment"): Promise<void> {
  const { model, relay } = scenarios;
  if (!["unknown-line", "unknown-write", "a-turn"].every((each) => holdsAt(scenarios.rig.plugin, each)))
    throw new Refusal("This build has no hold for the question of a write, or for a message that is handed over");
  const isInTheTurn = where !== "after-the-turn";
  const host = scenarios.host(join(dir, `its-row-waits-${where}`), true);
  addSecondPlugin(host, model.url, "first");
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  await orRefuse("The second plugin does not run", () => model.isPluginReady());
  const unwatch = relay.watchTurns(host.id);
  const [call, later] = [randomUUID(), randomUUID()] as const;
  const typed = tag("typed-first");
  const words = tag("of-a-person");
  model.holdShell(call);
  model.holdShell(later);
  const { steer, letGo, events } = heldBuild(host, jsonl(await host.file("events")).length);
  try {
    await host.prompt(`${typed} HOST-RECORDS-SHELL:${call}`);
    await orRefuse("The agent ran no tool", () => model.ran(call) > 0);
    const asked = model.requests.length;
    const copies = (): number => relay.deliveries.filter(({ data }) => data.includes(words)).length;
    const { rows } = shows(scenarios, host, words, asked);
    // The note that a person withdrew the message names its words too.
    const hasTheMessage = (each: Json): boolean => {
      if (!reads(each, words)) return false;
      const { itself, quotes } = howItStandsIn(each, words);
      return itself + quotes > 0;
    };
    const firstRead = (): number | undefined => model.requests.slice(asked).find(hasTheMessage)?.at;
    const sent = await send(scenarios, host, "person", words);
    await Bun.sleep(SETTLE_MS);
    if (firstRead() !== undefined || linesOf(scenarios, words, 0).length > 0) throw new Refusal("The message did not wait in the queue");
    const handOvers = async (): Promise<Json[]> => (await events("hand-over")).filter(({ identity }) => identity?.person?.id === sent.messageId);
    const questions = (): Promise<Json[]> => events("unknown-write");
    const older = (await handOvers()).map(({ pid }) => pid);
    if (older.length === 0) throw new Refusal("The first server did not hand the message over");
    const running =
      where !== "stopped-in-that-moment"
        ? undefined
        : await relay.heldTurn(host).catch((error: unknown) => {
            throw new Refusal(`No turn that Dispatch can stop: ${error}`);
          });
    await killServers(host);
    // The line that stands for a refused message can be the last thing that the model sees after the tool's result.
    if (isInTheTurn) for (const each of [call, REPLACED]) model.callsAgain.set(each, later);
    model.release(call);
    await Bun.sleep(SETTLE_MS);
    // The question of the line passes. The one for the write that follows is held beside the server's copy.
    steer(["hand-over", "unknown-write"], "hold");
    await host.press("-l", "/mcp reconnect all");
    await Bun.sleep(1_000);
    await host.press("Enter");
    await orRefuse("The plugin did not ask for the older write", async () => (await questions()).length > 0);
    const ofTheWrite = (await questions())[0]!;
    const [ofTheLine] = await events("unknown-line");
    if (ofTheLine === undefined || ofTheLine.at > ofTheWrite.at) throw new Refusal("The new server was not asked to save the line first");
    await orRefuse("The new server has no copy of the message", async () => (await handOvers()).some(({ pid }) => !older.includes(pid)));
    if (isInTheTurn) await orRefuse("The agent ran no second tool", () => model.ran(later) > 0);
    else await orRefuse("The turn does not end", async () => !(await isBusy(host)));
    const wasReadBefore = firstRead() !== undefined;
    const copyAt = Date.now();
    steer("unknown-write", "hold");
    await Bun.sleep(SETTLE_MS);
    const questionsBefore = (await questions()).length;
    if (running !== undefined) {
      const stoppedAt = Date.now();
      let stopAnsweredAfterMs = Number.NaN;
      const stopping = relay
        .interrupt(host.id, running.frame.turnId)
        .catch((error: unknown): Json => ({ outcome: "failed", error: String(error) }))
        .finally(() => {
          stopAnsweredAfterMs = Date.now() - stoppedAt;
        });
      await soon(() => model.cutShells.has(later), 2_000);
      await Bun.sleep(500);
      const wentOnAfterMs = Date.now() - stoppedAt;
      letGo();
      const stopped = await stopping;
      const end = await endOf(scenarios, sent, stopped);
      model.release(later);
      await host.capture("after-the-stop");
      await Bun.sleep(QUIET_MS * 2);
      const readByItselfAt = firstRead();
      const startedByItself = model.requests
        .slice(asked)
        .filter((each) => each.at > stoppedAt && isTurn(each) && [words, REPLACED, TAKEN_BACK].some((part) => lastWords(each).includes(part)))
        .map(({ at }) => at - stoppedAt);
      const next = await typedOn(scenarios, host, "the-session-goes-on", words);
      await Bun.sleep(QUIET_MS);
      await comesOnceMore(scenarios, sent);
      const seen = {
        where,
        questionsBefore,
        writeAskedAfterMs: ofTheWrite.at - ofTheLine.at,
        copyDuringTheQuestion: { afterMs: copyAt - ofTheWrite.at, beforeTheStopMs: stoppedAt - copyAt },
        wasReadBefore,
        stopped,
        stopAnsweredAfterMs,
        wentOnAfterMs,
        toolEndedAfterMs: (model.cutShells.get(later) ?? Number.NaN) - stoppedAt,
        startedByItself,
        ...end,
        ...(await toldAtTheEnd(scenarios, sent.messageId!)),
        copies: copies(),
        handOvers: (await handOvers()).map(({ at, pid, recordIds }) => ({ afterMs: at - stoppedAt, isByTheNewServer: !older.includes(pid), form: String(recordIds) })),
        readByItselfAfterMs: readByItselfAt === undefined ? null : readByItselfAt - stoppedAt,
        isRead: firstRead() !== undefined,
        doneAfterMs: (doneAt(scenarios, host, words) ?? Number.NaN) - stoppedAt,
        mostInOneRequest: whatTheAgentHad(scenarios, words, asked),
        requests: model.requests.slice(asked).filter((each) => holds(each, words)).map(({ at }) => at - stoppedAt),
        lines: linesOf(scenarios, words, stoppedAt),
        rows: await rows(),
        next,
      };
      record(join(host.dir, "unsaved-line.jsonl"), { at: Date.now(), then: "comes-again-while-its-row-waits", words, ...seen });
      await host.capture("final");
      const said = JSON.stringify(seen);
      const isToldNotRun = end.isTakenBack || seen.isWithdrawn || seen.told.some(saysNotRun);
      if (wasReadBefore) throw new Refusal(`The agent had the message before the Stop: ${said}`);
      assert(stopped.outcome !== "stopped" || startedByItself.length === 0, `A turn for the message started by itself after the Stop: ${said}`);
      if (next.didThePromptCarryIt || next.wasInComposer) throw new Refusal(`The composer or the driver's prompt held the message: ${said}`);
      assert(!isToldNotRun || !seen.isRead, `The person reads that the message did not run, and the agent had it: ${said}`);
      assert(
        seen.mostInOneRequest.itself <= 1 && seen.mostInOneRequest.quotes <= 1 && seen.mostInOneRequest.withdrawals <= 1,
        `The agent reads the message twice after the Stop: ${said}`
      );
      assert(isToldNotRun || end.isNotKnown || (seen.isRead && Number.isFinite(seen.doneAfterMs)), `The person is told nothing of the message: ${said}`);
      if (stopped.outcome !== "stopped") throw new Refusal(`The Stop ended no turn: ${said}`);
      if (!(seen.toolEndedAfterMs < wentOnAfterMs)) throw new Refusal(`The question was let go before the Stop ended the tool: ${said}`);
      return;
    }
    const letGoAt = Date.now();
    letGo();
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-question-is-answered");
    const releasedAt = Date.now();
    model.release(later);
    const nextRequest = (): Json | undefined =>
      model.requests.slice(asked).find((each) => isTurn(each) && JSON.stringify(each.input.messages).includes(`HOST-RECORDS-SHELL-RAN ${later}`));
    if (isInTheTurn) await orRefuse("The turn asked the model nothing after its second call", () => nextRequest() !== undefined);
    await soon(() => firstRead() !== undefined, COMES_AGAIN_MS);
    await soon(() => doneAt(scenarios, host, words) !== undefined, COMES_AGAIN_MS);
    await Bun.sleep(QUIET_MS * 2);
    const readAt = firstRead();
    const doneAtFirst = doneAt(scenarios, host, words);
    await host.capture("after-it");
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await Bun.sleep(QUIET_MS);
    const inTheTurn = nextRequest();
    const seen = {
      where,
      questionsBefore,
      writeAskedAfterMs: ofTheWrite.at - ofTheLine.at,
      copyDuringTheQuestion: { afterMs: copyAt - ofTheWrite.at, beforeItsAnswerMs: letGoAt - copyAt },
      wasReadBefore,
      copies: copies(),
      handOvers: (await handOvers()).map(({ at, pid, recordIds }) => ({ afterMs: at - letGoAt, isByTheNewServer: !older.includes(pid), form: String(recordIds) })),
      releasedAfterMs: releasedAt - letGoAt,
      readAfterMs: readAt === undefined ? null : readAt - letGoAt,
      doneAfterMs: doneAtFirst === undefined ? null : doneAtFirst - letGoAt,
      inTheNextRequestOfTheTurn: inTheTurn === undefined ? null : howItStandsIn(inTheTurn, words),
      mostInOneRequest: whatTheAgentHad(scenarios, words, asked),
      requests: model.requests.slice(asked).filter((each) => holds(each, words)).map(({ at }) => at - letGoAt),
      isReplaced: [...model.requests.slice(asked).map(({ input }) => input.messages), ...model.toldByThePlugin].some((each) => JSON.stringify(each).includes(REPLACED)),
      lines: linesOf(scenarios, words, letGoAt),
      rows: await rows(),
      ...(await toldAtTheEnd(scenarios, sent.messageId!)),
      next,
    };
    record(join(host.dir, "unsaved-line.jsonl"), { at: Date.now(), then: "comes-again-while-its-row-waits", words, ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    if (wasReadBefore) throw new Refusal(`The agent had the message before the question for the older write was answered: ${said}`);
    if (!seen.isReplaced) throw new Refusal(`The plugin refused no line of the message: ${said}`);
    if (next.didThePromptCarryIt || next.wasInComposer) throw new Refusal(`The composer or the driver's prompt held the message: ${said}`);
    assert(seen.mostInOneRequest.itself <= 1 && seen.mostInOneRequest.quotes <= 1, `The agent reads the person's message twice: ${said}`);
    assert(readAt !== undefined, `The agent does not get the person's message by itself: ${said}`);
    assert(doneAtFirst !== undefined, `The agent read the message, and it does not count as done: ${said}`);
    if (isInTheTurn) {
      const { itself = 0, quotes = 0 } = seen.inTheNextRequestOfTheTurn ?? {};
      assert(itself + quotes > 0, `The person's message comes late, not in the turn that still ran: ${said}`);
    } else assert(readAt - letGoAt <= SOON_AFTER_MS, `The person's message comes late after the turn: ${said}`);
  } finally {
    letGo();
    model.callsAgain.clear();
    for (const each of [call, later, typed, words]) model.release(each);
    unwatch();
  }
}

export async function claudeUnsavedLine(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  const comesAgain = (): Promise<void> => unsavedOnItsLine(scenarios, dir, "a-new-server", "comes-again-while-its-line-waits");
  if (process.env.HOST_RECORDS_UNSAVED_LINE === "comes-again") {
    await comesAgain();
    return;
  }
  // These cases need a build that holds at two points at once, so they run only by their name.
  if (process.env.HOST_RECORDS_UNSAVED_LINE === "row-waits") {
    await sideBySide(
      (["in-the-running-turn", "after-the-turn", "stopped-in-that-moment"] as const).map((where) => () => comesAgainWhileItsRowWaits(scenarios, dir, where)),
      1
    );
    return;
  }
  if (process.env.HOST_RECORDS_UNSAVED_LINE === "idle") {
    await savedByNoServerWhenIdle(scenarios, dir);
    return;
  }
  await sideBySide(
    [
      comesAgain,
      () => savedByNoServerWhenIdle(scenarios, dir),
      () => unsavedOnItsLine(scenarios, dir, "a-new-server", "goes-on"),
      () => unsavedOnItsLine(scenarios, dir, "a-new-server", "goes-on-with-its-request-open"),
      () => unsavedOnItsLine(scenarios, dir, "a-new-server", "a-stop"),
      () => unsavedOnItsLine(scenarios, dir, "a-short-outage", "goes-on"),
      () => stoppedOnTheWayIn(scenarios, dir, "slow"),
      () => stoppedOnTheWayIn(scenarios, dir, "down-in-the-stop"),
      () => stoppedOnTheWayIn(scenarios, dir, "down-past-the-stop"),
      () => serverCameBackLate(scenarios, dir),
      () => endedWithoutAServer(scenarios, dir),
    ],
    1
  );
}

export async function claudeServerAwayAfterAClear(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  const only = process.env.HOST_RECORDS_MOVED;
  const ways = (
    [
      ["a-clear", 10_000],
      ["a-clear", FIRST_SEARCH_MS],
      ["a-resume", 10_000],
      ["two-clears", 10_000],
      ["a-branch", 10_000],
      ["a-clear-without-a-server", FIRST_SEARCH_MS],
      ["a-resume-without-a-server", FIRST_SEARCH_MS],
      ["a-resume-into-a-turn", FIRST_SEARCH_MS],
    ] as const
  ).filter(([moved]) => only === undefined || only === moved);
  if (ways.length === 0) throw new Refusal(`HOST_RECORDS_MOVED names no way of this row: ${only}`);
  await sideBySide(
    ways.map(([moved, awayMs]) => () => serverAwayAfterAMove(scenarios, dir, moved, awayMs)),
    2
  );
}

interface InTheMove {
  readonly from: Sender;
  readonly session: string;
  readonly words: string;
  readonly at: number;
  id?: string;
  refusal?: string;
}

/** The server takes the plugin's part inside Claude Code for gone after ten seconds without a request. */
const HELD_AT_MOST_MS = 8_000;

const LINK_MOVES = ["alone", "beside", "held"] as const;
type LinkMove = (typeof LINK_MOVES)[number];

/**
 * The person types `/clear`, and messages come before, during and after it. `alone`: with one terminal the plugin's server keeps its socket.
 * `beside`: a second terminal has the older session open, and its server needs that socket, so the first one moves to the new session's while
 * messages come. `held`: the same, with the move held at the moment when both sockets are open, and a turn ends meanwhile. Each message shows once.
 */
async function messagesWhileTheLinkMoves(scenarios: Scenarios, dir: string, how: LinkMove): Promise<void> {
  const isHeld = how === "held";
  const { model, relay } = scenarios;
  if (isHeld && !holdsAt(scenarios.rig.plugin, "mod-moves")) throw new Refusal("This build has no hold where the link moves");
  const own = join(dir, how);
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, own);
  await host.start();
  const opening = `before-it-${randomUUID()}`;
  await answered(scenarios, host, opening);
  const first = serverStandings(host).flatMap(({ listens }) => listens);
  const beside = how !== "alone" ? scenarios.host(join(own, "beside"), true, host.id, undefined, host.root) : null;
  if (beside !== null) {
    beside.isBeside = true;
    beside.pluginData = host.pluginData;
    await beside.start(true, scenarios.rig.plugin, false);
    await orRefuse("The second terminal starts no server", () => serversOf(beside).length > 0);
    await Bun.sleep(SETTLE_MS);
  }
  const asked = model.requests.length;
  const { steer, letGo, events } = heldBuild(host, jsonl(await host.file("events")).length);
  const sent: InTheMove[] = [];
  const sends = async (from: Sender, session: string, name: string): Promise<void> => {
    const each: InTheMove = { from, session, words: tag(name), at: Date.now() };
    sent.push(each);
    if (from === "agent") {
      await relay.publish(session, each.words);
      return;
    }
    await relay.post(relay.rig.dispatch, `/api/v1/agents/${session}/messages`, { body: each.words, delivery: "steer" }, true).then(
      ({ id }) => (each.id = id as string),
      (error: unknown) => (each.refusal = String(error).slice(0, 300))
    );
  };
  const hasIt = ({ words }: InTheMove): boolean => {
    const { itself, quotes } = whatTheAgentHad(scenarios, words, asked);
    return itself + quotes > 0;
  };
  const clearedAt = Date.now();
  const sockets: { afterMs: number; listens: string[] }[] = [];
  let isOver = false;
  const watching = (async (): Promise<void> => {
    for (; !isOver; await Bun.sleep(100)) {
      const listens = serverStandings(host).flatMap((each) => each.listens).sort();
      if (JSON.stringify(listens) === JSON.stringify(sockets.at(-1)?.listens)) continue;
      // One look can miss a socket, so a change counts only when a second look sees the same.
      await Bun.sleep(20);
      const again = serverStandings(host).flatMap((each) => each.listens).sort();
      if (JSON.stringify(listens) === JSON.stringify(again)) sockets.push({ afterMs: Date.now() - clearedAt, listens });
    }
  })();
  void watching.catch(() => undefined);
  let move: Json | null = null;
  const hasMoved = (): boolean => {
    const listens = sockets.at(-1)?.listens ?? [];
    return listens.length > 0 && !listens.some((each) => first.includes(each));
  };
  try {
    if (isHeld) steer("mod-moves", "hold");
    else if (beside === null) await sends("agent", host.id, "just-before-the-clear");
    await host.prompt("/clear");
    const session = await sessionNamedAtTheClear(own);
    const next = scenarios.host(join(own, "after-clear"), true, session, undefined, host.root);
    next.pluginData = host.pluginData;
    if (!isHeld)
      // Dispatch keeps a message to a session that the listener does not list yet.
      for (let count = 0; count < 10; count++) {
        await sends("person", session, `at-once-${count}`);
        await Bun.sleep(50);
      }
    await orRefuse("The listener does not list the session after the /clear", async () => (await registered(scenarios, session)) !== null);
    if (isHeld) {
      if (!(await soon(async () => (await events("mod-moves")).length > 0, HEARS_MS))) {
        const said = JSON.stringify({ first, sockets, beside: serverStandings(beside!) });
        assert(sockets.some(({ listens }) => listens.some((each) => !first.includes(each))), `The server does not leave the socket that the second terminal's server asks for: ${said}`);
        throw new Refusal(`The plugin did not ask at a new socket: ${said}`);
      }
      const heldAt = (await events("mod-moves"))[0]!.at as number;
      const listens = serverStandings(host).flatMap((each) => each.listens);
      await sends("agent", session, "in-the-move-of-an-agent");
      await sends("person", session, "in-the-move-of-a-person");
      const typed = tag("typed-in-the-move");
      await host.prompt(typed);
      const left = (): number => Math.max(0, heldAt + HELD_AT_MOST_MS - 500 - Date.now());
      // The agent's answer stands in the conversation, so the turn is over, and not only its request.
      const isAnswered = async (): Promise<boolean> => {
        // The new session's file comes with its first row.
        const rows = jsonl(await next.stored("transcript").catch(() => ""));
        const at = rows.findIndex((each) => JSON.stringify(each).includes(typed));
        return at >= 0 && rows.slice(at + 1).some(({ type }) => type === "assistant");
      };
      const hasEnded = (await soon(isAnswered, left())) && (await soon(async () => !(await isBusy(host)), left()));
      await Bun.sleep(Math.min(500, left()));
      const wereRead = sent.filter(hasIt).map(({ words }) => words);
      letGo();
      move = { startsAfterMs: heldAt - clearedAt, heldMs: Date.now() - heldAt, letGoAt: Date.now(), listens, hasEnded, wereRead };
    } else
      for (let count = 0; count < 12; count++) {
        await sends(SENDERS[count % 2]!, session, `one-after-another-${count}`);
        await Bun.sleep(500);
      }
    // A build that never moves goes on here, and fails at the end.
    if (beside !== null) await soon(hasMoved, COMES_WITHIN_MS);
    await sends("agent", session, "after-the-move-of-an-agent");
    await sends("person", session, "after-the-move-of-a-person");
    await Bun.sleep(FAILS_WITHIN_MS);
    // Dispatch stores a message to a session that takes no steer, and tells the person that its delivery failed.
    for (const each of sent.filter(({ id }) => id !== undefined)) {
      const { message } = await relay.messageThread(each.id!);
      const deliveries = message.deliveries as Json[];
      if (deliveries.length > 0 && deliveries.every(({ state }) => state === "failed")) each.refusal = String(deliveries.at(-1)!.error).slice(0, 300);
    }
    const taken = sent.filter(({ refusal }) => refusal === undefined);
    const ofTheNext = taken.filter((each) => each.session === session);
    await soon(() => ofTheNext.every(hasIt), COMES_AGAIN_MS);
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-move");
    const byThemselves = new Set(taken.filter(hasIt).map(({ words }) => words));
    const isDone = async ({ from, words, id }: InTheMove): Promise<boolean> =>
      from === "agent" ? doneAt(scenarios, next, words) !== undefined : (await completionsOf(next, id!)).length === 1;
    await soon(async () => (await Promise.all(ofTheNext.map(isDone))).every(Boolean), COMES_WITHIN_MS);
    const areDone = await Promise.all(ofTheNext.map(isDone));
    isOver = true;
    await watching;
    await goOn(scenarios, host, "the-session-goes-on");
    if (beside !== null) await soon(() => serverStandings(beside).some(({ listens }) => listens.includes(first[0]!)), 15_000);
    const besideAtTheEnd = beside === null ? null : serverStandings(beside);
    await host.kill();
    await beside?.kill();
    await next.start(true);
    await goOn(scenarios, next, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    const early = taken.filter((each) => each.session === host.id);
    const wasReadWithoutAResume = early.every(hasIt);
    if (!wasReadWithoutAResume) {
      // It belongs to the session before the `/clear`, so it waits for that one.
      await next.prompt(`/resume ${host.id}`);
      await soon(() => early.every(hasIt), COMES_AGAIN_MS);
      await Bun.sleep(QUIET_MS);
    }
    await next.capture("final");
    const movedAfterMs = sockets.find(({ listens }) => listens.length > 0 && !listens.some((each) => first.includes(each)))?.afterMs ?? null;
    const readAt = (words: string): number => model.requests.slice(asked).find((request) => reads(request, words))?.at ?? Number.NaN;
    // The conversations whose requests hold the message: the one before the `/clear`, which begins with its own first message, and the one after it.
    const conversationsWith = (words: string): number =>
      new Set(model.requests.slice(asked).filter((request) => reads(request, words)).map((request) => holds(request, opening))).size;
    const seen = {
      how,
      isHeld,
      sessions: { before: host.id, next: session },
      first,
      sockets,
      movedAfterMs,
      besideAtTheEnd,
      move,
      wasReadWithoutAResume,
      messages: sent.map((each) => ({
        words: each.words,
        afterMs: each.at - clearedAt,
        ...(each.refusal === undefined ? {} : { refusal: each.refusal }),
        most: whatTheAgentHad(scenarios, each.words, asked),
        conversations: conversationsWith(each.words),
        readAfterMs: readAt(each.words) - each.at,
        copiesAfterMs: relay.deliveries.filter(({ data }) => String(data).includes(each.words)).map(({ at }) => at - clearedAt),
        isReadByItself: byThemselves.has(each.words),
        isDone: areDone[ofTheNext.indexOf(each)] ?? null,
      })),
    };
    record(join(dir, "while-the-link-moves.jsonl"), { at: Date.now(), ...seen });
    const said = JSON.stringify(seen);
    if (first.length !== 1) throw new Refusal(`The row cannot read the server's one socket: ${said}`);
    if (beside !== null) {
      assert(movedAfterMs !== null, `The server does not leave the socket that the second terminal's server asks for: ${said}`);
      if (isHeld && (move!.listens.length !== 2 || move!.heldMs > HELD_AT_MOST_MS + 1_000)) throw new Refusal(`The move was not held with both sockets open: ${said}`);
      const during = ofTheNext.filter(({ at }) => at - clearedAt < movedAfterMs).length;
      if (during < (isHeld ? 2 : 1) || ofTheNext.length - during < 2) throw new Refusal(`Too few messages came before or after the move: ${said}`);
      assert(besideAtTheEnd!.some(({ listens }) => listens.includes(first[0]!)), `The second terminal's server does not get the socket: ${said}`);
    } else assert(sockets.every(({ listens }) => JSON.stringify(listens) === JSON.stringify(first)), `The server changes its socket although no other terminal needs it: ${said}`);
    for (const each of seen.messages.filter(({ refusal }) => refusal === undefined)) {
      const { itself, quotes } = each.most;
      assert(itself + quotes > 0, `The agent never has ${each.words}: ${said}`);
      assert(itself <= 1 && quotes <= 1 && each.conversations === 1, `The agent has ${each.words} twice: ${said}`);
    }
    assert(ofTheNext.every(({ words }) => byThemselves.has(words)), `A message waits until the person types: ${said}`);
    // Envoy sends a message again whose hand-over got no answer for half a minute, so a lost one still comes, but late.
    if (isHeld)
      for (const { words, at } of ofTheNext.slice(0, 2))
        assert(readAt(words) - move!.letGoAt < 20_000, `${words}, sent ${at - clearedAt} ms after the /clear, comes late after the move: ${said}`);
    assert(areDone.every(Boolean), `A message is read and does not count as handled: ${said}`);
    if (isHeld && !move!.hasEnded) throw new Refusal(`No turn ended while the move was held: ${said}`);
  } finally {
    isOver = true;
    letGo();
  }
}

export async function claudeWhileTheLinkMoves(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  const only = process.env.HOST_RECORDS_LINK_MOVE;
  const moves = LINK_MOVES.filter((each) => only === undefined || only === each);
  if (moves.length === 0) throw new Refusal(`HOST_RECORDS_LINK_MOVE names no case of this row: ${only}`);
  await sideBySide(
    moves.map((how) => () => messagesWhileTheLinkMoves(scenarios, dir, how)),
    1
  );
}

/** The second plugin wins in the last three cases too, and its terminal ends: before a message comes, just before a `/clear` in the first terminal, or just after that plugin took a message. */
const WINNERS = ["the-second-plugin", "the-first-plugin", "the-second-plugin-whose-terminal-ends", "the-second-plugin-whose-terminal-ends-before-a-clear", "the-second-plugin-that-dies-with-a-message"] as const;
type Winner = (typeof WINNERS)[number];

/** The session's own Claude Code, and the tmux that shows it, which would wake it at once. The tmux comes first. */
function terminalOf(host: Host): number[] {
  const claudes = owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`)).filter(({ argv }) => argv[0]?.endsWith("/claude") === true);
  const above = claudes.flatMap(({ parent }) => {
    for (let each = inspect(parent); each !== undefined && each.pid > 1; each = inspect(each.parent)) if (/(^|\/)tmux\b/.test(each.argv[0] ?? "")) return [each.pid];
    return [];
  });
  if (claudes.length === 0 || above.length === 0) throw new Refusal(`The row does not see the terminal's Claude Code and its tmux: ${claudes.length} and ${above.length}`);
  return [...new Set([...above, ...claudes.map(({ pid }) => pid)])];
}

/** A plugin whose first search is over looks every five seconds, and takes a server that it has seen twice. */
const COMES_IN_MS = 14_000;

/**
 * The plugin that a server of the session has, by the id that the server names when it refuses another one. A connection at the socket is no sign of
 * it, since a plugin that only looks leaves one open too. A server without a plugin would take the row for one, so ask after a plugin had its time.
 */
async function pluginAt(socket: string): Promise<string | null> {
  const path = readFileSync("/proc/net/unix", "utf8")
    .split("\n")
    .map((line) => line.trim().split(/\s+/)[7] ?? "")
    .find((each) => each.endsWith(`/${socket}`));
  if (path === undefined) return null;
  const answer = await fetch("http://claude-envoy/events", {
    unix: path,
    method: "POST",
    headers: { "content-type": "application/json", "x-claude-envoy-mod": "host-records-asks", connection: "close" },
    body: JSON.stringify({ events: [] }),
  });
  return /belongs to mod ([\w-]+)/.exec(await answer.text())?.[1] ?? null;
}

/** The second server needs up to half a minute for its socket, and the listener sends a message again after a minute. */
const SHOWS_WITHIN_MS = 180_000;

/** Dispatch refuses a person's message, or marks it as failed, while the session has no plugin. The person sends it once more then. Gives when it was taken. */
async function sentByAPerson(
  relay: Scenarios["relay"],
  { to, body, end }: { to: string; body: string; end: number },
  isRead: () => boolean | Promise<boolean>,
  { refused, taken }: { refused: (reason: string) => void; taken: (id: string) => void }
): Promise<number | null> {
  let takenAt: number | null = null;
  for (; Date.now() < end; await Bun.sleep(1_000)) {
    const at = Date.now();
    const id = await relay
      .post(relay.rig.dispatch, `/api/v1/agents/${to}/messages`, { body, delivery: "steer" }, true)
      .then((answer) => answer.id as string)
      .catch((error: unknown) => {
        refused(String(error).slice(0, 200));
        return undefined;
      });
    if (id === undefined) continue;
    takenAt = at;
    taken(id);
    for (; Date.now() < end; await Bun.sleep(500)) {
      if (await isRead()) return takenAt;
      const { message } = await relay.messageThread(id);
      const deliveries = message.deliveries as Json[];
      if (deliveries.length === 0 || deliveries.some(({ state }) => state !== "failed")) continue;
      refused(String(deliveries.at(-1)!.error).slice(0, 200));
      break;
    }
  }
  return takenAt;
}

/**
 * One session is open in two terminals, and the first one's server dies and stays away for longer than its plugin's first search. From then on both
 * plugins look every five seconds for a server on that session, and either can win the one that comes. The row lets `winner` win: it stops the other
 * terminal's Claude Code until then. Later the person types `/clear` in the first terminal. The new session's messages reach that terminal alone,
 * and a message to the older session reaches the second one alone.
 */
async function twoTerminalsAfterALostServer(scenarios: Scenarios, dir: string, winner: Winner): Promise<void> {
  const { model, relay, rig } = scenarios;
  if (winner === "the-second-plugin-that-dies-with-a-message" && !holdsAt(rig.plugin, "mod-before-next")) throw new Refusal("This build has no hold before a row is written");
  const own = join(dir, `${winner}-wins`);
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, own);
  await host.start();
  const opening = `before-it-${randomUUID()}`;
  await answered(scenarios, host, opening);
  const [socket] = serverStandings(host).flatMap(({ listens }) => listens);
  if (socket === undefined) throw new Refusal("The row cannot read the socket of the first terminal's server");
  const firstPlugin = await pluginAt(socket);
  if (firstPlugin === null) throw new Refusal("The first terminal's server has no plugin");
  const beside = scenarios.host(join(own, "beside"), true, host.id, undefined, host.root);
  beside.isBeside = true;
  beside.pluginData = host.pluginData;
  await beside.start(true, rig.plugin, false);
  await orRefuse("The second terminal starts no server", () => serversOf(beside).length > 0);
  await Bun.sleep(SETTLE_MS);

  const isTheSecond = winner !== "the-first-plugin";
  const refusals: string[] = [];
  const sendsAsAPerson = (to: string, body: string, isRead: () => boolean | Promise<boolean>, end: number): Promise<number | null> =>
    sentByAPerson(relay, { to, body, end }, isRead, { refused: (reason) => refusals.push(reason), taken: () => undefined });
  const isSettled = (each: string): boolean =>
    relay.deliveries.filter(({ data }) => String(data).includes(each)).some((copy) => relay.answers(copy).some(({ data }) => data === "done"));
  const stopped = new Set<number>();
  const isStill = (): boolean => [...stopped].every((pid) => inspect(pid)?.state === "T");
  const stops = async (pids: readonly number[]): Promise<void> => {
    for (const pid of pids) {
      signal(pid, "SIGSTOP");
      stopped.add(pid);
    }
    await Bun.sleep(500);
    if (!isStill()) throw new Refusal("A process that the row stopped runs again");
  };
  const goOnAgain = (): void => {
    for (const pid of stopped) signal(pid, "SIGCONT");
    stopped.clear();
  };
  const at = Date.now();
  const stages: Json[] = [];
  const stage = (name: string): void => {
    stages.push({ name, afterMs: Date.now() - at, first: serverStandings(host), second: serverStandings(beside) });
  };
  const listens = (of: Host): boolean => serverStandings(of).some((each) => each.listens.includes(socket));
  const takesTheSocket = async (of: Host): Promise<boolean> => {
    for (const end = Date.now() + COMES_AGAIN_MS; Date.now() < end; await Bun.sleep(50)) if (listens(of)) return true;
    return false;
  };
  const holders: string[] = [];
  /** The row judges nothing when the server that it means is not at the socket, or has no plugin yet. */
  const notesTheHolder = async (of: Host): Promise<void> => {
    if (!listens(of)) throw new Refusal("The socket belongs to another server than the one that the row means");
    const holder = await pluginAt(socket);
    if (holder === null) throw new Refusal("No plugin came to the server");
    holders.push(holder);
  };
  const entries: Json[] = [];
  /** Which server the listener knows for the session, and what it says that the session takes. */
  const notesTheEntry = async (name: string): Promise<void> => {
    const { topics: _, ...entry } = (await registered(scenarios, host.id).catch((error: unknown): Json => ({ unread: String(error) }))) ?? { none: true };
    entries.push({ name, afterMs: Date.now() - at, ...entry });
  };
  const startsTheServer = async (): Promise<void> => {
    await host.press("-l", "/mcp reconnect all");
    await Bun.sleep(1_000);
    await host.press("Enter");
  };
  try {
    stage("two-terminals");
    const killedAt = Date.now();
    let stoppedForMs: number;
    if (isTheSecond) {
      // The second terminal's own server must not take the socket meanwhile.
      const servers = serversOf(beside).map(({ pid }) => pid);
      await stops(servers);
      await killServers(host);
      await Bun.sleep(FIRST_SEARCH_MS);
      const terminal = terminalOf(host);
      await startsTheServer();
      for (const end = Date.now() + HEARS_MS; Date.now() < end && serversOf(host).length === 0; ) await Bun.sleep(20);
      if (serversOf(host).length === 0) throw new Refusal("Claude Code started no new server in the first terminal");
      const since = Date.now();
      await stops(terminal);
      if (!(await takesTheSocket(host))) throw new Refusal("The first terminal's new server does not take its session's socket");
      for (const pid of servers) {
        signal(pid, "SIGCONT");
        stopped.delete(pid);
      }
      await Bun.sleep(COMES_IN_MS);
      await notesTheHolder(host);
      stoppedForMs = Date.now() - since;
    } else {
      // Before the socket is free, so that this terminal's plugin has no look open at the server that comes.
      const since = Date.now();
      await stops(terminalOf(beside));
      await killServers(host);
      if (!(await takesTheSocket(beside))) throw new Refusal("The second terminal's server does not take the socket that is free now");
      await Bun.sleep(COMES_IN_MS);
      await notesTheHolder(beside);
      stoppedForMs = Date.now() - since;
    }
    if (!isStill()) throw new Refusal("A process that the row stopped ran again before a plugin had won");
    stage("one-plugin-has-won");
    await notesTheEntry("one-plugin-has-won");
    goOnAgain();
    const wentOnAt = Date.now();
    if (winner === "the-first-plugin") {
      await Bun.sleep(Math.max(0, killedAt + FIRST_SEARCH_MS - Date.now()));
      await startsTheServer();
      await orRefuse("The first terminal has no server again", () => serversOf(host).length > 0);
    }
    await Bun.sleep(15_000);
    await notesTheHolder(isTheSecond ? host : beside);
    const hasWon = holders.every((each) => (each === firstPlugin) !== isTheSecond);
    stage("before-the-clear");
    await notesTheEntry("before-the-clear");
    await host.capture("before-the-clear");
    await beside.capture("before-the-clear");
    if (winner === "the-second-plugin-whose-terminal-ends") {
      const asked = model.requests.length;
      await beside.kill();
      const endedAt = Date.now();
      const words = { ofAnAgent: tag("to-the-first-terminal-of-an-agent"), ofAPerson: tag("to-the-first-terminal-of-a-person") };
      const readBy = (each: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, each));
      await relay.publish(host.id, words.ofAnAgent);
      const takenAt = await sendsAsAPerson(host.id, words.ofAPerson, () => readBy(words.ofAPerson).length > 0, endedAt + SHOWS_WITHIN_MS);
      await soon(() => Object.values(words).every((each) => readBy(each).length > 0), Math.max(0, endedAt + SHOWS_WITHIN_MS - Date.now()));
      await Bun.sleep(QUIET_MS);
      stage("at-the-end");
      await host.capture("final");
      const messages: Json = {};
      for (const [name, each] of Object.entries(words))
        messages[name] = {
          rows: matching(await host.stored("transcript"), host.id, each).length,
          isOnTheFirstScreen: unspaced(await host.file("output")).includes(each),
          most: whatTheAgentHad(scenarios, each, asked),
          readAfterMs: readBy(each)[0] === undefined ? null : readBy(each)[0]!.at - endedAt,
          isDone: isSettled(each),
        };
      const pluginAtTheEnd = await pluginAt(socket);
      const seen = { winner, hasWon, firstPlugin, pluginAtTheEnd, holders, stoppedForMs, socket, stages, refusals: [...new Set(refusals)], tries: refusals.length + 1, personTakenAfterMs: takenAt === null ? null : takenAt - endedAt, messages };
      record(join(dir, "two-terminals-after-a-lost-server.jsonl"), { at: Date.now(), ...seen });
      const said = JSON.stringify(seen);
      for (const [name, each] of Object.entries(messages) as [string, Json][]) {
        assert(each.rows > 0 && each.readAfterMs !== null, `${name} never shows in the first terminal: ${said}`);
        assert(each.most.itself <= 1 && each.most.quotes <= 1, `The agent has ${name} twice: ${said}`);
        assert(each.isDone, `${name} shows and is never settled: ${said}`);
      }
      if (!hasWon || pluginAtTheEnd !== firstPlugin) throw new Refusal(`The server did not go from the second plugin to the first: ${said}`);
      return;
    }
    if (winner === "the-second-plugin-that-dies-with-a-message") {
      const asked = model.requests.length;
      const { steer, letGo, events } = heldBuild(host, jsonl(await host.file("events")).length);
      const words = tag("taken-by-a-plugin-that-dies");
      const firstRequest = (): Json | undefined => model.requests.slice(asked).find((request) => reads(request, words));
      const sentAt = Date.now();
      let held: Json | undefined;
      try {
        steer("mod-before-next", "hold");
        const isHeld = async (): Promise<boolean> => (await events("mod-before-next")).length > 0;
        await sendsAsAPerson(host.id, words, isHeld, sentAt + BOTH_REGISTER_MS);
        if (!(await isHeld())) {
          stage("nobody-took-it");
          await notesTheEntry("nobody-took-it");
          throw new Refusal(`No plugin asked to write the message's row: ${JSON.stringify({ refusals: [...new Set(refusals)], tries: refusals.length, firstPlugin, holders, socket, entries, stages })}`);
        }
        held = (await events("mod-before-next"))[0]!;
        const { pid } = held;
        await notesTheHolder(host);
        if (holders.at(-1) === firstPlugin || serversOf(beside).some((each) => each.pid === pid))
          throw new Refusal(`The second plugin did not have the message at the first terminal's server: ${JSON.stringify({ held, holders, firstPlugin })}`);
        await beside.kill();
      } finally {
        letGo();
      }
      const endedAt = Date.now();
      const id = held?.dispatchMessageId as string | undefined;
      if (id === undefined) throw new Refusal("The held row names no message");
      const deliveries = async (): Promise<Json[]> => (await relay.messageThread(id)).message.deliveries as Json[];
      const isToldOfAFailure = async (): Promise<boolean> => {
        const all = await deliveries();
        return all.length > 0 && all.every(({ state }) => state === "failed");
      };
      await soon(async () => firstRequest() !== undefined || (await isToldOfAFailure()), SHOWS_WITHIN_MS);
      await Bun.sleep(QUIET_MS);
      stage("three-minutes-after-the-end");
      await host.capture("three-minutes-after-the-end");
      const readAfterMs = firstRequest() === undefined ? null : firstRequest()!.at - endedAt;
      const rows = matching(await host.stored("transcript"), host.id, words).length;
      const isTold = await isToldOfAFailure();
      const whileTheFirstLives = await deliveries();
      const wasSettled = isSettled(words);
      const pluginAtTheEnd = await pluginAt(socket);
      const restartedAt = Date.now();
      await host.kill();
      await host.start(true);
      await soon(() => firstRequest() !== undefined, COMES_AGAIN_MS);
      await Bun.sleep(QUIET_MS);
      await host.capture("final");
      const seen = {
        winner,
        hasWon,
        firstPlugin,
        holders,
        stoppedForMs,
        socket,
        stages,
        endedAfterMs: endedAt - sentAt,
        readAfterMs,
        rows,
        isTold,
        whileTheFirstLives,
        wasSettled,
        pluginAtTheEnd,
        refusals: [...new Set(refusals)],
        afterARestart: {
          readAfterMs: firstRequest() === undefined ? null : firstRequest()!.at - restartedAt,
          rows: matching(await host.stored("transcript"), host.id, words).length,
          deliveries: await deliveries(),
        },
        most: whatTheAgentHad(scenarios, words, asked),
        messages: {},
      };
      record(join(dir, "two-terminals-after-a-lost-server.jsonl"), { at: Date.now(), ...seen });
      const said = JSON.stringify(seen);
      if (!hasWon) throw new Refusal(`The second plugin did not have the first terminal's server when the message came: ${said}`);
      assert(readAfterMs !== null || isTold, `The message neither shows nor fails while the first terminal lives: ${said}`);
      assert(seen.most.itself <= 1 && seen.most.quotes <= 1, `The agent has the message twice: ${said}`);
      return;
    }

    const asked = model.requests.length;
    const hasEnded = winner === "the-second-plugin-whose-terminal-ends-before-a-clear";
    if (hasEnded) {
      // The first plugin posts to the server about 5, 15 and 25 seconds after its terminal goes on. The server takes the second one for gone at the
      // earliest five seconds after its end, so here it still refuses that third post.
      await Bun.sleep(Math.max(0, wentOnAt + 21_500 - Date.now()));
      await beside.kill();
    }
    const clearedAt = Date.now();
    await host.prompt("/clear");
    const session = await sessionNamedAtTheClear(own);
    const namedAfterMs = Date.now() - wentOnAt;
    const next = scenarios.host(join(own, "after-clear"), true, session, undefined, host.root);
    next.pluginData = host.pluginData;
    await orRefuse("The listener does not list the session after the /clear", async () => (await registered(scenarios, session)) !== null);
    // Nobody has the older session open once the second terminal has ended.
    const words = {
      newOfAnAgent: tag("to-the-new-session-of-an-agent"),
      newOfAPerson: tag("to-the-new-session-of-a-person"),
      ...(hasEnded ? {} : { older: tag("to-the-older-session") }),
    };
    const sentAt = Date.now();
    await relay.publish(session, words.newOfAnAgent);
    if (words.older !== undefined) await relay.publish(host.id, words.older);
    const readBy = (each: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, each));
    const personTakenAt = await sendsAsAPerson(session, words.newOfAPerson, () => readBy(words.newOfAPerson).length > 0, sentAt + SHOWS_WITHIN_MS);
    const personTakenAfterMs = personTakenAt === null ? null : personTakenAt - sentAt;
    await soon(() => Object.values(words).every((each) => readBy(each).length > 0), Math.max(0, sentAt + SHOWS_WITHIN_MS - Date.now()));
    await Bun.sleep(QUIET_MS);
    stage("at-the-end");
    await host.capture("final");
    if (!hasEnded) await beside.capture("final");
    let missing: string | null = null;
    // A session after a `/clear` that never had a message can have no file.
    const ofTheNext = await next.stored("transcript").catch((error: unknown) => {
      missing = String(error).slice(0, 200);
      return "";
    });
    const inConversations = async (each: string): Promise<{ older: number; next: number }> => ({
      older: matching(await host.stored("transcript"), host.id, each).length,
      next: ofTheNext === "" ? 0 : matching(ofTheNext, session, each).length,
    });
    const onScreens = async (each: string): Promise<{ first: boolean; second: boolean }> => ({
      first: unspaced(await host.file("output")).includes(each),
      second: !hasEnded && unspaced(await beside.file("output")).includes(each),
    });
    const messages: Json = {};
    for (const [name, each] of Object.entries(words)) {
      const requests = readBy(each);
      const ofTheOlder = requests.filter((request) => holds(request, opening)).length;
      messages[name] = {
        rows: await inConversations(each),
        screens: await onScreens(each),
        requests: { older: ofTheOlder, next: requests.length - ofTheOlder },
        most: whatTheAgentHad(scenarios, each, asked),
        readAfterMs: requests[0] === undefined ? null : requests[0].at - sentAt,
        isDone: isSettled(each),
      };
    }
    // The first terminal's server may still stand at the older session's socket. It has to leave once a terminal opens that session.
    const standsAtTheOldSocket = listens(host);
    let openedAgain: Json | null = null;
    let notOpened: unknown = null;
    if (hasEnded)
      try {
        const socketsOf = (of: Host): string[] => serverStandings(of).flatMap(({ listens: sockets }) => sockets);
        const namedByAClear = (): string[] =>
          jsonl(readFileSync(join(own, SWITCHES), "utf8"))
            .filter(({ hook_event_name, source }) => hook_event_name === "SessionStart" && source === "clear")
            .map(({ session_id }) => session_id as string);
        const left = standsAtTheOldSocket ? socket : socketsOf(host)[0];
        if (left === undefined) throw new Refusal("The first terminal's server has no socket");
        let older: Host = host;
        let newer: Host = next;
        if (!standsAtTheOldSocket) {
          // It left while it had no plugin. With a plugin it stays at the session that this /clear leaves.
          await host.prompt("/clear");
          await orRefuse("Claude Code named no session after the second /clear", () => namedByAClear().length > 1);
          const second = scenarios.host(join(own, "after-the-second-clear"), true, namedByAClear()[1]!, undefined, host.root);
          second.pluginData = host.pluginData;
          await orRefuse("The listener does not list the session after the second /clear", async () => (await registered(scenarios, second.id)) !== null);
          older = next;
          newer = second;
        }
        const mark = older === host ? opening : words.newOfAnAgent;
        const third = scenarios.host(join(own, "opened-again"), true, older.id, undefined, host.root);
        third.isBeside = true;
        third.pluginData = host.pluginData;
        const before = socketsOf(host);
        await third.start(true, scenarios.rig.plugin, false);
        await orRefuse("The terminal that opens the session again starts no server", () => serversOf(third).length > 0);
        const mails = { older: tag("to-the-session-opened-again"), newer: tag("to-the-new-session-after-that") };
        const mailedAt = Date.now();
        await relay.publish(older.id, mails.older);
        await relay.publish(newer.id, mails.newer);
        await soon(() => Object.values(mails).every((each) => readBy(each).length > 0), SHOWS_WITHIN_MS);
        await Bun.sleep(QUIET_MS);
        await third.capture("final");
        const conversations = { older: await older.stored("transcript"), newer: await newer.stored("transcript").catch(() => "") };
        const screens = { older: unspaced(await third.file("output")), newer: unspaced(await host.file("output")) };
        const ids = { older: older.id, newer: newer.id };
        const rowsIn = (which: "older" | "newer", each: string): number => (conversations[which] === "" ? 0 : matching(conversations[which], ids[which], each).length);
        const told: Json = {};
        for (const which of ["older", "newer"] as const) {
          const other = which === "older" ? "newer" : "older";
          const each = mails[which];
          const requests = readBy(each);
          const ofTheOlder = requests.filter((request) => holds(request, mark)).length;
          const its = which === "older" ? ofTheOlder : requests.length - ofTheOlder;
          told[which] = {
            readAfterMs: requests[0] === undefined ? null : requests[0].at - mailedAt,
            requests: { its, others: requests.length - its },
            rows: { its: rowsIn(which, each), others: rowsIn(other, each) },
            screens: { its: screens[which].includes(each), others: screens[other].includes(each) },
            most: whatTheAgentHad(scenarios, each, asked),
            isDone: isSettled(each),
          };
        }
        openedAgain = { ids, sockets: { left, before, first: socketsOf(host), third: socketsOf(third) }, messages: told };
      } catch (error) {
        notOpened = error;
      }
    const seen = { openedAgain, winner, hasWon, firstPlugin, holders, stoppedForMs, sessions: { older: host.id, next: session }, socket, clearedAfterMs: clearedAt - at, namedAfterMs, standsAtTheOldSocket, stages, refusals: [...new Set(refusals)], tries: refusals.length + 1, personTakenAfterMs, missing, messages };
    record(join(dir, "two-terminals-after-a-lost-server.jsonl"), { at: Date.now(), ...seen });
    const said = JSON.stringify(seen);
    for (const [name, { rows, requests, most, isDone }] of Object.entries(messages) as [string, Json][]) {
      const [right, wrong] = name === "older" ? (["older", "next"] as const) : (["next", "older"] as const);
      const where = right === "older" ? "second" : "first";
      assert(rows[wrong] === 0 && requests[wrong] === 0, `${name} shows in the other terminal's conversation: ${said}`);
      assert(rows[right] > 0 && requests[right] > 0, `${name} never shows in the ${where} terminal: ${said}`);
      assert(most.itself <= 1 && most.quotes <= 1, `The agent has ${name} twice: ${said}`);
      assert(isDone, `${name} shows and is never settled: ${said}`);
    }
    // A repair may keep a plugin from another terminal's server. The messages then come right, and this order is not tested.
    if (!hasWon) throw new Refusal(`The plugin that the row lets win did not have the server until the /clear: ${said}`);
    if (hasEnded) {
      if (notOpened !== null) throw notOpened instanceof Refusal ? notOpened : new Refusal(`The session was not opened again: ${String(notOpened)}; ${said}`);
      for (const [which, each] of Object.entries((openedAgain as Json).messages) as [string, Json][]) {
        assert(each.readAfterMs !== null && each.rows.its > 0 && each.screens.its, `A message to the ${which} session never shows once that session is open again: ${said}`);
        assert(each.rows.others === 0 && !each.screens.others && each.requests.others === 0, `A message to the ${which} session shows in the other terminal: ${said}`);
        assert(each.most.itself <= 1 && each.most.quotes <= 1, `The agent has a message to the ${which} session twice: ${said}`);
        assert(each.isDone, `A message to the ${which} session shows and is never settled: ${said}`);
      }
      const { left, before, first, third } = (openedAgain as Json).sockets;
      if (!before.includes(left) || first.includes(left) || !third.includes(left)) throw new Refusal(`The first terminal's server did not give its socket to the third one's: ${said}`);
      if (namedAfterMs > 24_500) throw new Refusal(`The /clear came too late for the first plugin's third post: ${said}`);
    }
  } finally {
    goOnAgain();
  }
}

export async function claudeTwoTerminalsAfterALostServer(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  const only = process.env.HOST_RECORDS_WINNER;
  // The last case needs a build with holds, so it runs only by its name.
  const winners = WINNERS.filter((each) => (only === undefined ? each !== "the-second-plugin-that-dies-with-a-message" : only === each));
  if (winners.length === 0) throw new Refusal(`HOST_RECORDS_WINNER names no case of this row: ${only}`);
  await sideBySide(
    winners.map((winner) => () => twoTerminalsAfterALostServer(scenarios, dir, winner)),
    1
  );
}

/** Zero leaves the slow hook out, to see what the hook itself changes. */
const SLOW_SECONDS = Number(process.env.HOST_RECORDS_HOOK_SECONDS ?? "8");
const HOOK_BESIDE = process.env.HOST_RECORDS_HOOK_BESIDE ?? "0";
const HOOK_RESTART = process.env.HOST_RECORDS_HOOK_RESTART ?? "0";
const HOOK_AGAIN = process.env.HOST_RECORDS_HOOK_AGAIN ?? "0";
/** The plugin comes from a marketplace, and a newer version of it replaces the running server before the first change of session. */
const HOOK_UPDATED = process.env.HOST_RECORDS_HOOK_UPDATED ?? "0";

/**
 * A hook of the person runs for eight seconds at each start of a session, and the person changes the session in one terminal three times: by `/clear`,
 * `/resume` and `/branch`. The plugin may hear of its new session only after the hook, while its server knows it at once. A message that comes at
 * once and one that comes well after the hook show once, each in the session that the terminal has then.
 */
/**
 * Two terminals have one session open, and it follows `X.>`. The agent asks for `X` in the first one. Then a person ends `X.>`, and only the second
 * terminal's server can take that request. A message to `X` still comes.
 */
export async function claudeAskedInTheOtherTerminal(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  const { relay } = scenarios;
  const own = join(dir, "the-session");
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const issue = await relay.ensureIssue("UNSB", "Asked for in the other terminal");
  const all = topicOf(issue);
  const bare = all.slice(0, -2);
  const comes = async (name: string): Promise<{ readAfterMs: number | null; rows: number }> => {
    const words = tag(name);
    const at = Date.now();
    await relay.publish(host.id, words, {}, bare);
    const rows = async (): Promise<number> => matching(await host.stored("transcript"), host.id, words).length;
    const hasCome = await soon(async () => (await rows()) > 0, COMES_AGAIN_MS);
    const readAfterMs = hasCome ? Date.now() - at : null;
    await Bun.sleep(QUIET_MS);
    return { readAfterMs, rows: await rows() };
  };
  await follow(scenarios, host, all);
  const second = scenarios.host(join(own, "beside"), true, host.id, undefined, host.root);
  second.isBeside = true;
  second.pluginData = host.pluginData;
  await second.start(true, scenarios.rig.plugin, false);
  await orRefuse("The second terminal starts no server", () => serversOf(second).length > 0);
  await Bun.sleep(QUIET_MS);
  const before = await comes("before");
  if (before.rows === 0) throw new Refusal("A message did not come before the follow had ended");
  await follow(scenarios, host, bare);
  await orRefuse("The first terminal did not save the agent's follow of the bare topic", async () =>
    hostRecords(await host.stored("records")).some(({ kind, payload }) => kind === "follow-change" && [payload.asked, payload.added?.asked].flat().includes(bare))
  );
  await Bun.sleep(QUIET_MS);
  const stopped = serversOf(host).map(({ pid }) => pid);
  if (stopped.length !== 1) throw new Refusal(`The first terminal has ${stopped.length} servers`);
  let endedAfterMs: number | null = null;
  let followsWhileStopped: string[] = [];
  try {
    for (const pid of stopped) process.kill(pid, "SIGSTOP");
    await askToEnd({ relay, session: host.id }, issue);
    endedAfterMs = await confirmedAfterMs({ relay, session: host.id }, issue);
    followsWhileStopped = await interests(scenarios, host);
  } finally {
    for (const pid of stopped) process.kill(pid, "SIGCONT");
  }
  await Bun.sleep(QUIET_MS);
  const follows = await interests(scenarios, host);
  const after = await comes("after-the-end");
  const seen = { issue, endedAfterMs, followsWhileStopped, follows, before, after, page: (await listed({ relay, session: host.id }, issue)) ?? null };
  record(join(dir, "asked-in-the-other-terminal.jsonl"), { at: Date.now(), ...seen });
  await host.capture("final");
  await second.capture("final");
  const said = JSON.stringify(seen);
  if (endedAfterMs === null) throw new Refusal(`The second terminal did not take the person's request: ${said}`);
  assert(after.rows > 0, `A message to a topic that the agent asked for in the other terminal never came: ${said}`);
  assert(follows.includes(bare) && !follows.includes(all), `The listener holds other topics than the agent asked for: ${said}`);
}

async function changesWithASlowStartHook(scenarios: Scenarios, dir: string, registry?: ReturnType<typeof ownRegistry>): Promise<void> {
  if (!Number.isFinite(SLOW_SECONDS) || ![HOOK_BESIDE, HOOK_RESTART, HOOK_AGAIN].every((each) => ["0", "1"].includes(each)))
    throw new Refusal(`The row does not know this setting: ${process.env.HOST_RECORDS_HOOK_SECONDS} ${HOOK_BESIDE} ${HOOK_RESTART} ${HOOK_AGAIN}`);
  const { model, relay } = scenarios;
  const shows = SLOW_SECONDS * 1_000 + COMES_AGAIN_MS;
  const own = join(dir, "the-session");
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, own, SLOW_SECONDS);
  const log = join(host.root, "claude-debug.log");
  const linesOfTheServers = (): string[] =>
    [...(existsSync(log) ? readFileSync(log, "utf8") : "").matchAll(/envoy-channel: [^\n]*?(?:already serves|two processes|link to)[^\n]{0,200}/g)].map(([line]) => String(line));
  if (registry !== undefined) {
    hasThePluginFromAMarketplace(scenarios, host, registry, false);
    registry.release(OLDER, scenarios.rig.plugin, false);
  }
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const switches = (): Json[] => jsonl(readFileSync(join(own, SWITCHES), "utf8"));
  if (registry !== undefined) {
    const serversNow = (): Json[] => serversOf(host).map(({ pid, argv }) => ({ pid, script: argv.find((each) => each.endsWith("/envoy-channel.js")) ?? null, listens: serverStanding(pid)?.listens ?? [] }));
    const servers = [{ afterMs: 0, now: serversNow() }];
    registry.release(NEWER, scenarios.rig.plugin, false);
    const commands = [await inAnotherTerminal(scenarios, host, ["marketplace", "update", MARKET]), await inAnotherTerminal(scenarios, host, ["update", INSTALLED])];
    const linesBefore = linesOfTheServers().length;
    await host.prompt("/reload-plugins");
    const typedAt = Date.now();
    let lookedAt = typedAt;
    let longestGapMs = 0;
    for (const end = typedAt + 20_000; Date.now() < end; await Bun.sleep(20)) {
      const now = serversNow();
      longestGapMs = Math.max(longestGapMs, Date.now() - lookedAt);
      lookedAt = Date.now();
      if (JSON.stringify(now) !== JSON.stringify(servers.at(-1)!.now)) servers.push({ afterMs: Date.now() - typedAt, now });
    }
    const lines = linesOfTheServers().slice(linesBefore);
    // Two servers at one time are no sign of a second terminal to the product. Only its own line tells that it noted one.
    const update = { commands, servers, longestGapMs, log: lines, hasOverlap: servers.some(({ now }) => now.length > 1), hasNoted: lines.some((line) => /already serves|two processes/.test(line)) };
    record(join(dir, "updated-before-a-slow-hook.jsonl"), { at: Date.now(), ...update });
    const last = servers.at(-1)!.now;
    if (last.length !== 1 || !String(last[0]!.script).includes(`/${NEWER}/`)) throw new Refusal(`The newer version's server does not run alone after the update: ${JSON.stringify(update)}`);
    await orRefuse("The terminal stays busy", async () => !(await isBusy(host)));
    await answered(scenarios, host, `after-the-update-${randomUUID()}`);
  }
  const known = new Set([host.id]);
  const socketsAtFirst = serverStandings(host).flatMap(({ listens }) => listens);
  const hasBeside = HOOK_BESIDE === "1";
  const socketsOf = (of: Host): string[] => serverStandings(of).flatMap(({ listens }) => listens);
  const opensBeside = async (session: string, where: string): Promise<Host> => {
    const second = scenarios.host(join(own, where), true, session, undefined, host.root);
    second.isBeside = true;
    second.pluginData = host.pluginData;
    await second.start(true, scenarios.rig.plugin, false);
    await orRefuse("The second terminal starts no server", () => serversOf(second).length > 0);
    return second;
  };
  let beside: Host | null = null;
  const hookEnds = (): number[] => (existsSync(join(own, SLOW_HOOK_ENDS)) ? readFileSync(join(own, SLOW_HOOK_ENDS), "utf8").split("\n").filter(Boolean).map(Number) : []);
  const pidsNow = (other: Host | null): string => JSON.stringify([host, ...(other === null ? [] : [other])].map((of) => serversOf(of).map(({ pid }) => pid)));
  for (const [name, command] of [
    ["a-clear", "/clear"],
    ["a-resume", `/resume ${host.id}`],
    ["a-branch", `/branch host-records-${randomUUID().slice(0, 8)}`],
  ] as const) {
    const asked = model.requests.length;
    const before = switches().length;
    const endsBefore = hookEnds().length;
    const socketsBefore = socketsOf(host);
    const typedAt = Date.now();
    await host.prompt(command);
    const starts = (): Json[] =>
      switches()
        .slice(before)
        .filter(({ hook_event_name }) => hook_event_name === "SessionStart");
    const start = (): Json | undefined => starts().at(-1);
    await orRefuse(`Claude Code named no session after ${command}`, () => start() !== undefined);
    const firstNamedAt = Date.now();
    let againAt = null as number | null;
    if (HOOK_AGAIN === "1" && name === "a-resume") {
      // The hook still runs and the person sees nothing, so they type the same command once more.
      await Bun.sleep(500);
      await host.press("-l", command);
      await Bun.sleep(1_000);
      againAt = Date.now();
      await host.press("Enter");
      if (!(await soon(() => starts().length > 1, SLOW_SECONDS * 2_000 + 30_000))) {
        await host.capture("typed-again");
        throw new Refusal(`Claude Code did not open the session a second time: ${JSON.stringify(starts())}`);
      }
    }
    const namedAt = Date.now();
    const session = start()!.session_id as string;
    const sockets: { afterMs: number; listens: string[] }[] = [];
    let isOver = false;
    const watching = (async (): Promise<void> => {
      for (; !isOver; await Bun.sleep(200)) {
        const listens = serverStandings(host).flatMap((each) => each.listens).sort();
        if (JSON.stringify(listens) !== JSON.stringify(sockets.at(-1)?.listens)) sockets.push({ afterMs: Date.now() - namedAt, listens });
      }
    })();
    void watching.catch(() => undefined);
    const readBy = (words: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, words));
    const refusals: string[] = [];
    const toTheSecond: { which: string; words: string; at: number; wasOnTheFirstScreen: boolean }[] = [];
    const sendsToTheSecond = async (which: string, to: Host): Promise<void> => {
      const words = tag(`${which}-to-the-second-terminal-after-a-resume`);
      const mail = { which, words, at: Date.now(), wasOnTheFirstScreen: false };
      toTheSecond.push(mail);
      // While the hook runs, the first terminal may show it and write it into the second one's conversation, so only its screen tells.
      const looks = async (): Promise<void> => {
        if (unspaced(await host.file("output")).includes(words)) mail.wasOnTheFirstScreen = true;
      };
      await relay.publish(to.id, words);
      await soon(async () => {
        await looks();
        return readBy(words).length > 0;
      }, shows);
      for (const end = Date.now() + QUIET_MS; Date.now() < end; await Bun.sleep(500)) await looks();
    };
    const sent: { name: string; words: string; at: number }[] = [];
    const ids = new Map<string, string>();
    const takes = new Map<string, number[]>();
    // A message can stand in Claude Code's queue, go away with the screen of the old conversation, or stand cut, so each change is kept with its screen.
    const looksOf = new Map<string, { at: number; stands: "whole" | "begun" | "no" }[]>();
    const standsOn = (screen: string, words: string): "whole" | "begun" | "no" => (screen.includes(words) ? "whole" : screen.includes(words.slice(0, -37)) ? "begun" : "no");
    const looking = (async (): Promise<void> => {
      for (; !isOver; await Bun.sleep(300)) {
        if (sent.length === 0) continue;
        const shown = await host.file("output").catch(() => "");
        if (shown === "") continue;
        const at = Date.now();
        const screen = unspaced(shown);
        for (const { name: which, words } of sent) {
          const looks = looksOf.get(words) ?? [];
          const stands = standsOn(screen, words);
          if (stands === (looks.at(-1)?.stands ?? "no")) continue;
          looksOf.set(words, [...looks, { at, stands }]);
          writeFileSync(join(own, `screen-${which}-after-${name}-${looks.length + 1}-${stands}.txt`), shown);
        }
      }
    })();
    void looking.catch(() => undefined);
    // A server may look at a file often while a message waits. This tells what that costs, beside the seconds after the hook.
    const load: { afterMs: number; first: number; second: number | null; isWhole: boolean }[] = [];
    const measuring = (async (): Promise<void> => {
      while (!isOver) {
        const from = Date.now();
        const other = beside;
        const pids = pidsNow(other);
        const used = { first: processorMsOf(host), second: other === null ? null : processorMsOf(other) };
        await Bun.sleep(5_000);
        const over = Date.now() - from;
        load.push({
          afterMs: from - namedAt,
          first: (processorMsOf(host) - used.first) / over,
          second: other === null || used.second === null ? null : (processorMsOf(other) - used.second) / over,
          isWhole: pids === pidsNow(other),
        });
      }
    })();
    void measuring.catch(() => undefined);
    const sends = async (when: string): Promise<void> => {
      const agent = { name: `${when}-of-an-agent`, words: tag(`${when}-of-an-agent-after-${name}`), at: Date.now() };
      const person = { name: `${when}-of-a-person`, words: tag(`${when}-of-a-person-after-${name}`), at: Date.now() };
      sent.push(agent, person);
      await relay.publish(session, agent.words);
      await sentByAPerson(relay, { to: session, body: person.words, end: Date.now() + shows }, () => readBy(person.words).length > 0, {
        refused: (reason) => refusals.push(reason),
        taken: (id) => {
          ids.set(person.name, id);
          takes.set(person.words, [...(takes.get(person.words) ?? []), Date.now()]);
        },
      });
      await soon(() => readBy(agent.words).length > 0, Math.max(0, agent.at + shows - Date.now()));
    };
    try {
      // While a long hook runs, the first plugin may still take the second terminal's session for its own.
      const second = beside;
      const meanwhile =
        name === "a-resume" && second !== null && SLOW_SECONDS > 30 ? Bun.sleep(Math.max(0, namedAt + 25_000 - Date.now())).then(() => sendsToTheSecond("meanwhile", second)) : Promise.resolve();
      void meanwhile.catch(() => undefined);
      await sends("at-once");
      await Bun.sleep(Math.max(0, namedAt + (SLOW_SECONDS + 15) * 1_000 - Date.now()));
      await sends("later");
      if (name === "a-resume" && beside !== null) await sendsToTheSecond("later", beside);
      await meanwhile;
      await Bun.sleep(QUIET_MS);
    } finally {
      isOver = true;
    }
    await Promise.all([watching, looking, measuring]);
    await host.capture(`after-${name}`);
    if (toTheSecond.length > 0) await beside!.capture("after-the-resume");
    const of = session === host.id ? host : scenarios.host(join(own, `after-${name}`), true, session, undefined, host.root);
    of.pluginData = host.pluginData;
    let missing: string | null = null;
    const transcript = await of.stored("transcript").catch((error: unknown) => {
      missing = String(error).slice(0, 200);
      return "";
    });
    writeFileSync(join(own, `after-${name}-transcript.txt`), transcript);
    const isSettled = (words: string): boolean => relay.deliveries.filter(({ data }) => String(data).includes(words)).some((copy) => relay.answers(copy).some(({ data }) => data === "done"));
    let unread: string | null = null;
    const theirs =
      toTheSecond.length === 0
        ? ""
        : await beside!.stored("transcript").catch((error: unknown) => {
            unread = String(error).slice(0, 200);
            return "";
          });
    if (toTheSecond.length > 0) writeFileSync(join(own, `after-${name}-transcript-of-the-second.txt`), theirs);
    const screens = toTheSecond.length === 0 ? null : { first: unspaced(await host.file("output")), second: unspaced(await beside!.file("output")) };
    const ofTheSecond = toTheSecond.map(({ which, words, at, wasOnTheFirstScreen }) => ({
      which,
      wasOnTheFirstScreen,
      sentAfterMs: at - namedAt,
      readAfterMs: readBy(words)[0] === undefined ? null : readBy(words)[0]!.at - at,
      rows: { first: transcript === "" ? 0 : matching(transcript, session, words).length, second: theirs === "" ? 0 : matching(theirs, beside!.id, words).length },
      screens: { first: screens!.first.includes(words), second: screens!.second.includes(words) },
      most: whatTheAgentHad(scenarios, words, asked) as { itself: number; quotes: number },
      isDone: isSettled(words),
    }));
    const events = switches().slice(before).map(({ hook_event_name, source, reason, session_id }) => ({ hook_event_name, source, reason, session_id }));
    const change = {
      name,
      events,
      missing,
      session,
      source: start()!.source,
      namedAfterMs: namedAt - typedAt,
      again: againAt === null ? null : { typedAfterMs: againAt - firstNamedAt, startedAfterMs: namedAt - firstNamedAt, firstHookEndedAfterMs: hookEnds()[endsBefore] === undefined ? null : hookEnds()[endsBefore]! - firstNamedAt },
      hookEndedAfterMs: hookEnds()
        .slice(endsBefore)
        .map((at) => at - namedAt),
      sockets,
      load,
      logOfTheServers: registry === undefined ? null : linesOfTheServers().slice(-12),
      socketsBefore,
      beside: beside === null ? null : serverStandings(beside),
      unread,
      ofTheSecond,
      refusals: [...new Set(refusals)],
      messages: sent.map(({ name: which, words, at }) => ({
        which,
        sentAfterMs: at - namedAt,
        onScreen: (looksOf.get(words) ?? []).map(({ at: seenAt, stands }) => ({ afterMs: seenAt - at, stands })),
        takenAfterMs: (takes.get(words) ?? []).map((each) => each - at),
        readAfterMs: readBy(words)[0] === undefined ? null : readBy(words)[0]!.at - at,
        rows: transcript === "" ? 0 : matching(transcript, session, words).length,
        most: whatTheAgentHad(scenarios, words, asked),
        isDone: isSettled(words),
      })),
    };
    record(join(dir, "slow-start-hook.jsonl"), { at: Date.now(), before: host.id, ...change });
    const said = JSON.stringify(change);
    const hidden = sent.filter(({ words }) => readBy(words).length === 0);
    if (HOOK_RESTART === "1" && name === "a-resume" && hidden.length > 0) {
      try {
        const inDispatch = async (): Promise<Json> => Object.fromEntries(await Promise.all([...ids].map(async ([which, id]) => [which, (await relay.messageThread(id)).message.deliveries])));
        const answersTo = (words: string): string[] => relay.deliveries.filter(({ data }) => String(data).includes(words)).flatMap((copy) => relay.answers(copy).map(({ data }) => String(data).slice(0, 200)));
        const beforeTheRestart = { inDispatch: await inDispatch(), toTheListener: Object.fromEntries(hidden.map(({ name: which, words }) => [which, answersTo(words)])) };
        const restartedAt = Date.now();
        await host.kill();
        await host.start(true, scenarios.rig.plugin, false);
        await soon(() => hidden.every(({ words }) => readBy(words).length > 0), shows);
        await Bun.sleep(QUIET_MS);
        await host.capture("after-the-restart");
        const again = await host.stored("transcript").catch((error: unknown) => String(error).slice(0, 200));
        writeFileSync(join(own, "after-the-restart-transcript.txt"), again);
        record(join(dir, "restart-after-a-resume.jsonl"), {
          at: Date.now(),
          session,
          hiddenForMs: restartedAt - namedAt,
          beforeTheRestart,
          hidden: hidden.map(({ name: which, words }) => ({
            which,
            readAfterMs: readBy(words)[0] === undefined ? null : readBy(words)[0]!.at - restartedAt,
            rows: matching(again, session, words).length,
            most: whatTheAgentHad(scenarios, words, asked),
            toTheListener: answersTo(words),
          })),
          inDispatch: await inDispatch(),
        });
      } catch (error) {
        record(join(dir, "restart-after-a-resume.jsonl"), { at: Date.now(), session, error: String(error).slice(0, 400) });
      }
    }
    const named = new Set(events.filter(({ hook_event_name }) => hook_event_name === "SessionStart").map(({ session_id }) => session_id as string));
    const isRight = named.size === 1 && (name === "a-resume" ? session === host.id : !known.has(session));
    if (!isRight) throw new Refusal(`Claude Code names another session than the row expects: ${said}`);
    known.add(session);
    const wasClear = name === "a-clear";
    for (const { which, readAfterMs, rows, most, isDone } of change.messages) {
      assert(readAfterMs !== null && rows > 0, `${which} never shows after ${name}: ${said}`);
      assert((most as Json).itself <= 1 && (most as Json).quotes <= 1, `The agent has ${which} twice after ${name}: ${said}`);
      assert(isDone, `${which} shows after ${name} and is never settled: ${said}`);
    }
    if (unread !== null) throw new Refusal(`The second terminal's conversation cannot be read: ${said}`);
    for (const { which, rows, readAfterMs, most, isDone, screens: shown, wasOnTheFirstScreen } of ofTheSecond) {
      assert(rows.first === 0 && !wasOnTheFirstScreen, `A message to the second terminal's session shows in the first one (${which}): ${said}`);
      assert(readAfterMs !== null && rows.second > 0 && shown.second, `A message to the second terminal's session never shows there (${which}): ${said}`);
      assert(most.itself <= 1 && most.quotes <= 1, `The agent has the second terminal's message twice (${which}): ${said}`);
      assert(isDone, `The second terminal's message shows and is never settled (${which}): ${said}`);
    }
    for (const terminal of ["first", "second"] as const)
      assert(!load.some((each, at) => at > 0 && Math.min(each[terminal] ?? 0, load[at - 1]![terminal] ?? 0) >= 0.2), `The ${terminal} terminal's server is busy without a pause after ${name}: ${said}`);
    if (load.length * 5_000 < SLOW_SECONDS * 1_000 || load.some(({ isWhole }) => !isWhole)) throw new Refusal(`The servers' processor time was not measured through the whole hook: ${said}`);
    if (change.again !== null) {
      const { typedAfterMs, firstHookEndedAfterMs } = change.again;
      const ends = events.filter(({ hook_event_name }) => hook_event_name === "SessionEnd").map(({ session_id }) => session_id);
      if (firstHookEndedAfterMs === null || typedAfterMs > firstHookEndedAfterMs) throw new Refusal(`The command was typed again only after the hook had ended: ${said}`);
      if (ends.length !== 2 || ends[1] !== session) throw new Refusal(`The second command did not leave the session that the first one had opened: ${said}`);
    }
    if (SLOW_SECONDS > 0 && !change.hookEndedAfterMs.some((after) => after > (SLOW_SECONDS - 2) * 1_000)) throw new Refusal(`The hook did not run for long after the change: ${said}`);
    if (name === "a-resume" && beside !== null && !sockets.some(({ listens }) => listens.some((each) => !socketsBefore.includes(each))))
      throw new Refusal(`The first terminal's server did not move for the second one: ${said}`);
    if (wasClear && hasBeside) {
      // A server moves only for another terminal. One on the session before the `/clear` sends the first server to its present session's socket.
      const [ofTheOlder] = socketsAtFirst;
      const earlier = await opensBeside(host.id, "beside-the-older");
      const hasLeft = await soon(() => socketsOf(host).length > 0 && !socketsOf(host).includes(ofTheOlder!), 30_000);
      await earlier.kill();
      if (!hasLeft) throw new Refusal(`The first terminal's server did not leave ${ofTheOlder} for a second one: ${JSON.stringify(socketsOf(host))}`);
      // This one opens the session that the first terminal leaves at the `/resume`, so its server needs that socket.
      beside = await opensBeside(session, "beside");
      await Bun.sleep(SLOW_SECONDS * 1_000 + QUIET_MS);
    }
  }
}

export async function claudeSlowStartHook(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  if (!["0", "1"].includes(HOOK_UPDATED)) throw new Refusal(`The row does not know this setting: HOST_RECORDS_HOOK_UPDATED=${HOOK_UPDATED}`);
  if (HOOK_UPDATED === "0") return changesWithASlowStartHook(scenarios, dir);
  if ([HOOK_BESIDE, HOOK_RESTART].includes("1")) throw new Refusal("The updated plugin does not outlive a second start");
  const releases = mkdtempSync(join(tmpdir(), "hr-releases-"));
  const registry = ownRegistry(releases);
  try {
    await changesWithASlowStartHook(scenarios, dir, registry);
  } finally {
    registry.stop();
    rmSync(releases, { recursive: true, force: true });
  }
}

/** A person's own Bun runs the plugin's server. This one names a refused connection otherwise than the Bun that the tests run on. */
const OLDER_BUN = { version: "1.3.14", integrity: "sha512-7OVTAKvwfPmSbIV1HpdOoVVx5VRc427GuPPne93N6vk4eQBPId9nXmZDh9/zGaKPdbVjVtQSZafWQoUjx38Utw==" };

/** `own` runs the server on the driver's Bun, to see what the older one changes. */
const SERVER_BUN = process.env.HOST_RECORDS_SERVER_BUN ?? "older";

async function olderBun(into: string): Promise<string> {
  const npm = Bun.spawn(["npm", "install", "--prefix", into, "--ignore-scripts", "--no-audit", "--no-fund", `@oven/bun-linux-x64@${OLDER_BUN.version}`], { cwd: into, stdout: "pipe", stderr: "pipe" });
  const [exited, stderr] = await Promise.all([npm.exited, new Response(npm.stderr).text()]);
  if (exited !== 0) throw new Refusal(`npm did not install Bun ${OLDER_BUN.version}: ${stderr.slice(-400)}`);
  const at = "node_modules/@oven/bun-linux-x64";
  const lock = JSON.parse(readFileSync(join(into, "node_modules/.package-lock.json"), "utf8")) as { packages: Record<string, { integrity?: string }> };
  if (lock.packages[at]?.integrity !== OLDER_BUN.integrity) throw new Refusal(`npm installed another Bun than the pinned one: ${JSON.stringify(lock.packages[at])}`);
  const bun = realpathSync(join(into, at, "bin/bun"));
  const printed = Bun.spawnSync([bun, "--version"]).stdout.toString().trim();
  if (printed !== OLDER_BUN.version) throw new Refusal(`The installed Bun calls itself ${printed}`);
  return bun;
}

/** The server is killed and leaves its socket's file, and the terminal ends too. The session comes back, and its new server has to take that socket. */
async function killedServerOnAnOlderBun(scenarios: Scenarios, dir: string, bun: string): Promise<void> {
  const { model, relay } = scenarios;
  const own = join(dir, "the-session");
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  host.serverBun = bun;
  if (SERVER_BUN === "older") host.environment = { ...host.environment, PATH: `${dirname(bun)}:${process.env.PATH}` };
  const runsOn = (): string[] => serversOf(host).map(({ exe }) => exe);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const first = { standings: serverStandings(host), runsOn: runsOn() };
  const [socket] = first.standings.flatMap(({ listens }) => listens);
  const path = readFileSync("/proc/net/unix", "utf8")
    .split("\n")
    .map((line) => line.trim().split(/\s+/)[7] ?? "")
    .find((each) => socket !== undefined && each.endsWith(`/${socket}`));
  if (path === undefined) throw new Refusal(`The first server has no socket: ${JSON.stringify(first)}`);
  for (const { pid } of serversOf(host)) signal(pid, "SIGKILL");
  await host.kill();
  const isLeft = existsSync(path);
  const asks = 'fetch("http://x/", { unix: process.env.AT }).then(() => console.log("answered"), (error) => console.log(error.code))';
  const refusalNamed = Bun.spawnSync([bun, "-e", asks], { env: { ...process.env, AT: path } }).stdout.toString().trim();
  const asked = model.requests.length;
  const readBy = (words: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, words));
  const refusals: string[] = [];
  await host.start(true, scenarios.rig.plugin, false);
  await orRefuse("The session that came back starts no server", () => serversOf(host).length > 0);
  const cameAt = Date.now();
  const words = { ofAnAgent: tag("after-a-killed-server-of-an-agent"), ofAPerson: tag("after-a-killed-server-of-a-person") };
  await relay.publish(host.id, words.ofAnAgent);
  await sentByAPerson(relay, { to: host.id, body: words.ofAPerson, end: cameAt + SHOWS_WITHIN_MS }, () => readBy(words.ofAPerson).length > 0, {
    refused: (reason) => refusals.push(reason),
    taken: () => undefined,
  });
  await soon(() => readBy(words.ofAnAgent).length > 0, Math.max(0, cameAt + SHOWS_WITHIN_MS - Date.now()));
  await Bun.sleep(QUIET_MS);
  await host.capture("final");
  const transcript = await host.stored("transcript");
  const seen = {
    serverBun: SERVER_BUN,
    isLeft,
    refusalNamed,
    first,
    after: { standings: serverStandings(host), runsOn: runsOn() },
    refusals: [...new Set(refusals)],
    messages: Object.fromEntries(
      Object.entries(words).map(([name, each]) => [
        name,
        {
          readAfterMs: readBy(each)[0] === undefined ? null : readBy(each)[0]!.at - cameAt,
          rows: matching(transcript, host.id, each).length,
          most: whatTheAgentHad(scenarios, each, asked),
          isDone: relay.deliveries.filter(({ data }) => String(data).includes(each)).some((copy) => relay.answers(copy).some(({ data }) => data === "done")),
        },
      ])
    ),
  };
  record(join(dir, "killed-server-on-an-older-bun.jsonl"), { at: Date.now(), ...seen });
  const said = JSON.stringify(seen);
  if (!isLeft) throw new Refusal(`The killed server's socket did not stay: ${said}`);
  if (first.runsOn.length === 0 || [...first.runsOn, ...seen.after.runsOn].some((each) => each !== bun)) throw new Refusal(`A server ran on another Bun: ${said}`);
  if (SERVER_BUN === "older" && ["ECONNREFUSED", "ENOENT", "answered", ""].includes(refusalNamed)) throw new Refusal(`The older Bun names the refused connection as the newer one does: ${said}`);
  assert(seen.after.standings.length > 0, `No server runs at the end: ${said}`);
  assert(seen.after.standings.some(({ listens }) => listens.some((each) => path.endsWith(`/${each}`))), `The new server never takes the killed server's socket: ${said}`);
  for (const [name, { readAfterMs, rows, most, isDone }] of Object.entries(seen.messages)) {
    assert(readAfterMs !== null && rows > 0, `${name} never shows after the server was killed: ${said}`);
    assert((most as Json).itself <= 1 && (most as Json).quotes <= 1, `The agent has ${name} twice: ${said}`);
    assert(isDone, `${name} shows and is never settled: ${said}`);
  }
}

export async function claudeKilledServerOnAnOlderBun(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  if (!["own", "older"].includes(SERVER_BUN)) throw new Refusal(`HOST_RECORDS_SERVER_BUN names no Bun of this row: ${SERVER_BUN}`);
  const into = mkdtempSync(join(tmpdir(), "hr-bun-"));
  try {
    const bun =
      SERVER_BUN === "own"
        ? realpathSync(process.execPath)
        : await olderBun(into).catch((error: unknown) => {
            throw error instanceof Refusal ? error : new Refusal(`The older Bun is not there: ${String(error)}`);
          });
    await killedServerOnAnOlderBun(scenarios, dir, bun);
  } finally {
    rmSync(into, { recursive: true, force: true });
  }
}

/** The hook runs this long at one start alone: the one that takes the first terminal to the session that the second one had. */
const EXCHANGE_HOOK_SECONDS = 25;
const SLOW_FOR = "slow-hook-for.txt";
const SHARE_OVER_MS = 30_000;

/** The processor time that the terminal's servers have used, in ms. The kernel counts it in hundredths of a second. */
const processorMsOf = (host: Host): number =>
  serversOf(host).reduce((sum, { pid }) => {
    let stat: string;
    try {
      stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    } catch {
      return sum;
    }
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    return sum + (Number(fields[11]) + Number(fields[12])) * 10;
  }, 0);

/**
 * Both terminals begin in one session, and each goes to a new one. Then the second one takes up the first session again, and the first one takes up the
 * session that the second one had, with a long start hook. Now each server has the socket that belongs to the other terminal's session.
 */
async function terminalsThatExchangeSessions(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay } = scenarios;
  const own = join(dir, "the-session");
  const first = scenarios.host(own, true);
  first.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(first, own);
  const file = "cwd/.claude/settings.json";
  const settings = JSON.parse(first.files[file]!) as { hooks: { SessionStart: Json[]; SessionEnd: Json[] } };
  const slow = `input=$(cat); slow=$(cat '${join(own, SLOW_FOR)}' 2>/dev/null); if [ -n "$slow" ]; then case "$input" in *"$slow"*) sleep ${EXCHANGE_HOOK_SECONDS}; date +%s%3N >> '${join(own, SLOW_HOOK_ENDS)}';; esac; fi`;
  settings.hooks.SessionStart.push({ hooks: [{ type: "command", command: "sh", args: ["-c", slow], timeout: EXCHANGE_HOOK_SECONDS + 20 }] });
  first.files[file] = JSON.stringify(settings);
  const switches = (): Json[] => jsonl(readFileSync(join(own, SWITCHES), "utf8"));
  const socketsOf = (of: Host): string[] => serverStandings(of).flatMap(({ listens }) => listens).sort();
  const isIdle = async (terminal: Host, what: string): Promise<void> => orRefuse(`${what} stays busy`, async () => !(await isBusy(terminal)));
  const opens = async (what: string, act: () => Promise<unknown>, source: string): Promise<{ session: string; namedAt: number }> => {
    const before = switches().length;
    await act();
    const start = (): Json | undefined =>
      switches()
        .slice(before)
        .find((each) => each.hook_event_name === "SessionStart" && each.source === source);
    await orRefuse(`Claude Code named no session: ${what}`, () => start() !== undefined);
    return { session: start()!.session_id as string, namedAt: Date.now() };
  };
  const showsBefore = async (terminal: Host, session: string, what: string): Promise<void> => {
    await orRefuse(`The server has no socket before the exchange: ${what}`, () => socketsOf(terminal).length > 0);
    const words = tag(what);
    const from = model.requests.length;
    await relay.publish(session, words);
    if (!(await soon(() => model.requests.slice(from).some((request) => reads(request, words)), SHOWS_WITHIN_MS))) throw new Refusal(`A message does not show before the exchange: ${what}`);
    await isIdle(terminal, what);
  };
  await first.start();
  await answered(scenarios, first, `before-it-${randomUUID()}`);
  const ofTheFirstSession = socketsOf(first);
  const second = scenarios.host(join(own, "beside"), true, first.id, undefined, first.root);
  second.isBeside = true;
  second.pluginData = first.pluginData;
  await opens("the second terminal", () => second.start(true, scenarios.rig.plugin, false), "resume");
  await orRefuse("The second terminal starts no server", () => serversOf(second).length > 0);
  await Bun.sleep(QUIET_MS);
  await isIdle(second, "The second terminal");
  const theirs = await opens("the /clear of the second terminal", () => second.prompt("/clear"), "clear");
  await showsBefore(second, theirs.session, "in-the-second-terminal-after-its-clear");
  const ofTheirSession = socketsOf(second);
  const cleared = await opens("the /clear of the first terminal", () => first.prompt("/clear"), "clear");
  await showsBefore(first, cleared.session, "in-the-first-terminal-after-its-clear");
  await opens("the /resume of the second terminal", () => second.prompt(`/resume ${first.id}`), "resume");
  await showsBefore(second, first.id, "in-the-second-terminal-after-its-resume");
  const pidsNow = (): string => JSON.stringify({ first: serversOf(first).map(({ pid }) => pid), second: serversOf(second).map(({ pid }) => pid) });
  const shareOf = async (ms: number): Promise<{ first: number; second: number; isWhole: boolean }> => {
    const pids = pidsNow();
    const at = Date.now();
    const before = { first: processorMsOf(first), second: processorMsOf(second) };
    await Bun.sleep(ms);
    const over = Date.now() - at;
    const after = { first: processorMsOf(first), second: processorMsOf(second) };
    return { first: (after.first - before.first) / over, second: (after.second - before.second) / over, isWhole: pids === pidsNow() };
  };
  const shareBefore = await shareOf(SHARE_OVER_MS);
  const socketsBefore = { first: socketsOf(first), second: socketsOf(second) };
  const asked = model.requests.length;
  writeFileSync(join(own, SLOW_FOR), theirs.session);
  const exchange = await opens("the /resume of the first terminal", () => first.prompt(`/resume ${theirs.session}`), "resume");
  const sockets: Json[] = [];
  const plugins: Json[] = [];
  let isOver = false;
  const watching = (async (): Promise<void> => {
    for (; !isOver; await Bun.sleep(200)) {
      const listens = { first: socketsOf(first), second: socketsOf(second) };
      if (JSON.stringify(listens) !== JSON.stringify(sockets.at(-1)?.listens)) sockets.push({ afterMs: Date.now() - exchange.namedAt, listens });
      const hasPlugin = { first: serverStandings(first).some(({ connected }) => connected.length > 0), second: serverStandings(second).some(({ connected }) => connected.length > 0) };
      if (JSON.stringify(hasPlugin) !== JSON.stringify(plugins.at(-1)?.hasPlugin)) plugins.push({ afterMs: Date.now() - exchange.namedAt, hasPlugin });
    }
  })();
  void watching.catch(() => undefined);
  const shares: Json[] = [];
  const measuring = (async (): Promise<void> => {
    while (!isOver) {
      const afterMs = Date.now() - exchange.namedAt;
      shares.push({ afterMs, ...(await shareOf(5_000)) });
    }
  })();
  void measuring.catch(() => undefined);
  const hookEnds = (): number[] => (existsSync(join(own, SLOW_HOOK_ENDS)) ? readFileSync(join(own, SLOW_HOOK_ENDS), "utf8").split("\n").filter(Boolean).map(Number) : []);
  const readBy = (words: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, words));
  const refusals: string[] = [];
  const mails: { which: string; words: string; at: number; terminal: "first" | "second"; session: string }[] = [];
  const mail = (which: string, terminal: "first" | "second", session: string): string => {
    const words = tag(which);
    mails.push({ which, words, at: Date.now(), terminal, session });
    return words;
  };
  let shareAfter: Awaited<ReturnType<typeof shareOf>>;
  try {
    // The plugins look for their servers again here, and one of them can stand without a server for some seconds.
    await Bun.sleep(Math.max(0, exchange.namedAt + 17_000 - Date.now()));
    await relay.publish(theirs.session, mail("an-agent-to-the-first-terminal-while-it-settles", "first", theirs.session));
    await relay.publish(first.id, mail("an-agent-to-the-second-terminal-while-it-settles", "second", first.id));
    await orRefuse("The long hook does not end", () => hookEnds().length > 0);
    await Bun.sleep(15_000);
    await relay.publish(theirs.session, mail("an-agent-to-the-first-terminal", "first", theirs.session));
    await relay.publish(first.id, mail("an-agent-to-the-second-terminal", "second", first.id));
    const words = mail("a-person-to-the-first-terminal", "first", theirs.session);
    const end = Date.now() + SHOWS_WITHIN_MS;
    await sentByAPerson(relay, { to: theirs.session, body: words, end }, () => readBy(words).length > 0, {
      refused: (reason) => refusals.push(reason),
      taken: () => undefined,
    });
    await soon(() => mails.every((each) => readBy(each.words).length > 0), Math.max(0, end - Date.now()));
    await Bun.sleep(QUIET_MS);
    shareAfter = await shareOf(SHARE_OVER_MS);
  } finally {
    isOver = true;
  }
  await Promise.all([watching, measuring]);
  await first.capture("after-the-exchange");
  await second.capture("after-the-exchange");
  const screens = { first: unspaced(await first.file("output")), second: unspaced(await second.file("output")) };
  const inTheirs = scenarios.host(join(own, "their-session"), true, theirs.session, undefined, first.root);
  inTheirs.pluginData = first.pluginData;
  const transcripts: Record<string, string> = {
    [theirs.session]: await inTheirs.stored("transcript"),
    [first.id]: await first.stored("transcript"),
  };
  const seen = {
    sessions: { atFirst: first.id, theirs: theirs.session, cleared: cleared.session },
    ofTheFirstSession,
    ofTheirSession,
    socketsBefore,
    sockets,
    plugins,
    shares,
    hookEndedAfterMs: hookEnds().map((at) => at - exchange.namedAt),
    shareBefore,
    shareAfter,
    refusals: [...new Set(refusals)],
    messages: mails.map(({ which, words, at, terminal, session }) => ({
      which,
      sentAfterMs: at - exchange.namedAt,
      readAfterMs: readBy(words)[0] === undefined ? null : readBy(words)[0]!.at - at,
      rows: matching(transcripts[session]!, session, words).length,
      isOnItsScreen: screens[terminal].includes(words),
      isOnTheOtherScreen: screens[terminal === "first" ? "second" : "first"].includes(words),
      most: whatTheAgentHad(scenarios, words, asked),
      isDone: relay.deliveries.filter(({ data }) => String(data).includes(words)).some((copy) => relay.answers(copy).some(({ data }) => data === "done")),
    })),
  };
  record(join(dir, "terminals-that-exchange-sessions.jsonl"), { at: Date.now(), ...seen });
  const said = JSON.stringify(seen);
  for (const { which, readAfterMs, rows, isOnItsScreen, isOnTheOtherScreen, most, isDone } of seen.messages) {
    assert(readAfterMs !== null && rows > 0, `${which} never shows after the exchange: ${said}`);
    assert(isOnItsScreen, `${which} is not on its terminal's screen: ${said}`);
    assert(!isOnTheOtherScreen, `${which} shows in the other terminal: ${said}`);
    assert(most.itself <= 1 && most.quotes <= 1, `The agent has ${which} twice: ${said}`);
    assert(isDone, `${which} shows and is never settled: ${said}`);
  }
  const isCrossed = ofTheFirstSession.length === 1 && ofTheirSession.length === 1 && ofTheFirstSession[0] !== ofTheirSession[0];
  if (!isCrossed || JSON.stringify(socketsBefore) !== JSON.stringify({ first: ofTheFirstSession, second: ofTheirSession }))
    throw new Refusal(`The servers did not stand at each other's session before the exchange: ${said}`);
  if (!seen.hookEndedAfterMs.some((after) => after > (EXCHANGE_HOOK_SECONDS - 2) * 1_000)) throw new Refusal(`The hook did not run for long after the exchange: ${said}`);
  if (Math.max(shareBefore.first, shareBefore.second) >= 0.1) throw new Refusal(`A server is busy before the exchange: ${said}`);
  assert(shareBefore.isWhole && shareAfter.isWhole, `A server ended while its processor time was measured: ${said}`);
  // The servers may ask each other for a while only, so each stretch counts and not the end alone. A turn of the agent keeps none busy for two in a row.
  const isLong = (terminal: "first" | "second"): boolean => shares.some((each, at) => at > 0 && Math.min(each[terminal], shares[at - 1]![terminal]) >= 0.2);
  for (const terminal of ["first", "second"] as const) assert(shareAfter[terminal] < 0.2 && !isLong(terminal), `The ${terminal} terminal's server is busy without a pause: ${said}`);
}

export async function claudeTerminalsThatExchangeSessions(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  await terminalsThatExchangeSessions(scenarios, dir);
}

/**
 * The calls of the plugin to its server by Claude Code's debug log. The first and the last ones
 * tell whether a plugin that was replaced goes on asking.
 */
function callsOfThePlugin(lines: readonly string[]): { count: number; first: string[]; last: string[] } {
  const calls = lines.filter((line) => line.includes("$.http.fetch (claude-envoy)")).map((line) => line.slice(0, 200));
  return { count: calls.length, first: calls.slice(0, 40), last: calls.slice(40).slice(-30) };
}

/** The person types `/clear`, and a message shows in the session that follows. */
async function nextSessionThatHears({ model, relay }: Scenarios, host: Host, own: string): Promise<string> {
  await host.prompt("/clear");
  const session = await sessionNamedAtTheClear(own);
  const words = tag("after-the-clear");
  const from = model.requests.length;
  await relay.publish(session, words);
  if (!(await soon(() => model.requests.slice(from).some((request) => reads(request, words)), SHOWS_WITHIN_MS))) throw new Refusal("A message does not show after the /clear");
  await orRefuse("The terminal stays busy", async () => !(await isBusy(host)));
  return session;
}

/**
 * The person types `/reload-plugins`, once in the first session and once after a `/clear`. The plugin's own configuration starts the server here, as it
 * does for a person. The row tells whether the plugin and its server are new afterwards, and whether messages show. In the third case the plugin's file
 * changes first, as an update changes it.
 */
type Reload = "in-the-first-session" | "after-a-clear" | "with-a-changed-plugin" | "with-a-changed-plugin-after-a-clear";
/** `changed` leaves out the two cases in which Claude Code keeps the plugin that it has. */
const RELOADS = process.env.HOST_RECORDS_RELOADS ?? "all";

async function pluginsReloaded(scenarios: Scenarios, dir: string, which: Reload): Promise<void> {
  const { model, relay } = scenarios;
  const isAfterAClear = which.endsWith("after-a-clear");
  const own = join(dir, which);
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  host.startsOwnServer = true;
  reportsItsSessions(host, own);
  const plugin = which.startsWith("with-a-changed-plugin") ? join(host.root, "plugin-of-its-own") : scenarios.rig.plugin;
  if (plugin !== scenarios.rig.plugin) cpSync(scenarios.rig.plugin, plugin, { recursive: true });
  const serversNow = (): Json[] =>
    serversOf(host).map(({ pid, started, exe, argv }) => ({ pid, started, exe, script: argv.find((each) => each.endsWith("/envoy-channel.js")) ?? null, listens: serverStanding(pid)?.listens ?? [] }));
  const log = join(host.root, "claude-debug.log");
  const logLines = (): string[] => (existsSync(log) ? readFileSync(log, "utf8").split("\n") : []);
  await host.start(false, plugin);
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const first = serversNow();
  const session = isAfterAClear ? await nextSessionThatHears(scenarios, host, own) : host.id;
  const pluginNow = async (): Promise<string | null> => {
    const [socket] = serverStandings(host).flatMap(({ listens }) => listens);
    return socket === undefined ? null : pluginAt(socket);
  };
  const before = { servers: serversNow() };
  if (before.servers.length !== 1) throw new Refusal(`The session has not one server before the reload: ${JSON.stringify(before)}`);
  const asked = model.requests.length;
  const switchesBefore = jsonl(readFileSync(join(own, SWITCHES), "utf8")).length;
  const linesBefore = logLines().length;
  if (plugin !== scenarios.rig.plugin) appendFileSync(join(plugin, "hooks/mod.ts"), "\nexport const changed = 1\n");
  const typedAt = Date.now();
  await host.prompt("/reload-plugins");
  const servers: Json[] = [];
  let isOver = false;
  const watching = (async (): Promise<void> => {
    for (; !isOver; await Bun.sleep(200)) {
      const now = serversNow();
      if (JSON.stringify(now) !== JSON.stringify(servers.at(-1)?.now)) servers.push({ afterMs: Date.now() - typedAt, now });
    }
  })();
  void watching.catch(() => undefined);
  const readBy = (words: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, words));
  const refusals: string[] = [];
  const words = { atTheReload: tag("at-the-reload-of-an-agent"), ofAnAgent: tag("after-the-reload-of-an-agent"), ofAPerson: tag("after-the-reload-of-a-person") };
  let sentAt = 0;
  let sentAtTheReload = 0;
  let screen = "";
  const isSettled = (each: string): boolean =>
    relay.deliveries.filter(({ data }) => String(data).includes(each)).some((copy) => relay.answers(copy).some(({ data }) => data === "done"));
  try {
    // The new plugin can wait for its server here, and the message with it.
    await Bun.sleep(300);
    sentAtTheReload = Date.now();
    await relay.publish(session, words.atTheReload);
    await Bun.sleep(20_000);
    screen = await host.file("output");
    await host.capture("after-the-reload");
    sentAt = Date.now();
    await relay.publish(session, words.ofAnAgent);
    await sentByAPerson(relay, { to: session, body: words.ofAPerson, end: sentAt + SHOWS_WITHIN_MS }, () => readBy(words.ofAPerson).length > 0, {
      refused: (reason) => refusals.push(reason),
      taken: () => undefined,
    });
    await soon(() => readBy(words.ofAnAgent).length > 0, Math.max(0, sentAt + SHOWS_WITHIN_MS - Date.now()));
    // The listener sends a message again a minute after a server took it and did not answer.
    await soon(() => Object.values(words).every((each) => readBy(each).length > 0 && isSettled(each)), SHOWS_WITHIN_MS);
    await Bun.sleep(QUIET_MS);
  } finally {
    isOver = true;
  }
  await watching;
  await host.capture("at-the-end");
  // The question makes the asker the plugin of a server that has none, so it comes last. Only a build whose refusal names the plugin answers it.
  const after = { servers: serversNow(), plugin: await pluginNow() };
  const of = isAfterAClear ? scenarios.host(join(own, "the-next-session"), true, session, undefined, host.root) : host;
  of.pluginData = host.pluginData;
  const transcript = await of.stored("transcript");
  const seen = {
    which,
    session,
    first,
    screen: screen.split("\n").filter((line) => /reload|plugin|unknown/i.test(line)).map((line) => line.trim().slice(0, 200)).slice(-6),
    events: jsonl(readFileSync(join(own, SWITCHES), "utf8")).slice(switchesBefore).map(({ hook_event_name, source, session_id }) => ({ hook_event_name, source, session_id })),
    before,
    after,
    isServerTheSame: after.servers.length === 1 && before.servers[0]!.pid === after.servers[0]?.pid && before.servers[0]!.started === after.servers[0]?.started,
    log: logLines()
      .slice(linesBefore)
      .filter((line) => /claude-envoy|hooks module|\bmods?\b|reload/i.test(line))
      .map((line) => line.slice(0, 220))
      .slice(0, 40),
    calls: callsOfThePlugin(logLines().slice(linesBefore)),
    servers,
    refusals: [...new Set(refusals)],
    messages: Object.fromEntries(
      Object.entries(words).map(([name, each]) => [
        name,
        { readAfterMs: readBy(each)[0] === undefined ? null : readBy(each)[0]!.at - (name === "atTheReload" ? sentAtTheReload : sentAt), rows: matching(transcript, session, each).length, most: whatTheAgentHad(scenarios, each, asked),
          isDone: isSettled(each) },
      ])
    ),
  };
  record(join(dir, "plugins-reloaded.jsonl"), { at: Date.now(), ...seen });
  const said = JSON.stringify(seen);
  for (const [name, { readAfterMs, rows, most, isDone }] of Object.entries(seen.messages)) {
    assert(readAfterMs !== null && rows > 0, `${name} never shows after the reload: ${said}`);
    assert((most as Json).itself <= 1 && (most as Json).quotes <= 1, `The agent has ${name} twice after the reload: ${said}`);
    assert(isDone, `${name} shows after the reload and is never settled: ${said}`);
  }
  if (!/Reloaded: \d+ plugins?\b/.test(screen) || /errors? during load|reload failed|did not load/i.test(screen)) throw new Refusal(`The terminal does not say that it reloaded its plugins: ${said}`);
}

export async function claudePluginsReloaded(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  if (!["all", "changed"].includes(RELOADS)) throw new Refusal(`HOST_RECORDS_RELOADS names no cases of this row: ${RELOADS}`);
  const cases: readonly Reload[] = [...(RELOADS === "all" ? (["in-the-first-session", "after-a-clear"] as const) : []), "with-a-changed-plugin", "with-a-changed-plugin-after-a-clear"];
  await sideBySide(cases.map((which) => () => pluginsReloaded(scenarios, dir, which)), 1);
}

const MARKET = "legion-plugins";
const INSTALLED = `claude-envoy@${MARKET}`;
const PACKAGE = "@sjawhar/claude-envoy";
const OLDER = "90.0.1";
const NEWER = "90.0.2";
/** Claude Code waits up to ten minutes after the first message before it updates plugins by itself. */
const UPDATES_ITSELF_WITHIN_MS = 13 * 60_000;
const UPDATED_BY = process.env.HOST_RECORDS_UPDATED_BY ?? "both";

type Update = { readonly by: "the-person" | "itself"; readonly isAfterAClear: boolean; readonly hasTheSameMod: boolean };

/** An npm registry of the row's own. The session's user has it as the default one, so the product's own marketplace entry leads to it. */
function ownRegistry(folder: string): { url: string; asked: string[]; release: (version: string, plugin: string, changesTheMod: boolean) => void; stop: () => void } {
  const tarballs = new Map<string, Uint8Array<ArrayBuffer>>();
  const asked: string[] = [];
  let latest = "";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: (request) => {
      const { origin, pathname } = new URL(request.url);
      const path = decodeURIComponent(pathname);
      asked.push(`${request.method} ${path}`);
      const tarball = tarballs.get(/\/claude-envoy-([\d.]+)\.tgz$/.exec(path)?.[1] ?? "");
      if (tarball !== undefined) return new Response(tarball);
      if (path !== `/${PACKAGE}` || latest === "") return new Response("{}", { status: 404 });
      const versions = [...tarballs].map(([version, bytes]) => [
        version,
        {
          name: PACKAGE,
          version,
          dist: {
            tarball: `${origin}/${PACKAGE}/-/claude-envoy-${version}.tgz`,
            integrity: `sha512-${new Bun.CryptoHasher("sha512").update(bytes).digest("base64")}`,
            shasum: new Bun.CryptoHasher("sha1").update(bytes).digest("hex"),
          },
        },
      ]);
      return Response.json({ name: PACKAGE, "dist-tags": { latest }, versions: Object.fromEntries(versions) });
    },
  });
  const release = (version: string, plugin: string, changesTheMod: boolean): void => {
    const unpacked = join(folder, version, "package");
    cpSync(plugin, unpacked, { recursive: true });
    for (const name of ["package.json", ".claude-plugin/plugin.json"]) {
      const file = join(unpacked, name);
      writeFileSync(file, JSON.stringify({ ...JSON.parse(readFileSync(file, "utf8")), version }));
    }
    if (changesTheMod) appendFileSync(join(unpacked, "hooks/mod.ts"), "\nexport const changed = 1\n");
    const file = join(folder, `${version}.tgz`);
    const packed = Bun.spawnSync(["tar", "-czf", file, "-C", join(folder, version), "package"]);
    if (packed.exitCode !== 0) throw new Refusal(`The release ${version} is not packed: ${packed.stderr.toString()}`);
    tarballs.set(version, new Uint8Array(readFileSync(file)));
    latest = version;
  };
  return { url: `http://127.0.0.1:${server.port}`, asked, release, stop: () => void server.stop(true) };
}

/** The host installs the plugin from the product's own marketplace file, and the row's registry is its npm registry. */
function hasThePluginFromAMarketplace({ rig }: Scenarios, host: Host, registry: ReturnType<typeof ownRegistry>, updatesItself: boolean): void {
  host.pluginData = `plugins/data/claude-envoy-${MARKET}`;
  host.startsOwnServer = true;
  host.files["home/.npmrc"] = `registry=${registry.url}/\nallow-remote=all\nupdate-notifier=false\n`;
  host.files["market/.claude-plugin/marketplace.json"] = readFileSync(join(rig.root, ".claude-plugin/marketplace.json"), "utf8");
  host.marketplace = { folder: join(host.root, "market"), name: MARKET, plugin: INSTALLED, updatesItself };
  host.environment = { ...host.environment, CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL: "1", ...(updatesItself ? { FORCE_AUTOUPDATE_PLUGINS: "1" } : {}) };
}

/** The versions of the plugin that Claude Code has as installed for this configuration. */
function installedVersions(host: Host): string[] {
  const file = join(host.root, "config/plugins/installed_plugins.json");
  if (!existsSync(file)) return [];
  const { plugins } = JSON.parse(readFileSync(file, "utf8")) as { plugins?: Record<string, { version?: string }[]> };
  return (plugins?.[INSTALLED] ?? []).map(({ version }) => version ?? "");
}

async function inAnotherTerminal(scenarios: Scenarios, host: Host, words: readonly string[]): Promise<Json> {
  const ran = Bun.spawn([scenarios.rig.claude, "plugin", ...words], {
    cwd: join(host.root, "cwd"),
    env: cleanEnvironment({ HOME: join(host.root, "home"), CLAUDE_CONFIG_DIR: join(host.root, "config"), DISABLE_AUTOUPDATER: "1", DISABLE_TELEMETRY: "1", DISABLE_ERROR_REPORTING: "1" }),
    timeout: 120_000,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err, exitCode] = await Promise.all([new Response(ran.stdout).text(), new Response(ran.stderr).text(), ran.exited]);
  return { words, exitCode, said: `${out}${err}`.slice(0, 500) };
}

/**
 * A release reaches a person whose session runs: the marketplace names a newer version, the person updates the plugin in another terminal or
 * Claude Code does it by itself, and the person types `/reload-plugins`. Messages come after the update, at the reload and after it.
 */
async function pluginUpdated(scenarios: Scenarios, dir: string, update: Update, own: string, registry: ReturnType<typeof ownRegistry>): Promise<void> {
  const { model, relay, rig } = scenarios;
  const older = update.hasTheSameMod ? rig.plugin : (rig.basePlugin ?? rig.plugin);
  const modOf = (plugin: string): string => readFileSync(join(plugin, "hooks/mod.ts"), "utf8");
  const host = scenarios.host(own, true);
  hasThePluginFromAMarketplace(scenarios, host, registry, update.by === "itself");
  reportsItsSessions(host, own);
  const serversNow = (): Json[] =>
    serversOf(host).map(({ pid, started, argv }) => ({ pid, started, script: argv.find((each) => each.endsWith("/envoy-channel.js")) ?? null, listens: serverStanding(pid)?.listens ?? [] }));
  const log = join(host.root, "claude-debug.log");
  const logLines = (): string[] => (existsSync(log) ? readFileSync(log, "utf8").split("\n") : []);
  const about = (lines: readonly string[]): string[] =>
    lines.filter((line) => /hooks modules? [^:]*(claude-envoy|kept|unchanged)|claude-envoy.*(start|load|updat|version)|auto-?update|reload|session\.start/i.test(line)).map((line) => line.slice(0, 260));
  registry.release(OLDER, older, false);
  // Claude Code's own update looks once, some time after the first message, so the newer version is there before that message.
  await host.start(false, rig.plugin, false).catch((error: unknown) => {
    throw new Refusal(`The older version does not start: ${String(error)}`);
  });
  if (!installedVersions(host).includes(OLDER)) throw new Refusal(`The older version is not installed: ${JSON.stringify(installedVersions(host))}`);
  registry.release(NEWER, rig.plugin, !update.hasTheSameMod && modOf(older) === modOf(rig.plugin));
  await host.awaitRegistered().catch((error: unknown) => {
    if (older === rig.plugin) throw error;
    throw new Refusal(`The older build does not register: ${String(error)}`);
  });
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const session = update.isAfterAClear ? await nextSessionThatHears(scenarios, host, own) : host.id;
  const pluginNow = async (): Promise<string | null> => {
    const [socket] = serverStandings(host).flatMap(({ listens }) => listens);
    return socket === undefined ? null : pluginAt(socket);
  };
  const before = { servers: serversNow() };
  if (before.servers.length !== 1)
    throw new Refusal(`The session has not one server before the update: ${JSON.stringify({ before, log: about(logLines()).slice(-12) })}`);
  const wasUpdatedBefore = installedVersions(host).includes(NEWER);
  const linesBefore = logLines().length;
  const asked = model.requests.length;
  const switchesBefore = jsonl(readFileSync(join(own, SWITCHES), "utf8")).length;
  const beganAt = Date.now();
  const servers: Json[] = [];
  let isOver = false;
  const watching = (async (): Promise<void> => {
    for (; !isOver; await Bun.sleep(500)) {
      const now = serversNow();
      if (JSON.stringify(now) !== JSON.stringify(servers.at(-1)?.now)) servers.push({ afterMs: Date.now() - beganAt, now });
    }
  })();
  void watching.catch(() => undefined);
  const readBy = (words: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, words));
  const refusals: string[] = [];
  const sent: Record<string, { words: string; at: number }> = {};
  const ofAnAgent = async (name: string): Promise<string> => {
    const words = tag(`${name}-of-an-agent`);
    sent[`${name}, of an agent`] = { words, at: Date.now() };
    await relay.publish(session, words);
    return words;
  };
  const ofBoth = async (name: string): Promise<void> => {
    const end = Date.now() + SHOWS_WITHIN_MS;
    const agents = await ofAnAgent(name);
    const persons = tag(`${name}-of-a-person`);
    sent[`${name}, of a person`] = { words: persons, at: Date.now() };
    await sentByAPerson(relay, { to: session, body: persons, end }, () => readBy(persons).length > 0, {
      refused: (reason) => refusals.push(`${name}: ${reason}`),
      taken: () => undefined,
    });
    await soon(() => readBy(agents).length > 0, Math.max(0, end - Date.now()));
  };
  const isDone = (words: string): boolean =>
    relay.deliveries.filter(({ data }) => String(data).includes(words)).some((copy) => relay.answers(copy).some(({ data }) => data === "done"));
  const count = (screen: string, pattern: RegExp): number => (screen.match(pattern) ?? []).length;
  const commands: Json[] = [];
  const reloads: Json[] = [];
  let updatedAt = 0;
  let notice = "";
  let linesAtTheReload = 0;
  try {
    if (update.by === "the-person")
      for (const words of [
        ["marketplace", "update", MARKET],
        ["update", INSTALLED],
      ])
        commands.push(await inAnotherTerminal(scenarios, host, words));
    if (!(await soon(() => installedVersions(host).includes(NEWER), update.by === "itself" ? UPDATES_ITSELF_WITHIN_MS : 5_000)))
      throw new Refusal(`The newer version is not installed: ${JSON.stringify({ commands, installed: installedVersions(host), asked: registry.asked.slice(-12), log: about(logLines()).slice(-12) })}`);
    updatedAt = Date.now();
    await Bun.sleep(5_000);
    notice = await host.file("output");
    await host.capture("after-the-update");
    await ofBoth("after-the-update");
    linesAtTheReload = logLines().length;
    // A terminal that stays busy gets no reload, and the row refuses after it has looked at the messages.
    const isIdle = await soon(async () => !(await isBusy(host)), 90_000);
    for (const command of isIdle ? ["/reload-plugins", "/reload-plugins --force"] : []) {
      const signs = { isRefused: /This reload changes MCP tools/g, isDone: /Reloaded: \d+ plugins?\b/g, hasErrors: /errors? during load|reload failed|did not load/gi };
      const shown = await host.file("output");
      const typedAt = Date.now();
      await host.prompt(command);
      if (reloads.length === 0) {
        await Bun.sleep(300);
        await ofAnAgent("at-the-reload");
      }
      await Bun.sleep(20_000);
      const screen = await host.file("output");
      const isNew = Object.fromEntries(Object.entries(signs).map(([sign, pattern]) => [sign, count(screen, pattern) > count(shown, pattern)]));
      reloads.push({ command, afterMs: typedAt - beganAt, ...isNew });
      if (isNew.isDone === true) break;
    }
    if (reloads.length > 0) {
      await host.capture("after-the-reload");
      await ofBoth("after-the-reload");
    }
    // The listener sends a message again a minute after a server took it and ended.
    await soon(() => Object.values(sent).every(({ words }) => readBy(words).length > 0 && isDone(words)), SHOWS_WITHIN_MS);
    await Bun.sleep(QUIET_MS);
  } finally {
    isOver = true;
  }
  await watching;
  await host.capture("at-the-end");
  // The question makes the asker the plugin of a server that has none, so it comes last. Only a build whose refusal names the plugin answers it.
  const after = { servers: serversNow(), plugin: await pluginNow() };
  const of = update.isAfterAClear ? scenarios.host(join(own, "the-next-session"), true, session, undefined, host.root) : host;
  of.pluginData = host.pluginData;
  const transcript = await of.stored("transcript");
  const runsTheNewer = after.servers.some(({ script }) => String(script).includes(`/${NEWER}/`));
  const loadsAnew = logLines().slice(linesBefore).some((line) => line.includes(`hooks module ${INSTALLED} loaded`));
  const seen = {
    which: updateName(update),
    runsTheNewer,
    loadsAnew,
    hasAnOlderBuild: older !== rig.plugin,
    session,
    commands,
    wasUpdatedBefore,
    updatedAfterMs: updatedAt - beganAt,
    notice: notice.split("\n").filter((line) => /reload|plugin|update/i.test(line)).map((line) => line.trim().slice(0, 200)).slice(-6),
    reloads,
    events: jsonl(readFileSync(join(own, SWITCHES), "utf8")).slice(switchesBefore).map(({ hook_event_name, source, session_id }) => ({ hook_event_name, source, session_id })),
    before,
    after,
    isServerTheSame: after.servers.length === 1 && before.servers[0]!.pid === after.servers[0]?.pid && before.servers[0]!.started === after.servers[0]?.started,
    servers,
    asked: registry.asked,
    logBefore: about(logLines().slice(0, linesAtTheReload)).slice(-15),
    log: about(logLines().slice(linesAtTheReload)).slice(0, 40),
    calls: callsOfThePlugin(logLines().slice(linesAtTheReload)),
    refusals: [...new Set(refusals)],
    messages: Object.fromEntries(
      Object.entries(sent).map(([name, { words, at }]) => [
        name,
        {
          readAfterMs: readBy(words)[0] === undefined ? null : readBy(words)[0]!.at - at,
          rows: matching(transcript, session, words).length,
          most: whatTheAgentHad(scenarios, words, asked),
          isDone: isDone(words),
        },
      ])
    ),
  };
  record(join(dir, "plugin-updated.jsonl"), { at: Date.now(), ...seen });
  const said = JSON.stringify(seen);
  const ofTheOlder: string[] = [];
  for (const [name, { readAfterMs, rows, most, isDone: isSettled }] of Object.entries(seen.messages)) {
    if (seen.hasAnOlderBuild && name.startsWith("after-the-update")) {
      if (readAfterMs === null || rows === 0 || !isSettled || (most as Json).itself > 1 || (most as Json).quotes > 1) ofTheOlder.push(name);
      continue;
    }
    assert(readAfterMs !== null && rows > 0, `A message never shows (${name}): ${said}`);
    assert((most as Json).itself <= 1 && (most as Json).quotes <= 1, `The agent has a message twice (${name}): ${said}`);
    assert(isSettled, `A message shows and is never settled (${name}): ${said}`);
  }
  if (reloads.at(-1)?.isDone !== true || reloads.at(-1)?.hasErrors === true) throw new Refusal(`The terminal does not say that it reloaded its plugins: ${said}`);
  if (!runsTheNewer && !loadsAnew) throw new Refusal(`Nothing of the newer version runs after the reload: ${said}`);
  if (ofTheOlder.length > 0) throw new Refusal(`The older build fails before the reload (${ofTheOlder.join("; ")}): ${said}`);
}

const updateName = ({ by, isAfterAClear, hasTheSameMod }: Update): string => `updated-by-${by}${hasTheSameMod ? "-with-the-same-mod" : ""}${isAfterAClear ? "-after-a-clear" : ""}`;

export async function claudePluginUpdated(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  if (!["both", "the-person", "itself"].includes(UPDATED_BY)) throw new Refusal(`HOST_RECORDS_UPDATED_BY names no cases of this row: ${UPDATED_BY}`);
  const updates: readonly Update[] = [false, true].flatMap((isAfterAClear) => [
    { by: "the-person" as const, isAfterAClear, hasTheSameMod: false },
    { by: "the-person" as const, isAfterAClear, hasTheSameMod: true },
    { by: "itself" as const, isAfterAClear, hasTheSameMod: false },
  ]);
  await sideBySide(
    updates
      .filter(({ by }) => UPDATED_BY === "both" || by === UPDATED_BY)
      .map((update) => async () => {
        const releases = mkdtempSync(join(tmpdir(), "hr-releases-"));
        const registry = ownRegistry(releases);
        try {
          await pluginUpdated(scenarios, dir, update, join(dir, updateName(update)), registry);
        } finally {
          registry.stop();
          rmSync(releases, { recursive: true, force: true });
        }
      }),
    2
  );
}

const SLEEPS_MS = 12_000;
const SLEEP_BESIDE = process.env.HOST_RECORDS_SLEEP_BESIDE ?? "0";

/**
 * The computer sleeps for twelve seconds just after a `/clear`, when the plugin's own hook has not named the new session to its server yet. After the
 * wake the server goes on first, then the terminal, then the hook. A message that came meanwhile, and those after the wake, show once in the new session.
 */
async function asleepAfterAClear(scenarios: Scenarios, dir: string): Promise<void> {
  if (!["0", "1"].includes(SLEEP_BESIDE)) throw new Refusal(`The row does not know this setting: ${SLEEP_BESIDE}`);
  const { model, relay } = scenarios;
  const own = join(dir, "the-session");
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, own);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  if (SLEEP_BESIDE === "1") {
    // The first server learns that another terminal had its session, and from then on it compares its session with its plugin's.
    const second = scenarios.host(join(own, "beside"), true, host.id, undefined, host.root);
    second.isBeside = true;
    second.pluginData = host.pluginData;
    await second.start(true, scenarios.rig.plugin, false);
    await orRefuse("The second terminal starts no server", () => serversOf(second).length > 0);
    await Bun.sleep(QUIET_MS);
    const theirs = serverStandings(second);
    if (theirs.length === 0 || theirs.some(({ listens }) => listens.length > 0)) throw new Refusal(`The two terminals' servers did not meet at one socket: ${JSON.stringify(theirs)}`);
    await second.kill();
    await Bun.sleep(QUIET_MS);
  }
  const before = serverStandings(host);
  const asked = model.requests.length;
  const servers = serversOf(host).map(({ pid }) => pid);
  const terminal = terminalOf(host);
  const known = new Set(readdirSync("/proc"));
  const partsOf = (pid: string, file: "cmdline" | "environ"): string[] => {
    try {
      return readFileSync(`/proc/${pid}/${file}`, "utf8").split("\0");
    } catch {
      return [];
    }
  };
  const hooks: number[] = [];
  // The hook names the new session almost first, so it is stopped in the same round that finds it.
  const stopsTheHook = (async (): Promise<void> => {
    for (const end = Date.now() + HEARS_MS; Date.now() < end && hooks.length === 0; await Bun.sleep(1))
      for (const pid of readdirSync("/proc").filter((each) => /^\d+$/.test(each) && !known.has(each))) {
        const argv = partsOf(pid, "cmdline");
        if (!argv.includes("open-asks") || !argv.some((each) => each.endsWith("session-hook.js"))) continue;
        if (!partsOf(pid, "environ").includes(`HOST_RECORDS_RUN=${host.run}`)) continue;
        signal(Number(pid), "SIGSTOP");
        hooks.push(Number(pid));
      }
  })();
  await host.prompt("/clear");
  await stopsTheHook;
  const session = await sessionNamedAtTheClear(own);
  const next = scenarios.host(join(own, "after-clear"), true, session, undefined, host.root);
  next.pluginData = host.pluginData;
  const all = [...hooks, ...terminal, ...servers];
  const refusals: string[] = [];
  const readBy = (words: string): Json[] => model.requests.slice(asked).filter((request) => reads(request, words));
  const words = { asleepOfAnAgent: tag("asleep-of-an-agent"), awakeOfAnAgent: tag("awake-of-an-agent"), awakeOfAPerson: tag("awake-of-a-person") };
  await Bun.sleep(1_000);
  const stoppedAt = Date.now();
  const atTheStop = serverStandings(host);
  const named = join(host.root, "config", PLUGIN_DIR_DATA, "sessions", String(terminal.at(-1)), "session-id");
  const namedAtTheStop = existsSync(named) ? readFileSync(named, "utf8").trim() : null;
  let wasStill = false;
  try {
    for (const pid of all) signal(pid, "SIGSTOP");
    await Bun.sleep(1_000);
    await relay.publish(session, words.asleepOfAnAgent);
    await Bun.sleep(SLEEPS_MS - 1_000);
    wasStill = all.every((pid) => inspect(pid)?.state === "T");
  } finally {
    for (const part of [servers, terminal, hooks]) {
      for (const pid of part) signal(pid, "SIGCONT");
      // The plugin asks its server once before the hook names the new session to it.
      await Bun.sleep(part === terminal ? 1_000 : 300);
    }
  }
  const wokeAt = Date.now();
  await Bun.sleep(SETTLE_MS);
  await relay.publish(session, words.awakeOfAnAgent);
  await sentByAPerson(relay, { to: session, body: words.awakeOfAPerson, end: wokeAt + SHOWS_WITHIN_MS }, () => readBy(words.awakeOfAPerson).length > 0, {
    refused: (reason) => refusals.push(reason),
    taken: () => undefined,
  });
  await soon(() => Object.values(words).every((each) => readBy(each).length > 0), Math.max(0, wokeAt + SHOWS_WITHIN_MS - Date.now()));
  await Bun.sleep(QUIET_MS);
  await host.capture("final");
  let missing: string | null = null;
  const transcript = await next.stored("transcript").catch((error: unknown) => {
    missing = String(error).slice(0, 200);
    return "";
  });
  const seen = {
    sessions: { before: host.id, next: session },
    wasStill,
    asleepForMs: wokeAt - stoppedAt,
    hooks,
    namedAtTheStop,
    missing,
    sockets: { before, atTheStop, after: serverStandings(host) },
    refusals: [...new Set(refusals)],
    messages: Object.fromEntries(
      Object.entries(words).map(([name, each]) => [
        name,
        {
          readAfterMs: readBy(each)[0] === undefined ? null : readBy(each)[0]!.at - wokeAt,
          rows: transcript === "" ? 0 : matching(transcript, session, each).length,
          most: whatTheAgentHad(scenarios, each, asked),
          isDone: relay.deliveries.filter(({ data }) => String(data).includes(each)).some((copy) => relay.answers(copy).some(({ data }) => data === "done")),
        },
      ])
    ),
  };
  record(join(dir, "asleep-after-a-clear.jsonl"), { at: Date.now(), ...seen });
  const said = JSON.stringify(seen);
  for (const [name, { readAfterMs, rows, most, isDone }] of Object.entries(seen.messages)) {
    assert(readAfterMs !== null && rows > 0, `${name} never shows after the wake: ${said}`);
    assert((most as Json).itself <= 1 && (most as Json).quotes <= 1, `The agent has ${name} twice: ${said}`);
    assert(isDone, `${name} shows and is never settled: ${said}`);
  }
  if (!wasStill || hooks.length === 0) throw new Refusal(`The hook was not stopped, or a process ran while the computer slept: ${said}`);
  if (namedAtTheStop === null || namedAtTheStop.includes(session)) throw new Refusal(`The hook had named the new session before the computer slept: ${said}`);
}

export async function claudeAsleepAfterAClear(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  onlyInATerminal(isTerminal);
  await asleepAfterAClear(scenarios, dir);
}

export async function claudeStoppedInTheHandOver(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await stoppedInTheHandOver(scenarios, dir);
}

export async function claudeRefusedBeforeAStop(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await refusedBeforeAStop(scenarios, dir);
}

export async function claudeStoppedInAPane(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(!isTerminal, "Only a Legion pane has the bridge");
  await sideBySide(
    (["during-the-compaction", "own-turn-overflows", "own-turn"] as const).flatMap((inPlay) =>
      SENDERS.map((from) => () => stoppedInAPane(scenarios, dir, from, inPlay))
    ),
    1
  );
}

export async function claudeTwoCardsInTheHook(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await twoCardsInTheHook(scenarios, dir);
}

const LETS_GO = ["once-the-turn-has-ended", "after-the-answer", "refused-after-the-answer"] as const;
/** A Stop whose turn does not end in this time is answered without it. */
const STOP_ANSWER_MS = 3_000;
/** Claude Code stores the line without the other plugin's hook once that hook has worked for so long after the turn's interruption. */
const HOOK_LIMIT_MS = 5_000;
const WITHDRAWAL = /The person withdrew \d+ messages? before you acted on/;

/**
 * A person's message waits in the queue when an Escape ends the turn, so the plugin holds it until a person types. As the next prompt
 * enters, another plugin refuses its line once. The plugin saves the line again in that prompt's turn, and the other plugin keeps that save.
 * A Stop ends the turn meanwhile. The line lands before the Stop's answer or after it, or is refused in the end.
 * The person then reads that it is not known whether the agent got the message. A line that landed stands once, with no word that
 * the person withdrew it, and the message starts no turn by itself.
 */
async function stoppedInItsSave(scenarios: Scenarios, dir: string, letsGo: (typeof LETS_GO)[number]): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `saved-${letsGo}`), true);
  addSecondPlugin(host, model.url, "first");
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const unwatch = relay.watchTurns(host.id);
  const words = tag("of-a-person");
  const before = tag("runs-a-tool");
  const typed = tag("the-next-prompt");
  const call = randomUUID();
  const told = (kind: string): Json[] =>
    model.toldByThePlugin.filter((each) => each.kind === kind && each.text?.includes(words) && !WITHDRAWAL.test(each.text));
  const isKept = (): boolean => told("kept-line").length > told("line").filter(({ isRefused }) => !isRefused).length;
  model.holdShell(call);
  try {
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await host.prompt(`${before} HOST-RECORDS-SHELL:${call}`);
    await orRefuse("The agent ran no tool", () => model.ran(call) > 0);
    const asked = model.requests.length;
    const sent = await send(scenarios, host, "person", words);
    await Bun.sleep(SETTLE_MS);
    await host.escapeTurn();
    model.release(call);
    await orRefuse("The Escape ended no turn", async () => !(await isBusy(host)));
    await emptyComposer(host);
    await Bun.sleep(SETTLE_MS);
    await host.capture("after-the-escape");
    if (told("line").length > 0) throw new Refusal(`The message did not wait for the person: ${JSON.stringify(told("line"))}`);
    model.refusesOnce.add(words);
    model.keepsLines.add(words);
    await orRefuse("The second plugin does not know what to keep", () => model.isPluginReady());
    model.hold(typed);
    await host.prompt(typed);
    await orRefuse("The next prompt brought no line of the message", () =>
      told("line").some(({ isRefused, door }) => isRefused && door === "note")
    );
    await orRefuse("The plugin did not save the line again in the same turn", isKept);
    await orRefuse("The next request of the turn did not begin", () =>
      model.requests.slice(asked).some((each) => holds(each, typed))
    );
    await Bun.sleep(SETTLE_MS);
    await host.capture("before-the-stop");
    const turn = await relay.heldTurn(host).catch((error: unknown) => {
      throw new Refusal(`No turn that Dispatch can stop while the line is saved: ${error}`);
    });
    const pressedAt = Date.now();
    const after = (at: number | undefined): number | null => (at === undefined ? null : at - pressedAt);
    const endedAt = (): number | undefined =>
      model.toldByThePlugin.find(({ kind, at, turnId }) => kind === "turn-complete" && turnId === turn.frame.turnId && at >= pressedAt)?.at;
    let answeredAt: number | undefined;
    const stopping = relay
      .interrupt(host.id, turn.frame.turnId)
      .catch((error: unknown): Json => ({ outcome: "failed", error: String(error) }))
      .finally(() => {
        answeredAt = Date.now();
      });
    const hasEnded = await soon(() => endedAt() !== undefined, 15_000);
    const isRefusedAtLast = letsGo === "refused-after-the-answer";
    if (letsGo !== "once-the-turn-has-ended") {
      await stopping;
      await Bun.sleep(500);
    }
    const wasKept = isKept();
    const letGoAt = Date.now();
    if (isRefusedAtLast) model.refusesLines.add(words);
    model.keepsLines.delete(words);
    const landed = (): Json | undefined => told("line").find(({ isRefused, at }) => !isRefused && at >= letGoAt);
    const refusedAgain = (): boolean => told("line").some(({ isRefused, at }) => isRefused && at >= letGoAt);
    await soon(() => landed() !== undefined || refusedAgain(), 10_000);
    const stopped = await stopping;
    model.release(typed);
    const end = await endOf(scenarios, sent, stopped);
    await Bun.sleep(QUIET_MS);
    await host.capture("the-line-is-let-go");
    const order = {
      endedAfterMs: after(endedAt()),
      answeredAfterMs: after(answeredAt),
      letGoAfterMs: letGoAt - pressedAt,
      landedAfterMs: after(landed()?.at),
      wasRefusedAtLast: refusedAgain(),
    };
    const startedByItself = model.requests.slice(asked).some((each) => holds(each, words));
    const next = await typedOn(scenarios, host, "the-session-goes-on", words);
    await Bun.sleep(QUIET_MS);
    await comesOnceMore(scenarios, sent);
    const atTheEnd = await toldAtTheEnd(scenarios, sent.messageId!);
    const agentHad = whatTheAgentHad(scenarios, words, asked);
    const raw = await host.stored("transcript");
    const seen = {
      letsGo,
      claude: rig.claudeVersion,
      ...order,
      ...end,
      stopped,
      ...atTheEnd,
      lines: linesOf(scenarios, words, pressedAt),
      denied: told("denied-line").map(({ deny }) => deny),
      startedByItself,
      next,
      agentHad,
      withdrawalNotes: jsonl(raw).filter((row) => WITHDRAWAL.test(JSON.stringify(row)) && JSON.stringify(row).includes(words)).length,
      standing: inConversation(raw, host.id, words).map((row) => rowText(row).slice(0, 160)),
    };
    record(join(host.dir, "stopped-in-its-save.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    console.log(`stopped-in-its-save ${said}`);
    if (!hasEnded) throw new Refusal(`The Stop ended no turn while the line was kept: ${said}`);
    if (!wasKept || (isRefusedAtLast ? !order.wasRefusedAtLast : order.landedAfterMs === null)) throw new Refusal(`The line was not saved after the turn's end: ${said}`);
    if (seen.denied.length > 0) throw new Refusal(`Claude Code itself refused the line: ${said}`);
    if (letsGo === "once-the-turn-has-ended" && order.answeredAfterMs! < order.letGoAfterMs)
      throw new Refusal(`The Stop was answered before the line was let go: ${said}`);
    if (order.letGoAfterMs >= HOOK_LIMIT_MS) throw new Refusal(`Claude Code stored the line by itself before it was let go: ${said}`);
    if (letsGo !== "once-the-turn-has-ended" && order.answeredAfterMs! < STOP_ANSWER_MS)
      throw new Refusal(`The Stop was answered although the save still ran: ${said}`);
    if (next.didThePromptCarryIt || next.wasInComposer)
      throw new Refusal(`The composer or the driver's prompt held the message: ${said}`);
    const isToldNotRun = end.isTakenBack || seen.isWithdrawn || seen.told.some((each) => !/not known/i.test(each) && saysNotRun(each));
    assert(!isToldNotRun, `The person reads that the message did not run, although its line was being saved: ${said}`);
    assert.equal(seen.withdrawalNotes, 0, `The agent reads that the person withdrew the message: ${said}`);
    assert(
      end.isNotKnown || seen.told.some((each) => /not known/i.test(each)),
      `The person does not read that the outcome is not known: ${said}`
    );
    assert(!startedByItself, `The message started a turn by itself after the Stop: ${said}`);
    assert(
      agentHad.itself + agentHad.quotes <= 1 && seen.standing.length === (isRefusedAtLast ? 0 : 1),
      `The message does not stand ${isRefusedAtLast ? "nowhere" : "once"} after the Stop: ${said}`
    );
  } finally {
    model.keepsLines.delete(words);
    model.refusesOnce.delete(words);
    model.refusesLines.delete(words);
    model.release(call);
    model.release(typed);
    unwatch();
  }
}

export async function claudeStoppedInItsSave(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    LETS_GO.map((letsGo) => () => stoppedInItsSave(scenarios, dir, letsGo)),
    1
  );
}

/** What the plugin adds to a message that the agent may have had before. */
const MAY_BE_A_REPEAT = "This may be a repeat";
/** Longer than the 30 s after which the plugin asks the mod for a message without an answer, and than the minute after which the listener sends one again. */
const LOOKS_ON_MS = 75_000;
type Busy = "hook" | "compact" | "shell" | "dialog" | "tool";
interface BusyTime {
  readonly by: Busy;
  readonly seconds: number;
  readonly from: Sender;
  readonly isInATurn?: true;
}

/** The project's own `UserPromptSubmit` hook, which works for so many seconds on each prompt that names SLOW-HOOK, and notes when. */
function addHookOfSeconds(host: Host, seconds: number): () => { readonly begun: number[]; readonly ended: number[] } {
  const notes = join(host.root, "slow-hook.txt");
  const note = (word: string): string => `echo "${word} $(date +%s%3N)" >> '${notes}'`;
  const command = `if grep -q SLOW-HOOK; then ${note("begun")}; sleep ${seconds}; ${note("ended")}; fi; exit 0`;
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: { UserPromptSubmit: [{ hooks: [{ type: "command", command, timeout: 600 }] }] },
  });
  return () => {
    const lines = existsSync(notes) ? readFileSync(notes, "utf8").trim().split("\n") : [];
    const of = (word: string): number[] => lines.filter((each) => each.startsWith(word)).map((each) => Number(each.split(" ")[1]));
    return { begun: of("begun"), ended: of("ended") };
  };
}

/** Keeps Claude Code busy from now on in one of the ways that a person's own work does, and answers how to end that. */
async function keepsBusy(scenarios: Scenarios, host: Host, by: Exclude<Busy, "hook">, seconds: number): Promise<() => Promise<void>> {
  const { model } = scenarios;
  const asked = model.requests.length;
  switch (by) {
    case "compact":
      model.holdSilently(COMPACTING);
      await host.press("-l", "/compact");
      await Bun.sleep(1_000);
      await host.press("Enter");
      await orRefuse("The typed /compact asked the model for no summary", () => model.requests.slice(asked).some(isCompaction));
      return async () => model.release(COMPACTING);
    case "shell": {
      const notes = join(host.root, "typed-shell.txt");
      await host.press("-l", "!");
      await Bun.sleep(500);
      await host.press("-l", `echo begun > ${notes} && sleep ${seconds}`);
      await Bun.sleep(1_000);
      await host.press("Enter");
      await orRefuse("The typed shell command did not run", () => existsSync(notes));
      return async () => undefined;
    }
    case "dialog": {
      await host.press("-l", "/config");
      await Bun.sleep(1_000);
      await host.press("Enter");
      await Bun.sleep(1_500);
      return async () => {
        await host.press("Escape");
        await Bun.sleep(1_000);
        await host.press("Escape");
      };
    }
    case "tool": {
      const call = randomUUID();
      model.holdShell(call);
      await host.prompt(`${tag("runs-a-tool")} HOST-RECORDS-SHELL:${call}`);
      await orRefuse("The agent ran no tool", () => model.ran(call) > 0);
      return async () => model.release(call);
    }
  }
}

/**
 * A message comes 2 s after something began to keep Claude Code busy: a hook of the project that works on each prompt, a typed /compact,
 * a typed shell command, an open dialog or a tool call. It shows once, with no word that it may be a repeat.
 * That holds for a hook too that works for longer than the 30 s that the plugin waits for an answer. A message that came behind such a
 * message shows once, soon after the hook.
 */
async function whileBusy(scenarios: Scenarios, dir: string, { by, seconds, from, isInATurn }: BusyTime): Promise<void> {
  const { model, relay, rig } = scenarios;
  const hasOneBehind = by === "hook" && seconds > 30;
  const name = `${by}-${seconds}s-${from}${isInATurn ? "-in-a-turn" : ""}`;
  const host = scenarios.host(join(dir, name), true);
  const hook = by === "hook" ? addHookOfSeconds(host, seconds) : () => ({ begun: [], ended: [] });
  await host.start();
  for (const each of ["before-it", "and-again"]) await answered(scenarios, host, `${each}-${randomUUID()}`);
  const words = `${tag(from === "agent" ? "of-another-agent" : "of-a-person")}-SLOW-HOOK`;
  const later = tag("behind-it");
  const asked = model.requests.length;
  let busyAt = Date.now();
  let freeAt: number | undefined;
  let sentAt = busyAt;
  const way = by === "hook" ? (isInATurn ? "tool" : undefined) : by;
  const ends = way === undefined ? undefined : await keepsBusy(scenarios, host, way, seconds);
  busyAt = Date.now();
  try {
    if (ends !== undefined) await Bun.sleep(2_000);
    sentAt = Date.now();
    await send(scenarios, host, from, words);
    if (by === "hook") await Bun.sleep(ends === undefined ? 0 : SETTLE_MS);
    else {
      await Bun.sleep(Math.max(0, busyAt + (seconds - 3) * 1_000 - Date.now()));
      await host.capture("still-busy");
      await Bun.sleep(3_000);
    }
  } finally {
    await ends?.();
    freeAt = Date.now();
  }
  const didTheHookRun = by === "hook" && (await soon(() => hook().begun.length > 0, 30_000));
  if (hasOneBehind) {
    await Bun.sleep(5_000);
    await send(scenarios, host, from === "agent" ? "person" : "agent", later);
  }
  const rowsOf = async (each: string): Promise<Json[]> => matching(await host.stored("transcript"), host.id, each);
  const reader = (each: string): Json | undefined => model.requests.slice(asked).find((request) => reads(request, each));
  await soon(() => (!didTheHookRun || hook().ended.length > 0) && reader(words) !== undefined, seconds * 1_000 + 60_000);
  await Bun.sleep(LOOKS_ON_MS);
  await soon(() => hook().begun.length === hook().ended.length, seconds * 1_000 + 10_000);
  await Bun.sleep(QUIET_MS);
  await host.capture("final");
  const after = (at: number | undefined): number | null => (at === undefined ? null : at - sentAt);
  const copiesOf = (each: string) =>
    relay.deliveries
      .filter(({ session, data }) => session === host.id && String(data).includes(each))
      .map((copy) => ({ atMs: after(copy.at), answers: relay.answers(copy).map(({ data, at }) => `${String(data).slice(0, 40)} ${after(at)}`) }));
  const standing = (rows: readonly Json[]) =>
    rows.map((row) => ({ type: row.type, atMs: after(Date.parse(row.timestamp)), saysRepeat: rowText(row).includes(MAY_BE_A_REPEAT) }));
  const isRepeatTold = model.requests.slice(asked).some((each) => reads(each, words) && JSON.stringify(each.input.messages).includes(MAY_BE_A_REPEAT));
  const rows = standing(await rowsOf(words));
  const { begun, ended } = hook();
  const seen = {
    name,
    claude: rig.claudeVersion,
    busyMs: after(busyAt),
    freeMs: after(freeAt),
    hook: { begunMs: begun.map(after), endedMs: ended.map(after) },
    rows,
    readAfterMs: after(reader(words)?.at),
    agentHad: whatTheAgentHad(scenarios, words, asked),
    isRepeatTold,
    isDone: relay.answered(host.id, words) !== undefined,
    copies: copiesOf(words),
    ...(hasOneBehind ? { later: { rows: standing(await rowsOf(later)), readAfterMs: after(reader(later)?.at), agentHad: whatTheAgentHad(scenarios, later, asked), copies: copiesOf(later) } } : {}),
  };
  record(join(host.dir, "while-busy.jsonl"), { at: Date.now(), words, later, ...seen });
  const said = JSON.stringify(seen);
  console.log(`while-busy ${said}`);
  if (by === "hook" && !didTheHookRun) throw new Refusal(`Claude Code ran no hook for the message: ${said}`);
  if (begun.length !== ended.length) throw new Refusal(`A hook still works: ${said}`);
  assert(rows.length > 0 && seen.readAfterMs !== null, `The message never shows: ${said}`);
  assert(seen.isDone, `The message shows and is never settled: ${said}`);
  const { itself, quotes } = seen.agentHad;
  if (by !== "hook" && seen.readAfterMs < after(freeAt)!) console.log(`while-busy-not-held ${name}: the model read the message before the busy time ended`);
  assert(rows.length === 1 && itself <= 1 && quotes <= 1, `The message shows ${Math.max(rows.length, itself)} times after ${name}: ${said}`);
  assert(!isRepeatTold && !rows[0]!.saysRepeat, `The message says that it may be a repeat after ${name}: ${said}`);
  if (isInATurn && rows[0]!.type !== "attachment") throw new Refusal(`The message entered no running turn: ${said}`);
  if (!hasOneBehind) return;
  const behind = seen.later!;
  assert(behind.rows.length === 1 && behind.readAfterMs !== null && behind.agentHad.itself <= 1 && behind.agentHad.quotes <= 1, `The message behind it does not show once: ${said}`);
  assert(behind.readAfterMs <= after(ended[0])! + 30_000, `The message behind it waited for the first: ${said}`);
}

const BUSY_TIMES: Readonly<Record<Busy, readonly BusyTime[]>> = {
  hook: [
    { by: "hook", seconds: 4, from: "person" },
    { by: "hook", seconds: 5, from: "person" },
    { by: "hook", seconds: 5, from: "agent" },
    { by: "hook", seconds: 5, from: "person", isInATurn: true },
    { by: "hook", seconds: 45, from: "person" },
    { by: "hook", seconds: 45, from: "agent" },
  ],
  compact: SENDERS.map((from) => ({ by: "compact", seconds: 75, from })),
  shell: SENDERS.map((from) => ({ by: "shell", seconds: 75, from })),
  dialog: SENDERS.map((from) => ({ by: "dialog", seconds: 75, from })),
  tool: SENDERS.map((from) => ({ by: "tool", seconds: 75, from })),
};

const claudeWhileBusy =
  (by: Busy) =>
  async (scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> => {
    onlyInATerminal(isTerminal);
    await sideBySide(BUSY_TIMES[by].map((each) => () => whileBusy(scenarios, dir, each)), 2);
  };

/** Longer than each limit that the plugin's mod gives a request to the plugin's server: 10 s, and 15 s for its poll. */
const SILENT_MS = 25_000;
/** So long that the mod gives up a second poll too, so a message comes in the late answer of a poll that the mod no longer waits for. */
const SILENT_FOR_TWO_POLLS_MS = 35_000;
/** No message and no turn for longer than any time limit or heartbeat of the plugin. */
const IDLE_MS = 75_000;
type Silence = "in-a-turn" | "with-a-message" | "while-idle" | "never";

/** The connections at the server's socket, those that the server has not taken yet among them. */
function connectionsAt(socket: string): number {
  const rows = readFileSync("/proc/net/unix", "utf8").split("\n").map((line) => line.trim().split(/\s+/));
  return rows.filter((parts) => parts[7]?.endsWith(`/${socket}`) && parts[3] !== "00010000").length;
}

/**
 * The plugin's server stands still for 25 s, in a turn whose end comes in that time or in an idle session, and goes on. A person's and an
 * agent's message that come meanwhile and two that come after it show once each, and the session goes on. With `with-a-message` a
 * person's message waits behind the turn before the silence, and enters the turn while the server is silent. With `never` the server works,
 * and the session has nothing to do for 75 s before its two messages.
 */
async function serverIsSilent(scenarios: Scenarios, dir: string, silence: Silence): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `silent-${silence}`), true);
  await host.start();
  for (const each of ["before-it", "and-again"]) await answered(scenarios, host, `${each}-${randomUUID()}`);
  const asked = model.requests.length;
  const of = (when: string): readonly (readonly [Sender, string])[] => SENDERS.map((from) => [from, tag(`${when}-of-${from}`)] as const);
  const before = silence === "with-a-message" ? of("before").filter(([from]) => from === "person") : [];
  const meanwhile = silence === "never" ? [] : of("meanwhile");
  const afterwards = of("afterwards");
  const seconds: Json = {};
  if (silence === "never") await Bun.sleep(IDLE_MS);
  else {
    const isInATurn = silence !== "while-idle";
    const ends = isInATurn ? await keepsBusy(scenarios, host, "tool", 0) : undefined;
    for (const [from, words] of before) await send(scenarios, host, from, words);
    if (before.length > 0) await Bun.sleep(SETTLE_MS);
    const servers = serversOf(host).map(({ pid }) => pid);
    const [socket] = serverStandings(host).flatMap(({ listens }) => listens);
    if (servers.length !== 1 || socket === undefined) throw new Refusal(`The session has ${servers.length} servers of the plugin, and the socket ${socket}`);
    const isStill = (): boolean => servers.every((pid) => inspect(pid)?.state === "T");
    let wasStill = false;
    const stoppedAt = Date.now();
    try {
      for (const pid of servers) signal(pid, "SIGSTOP");
      await Bun.sleep(500);
      wasStill = isStill();
      seconds.connectionsAtFirst = connectionsAt(socket);
      await Bun.sleep(1_500);
      // The listener can hold a message back while the server takes none, so nothing here waits for its frame.
      for (const [from, words] of meanwhile) await (from === "agent" ? relay.publish(host.id, words) : relay.person(host.id, words, "steer"));
      await ends?.();
      const silentUntil = stoppedAt + (isInATurn ? SILENT_MS : SILENT_FOR_TWO_POLLS_MS);
      if (isInATurn) {
        const hasEnded = await soon(async () => !(await isBusy(host)), silentUntil - Date.now() - 1_000);
        seconds.turnEndedMs = hasEnded ? Date.now() - stoppedAt : null;
        await host.capture("still-silent");
      }
      await Bun.sleep(Math.max(0, silentUntil - Date.now()));
      wasStill &&= isStill();
      seconds.connectionsAtLast = connectionsAt(socket);
    } finally {
      for (const pid of servers) signal(pid, "SIGCONT");
    }
    seconds.silentMs = Date.now() - stoppedAt;
    if (!wasStill) throw new Refusal("The plugin's server did not stand still for the whole time");
    if (seconds.connectionsAtLast <= seconds.connectionsAtFirst) throw new Refusal(`The mod gave up no request in the silence: ${JSON.stringify(seconds)}`);
    await Bun.sleep(SETTLE_MS);
  }
  const sentAt = Date.now();
  for (const [from, words] of afterwards) await send(scenarios, host, from, words);
  const all = [...before, ...meanwhile, ...afterwards];
  const reader = (words: string): Json | undefined => model.requests.slice(asked).find((request) => reads(request, words));
  await soon(() => all.every(([, words]) => reader(words) !== undefined), 90_000);
  await answered(scenarios, host, `goes-on-${randomUUID()}`);
  await Bun.sleep(LOOKS_ON_MS);
  await host.capture("final");
  const transcript = await host.stored("transcript");
  const seen = all.map(([from, words]) => {
    const rows = matching(transcript, host.id, words);
    return {
      from,
      when: [before, meanwhile].map((group) => group.some(([, each]) => each === words)).indexOf(true),
      rows: rows.map((row) => ({ type: row.type, afterMs: Date.parse(row.timestamp) - sentAt, saysRepeat: rowText(row).includes(MAY_BE_A_REPEAT) })),
      agentHad: whatTheAgentHad(scenarios, words, asked),
      isDone: relay.answered(host.id, words) !== undefined,
      copies: relay.deliveries
        .filter(({ session, data }) => session === host.id && String(data).includes(words))
        .map((copy) => relay.answers(copy).map(({ data, at }) => `${String(data).slice(0, 40)} ${at - sentAt}`)),
    };
  });
  const said = JSON.stringify({ silence, claude: rig.claudeVersion, ...seconds, seen });
  record(join(host.dir, "silent-server.jsonl"), { at: Date.now(), said });
  console.log(`silent-server ${said}`);
  for (const { from, when, rows, agentHad, isDone } of seen) {
    const name = `The message of ${from === "agent" ? "an agent" : "a person"} ${["before the silence", "in the silence"][when] ?? "after the silence"}`;
    assert(rows.length === 1 && agentHad.itself <= 1 && agentHad.quotes <= 1, `${name} shows ${Math.max(rows.length, agentHad.itself)} times: ${said}`);
    assert(agentHad.itself + agentHad.quotes > 0, `${name} never reached the agent: ${said}`);
    assert(!rows[0]!.saysRepeat, `${name} says that it may be a repeat: ${said}`);
    assert(isDone, `${name} is never settled: ${said}`);
  }
}

const claudeSilentServer =
  (silence: Silence) =>
  async (scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> => {
    onlyInATerminal(isTerminal);
    await serverIsSilent(scenarios, dir, silence);
  };

export const claudeBusy = {
  "busy-in-a-hook": claudeWhileBusy("hook"),
  "busy-in-a-compaction": claudeWhileBusy("compact"),
  "busy-in-a-typed-shell": claudeWhileBusy("shell"),
  "busy-in-a-dialog": claudeWhileBusy("dialog"),
  "busy-in-a-tool": claudeWhileBusy("tool"),
  "silent-server-in-a-turn": claudeSilentServer("in-a-turn"),
  "silent-server-with-a-message": claudeSilentServer("with-a-message"),
  "silent-server-while-idle": claudeSilentServer("while-idle"),
  "idle-for-a-while": claudeSilentServer("never"),
};
