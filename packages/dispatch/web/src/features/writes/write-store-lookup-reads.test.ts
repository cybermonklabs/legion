import { expect, test } from "bun:test";
import type { MutationKey } from "@tanstack/react-query";

import { signedInClient } from "../../__tests__/reloaded-write";
import { ApiError } from "../../api/client";
import { heldSends } from "../conversation/held-sends";
import type { WritePick } from "./write-groups";
import { plainWrite, type Write, type Writes, writesOf } from "./write-store";

const verdict = new ApiError(400, { code: "INVALID_INPUT", error: "refused" });

const CHANGED = 0;

interface RecordReads {
  during<T>(lookup: () => T): T;
  start(): void;
  stop(): void;
  readOtherThan(except: ReadonlySet<number>): number[];
}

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

function readerOf(writes: Writes, pick: WritePick, reads: RecordReads): () => void {
  reads.during(() => writes.picked(pick));
  return writes.subscribe(() => {
    reads.during(() => writes.picked(pick));
  }, [pick]);
}

const subjectOf = (index: number): string => `lookup-reads:subject-${index}`;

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

const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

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
