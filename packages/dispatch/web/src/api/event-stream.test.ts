import { afterEach, expect, spyOn, test } from "bun:test";

import { ApiError, api } from "./client";
import { eventStreamDecoder, readEventStream, type StreamEvent } from "./event-stream";

function decodeAll(pieces: readonly string[]): StreamEvent[] {
  const events: StreamEvent[] = [];
  const decode = eventStreamDecoder((event) => events.push(event));
  for (const piece of pieces) decode(piece);
  decode("", true);
  return events;
}

/** A draft stream as `draftstream.Serve` writes one, with an id on each frame. */
const frames =
  'id: 1\nevent: draft\ndata: {"body":"Ship "}\n\n' +
  'id: 2\nevent: draft\ndata: {"body":"Ship it?"}\n\n' +
  "id: 3\nevent: end\ndata: {}\n\n";

const expected: StreamEvent[] = [
  { data: '{"body":"Ship "}', id: "1", name: "draft" },
  { data: '{"body":"Ship it?"}', id: "2", name: "draft" },
  { data: "{}", id: "3", name: "end" },
];

test("a frame split anywhere between two pieces decodes as the whole stream does", () => {
  expect(decodeAll([frames])).toEqual(expected);
  for (let at = 1; at < frames.length; at += 1) {
    expect(decodeAll([frames.slice(0, at), frames.slice(at)])).toEqual(expected);
  }
  expect(decodeAll(Array.from(frames))).toEqual(expected);
});

test("CRLF and CR line breaks, a CR and its LF split between two pieces included, are one break each", () => {
  const crlf = frames.replaceAll("\n", "\r\n");
  for (let at = 1; at < crlf.length; at += 1) {
    expect(decodeAll([crlf.slice(0, at), crlf.slice(at)])).toEqual(expected);
  }
  expect(decodeAll([frames.replaceAll("\n", "\r")])).toEqual(expected);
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

const readStream = spyOn(api, "readStream");

afterEach(() => {
  readStream.mockReset();
});

test("an end event resolves the read with end, after every event before it reached the reader", async () => {
  const held = heldBody();
  readStream.mockResolvedValue(new Response(held.body));
  const seen: StreamEvent[] = [];
  const read = readEventStream(
    "/api/v1/asks/a/rewrite/stream",
    (event) => seen.push(event),
    new AbortController().signal,
    "2"
  );
  held.give(frames.slice(0, 30));
  held.give(frames.slice(30));
  expect(await read).toBe("end");
  expect(seen).toEqual(expected);
  expect(readStream).toHaveBeenCalledWith(
    "/api/v1/asks/a/rewrite/stream",
    expect.any(AbortSignal),
    "2"
  );
});

test("a 404 resolves the read with gone, and so does a body that drops before its end event", async () => {
  readStream.mockRejectedValue(new ApiError(404, { code: "NOT_FOUND", error: "no route" }));
  const none: StreamEvent[] = [];
  expect(
    await readEventStream("/s", (event) => none.push(event), new AbortController().signal)
  ).toBe("gone");
  expect(none).toEqual([]);

  for (const drop of ["close", "fail"] as const) {
    const held = heldBody();
    readStream.mockResolvedValue(new Response(held.body));
    const seen: StreamEvent[] = [];
    const first = Promise.withResolvers<void>();
    const read = readEventStream(
      "/s",
      (event) => {
        seen.push(event);
        first.resolve();
      },
      new AbortController().signal
    );
    held.give(frames.slice(0, frames.indexOf("id: 2")));
    await first.promise;
    if (drop === "close") held.close();
    else held.fail(new TypeError("network error"));
    expect(await read, drop).toBe("gone");
    expect(seen, drop).toEqual([expected[0]]);
  }
});

test("an abort stops the read: no event after it reaches the reader, and the body is cancelled", async () => {
  const held = heldBody();
  readStream.mockResolvedValue(new Response(held.body));
  const reading = new AbortController();
  const seen: StreamEvent[] = [];
  const first = Promise.withResolvers<void>();
  const read = readEventStream(
    "/s",
    (event) => {
      seen.push(event);
      first.resolve();
    },
    reading.signal
  );
  held.give(frames.slice(0, frames.indexOf("id: 2")));
  await first.promise;
  reading.abort();
  held.give(frames.slice(frames.indexOf("id: 2")));
  expect(await read).toBe("gone");
  expect(seen).toEqual([expected[0]]);
  expect(held.cancelled).toBe(true);
});
