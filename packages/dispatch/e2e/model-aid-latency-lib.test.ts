import { expect, test } from "bun:test";

import { stageFetch } from "./model-aid-latency-lib";

const encoder = new TextEncoder();

function answerOf(chunks: readonly string[]): Response {
  return new Response(
    new ReadableStream<Uint8Array>({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
        controller.close();
      },
    })
  );
}

async function timedReads(response: Response, from: number) {
  if (response.body === null) throw new Error("the staged answer has no body");
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  const reads: { readonly at: number; readonly text: string }[] = [];
  for (;;) {
    const read = await reader.read();
    if (read.done) return reads;
    reads.push({ at: performance.now() - from, text: decoder.decode(read.value) });
  }
}

for (const [name, end] of [
  ["LF", "\n"],
  ["CRLF", "\r\n"],
] as const) {
  test(`each event of a named stream passes at its stage and in order, with ${name} line ends`, async () => {
    const frame = (event: string, data: string) => `event: ${event}${end}data: ${data}${end}${end}`;
    const events = [
      frame("call", "{}"),
      frame("text", '{"text":"Two are open."}'),
      frame("keepalive", "{}"),
      frame("end", "{}"),
    ];
    const whole = events.join("");
    // The server's chunks cut an event in two, and hold several events in one.
    const chunks = [whole.slice(0, events[0].length + 9), whole.slice(events[0].length + 9)];
    const target = { fetch: (async () => answerOf(chunks)) as unknown as typeof fetch };
    stageFetch({ flags: "u", held: { call: 40, end: 120, text: 80 }, source: "/events$" }, target);
    const from = performance.now();
    const reads = await timedReads(await target.fetch("/api/v2/going-runs/run-1/events"), from);
    expect(reads.map((read) => read.text)).toEqual(events);
    const [call, text, keepalive, last] = reads.map((read) => read.at);
    expect(call).toBeGreaterThanOrEqual(39);
    expect(text).toBeGreaterThanOrEqual(79);
    expect(
      keepalive,
      "an event named in no stage, after the event before it"
    ).toBeGreaterThanOrEqual(text ?? Number.NaN);
    expect(last).toBeGreaterThanOrEqual(119);
  });
}

test("a stream the pattern does not name passes as the server gave it", async () => {
  const whole = "event: call\ndata: {}\n\nevent: end\ndata: {}\n\n";
  const target = { fetch: (async () => answerOf([whole])) as unknown as typeof fetch };
  stageFetch({ flags: "u", held: { call: 5_000, end: 5_000 }, source: "/events$" }, target);
  const from = performance.now();
  const reads = await timedReads(await target.fetch("/api/v2/going-runs/run-1/state"), from);
  expect(reads.map((read) => read.text).join("")).toBe(whole);
  expect(reads.at(-1)?.at).toBeLessThan(1_000);
});
