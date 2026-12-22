import { expect, test } from "bun:test";
import type { MutationKey } from "@tanstack/react-query";

import { signedInClient } from "../../__tests__/reloaded-write";
import { ApiError } from "../../api/client";
import { heldSends } from "../conversation/held-sends";
import type { WritePick } from "./write-groups";
import { plainWrite, type Write, type Writes, writesOf } from "./write-store";

// A reader of one subject or one key prefix reads only the writes it picks on a change of the
// store: a read is every write record read for it, by its selection or by the store's lookup for
// it. This file counts those reads from outside the store. Before the change, each write the store
// holds gets a counting getter on each of its fields, and a read counts while a reader's lookup
// runs (`Writes.picked`, as `useWriteSelection` calls it on each change it hears of), so a lookup
// that reads a write it does not hand back is seen, however the store finds a pick's writes. The
// store's own work on a change (moving its queue on, telling its listeners) is no reader's read and
// is not counted. The store-change rows of `hooks/write-state-cost.test.ts` count these reads too,
// and hold their total at N = 1,000 to 2.5 times that at N = 500. This file holds the records read
// outside each pick to none: a lookup that scans every write breaks that even where only one
// reader hears of a change, so that its cost grows linearly and the rows' ratio is met.

/** Dispatch's verdict on a write, which it is not tried again after: it stays, refused. */
const verdict = new ApiError(400, { code: "INVALID_INPUT", error: "refused" });

/** The write each row changes: the first one made. */
const CHANGED = 0;

/** Each record whose field is read inside a reader's lookup, by the id of the write it is of. */
interface RecordReads {
  /** Runs `lookup`, counting each record read while it runs, once `start` has been called. */
  during<T>(lookup: () => T): T;
  start(): void;
  stop(): void;
  /** The ids of the records read inside lookups while counting, other than `except`. */
  readOtherThan(except: ReadonlySet<number>): number[];
}

/** A count of record reads inside lookups, its records given their getters by `instrument`. */
function recordReads(): RecordReads & { instrument(records: readonly Write[]): void } {
  let counting = false;
  let inLookup = 0;
  const read = new Set<number>();
  const instrument = (records: readonly Write[]) => {
    for (const record of records) {
      const id = record.id;
      for (const field of Object.keys(record)) {
        const value = (record as unknown as Record<string, unknown>)[field];
        Object.defineProperty(record, field, {
          configurable: true,
          enumerable: true,
          get: () => {
            if (counting && inLookup > 0) read.add(id);
            return value;
          },
        });
      }
    }
  };
  return {
    during: (lookup) => {
      inLookup += 1;
      try {
        return lookup();
      } finally {
        inLookup -= 1;
      }
    },
    instrument,
    readOtherThan: (except) => [...read].filter((id) => !except.has(id)),
    start: () => {
      counting = true;
    },
    stop: () => {
      counting = false;
    },
  };
}

/** Mounts one reader of `pick` as `useWriteSelection` reads: it reads the pick at once and again
 *  on each change the store tells it of, each read inside `reads.during`. */
function readerOf(writes: Writes, pick: WritePick, reads: RecordReads): () => void {
  reads.during(() => writes.picked(pick));
  return writes.subscribe(() => {
    reads.during(() => writes.picked(pick));
  }, [pick]);
}

const subjectOf = (index: number): string => `lookup-reads:subject-${index}`;

/** `count` writes, each of a subject of its own and held unanswered, one reader of each subject;
 *  then Dispatch refuses the first. Answers the ids of the other records read during that change. */
