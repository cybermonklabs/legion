import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { DispatchGate, DispatchState } from "./host-records-dispatch-gate";
import type { Relay } from "./host-records-relay-wire";
import { type Json, Refusal, record, sideBySide, until } from "./host-records-runtime";

const NOT_KNOWN = /result is (?:not known|unknown)/i;
const MINUTE_MS = 60_000;
const AWAY_MS = 12 * MINUTE_MS;
const NOTICE_AFTER_MS = 10 * MINUTE_MS;
const LATER_MAIL_MS = 5_000;
const NOTICE_MS = 45_000;
const POLL_MS = 5_000;
const ASKS_AGAIN_MS = 10_000;

/** What a person asks of the session: a side question, or a command. */
export type Asked = "question" | "command";

type Away = Extract<DispatchState, "silent" | "signed-out" | "proxy-refuses" | "tunnel-refused">;

/** A running session of one host, whose calls of Dispatch go by a route that the schedule changes. */
interface AnsweringSession {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly gate: DispatchGate;
  readonly asked: Asked;
  /** The text of the person's message, which holds `mark`. */
  readonly words: (mark: string) => string;
  /** How often the host put the side question to its model, or ran the command. */
  readonly runs: (mark: string) => number;
  /** Keeps the side question or the command from its end, until `release`. */
  readonly hold: (mark: string) => void;
  readonly release: (mark: string) => void;
  /** The text of each row that the conversation shows, in order. */
  readonly rows: () => Promise<string[]>;
  readonly records: () => Promise<Json[]>;
  readonly savesAnswers?: boolean;
  /** Holds the next record of the message, and returns a wait for the host to be there. */
  readonly holdRecord: (delivery: Json) => Promise<() => Promise<unknown>>;
  /** Kills the host, runs `between`, and starts it again without a hold. */
  readonly restart: (between?: () => Promise<void>) => Promise<void>;
  /** The process that writes the conversation. */
  readonly writer: () => Promise<number>;
  /** Whether the host queues a notice, so that its row can come after the record. */
  readonly queuesNotices: boolean;
  /** Where the harness keeps a notice back for the agent's next request: the notices that wait, and how to make that request. */
  readonly keptBack?:
    | {
        readonly notices: () => Promise<string[]>;
        readonly askAgain: () => Promise<unknown>;
      }
    | undefined;
  /** Whether the host has handed the message with these words to a harness that shows it later, in a turn of its own. */
  readonly handedOver?: (words: string) => boolean;
  /** How long the mail of three other sessions may take to show, where the host gives each message a turn of its own. */
  readonly ownTurnsMs?: number;
  readonly capture: (label: string) => Promise<void>;
  /** Saves what the session holds and ends it, where the next session needs its room. */
  readonly leave?: ((hasFailed: boolean) => Promise<void>) | undefined;
}

/** Starts a session in a directory of its own. `marks` names each message that the schedule will send to it. */
export type OpenSession = (options: {
  readonly dir: string;
  readonly asked: Asked;
  readonly marks: readonly string[];
  readonly asProxy: boolean;
}) => Promise<AnsweringSession>;

interface Post {
  readonly mark: string;
  readonly id: string;
  readonly delivery: Json;
}

interface Seen {
  /** Rows that hold the answer's text and the message's id. The output of a command, which the host may also show, does not name the message. */
  readonly told: number;
  /** Completion records of the message. */
  readonly recorded: number;
  readonly ran: number;
  /** The texts that Dispatch holds as replies to the message. */
  readonly replies: readonly string[];
}

async function post(session: AnsweringSession, mark: string): Promise<Post> {
  const { asked, relay, id: target } = session;
  const mode = asked === "question" ? "btw" : "steer";
  const { id } = await relay.person(target, session.words(mark), mode);
  return { mark, id, delivery: await relay.delivery(target, mark) };
}

async function firstAnswer(session: AnsweringSession, { mark, id }: Post): Promise<string> {
  const { sent } = await until(
    "the host to send its answer",
    () => session.gate.triesOf(id)[0],
    120_000
  );
  assert(typeof sent.body === "string" && sent.body.trim() !== "", "The answer has no text");
  if (session.asked === "question")
    assert(sent.body.includes(`HOST-RECORDS-SIDE-ANSWER-${mark}`), "The answer is not the model's");
  else assert.equal(sent.command_outcome, "ran", "The answer does not say that the command ran");
  return sent.body;
}

async function repliesTo(session: AnsweringSession, id: string): Promise<string[]> {
  const { replies = [] } = await session.relay.messageThread(id);
  return replies.filter((reply: Json) => reply.in_reply_to === id).map((reply: Json) => reply.body);
}

