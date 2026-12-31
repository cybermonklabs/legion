import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  GOING_ERROR_ANSWER_FAILED,
  GOING_EVENT_END,
  GOING_EVENT_ERROR,
  GOING_EVENT_ITEM,
  GOING_EVENT_TEXT,
} from "@legion/contracts";

import { onFakeClock, tick } from "../../../__tests__/fake-clock";
import { ApiError, api } from "../../../api/client";
import type { GoingEvent } from "../../../api/types";
import {
  freshAnswer,
  GOING_STREAM_REOPEN_MS,
  GOING_STREAM_REOPENS,
  type ShortGoingEvent,
  streamGoingAnswer,
  timedFrame,
  withFrame,
} from "./useGoingAnswer";

const item = {
  href: "/DEMO-12",
  id: "DEMO-12",
  kind: "issue",
  title: "Twelve",
} satisfies Extract<GoingEvent, { event: typeof GOING_EVENT_ITEM }>["data"];

const answerTexts: {
  readonly name: string;
  readonly frames: readonly ShortGoingEvent[];
  readonly text: string;
}[] = JSON.parse(
  readFileSync(
    new URL("../../../../../../envoy/going/testdata/answer-text.json", import.meta.url),
    "utf8"
  )
);

test.each(answerTexts)("the server's table of answers: $name", ({ frames, text }) => {
  expect(frames.reduce(withFrame, freshAnswer("q", "run-1")).text).toBe(text);
});

test("an item the stream names twice is one source of the answer", () => {
  const frames: readonly ShortGoingEvent[] = [
    { data: item, event: GOING_EVENT_ITEM },
    { data: { text: "DEMO\\-12" }, event: GOING_EVENT_TEXT },
    { data: item, event: GOING_EVENT_ITEM },
  ];
  const answer = frames.reduce(withFrame, freshAnswer("q", "run-1"));
  expect(answer.items).toEqual([item]);
  expect(answer.state).toBe("streaming");
});

test("an error frame fails the answer with its code, and an end frame ends it with its counts", () => {
  const asked = freshAnswer("q", "run-1");
  const failed = withFrame(asked, {
    data: { code: GOING_ERROR_ANSWER_FAILED },
    event: GOING_EVENT_ERROR,
  });
  expect([failed.state, failed.error]).toEqual(["failed", GOING_ERROR_ANSWER_FAILED]);
  const ended = withFrame(asked, { data: { items: 1, words: 3 }, event: GOING_EVENT_END });
  expect([ended.state, ended.end]).toEqual(["ended", { items: 1, words: 3 }]);
});

function bodyOf(text: string): ReadableStream<Uint8Array> {
  return new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(new TextEncoder().encode(text));
      controller.close();
    },
  });
}

function serve(...bodies: (string | Error)[]) {
  const opens: { path: string; lastEventId: string | undefined }[] = [];
  const spy = spyOn(api, "eventStream").mockImplementation(async (path, _signal, lastEventId) => {
    opens.push({ lastEventId, path });
    const next = bodies.shift();
    if (next === undefined) throw new Error("opened once too often");
    if (next instanceof Error) throw next;
    return new Response(bodyOf(next));
  });
  return { opens, spy };
}

const textFrame = 'id: 1\nevent: text\ndata: {"text":"Two"}\n\n';
const itemFrame = `id: 2\nevent: item\ndata: ${JSON.stringify(item)}\n\n`;
const endFrame = 'id: 3\nevent: end\ndata: {"words":1,"items":1}\n\n';

test("an end frame keeps how long the answer took since the question, and other frames keep no time", () => {
  const asked = freshAnswer("what is open in DEMO?", "run-1");
  const said = timedFrame(asked, { data: { text: "Two." }, event: GOING_EVENT_TEXT }, 1_000, 2_500);
  expect(said.tookMs).toBeUndefined();
  const ended = timedFrame(
    said,
    { data: { items: 2, words: 1 }, event: GOING_EVENT_END },
    1_000,
    5_200
  );
  expect(ended.state).toBe("ended");
  expect(ended.tookMs).toBe(4_200);
});

test("the card reads its run's stream from the first frame and hands on each frame until its end", async () => {
  const { opens, spy } = serve(textFrame + itemFrame + endFrame);
  const frames: string[] = [];
  await streamGoingAnswer(
    "run 1",
    (frame) => frames.push(frame.event),
    new AbortController().signal
  );
  expect(frames).toEqual(["text", "item", "end"]);
  expect(opens).toEqual([{ lastEventId: "0", path: "/api/v2/going-requests/run%201/stream" }]);
  spy.mockRestore();
});

test("the short stream ignores a block frame and still delivers subsequent text and the end", async () => {
  const { opens, spy } = serve(
    'id: 1\nevent: block\ndata: {"kind":"metric","value":42}\n\n' +
      'id: 2\nevent: text\ndata: {"text":"Forty two."}\n\n' +
      endFrame
  );
  const frames: GoingEvent[] = [];
  try {
    await streamGoingAnswer("run-1", (frame) => frames.push(frame), new AbortController().signal);
    expect(frames).toEqual([
      { data: { text: "Forty two." }, event: GOING_EVENT_TEXT },
      { data: { items: 1, words: 1 }, event: GOING_EVENT_END },
    ]);
    expect(opens).toHaveLength(1);
  } finally {
    spy.mockRestore();
  }
});

test("a stream that drops before its end frame reads on from its last frame, repeating none", async () => {
  await onFakeClock(async () => {
    const { opens, spy } = serve(textFrame + itemFrame, endFrame);
    const frames: string[] = [];
    const read = streamGoingAnswer(
      "run-1",
      (frame) => frames.push(frame.event),
      new AbortController().signal
    );
    await tick(GOING_STREAM_REOPEN_MS * GOING_STREAM_REOPENS);
    await read;
    expect(frames).toEqual(["text", "item", "end"]);
    expect(opens.map((open) => open.lastEventId)).toEqual(["0", "2"]);
    spy.mockRestore();
  });
});

test("a stream that keeps ending with nothing new is given up", async () => {
  await onFakeClock(async () => {
    const empties = Array.from({ length: GOING_STREAM_REOPENS }, () => ": keepalive\n\n");
    const { opens, spy } = serve(...empties);
    const read = streamGoingAnswer("run-1", () => undefined, new AbortController().signal).catch(
      (error: unknown) => error
    );
    await tick(GOING_STREAM_REOPEN_MS * GOING_STREAM_REOPENS);
    expect(await read).toBeInstanceOf(Error);
    expect(opens).toHaveLength(GOING_STREAM_REOPENS);
    spy.mockRestore();
  });
});

test("a run Dispatch no longer serves fails the read in words, and a frame of a later Dispatch is read past", async () => {
  await onFakeClock(async () => {
    const gone = serve(
      ...Array.from(
        { length: GOING_STREAM_REOPENS },
        () => new ApiError(404, { code: "NOT_FOUND" })
      )
    );
    const read = streamGoingAnswer("run-1", () => undefined, new AbortController().signal).catch(
      (error: unknown) => (error as Error).message
    );
    await tick(GOING_STREAM_REOPEN_MS * GOING_STREAM_REOPENS);
    expect(await read).toBe("Dispatch no longer holds this answer.");
    gone.spy.mockRestore();
  });

  const later = serve(`id: 1\nevent: a_later_frame\ndata: {}\n\n${endFrame}`);
  const frames: string[] = [];
  await streamGoingAnswer(
    "run-1",
    (frame) => frames.push(frame.event),
    new AbortController().signal
  );
  expect(frames).toEqual(["end"]);
  later.spy.mockRestore();
});
