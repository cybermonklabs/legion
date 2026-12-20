import { expect, spyOn, test } from "bun:test";

import { ApiError, api } from "./client";
import { eventStreamDecoder, readEventStream } from "./event-stream";

function decodeAll(pieces: readonly string[]): unknown[] {
  const events: unknown[] = [];
  const decode = eventStreamDecoder((event) => events.push(event));
  for (const piece of pieces) decode(piece);
  decode("", true);
  return events;
}

/** Dispatch's answer stream as `writeGoingFrame` writes it. */
const frames =
  'id: 1\nevent: text\ndata: {"text":"Two "}\n\n' +
  'id: 2\nevent: item\ndata: {"kind":"issue","id":"DEMO-1","href":"/issues/DEMO-1","title":"t"}\n\n' +
  'id: 3\nevent: end\ndata: {"words":2,"items":1}\n\n';

const expected = [
  { data: '{"text":"Two "}', id: "1", name: "text" },
  {
    data: '{"kind":"issue","id":"DEMO-1","href":"/issues/DEMO-1","title":"t"}',
    id: "2",
    name: "item",
  },
  { data: '{"words":2,"items":1}', id: "3", name: "end" },
];

test("frames split anywhere across the pieces the network delivers decode as the whole stream does", () => {
  expect(decodeAll([frames])).toEqual(expected);
  // Every split point: a frame cut inside its field name, its JSON, between its two newlines.
  for (let at = 1; at < frames.length; at += 1) {
    expect(decodeAll([frames.slice(0, at), frames.slice(at)])).toEqual(expected);
  }
  expect(decodeAll(Array.from(frames))).toEqual(expected);
});

test("CRLF and CR line breaks, a CRLF split across two pieces included, are one break each", () => {
  const crlf = frames.replaceAll("\n", "\r\n");
  for (let at = 1; at < crlf.length; at += 1) {
    expect(decodeAll([crlf.slice(0, at), crlf.slice(at)])).toEqual(expected);
  }
  expect(decodeAll([frames.replaceAll("\n", "\r")])).toEqual(expected);
});

test("comments are skipped, data lines join with a newline, and an id holds until replaced", () => {
  expect(
    decodeAll([": keepalive\n\nid: 7\ndata: one\ndata: two\n\nevent: text\ndata:three\n\n"])
  ).toEqual([
    { data: "one\ntwo", id: "7", name: "message" },
    { data: "three", id: "7", name: "text" },
  ]);
});

test("an event cut off by the end of the stream is not dispatched", () => {
  expect(decodeAll(['id: 1\nevent: text\ndata: {"text":"a"}\n'])).toEqual([]);
});

function bodyOf(pieces: readonly string[]): ReadableStream<Uint8Array> {
  const bytes = new TextEncoder();
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const piece of pieces) controller.enqueue(bytes.encode(piece));
      controller.close();
    },
  });
}

/** `api.eventStream` answering each open with the next of `bodies`, recording what it was asked. */
function serve(...bodies: (ReadableStream<Uint8Array> | Error)[]) {
  const opens: { path: string; lastEventId: string | undefined }[] = [];
  const spy = spyOn(api, "eventStream").mockImplementation(async (path, _signal, lastEventId) => {
    opens.push({ lastEventId, path });
    const next = bodies.shift();
    if (next === undefined || next instanceof Error) throw next ?? new Error("no body left");
    return new Response(next);
  });
  return { opens, spy };
}

test("a stream read to its end hands on every event and resolves end", async () => {
  const { opens, spy } = serve(bodyOf([frames]));
  const seen: string[] = [];
  const read = await readEventStream(
    "/api/v2/going-requests/r1/stream",
    (event) => seen.push(`${event.id}:${event.name}`),
    new AbortController().signal,
    "4"
  );
  expect(read).toBe("end");
  expect(seen).toEqual(["1:text", "2:item", "3:end"]);
  expect(opens).toEqual([{ lastEventId: "4", path: "/api/v2/going-requests/r1/stream" }]);
  spy.mockRestore();
});