async function seen(session: AnsweringSession, { mark, id }: Post, answer: string): Promise<Seen> {
  return {
    told: (await session.rows()).filter((text) => text.includes(answer) && text.includes(id))
      .length,
    recorded: (await session.records()).filter(
      (row) => row.kind === "completion" && row.payload.identity.person?.id === id
    ).length,
    ran: session.runs(mark),
    replies: await repliesTo(session, id),
  };
}

async function hasSavedAnswer(
  session: AnsweringSession,
  { id }: Post,
  answer: string
): Promise<boolean> {
  const records = (await session.records()).filter(
    (row) => row.payload.identity?.person?.id === id
  );
  assert.equal(
    records.filter((row) => row.kind === "completion").length,
    0,
    "The crash cut already has a completion record"
  );
  const debt = records.findLast((row) => row.kind === "owed")?.payload.debt;
  const savedAnswer = debt?.kind === "answer";
  assert.equal(
    savedAnswer,
    session.savesAnswers === true,
    "The stopped host's answer debt does not match its declared persistence contract"
  );
  if (!savedAnswer) return false;
  assert.equal(debt.reply.body, answer, "The saved debt does not hold the original answer");
  assert(
    typeof debt.key === "string" && debt.key.trim() !== "",
    "The saved answer has no request key"
  );
  assert.equal(
    session.gate.triesOf(id)[0]?.key,
    debt.key,
    "The answer was not sent under the saved key"
  );
  if (session.asked === "command")
    assert.equal(debt.reply.command_outcome, "ran", "The saved command result is not known");
  return true;
}

/** A completed refusal stays refused; an unfinished saved answer is sent unchanged once Dispatch opens. */
function assertAnswers(
  session: AnsweringSession,
  state: "refuses" | "may-have-stored",
  {
    id,
    answer,
    replies,
    wasRecorded,
    savedAnswer = false,
  }: {
    id: string;
    answer: string;
    replies: readonly string[];
    wasRecorded: boolean;
    savedAnswer?: boolean;
  }
): void {
  const { asked, gate } = session;
  const expectsSavedAnswer = !wasRecorded && session.savesAnswers === true;
  assert.equal(savedAnswer, expectsSavedAnswer, "The required saved answer did not survive");
  if (expectsSavedAnswer) {
    const tries = gate.triesOf(id);
    for (const { sent, key } of tries) {
      assert.equal(key, tries[0]?.key, "The saved answer was sent under another key");
      assert.equal(sent.body, answer, "The host changed its saved answer after the crash");
      if (asked === "command")
        assert.equal(sent.command_outcome, "ran", "The host forgot its saved command result");
    }
  }
  if (state === "may-have-stored" || expectsSavedAnswer) {
    assert.deepEqual(replies, [answer], "Dispatch does not hold the stored answer alone");
    return;
  }
  const expected = asked === "command" && !wasRecorded ? 1 : 0;
  assert.equal(replies.length, expected, `Dispatch holds another answer: ${replies.join(" | ")}`);
  for (const reply of replies)
    assert.match(
      reply,
      NOT_KNOWN,
      "Dispatch says something else than that the result is not known"
    );
}

function note(session: AnsweringSession, row: Json): void {
  record(join(session.dir, "answers.jsonl"), { at: Date.now(), ...row });
}

async function isKeptBack({ keptBack }: AnsweringSession, { id }: Post): Promise<boolean> {
  return (await keptBack?.notices())?.some((text) => text.includes(id)) === true;
}

/** Waits for the notice that the harness keeps back, if it does so, and makes the agent's next request. */
async function bringNotice(session: AnsweringSession, given: Post): Promise<void> {
  if (session.keptBack === undefined) return;
  await until(
    "the notice that waits for the agent's next request",
    async () => ((await isKeptBack(session, given)) ? true : undefined),
    120_000
  );
  await session.keptBack.askAgain();
}

/** Makes the agent read a notice that is still kept back, so that the conversation shows what the agent was told. */
async function readKeptBack(session: AnsweringSession, given: Post): Promise<void> {
  if (!(await isKeptBack(session, given))) return;
  await session.keptBack?.askAgain();
  await until("the agent to read the notice that was kept back", async () =>
    (await isKeptBack(session, given)) ? undefined : true
  );
}

