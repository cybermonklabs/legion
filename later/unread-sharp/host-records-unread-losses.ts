import assert from "node:assert/strict";
import type { Relay } from "./host-records-relay-wire";
import { until } from "./host-records-runtime";

export interface UnreadLossesOptions {
  readonly relay: Relay;
  readonly listener: string;
  readonly session: string;
  readonly stackCommand: (operation: "listeners-pause" | "listeners-resume") => Promise<unknown>;
  readonly leave: () => Promise<void>;
  readonly comeBack: () => Promise<void>;
  readonly handle: (label: string) => Promise<void>;
  /** The text of each row of the conversation that holds the words. */
  readonly rows: (words: string) => Promise<readonly string[]>;
}

const QUIET_MS = 15_000;
const LOSS = "messages may be missing";
const REGISTERED_AGAIN_MS = 90_000;
const FURTHER_LOSSES =
  "More messages can be lost in the same way until this session takes its next one or starts again after a stop.";

/**
 * A host registers again after it was told of a gap, and the listener then notes the place that the host names. A kill
 * before that hides a listener that takes the next loss for the one it told.
 */
async function registeredTwice(listener: string, session: string): Promise<void> {
  const lastSeen = async (): Promise<number | undefined> => {
    try {
      const answer = await fetch(`${listener}/v1/registry/${session}`, {
        signal: AbortSignal.timeout(3_000),
      });
      const seen: unknown = answer.ok ? (await answer.json()).last_seen : undefined;
      return typeof seen === "number" ? seen : undefined;
    } catch {
      return undefined;
    }
  };
  let before = await until("the session's registration", lastSeen, REGISTERED_AGAIN_MS);
  for (const which of ["first", "second"]) {
    before = await until(
      `the ${which} registration after the notice`,
      async () => {
        const seen = await lastSeen();
        return seen !== undefined && seen > before ? seen : undefined;
      },
      REGISTERED_AGAIN_MS
    );
  }
}

export async function unreadLosses(options: UnreadLossesOptions): Promise<void> {
  const { relay, listener, session, stackCommand, leave, comeBack, handle, rows } = options;
  const told = (): Promise<readonly string[]> => rows(LOSS);
  const lose = async (label: string): Promise<void> => {
    await leave();
    await stackCommand("listeners-pause");
    try {
      const { ack } = await relay.publish(session, `HOST-RECORDS-unread-${label}`);
      await relay.expireUnread(ack.stream, ack.seq);
    } finally {
      await stackCommand("listeners-resume");
    }
    await comeBack();
  };
  const loseWhileRunning = async (label: string): Promise<void> => {
    const releaseMail = await relay.holdMail(session);
    try {
      const { ack } = await relay.publish(session, `HOST-RECORDS-unread-${label}`);
      await relay.expireStreamThrough(ack.stream, ack.seq);
    } finally {
      await releaseMail();
    }
  };
  const toldInAll = async (expected: number): Promise<void> => {
    await until(
      `${expected} told losses`,
      async () => ((await told()).length >= expected ? true : undefined),
      180_000
    );
    await handle(`after-${expected}-told`);
    assert.equal((await told()).length, expected, "A loss is not told exactly once");
  };
  await handle("before-the-losses");
  await lose("first");
  await until(
    "the first loss to be told",
    async () => ((await told()).length > 0 ? true : undefined),
    180_000
  );
  const [first = ""] = await told();
  assert(first.includes(FURTHER_LOSSES), "The notice does not say that more messages can be lost");
  await registeredTwice(listener, session);
  await lose("second");
  await handle("after-the-second-loss");
  await toldInAll(2);
  await lose("third");
  await handle("after-the-third-loss");
  await toldInAll(3);

  await loseWhileRunning("fourth");
  await until(
    "a loss of the running session to be told",
    async () => ((await told()).length > 3 ? true : undefined),
    180_000
  );
  for (const label of ["fifth", "sixth"]) {
    await loseWhileRunning(label);
    await Bun.sleep(QUIET_MS);
    assert.equal(
      (await told()).length,
      4,
      "A further loss was told before the session took its next message"
    );
  }
  await handle("after-the-running-losses");
  await toldInAll(5);
}
