import { expect, spyOn, test } from "bun:test";

import { ApiError, api } from "./client";
import { eventStreamDecoder, readEventStream, type StreamEvent } from "./event-stream";

function decodeAll(pieces: readonly string[]): StreamEvent[] {
  const events: StreamEvent[] = [];
  const decode = eventStreamDecoder((event) => events.push(event));
  for (const piece of pieces) decode(piece);
  decode("", true);
  return events;
}

const rewritePath = "/api/v1/asks/a/rewrites/stream";
const goingPath = "/api/v2/going-requests/r1/stream";

/** A draft stream as `draftstream.Serve` writes one, with an id on each frame. */
const draftFrames =
  'id: 1\nevent: draft\ndata: {"body":"Ship "}\n\n' +
  'id: 2\nevent: draft\ndata: {"body":"Ship it?"}\n\n' +
  "id: 3\nevent: end\ndata: {}\n\n";

const expectedDraft: StreamEvent[] = [
  { data: '{"body":"Ship "}', id: "1", name: "draft" },
  { data: '{"body":"Ship it?"}', id: "2", name: "draft" },
  { data: "{}", id: "3", name: "end" },
];

test("a frame split anywhere between two pieces decodes as the whole stream does", () => {
  expect(decodeAll([draftFrames])).toEqual(expectedDraft);
  for (let at = 1; at < draftFrames.length; at += 1) {
    expect(decodeAll([draftFrames.slice(0, at), draftFrames.slice(at)])).toEqual(expectedDraft);
  }
  expect(decodeAll(Array.from(draftFrames))).toEqual(expectedDraft);
});

test("CRLF and CR line breaks, a CR and its LF split between two pieces included, are one break each", () => {
  const crlf = draftFrames.replaceAll("\n", "\r\n");
  for (let at = 1; at < crlf.length; at += 1) {
    expect(decodeAll([crlf.slice(0, at), crlf.slice(at)])).toEqual(expectedDraft);
  }
  expect(decodeAll([draftFrames.replaceAll("\n", "\r")])).toEqual(expectedDraft);
});

test("an id holds until replaced, an event with no name is a message, and comments are skipped", () => {
  expect(
    decodeAll([": keepalive\n\nid: 7\ndata: one\ndata: two\n\nevent: draft\ndata:three\n\n"])
  ).toEqual([
    { data: "one\ntwo", id: "7", name: "message" },
    { data: "three", id: "7", name: "draft" },
  ]);
  expect(decodeAll(["event: draft\ndata: {}\n\n"])).toEqual([{ data: "{}", name: "draft" }]);
});

/** A body the test feeds piece by piece, which tells whether its reader cancelled it. A piece
 *  given after the cancel is dropped, as a cancelled body takes none. */
function heldBody() {
  const bytes = new TextEncoder();
  let controller: ReadableStreamDefaultController<Uint8Array> | undefined;
  let cancelled = false;
  const body = new ReadableStream<Uint8Array>({
    cancel() {
      cancelled = true;
    },
    start(given) {
      controller = given;
    },
  });
  return {
    body,
    get cancelled() {
      return cancelled;
    },
    close: () => controller?.close(),
    fail: (reason: unknown) => controller?.error(reason),
    give: (piece: string) => {
      try {
        controller?.enqueue(bytes.encode(piece));
      } catch {
        // The reader cancelled the body, which closed it.
      }
    },
  };
}

test("an end event resolves the read with end, after every event before it reached the reader", async () => {
  const held = heldBody();
  const readStream = spyOn(api, "readStream").mockResolvedValue(new Response(held.body));
  const seen: StreamEvent[] = [];
  const read = readEventStream(
    rewritePath,
    (event) => seen.push(event),
    new AbortController().signal,
    "2"
  );
  held.give(draftFrames.slice(0, 30));
  held.give(draftFrames.slice(30) + 'event: draft\ndata: {"body":"too late"}\n\n');
  expect(await read).toBe("end");
  expect(seen).toEqual(expectedDraft);
  expect(readStream).toHaveBeenCalledWith(rewritePath, expect.any(AbortSignal), "2");
  expect(held.cancelled).toBe(true);
  readStream.mockRestore();
});