async function settled(session: AnsweringSession, given: Post, floor = 0): Promise<void> {
  let lastAsked = 0;
  await until(
    "the host to settle the message's delivery",
    async () => {
      const answered = session.relay.answered(session.id, given.mark, floor);
      if (answered !== undefined) return answered;
      if (Date.now() - lastAsked >= ASKS_AGAIN_MS && (await isKeptBack(session, given))) {
        await session.keptBack?.askAgain();
        lastAsked = Date.now();
      }
      return undefined;
    },
    180_000
  );
}

async function brought(session: AnsweringSession, { delivery }: Post): Promise<void> {
  await session.relay.done(await session.relay.redeliver(delivery));
}

async function heard(session: AnsweringSession, given: Post, answer: string): Promise<void> {
  await until(
    "the notice of an answer that Dispatch did not take, whose message is recorded",
    async () => ((await seen(session, given, answer)).told > 0 ? true : undefined),
    NOTICE_MS
  );
}

async function refusedOnce(
  session: AnsweringSession,
  state: "refuses" | "may-have-stored",
  mark: string
): Promise<void> {
  const { asked, gate } = session;
  gate.become(state);
  const given = await post(session, mark);
  const answer = await firstAnswer(session, given);
  await settled(session, given);
  const once = { told: 1, recorded: 1, ran: 1, replies: state === "refuses" ? [] : [answer] };
  await heard(session, given, answer);
  const first = await seen(session, given, answer);
  note(session, { asked, state, cut: "none", id: given.id, answer, ...first });
  assert.deepEqual(
    first,
    once,
    "The agent was not told once of an answer that Dispatch did not take"
  );
  gate.become("open");
  await brought(session, given);
  await session.restart();
  await brought(session, given);
  assert.deepEqual(
    await seen(session, given, answer),
    once,
    "A repeat told the agent, ran, or answered again"
  );
}

async function killedBeforeNotice(
  session: AnsweringSession,
  state: "refuses" | "may-have-stored",
  mark: string
): Promise<void> {
  const { asked, gate, relay } = session;
  gate.become("holds");
  const given = await post(session, mark);
  const answer = await firstAnswer(session, given);
  assert.deepEqual(
    await seen(session, given, answer),
    { told: 0, recorded: 0, ran: 1, replies: [] },
    "The message was told or recorded before Dispatch said anything"
  );
  relay.assertHeld(given.delivery);
  await session.capture(`${asked}-${state}-before-the-notice`);
  let savedAnswer = false;
  const floor = relay.deliveries.length;
  await session.restart(async () => {
    savedAnswer = await hasSavedAnswer(session, given, answer);
    gate.become(state);
    await until("Dispatch to have done with the answer of the dead host", () =>
      gate.triesOf(given.id).every(({ end }) => end !== undefined) ? true : undefined
    );
    gate.become("open");
  });
  await settled(session, given, floor);
  await brought(session, given);
  const { replies, ...last } = await seen(session, given, answer);
  note(session, {
    asked,
    state,
    cut: "before-the-notice",
    id: given.id,
    answer,
    savedAnswer,
    replies,
    ...last,
  });
  assert.deepEqual(
    last,
    { told: 0, recorded: 1, ran: 1 },
    "After a kill with Dispatch's response held the message did not recover once without a notice"
  );
  assertAnswers(session, state, {
    id: given.id,
    answer,
    replies,
    wasRecorded: false,
    savedAnswer,
  });
}

async function killedAfterRecord(
  session: AnsweringSession,
  state: "refuses" | "may-have-stored",
  mark: string
): Promise<void> {
  const { asked, gate, relay } = session;
  const writer = await session.writer();
  gate.become(state);
  const given = await post(session, mark);
  await bringNotice(session, given);
  const latest = Date.now() + 120_000;
  while (relay.answered(session.id, mark) === undefined) {
    assert(Date.now() < latest, "The host did not settle the message's delivery");
    await Bun.sleep(1);
  }
  process.kill(writer, "SIGKILL");
  const answer = await firstAnswer(session, given);
  await session.restart(async () => gate.become("open"));
  await heard(session, given, answer);
  await brought(session, given);
  const { replies, ...last } = await seen(session, given, answer);
  note(session, { asked, state, cut: "after-the-record", id: given.id, answer, replies, ...last });
  assert.deepEqual(
    last,
    { told: 1, recorded: 1, ran: 1 },
    "After a kill right after the record the message did not stay as it was"
  );
  assertAnswers(session, state, { id: given.id, answer, replies, wasRecorded: true });
}