test("a stream Dispatch no longer serves (404) resolves gone, and another refusal is thrown", async () => {
  const gone = serve(new ApiError(404, { code: "NOT_FOUND", error: "no such request" }));
  expect(await readEventStream("/s", () => undefined, new AbortController().signal)).toBe("gone");
  gone.spy.mockRestore();

  const refused = new ApiError(403, { code: "FORBIDDEN", error: "not yours" });
  const forbidden = serve(refused);
  expect(
    await readEventStream("/s", () => undefined, new AbortController().signal).catch(
      (error: unknown) => error
    )
  ).toBe(refused);
  forbidden.spy.mockRestore();
});

test("a body that drops before its end resolves gone, with every event before the drop handed on", async () => {
  // One frame arrives, and the connection drops once the reader has taken it.
  const firstSeen = Promise.withResolvers<void>();
  let pulls = 0;
  const dropping = new ReadableStream<Uint8Array>({
    async pull(controller) {
      pulls += 1;
      if (pulls === 1) {
        controller.enqueue(new TextEncoder().encode('id: 1\nevent: text\ndata: {"text":"a"}\n\n'));
        return;
      }
      await firstSeen.promise;
      controller.error(new TypeError("network connection lost"));
    },
  });
  const { spy } = serve(dropping);
  const seen: string[] = [];
  const read = await readEventStream(
    "/s",
    (event) => {
      seen.push(event.name);
      firstSeen.resolve();
    },
    new AbortController().signal
  );
  expect(read).toBe("gone");
  expect(seen).toEqual(["text"]);
  spy.mockRestore();
});

test("an abort stops the read at once and cancels the body, which takes no more frames", async () => {
  let cancelled = false;
  const live = new ReadableStream<Uint8Array>({
    cancel() {
      cancelled = true;
    },
    start(controller) {
      controller.enqueue(new TextEncoder().encode('event: text\ndata: {"text":"a"}\n\n'));
    },
  });
  const { spy } = serve(live);
  const stop = new AbortController();
  const seen: string[] = [];
  const first = Promise.withResolvers<void>();
  const read = readEventStream(
    "/s",
    (event) => {
      seen.push(event.name);
      first.resolve();
    },
    stop.signal
  );
  await first.promise;
  stop.abort();
  expect(cancelled).toBe(true);
  expect(await read.catch((error: unknown) => (error as Error).name)).toBe("AbortError");
  expect(seen).toEqual(["text"]);
  spy.mockRestore();
});

test("an event handler that throws cancels the body it was reading, which is still open", async () => {
  let cancelled = false;
  const body = new ReadableStream<Uint8Array>({
    cancel() {
      cancelled = true;
    },
    start(controller) {
      // A live stream: one frame in, and the body neither ends nor fails.
      controller.enqueue(new TextEncoder().encode('id: 1\nevent: text\ndata: {"text":"a"}\n\n'));
    },
  });
  const { spy } = serve(body);
  const thrown = new Error("a frame the reader could not take");
  const read = readEventStream(
    "/s",
    () => {
      throw thrown;
    },
    new AbortController().signal
  );
  expect(await read.catch((error: unknown) => error)).toBe(thrown);
  expect(cancelled).toBe(true);
  spy.mockRestore();
});

test("a multi-byte character split across two pieces of bytes decodes whole", async () => {
  const encoded = new TextEncoder().encode('data: {"text":"é"}\n\n');
  const split = encoded.indexOf(0xc3) + 1;
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(encoded.slice(0, split));
      controller.enqueue(encoded.slice(split));
      controller.close();
    },
  });
  const { spy } = serve(body);
  const data: string[] = [];
  await readEventStream("/s", (event) => data.push(event.data), new AbortController().signal);
  expect(data).toEqual(['{"text":"é"}']);
  spy.mockRestore();
});

test("the client opens a stream with the reads' headers, asking for events after the last one", async () => {
  const sent: Headers[] = [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
    _input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    sent.push(new Headers(init?.headers));
    return new Response(bodyOf([frames]), {
      headers: { "Content-Type": "text/event-stream" },
    });
  }) as typeof fetch);
  const response = await api.eventStream("/api/v2/going-requests/r1/stream", undefined, "7");
  expect(response.ok).toBe(true);
  expect(sent[0]?.get("Accept")).toBe("text/event-stream");
  expect(sent[0]?.get("Last-Event-ID")).toBe("7");
  await api.eventStream("/api/v2/going-requests/r1/stream", undefined);
  expect(sent[1]?.has("Last-Event-ID")).toBe(false);
  fetched.mockRestore();
});
