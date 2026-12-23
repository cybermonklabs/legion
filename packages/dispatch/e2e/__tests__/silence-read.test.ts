import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { readUntilSilent, type SilenceRead } from "../silence-read";

const route = "/api/v1/delivery/timeline?from=a&to=b";
const withinMs = 3_000;
const silent = `the read of ${route} received nothing for 3 s (--read-within)`;

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  jest.useRealTimers();
});

type Give = (piece: string | null) => void;

interface HandGet {
  request(signal: AbortSignal): Promise<Response>;
  answer(): void;
  asked(): Promise<Give>;
}

function handGet(): HandGet {
  const encoder = new TextEncoder();
  const headers = Promise.withResolvers<Response>();
  let asking = Promise.withResolvers<Give>();
  let aborted = false;
  let stream: ReadableStreamDefaultController<Uint8Array> | undefined;
  const body = new ReadableStream<Uint8Array>(
    {
      pull(controller) {
        const given = Promise.withResolvers<void>();
        asking.resolve((piece) => {
          if (!aborted) {
            if (piece === null) controller.close();
            else controller.enqueue(encoder.encode(piece));
          }
          given.resolve();
        });
        return given.promise;
      },
      start(controller) {
        stream = controller;
      },
    },
    { highWaterMark: 0 }
  );
  return {
    answer: () => headers.resolve(new Response(body)),
    async asked() {
      const give = await asking.promise;
      asking = Promise.withResolvers();
      return give;
    },
    request(signal) {
      signal.addEventListener("abort", () => {
        aborted = true;
        headers.reject(signal.reason);
        stream?.error(signal.reason);
      });
      return headers.promise;
    },
  };
}

interface Reading {
  readonly reading: Promise<SilenceRead>;
  asked(): Promise<Give>;
}

function startRead(get: HandGet): Reading {
  const reading = readUntilSilent(route, (signal) => get.request(signal), withinMs);
  const ended = reading.then(
    () => new Error("the read ended before it asked for its next piece"),
    (error: unknown) => (error instanceof Error ? error : new Error(String(error)))
  );
  return {
    async asked() {
      const next = await Promise.race([get.asked(), ended]);
      if (next instanceof Error) throw next;
      return next;
    },
    reading,
  };
}

function watch(waiting: Promise<unknown>): () => boolean {
  let settled = false;
  const done = () => {
    settled = true;
  };
  waiting.then(done, done);
  return () => settled;
}

const nextTurn = () => new Promise<void>((resolve) => setImmediate(resolve));

async function failsAtDeadline(read: Reading): Promise<void> {
  const settled = watch(read.reading);
  jest.advanceTimersByTime(withinMs);
  await nextTurn();
  expect(
    settled(),
    "the read had not failed once the fake clock reached its 3 s --read-within"
  ).toBe(true);
  await expect(read.reading).rejects.toThrow(silent);
}

test("the deadline starts over on the headers and on each piece, so a long read is read whole", async () => {
  const get = handGet();
  const read = startRead(get);
  const pieces = ['{"prs":', "[1,", "2,", "3]}"];

  jest.advanceTimersByTime(withinMs - 1);
  get.answer();
  for (const piece of pieces) {
    const give = await read.asked();
    jest.advanceTimersByTime(withinMs - 1);
    give(piece);
  }
  const end = await read.asked();
  jest.advanceTimersByTime(withinMs - 1);
  end(null);

  const { response, text } = await read.reading;
  expect(response.status).toBe(200);
  expect(text).toBe(pieces.join(""));
  expect(jest.getTimerCount()).toBe(0);
});

test("a read whose body falls silent for the deadline fails, naming its route", async () => {
  const get = handGet();
  const read = startRead(get);

  get.answer();
  const give = await read.asked();
  give('{"prs":');
  await read.asked();
  await failsAtDeadline(read);
  expect(jest.getTimerCount()).toBe(0);
});

test("a read whose headers never come fails at the deadline, naming its route", async () => {
  const get = handGet();
  const read = startRead(get);

  await failsAtDeadline(read);
  expect(jest.getTimerCount()).toBe(0);
});