async function killedBeforeRecord(
  session: AnsweringSession,
  state: "refuses" | "may-have-stored",
  mark: string
): Promise<void> {
  const { asked, gate, relay } = session;
  gate.become("holds");
  const given = await post(session, mark);
  const answer = await firstAnswer(session, given);
  const reached = await session.holdRecord(given.delivery);
  gate.become(state);
  await bringNotice(session, given);
  await reached();
  const at = await seen(session, given, answer);
  note(session, { asked, state, cut: "at-the-record", id: given.id, answer, ...at });
  const { told, ...rest } = at;
  assert.deepEqual(
    rest,
    { recorded: 0, ran: 1, replies: state === "refuses" ? [] : [answer] },
    "The host was not held at the record of the message"
  );
  assert(
    told === 1 || (told === 0 && session.queuesNotices),
    `The host went to record the message while its conversation held ${told} notices`
  );
  relay.assertHeld(given.delivery);
  await session.capture(`${asked}-${state}-before-the-record`);
  const floor = relay.deliveries.length;
  let savedAnswer = false;
  await session.restart(async () => {
    savedAnswer = await hasSavedAnswer(session, given, answer);
    gate.become("open");
  });
  await settled(session, given, floor);
  await brought(session, given);
  await heard(session, given, answer);
  const { replies, ...last } = await seen(session, given, answer);
  note(session, {
    asked,
    state,
    cut: "before-the-record",
    id: given.id,
    answer,
    savedAnswer,
    replies,
    ...last,
  });
  assert.deepEqual(
    last,
    { told: 1, recorded: 1, ran: 1 },
    "After a kill between the notice and the record the message did not go on as after any crash"
  );
  assertAnswers(session, state, {
    id: given.id,
    answer,
    replies,
    wasRecorded: false,
    savedAnswer,
  });
}

async function whileAway(session: AnsweringSession, state: Away, mark: string): Promise<void> {
  const { asked, gate, relay } = session;
  session.hold(mark);
  const given = await post(session, mark);
  await until(
    "the host to have the message in hand",
    () => (session.runs(mark) > 0 ? true : undefined),
    120_000
  );
  gate.become(state);
  const away = Date.now();
  session.release(mark);

  const later = [1, 2, 3].map((n) => `HOST-RECORDS-later-mail-${n}-${randomUUID()}`);
  await Bun.sleep(MINUTE_MS);
  const sentAt = Date.now();
  for (const words of later) await relay.agent(session.id, words, `host-records-${randomUUID()}`);
  const { handedOver } = session;
  if (handedOver !== undefined)
    await until(
      "the host to hand over the mail of three other sessions while the answer waits",
      () => (later.every(handedOver) ? true : undefined),
      LATER_MAIL_MS
    );
  const handedMs = Date.now() - sentAt;
  const order = await until(
    "the mail of three other sessions to show while the answer waits",
    async () => {
      const rows = await session.rows();
      const places = later.map((words) => rows.findIndex((text) => text.includes(words)));
      return places.includes(-1) ? undefined : places;
    },
    session.ownTurnsMs ?? LATER_MAIL_MS
  );
  note(session, {
    asked,
    state,
    id: given.id,
    laterMail: { handedMs, ms: Date.now() - sentAt, order },
  });
  assert.deepEqual(
    order,
    [...order].sort((left, right) => left - right),
    "Mail that came while the answer waited showed out of order"
  );

  const notices = async (): Promise<string[]> =>
    [...((await session.keptBack?.notices()) ?? []), ...(await session.rows())].filter((text) =>
      text.includes(given.id)
    );
  let noticedAfter: number | undefined;
  while (Date.now() - away < AWAY_MS) {
    const read = Date.now() - away;
    const [notice] = await notices();
    if (notice !== undefined) noticedAfter ??= read;
    assert(
      noticedAfter === undefined ||
        (state !== "silent" && noticedAfter >= NOTICE_AFTER_MS - POLL_MS),
      `The agent was told of the waiting answer after ${noticedAfter} ms: ${notice}`
    );
    relay.assertHeld(given.delivery);
    await Bun.sleep(POLL_MS);
  }
  const heard = await notices();
  note(session, { asked, state, id: given.id, noticedAfter, notices: heard });
  assert.equal(
    heard.length,
    state === "silent" ? 0 : 1,
    "The agent was not told of the waiting answer as often as it must be"
  );

  gate.become("open");
  await settled(session, given);
  await readKeptBack(session, given);
  const tries = gate.triesOf(given.id);
  const answer = await firstAnswer(session, given);
  for (const notice of heard) {
    assert(notice.includes(answer), "The notice does not hold the answer that waits");
    assert(/sign-?in|signed in|\b40[13]\b/i.test(notice), "The notice does not say why it waits");
    assert(
      /\b(?:again|by itself|automatically)\b/i.test(notice),
      "The notice does not say that the answer is sent by itself"
    );
  }
  assert.deepEqual(
    [...new Set(tries.map(({ sent }) => sent.body))],
    [answer],
    "The host sent another answer than its first"
  );
  await brought(session, given);
  const outcome = await relay.commandOutcome(session.id, given.id);
  const last = await seen(session, given, answer);
  note(session, { asked, state, id: given.id, answer, outcome, tries: tries.length, ...last });
  assert.deepEqual(
    last,
    { told: heard.length, recorded: 1, ran: 1, replies: [answer] },
    "The answer that waited was told, recorded, made or stored another number of times"
  );
  assert.equal(
    outcome,
    asked === "command" ? "ran" : undefined,
    "Dispatch has another result of the command"
  );
  await session.capture(`${asked}-${state}`);
}