async function subjectChange(count: number): Promise<number[]> {
  const client = signedInClient();
  const writes = writesOf(client);
  const refusers: ((refusal: Error) => void)[] = [];
  const ended: Promise<unknown>[] = [];
  for (let index = 0; index < count; index += 1) {
    const answer = Promise.withResolvers<unknown>();
    refusers.push(answer.reject);
    ended.push(
      writes
        .run({
          detail: null,
          kind: plainWrite,
          label: `Rename ${index}`,
          method: "PATCH",
          presentation: "indicator",
          subject: subjectOf(index),
          write: () => answer.promise,
        })
        .then(
          () => undefined,
          (refusal: unknown) => refusal
        )
    );
  }
  const reads = recordReads();
  const stops = Array.from({ length: count }, (_, index) =>
    readerOf(writes, { subject: subjectOf(index) }, reads)
  );
  const records = writes.rows();
  expect(records).toHaveLength(count);
  const changed = records.find((record) => record.subject === subjectOf(CHANGED));
  expect(changed).toBeDefined();
  reads.instrument(records);
  try {
    reads.start();
    refusers[CHANGED]?.(verdict);
    expect(await ended[CHANGED]).toBeInstanceOf(ApiError);
    reads.stop();
    return reads.readOtherThan(new Set([changed?.id ?? -1]));
  } finally {
    reads.stop();
    for (const stop of stops) stop();
    writes.clear();
    client.clear();
  }
}

/** The name every comment edit's save sits beneath, as each thread card reads it. */
const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

/** One comment edit's save under the prefix, held until the row answers it, and `count - 1` read
 *  marks held unanswered, with `count` readers of the prefix; then Dispatch refuses the save.
 *  Answers the ids of the records read during that change other than the save's. */
async function prefixChange(count: number): Promise<number[]> {
  const client = signedInClient();
  const writes = writesOf(client);
  const save = Promise.withResolvers<unknown>();
  heldSends(client).send([...COMMENT_EDIT_SEND_KEY, `comment-${CHANGED}`], {
    anchor: undefined,
    ask: { multiple: false, options: [], urgency: "med" },
    draft: { body: "Edited", replacement: "" },
    edit: {
      base: "Written",
      blocks: undefined,
      id: `comment-${CHANGED}`,
      ifMatch: '"1"',
      save: () => save.promise,
    },
    kind: "comment",
    owner: { issueKey: "CORE-1", kind: "issue" },
    plainDelivery: "steer",
    replyTo: null,
    sendKey: "send-edit",
  });
  const unanswered = Promise.withResolvers<never>().promise;
  for (let index = CHANGED + 1; index < count; index += 1) {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Read mark",
        presentation: "quiet",
        request: {
          body: { read_through: "2026-12-10T00:00:00Z" },
          method: "PUT",
          path: `/api/v1/me/threads/thread-${index}/read`,
        },
        target: `thread-read:thread-${index}`,
        write: () => unanswered,
      })
      .catch(() => {});
  }
  const pick: WritePick = { under: COMMENT_EDIT_SEND_KEY };
  const reads = recordReads();
  const stops = Array.from({ length: count }, () => readerOf(writes, pick, reads));
  const records = writes.rows();
  expect(records).toHaveLength(count);
  const saves = writes.picked(pick);
  expect(saves).toHaveLength(1);
  const refused = Promise.withResolvers<void>();
  const stopHearing = writes.onOutcome((outcome) => {
    if (outcome.kind === "refused") refused.resolve();
  });
  reads.instrument(records);
  try {
    reads.start();
    save.reject(verdict);
    await refused.promise;
    reads.stop();
    return reads.readOtherThan(new Set(saves.map((write) => write.id)));
  } finally {
    reads.stop();
    stopHearing();
    for (const stop of stops) stop();
    writes.clear();
    client.clear();
  }
}

test("one write-store change read by N readers, each of a subject of its own, reads no write record but the changed write's, at N = 500 and N = 1,000", async () => {
  for (const count of [500, 1000]) {
    const others = await subjectChange(count);
    console.log(
      `N = ${count} subject readers: other write records read during the change: ${others.length}`
    );
    expect(others).toEqual([]);
  }
});

test("one write-store change read by N readers of one key prefix, with N writes and one under the prefix, reads no write record outside the prefix, at N = 500 and N = 1,000", async () => {
  for (const count of [500, 1000]) {
    const others = await prefixChange(count);
    console.log(
      `N = ${count} prefix readers: write records outside the prefix read during the change: ${others.length}`
    );
    expect(others).toEqual([]);
  }
});