test("a Rewrite refusal or a body that drops before its end event resolves gone", async () => {
  const readStream = spyOn(api, "readStream");
  const none: StreamEvent[] = [];
  for (const status of [404, 403]) {
    readStream.mockRejectedValue(
      new ApiError(status, {
        code: status === 404 ? "NOT_FOUND" : "FORBIDDEN",
        error: "stream refused",
      })
    );
    expect(
      await readEventStream(rewritePath, (event) => none.push(event), new AbortController().signal)
    ).toBe("gone");
    expect(none).toEqual([]);
  }

  for (const drop of ["close", "fail"] as const) {
    const held = heldBody();
    readStream.mockResolvedValue(new Response(held.body));
    const seen: StreamEvent[] = [];
    const first = Promise.withResolvers<void>();
    const read = readEventStream(
      rewritePath,
      (event) => {
        seen.push(event);
        first.resolve();
      },
      new AbortController().signal
    );
    held.give(draftFrames.slice(0, draftFrames.indexOf("id: 2")));
    await first.promise;
    if (drop === "close") held.close();
    else held.fail(new TypeError("network error"));
    expect(await read, drop).toBe("gone");
    expect(seen, drop).toEqual([expectedDraft[0]]);
  }
  readStream.mockRestore();
});

test("an abort stops the read: no event after it reaches the reader, and the body is cancelled", async () => {
  const held = heldBody();
  const readStream = spyOn(api, "readStream").mockResolvedValue(new Response(held.body));
  const reading = new AbortController();
  const seen: StreamEvent[] = [];
  const first = Promise.withResolvers<void>();
  const read = readEventStream(
    rewritePath,
    (event) => {
      seen.push(event);
      first.resolve();
    },
    reading.signal
  );
  held.give(draftFrames.slice(0, draftFrames.indexOf("id: 2")));
  await first.promise;
  reading.abort();
  held.give(draftFrames.slice(draftFrames.indexOf("id: 2")));
  expect(await read).toBe("gone");
  expect(seen).toEqual([expectedDraft[0]]);
  expect(held.cancelled).toBe(true);
  readStream.mockRestore();
});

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
    goingPath,
    (event) => seen.push(`${event.id}:${event.name}`),
    new AbortController().signal,
    "4"
  );
  expect(read).toBe("end");
  expect(seen).toEqual(["1:text", "2:item", "3:end"]);
  expect(opens).toEqual([{ lastEventId: "4", path: goingPath }]);
  spy.mockRestore();
});

test("a clean close without an end frame still resolves end for an answer stream", async () => {
  const { spy } = serve(bodyOf(["event: text\ndata: one\n\n"]));
  const seen: string[] = [];
  const result = await readEventStream(
    goingPath,
    (event) => seen.push(event.data),
    new AbortController().signal
  );
  expect(result).toBe("end");
  expect(seen).toEqual(["one"]);
  spy.mockRestore();
});

test("a stream Dispatch no longer serves (404) resolves gone, and another refusal is thrown", async () => {
  const gone = serve(new ApiError(404, { code: "NOT_FOUND", error: "no such request" }));
  expect(await readEventStream(goingPath, () => undefined, new AbortController().signal)).toBe(
    "gone"
  );
  gone.spy.mockRestore();

  const refused = new ApiError(403, { code: "FORBIDDEN", error: "not yours" });
  const forbidden = serve(refused);
  expect(
    await readEventStream(goingPath, () => undefined, new AbortController().signal).catch(
      (error: unknown) => error
    )
  ).toBe(refused);
  forbidden.spy.mockRestore();
});

test("a body that drops before its end resolves gone, with every event before the drop handed on", async () => {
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
    goingPath,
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
    goingPath,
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
    goingPath,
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
  await readEventStream(goingPath, (event) => data.push(event.data), new AbortController().signal);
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
  const response = await api.eventStream(goingPath, undefined, "7");
  expect(response.ok).toBe(true);
  expect(sent[0]?.get("Accept")).toBe("text/event-stream");
  expect(sent[0]?.get("Last-Event-ID")).toBe("7");
  await api.eventStream(goingPath, undefined);
  expect(sent[1]?.has("Last-Event-ID")).toBe(false);
  fetched.mockRestore();
});
