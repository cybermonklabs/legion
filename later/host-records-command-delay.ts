import assert from "node:assert/strict";
import { join } from "node:path";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, until } from "./host-records-runtime";

const TWO_MINUTES = 120_000;
const TEN_MINUTES = 600_000;
const QUIET_MS = 5_000;

export interface DelayedCommands {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly marks: readonly [string, string];
  readonly command: (mark: string) => string;
  readonly ran: (mark: string) => number;
  readonly rows: (mark: string) => Promise<readonly string[]>;
  readonly returnsOutput: boolean;
  readonly holdAcceptance: (held: boolean) => void;
  readonly works: () => Promise<() => void>;
  readonly restart: (between?: () => Promise<void>) => Promise<void>;
  readonly silence: () => Promise<() => Promise<void>>;
  readonly capture: (label: string) => Promise<void>;
}

export type CommandDelay = "restart" | "store" | "turn";

async function accepted(session: DelayedCommands, mark: string, hold: boolean): Promise<{
  readonly id: string;
  readonly floor: number;
  readonly acceptedAt: number;
}> {
  const floor = session.relay.deliveries.length;
  session.holdAcceptance(hold);
  const { id } = await session.relay.person(session.id, session.command(mark), "steer");
  const acceptedAt = await until("Dispatch to give the session the command", async () => {
    const { message } = await session.relay.messageThread(id);
    const at = (message.deliveries as Json[]).find(({ accepted_at }) => accepted_at != null)?.accepted_at;
    return at == null ? undefined : Date.parse(at);
  });
  assert.equal(session.ran(mark), 0, "The command ran before the required waiting point");
  record(join(session.dir, "command-delay.jsonl"), { step: "accepted", id, mark, acceptedAt });
  return { id, floor, acceptedAt };
}

async function staysWaiting(session: DelayedCommands, mark: string, ms: number): Promise<void> {
  const began = Date.now();
  for (const end = began + ms; Date.now() < end;) {
    assert.equal(session.ran(mark), 0, "The command ran while it had to wait");
    await Bun.sleep(Math.min(1_000, Math.max(0, end - Date.now())));
  }
  record(join(session.dir, "command-delay.jsonl"), {
    step: "waited", mark, requestedMs: ms, elapsedMs: Date.now() - began, ran: session.ran(mark),
  });
}

async function result(
  session: DelayedCommands,
  sent: { readonly id: string; readonly floor: number; readonly acceptedAt: number },
  mark: string,
  expected: 0 | 1,
  label: string,
): Promise<void> {
  await session.relay.settled(session.id, sent.id, sent.floor, 180_000);
  const outcome = await until(
    "Dispatch to hold the command's final result",
    () => session.relay.commandOutcome(session.id, sent.id),
    120_000,
  );
  await Bun.sleep(QUIET_MS);
  const thread = await session.relay.messageThread(sent.id);
  const attempts = thread.message.deliveries as Json[];
  assert.equal(attempts.length, 1, "The command changed its Dispatch attempt count");
  const replies = (thread.replies ?? []) as Json[];
  const waiting = replies.filter(
    ({ body }) => typeof body === "string" && /\bis still running\b.*\boutput follows\b/s.test(body),
  );
  const results = replies.filter((reply) => !waiting.includes(reply));
  record(join(session.dir, "command-delay.jsonl"), {
    step: label,
    ...sent,
    elapsedSinceAcceptedMs: Date.now() - sent.acceptedAt,
    mark,
    ran: session.ran(mark),
    outcome,
    attempts: attempts.map(({ attempt, state, error, accepted_at }) => ({
      attempt, state, error, acceptedAt: accepted_at,
    })),
    replies: replies.map(({ body }) => body),
  });
  await session.capture(label);
  assert.equal(session.ran(mark), expected, `${label}: the command ran the wrong number of times`);
  if (expected === 1) {
    assert.equal(outcome, "ran", "Dispatch did not receive the true command result");
    assert(waiting.length <= 1, "The sender received repeated command-waiting notices");
    assert.equal(results.length, 1, "The sender did not receive exactly one final command result");
    if (session.returnsOutput)
      assert(
        results[0]?.body.includes(`HOST-RECORDS-SHELL-RAN ${mark}`),
        "Dispatch did not receive the command's actual output",
      );
  } else {
    assert.equal(
      outcome,
      "not_sent",
      "Dispatch did not tell the sender that the delayed command never started",
    );
    assert(results.length <= 1, `${label}: the sender was told ${results.length} times that the command did not run`);
    assert(
      replies.some(({ body }) => typeof body === "string" && /(?:not run|did not run|wasn't run|not started|did not start|never started)/i.test(body)) ||
      attempts.some(({ error }) => typeof error === "string" && /(?:not run|did not run|wasn't run|not started|did not start|never started)/i.test(error)),
      "Dispatch has no explanation to the sender that the delayed command did not run",
    );
    assert.equal((await session.rows(mark)).length, 0, "The expired accepted command showed as a card");
  }
}

export async function delayedCommand(session: DelayedCommands, kind: CommandDelay): Promise<void> {
  const [short, late] = session.marks;
  let goOn = await session.works();
  let sent = await accepted(session, short, kind !== "turn");
  if (kind === "restart") {
    await session.restart(async () => {
      session.holdAcceptance(false);
      goOn();
    });
  } else if (kind === "store") {
    const release = await session.silence();
    try {
      session.holdAcceptance(false);
      goOn();
      await staysWaiting(session, short, 2_000);
    } finally {
      await release();
    }
  } else {
    await staysWaiting(session, short, 2_000);
    goOn();
  }
  await result(session, sent, short, 1, `${kind}-short-control`);

  goOn = await session.works();
  sent = await accepted(session, late, kind !== "turn");
  if (kind === "restart") {
    await session.restart(async () => {
      goOn();
      await staysWaiting(session, late, TWO_MINUTES);
      session.holdAcceptance(false);
    });
  } else if (kind === "store") {
    const release = await session.silence();
    try {
      session.holdAcceptance(false);
      goOn();
      await staysWaiting(session, late, TWO_MINUTES);
    } finally {
      await release();
    }
  } else {
    await staysWaiting(session, late, TEN_MINUTES);
    goOn();
  }
  await result(session, sent, late, kind === "turn" ? 1 : 0, `${kind}-long`);
  const beforeReplay = await session.relay.messageThread(sent.id);
  const repliesBeforeReplay = (beforeReplay.replies ?? []).map(({ id, body }: Json) => ({ id, body }));
  await session.restart();
  const copy = session.relay.deliveries.slice(sent.floor).find(
    (row: Json) => row.session === session.id && row.data.includes(sent.id),
  );
  assert(copy, "The driver captured no copy of the command");
  await session.relay.done(await session.relay.deliverDirectly(session.id, copy.data));
  await result(session, sent, late, kind === "turn" ? 1 : 0, `${kind}-after-replay`);
  assert.equal(session.ran(short), 1, "A later restart repeated the short command control");
  const afterReplay = await session.relay.messageThread(sent.id);
  assert.deepEqual(
    (afterReplay.replies ?? []).map(({ id, body }: Json) => ({ id, body })),
    repliesBeforeReplay,
    "A restart or replay changed the command's final replies",
  );
  record(join(session.dir, "command-delay.jsonl"), { step: "after-restart", kind, id: sent.id, ran: session.ran(late) });
}