/** The host is killed while Claude Code still keeps the notice back for the agent's next request. */
async function killedWhileHeld(
  session: AnsweringSession,
  state: "refuses" | "may-have-stored",
  mark: string
): Promise<void> {
  const { asked, gate, relay } = session;
  gate.become(state);
  const given = await post(session, mark);
  const answer = await firstAnswer(session, given);
  await until(
    "the notice to be kept back for the agent's next request",
    async () => ((await isKeptBack(session, given)) ? true : undefined),
    120_000
  );
  const { replies: _, ...held } = await seen(session, given, answer);
  assert.deepEqual(
    held,
    { told: 0, recorded: 0, ran: 1 },
    "The message was told or recorded while its notice was kept back"
  );
  relay.assertHeld(given.delivery);
  await session.capture(`${asked}-${state}-notice-held`);
  const floor = relay.deliveries.length;
  let savedAnswer = false;
  await session.restart(async () => {
    savedAnswer = await hasSavedAnswer(session, given, answer);
    gate.become("open");
  });
  await settled(session, given, floor);
  await brought(session, given);
  await heard(session, given, answer);
  const { replies, ...last } = await seen(session, given, answer);
  note(session, {
    asked,
    state,
    cut: "notice-held",
    id: given.id,
    answer,
    savedAnswer,
    replies,
    ...last,
  });
  assert.deepEqual(
    last,
    { told: 1, recorded: 1, ran: 1 },
    "After a kill with the notice held it was not told once, or the message ran again"
  );
  assertAnswers(session, state, {
    id: given.id,
    answer,
    replies,
    wasRecorded: false,
    savedAnswer,
  });
}

/** Runs one schedule, with a session of its own for each ask and each thing that Dispatch does, side by side. */
export async function runAnswers(
  name: string,
  open: OpenSession,
  asks: readonly Asked[],
  dir: string,
  atOnce?: number
): Promise<void> {
  const inSessions = async <State extends DispatchState>(
    states: readonly State[],
    messages: number,
    prove: (session: AnsweringSession, state: State, marks: readonly string[]) => Promise<void>
  ): Promise<void> => {
    const works = asks.flatMap((asked) => states.map((state) => ({ asked, state })));
    await sideBySide(
      works.map(({ asked, state }) => async () => {
        const marks = Array.from({ length: messages }, () => randomUUID());
        const session = await open({
          dir: join(dir, `${asked}-${state}`),
          asked,
          marks,
          asProxy: state === "proxy-refuses" || state === "tunnel-refused",
        });
        let hasFailed = false;
        try {
          await prove(session, state, marks);
        } catch (error) {
          hasFailed = true;
          throw error;
        } finally {
          session.gate.close();
          await session.leave?.(hasFailed);
        }
      }),
      atOnce
    );
  };
  const waits = (states: readonly Away[]): Promise<void> =>
    inSessions(states, 1, (session, state, [mark]) => whileAway(session, state, mark!));
  switch (name) {
    case "answer-not-taken":
      return inSessions(["refuses", "may-have-stored"], 5, async (session, state, marks) => {
        await refusedOnce(session, state, marks[0]!);
        await killedBeforeNotice(session, state, marks[1]!);
        await killedAfterRecord(session, state, marks[2]!);
        await killedBeforeRecord(session, state, marks[3]!);
        if (session.keptBack !== undefined) await killedWhileHeld(session, state, marks[4]!);
      });
    case "answer-waits":
      return waits(["silent", "signed-out"]);
    case "answer-behind-a-proxy":
      return waits(["proxy-refuses", "tunnel-refused"]);
    default:
      throw new Refusal(`No schedule of answers is called ${name}`);
  }
}
