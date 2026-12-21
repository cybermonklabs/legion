import { afterAll, beforeAll, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { fileURLToPath } from "node:url";

import type { FakeModelRequests, FakeModelRule } from "../fake-model";
import { withoutHarnessPort } from "../harness-ports";
import { eventually, rowLimit } from "./bounded-subprocess";

// The stand-in model is the browser harness's own fixture (e2e/fake-model.ts), so these tests run
// here, against a stand-in of their own on a port the OS chooses, read from its listening line, as
// e2e/__tests__/fake-envoy.test.ts runs the fake Envoy.
const fakeModelModule = fileURLToPath(new URL("../fake-model.ts", import.meta.url));

let origin = "";
let stop = async () => {};

beforeAll(async () => {
  const fake = spawn("bun", [fakeModelModule], {
    env: withoutHarnessPort("fakeModel"),
    stdio: ["ignore", "pipe", "inherit"],
  });
  const exited = once(fake, "exit");
  stop = async () => {
    fake.kill();
    await exited;
  };
  const ready = Promise.withResolvers<number>();
  let output = "";
  fake.stdout.setEncoding("utf8");
  fake.stdout.on("data", (chunk: string) => {
    output += chunk;
    const listening = /fake model listener on 127\.0\.0\.1:(\d+)\n/.exec(output);
    if (listening !== null) ready.resolve(Number(listening[1]));
  });
  fake.once("exit", (code) => {
    ready.reject(new Error(`the stand-in model exited ${code} before it listened: ${output}`));
  });
  fake.once("error", ready.reject);
  origin = `http://127.0.0.1:${await ready.promise}`;
});

afterAll(async () => {
  await stop();
});

function put(path: string, body: unknown): Promise<Response> {
  return Bun.fetch(`${origin}${path}`, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
}

function post(path: string, body: unknown): Promise<Response> {
  return Bun.fetch(`${origin}${path}`, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
}

async function requestsSeen(): Promise<FakeModelRequests> {
  const response = await Bun.fetch(`${origin}/__fixture/requests`);
  return (await response.json()) as FakeModelRequests;
}

test(
  "request evidence distinguishes pending calls, records actual answers, and stays reset-local",
  async () => {
    expect((await put("/__fixture/reset", {})).ok).toBe(true);
    expect((await put("/__fixture/rules", [{ reply: { delayMs: 250, status: 429 } }])).ok).toBe(
      true
    );
    const answer = post("/v1/messages", { messages: [], model: "delayed" });
    let evidence: FakeModelRequests = { requests: [] };
    await eventually("the stand-in to record the pending call", async () => {
      evidence = await requestsSeen();
      return evidence.requests.length === 1;
    });
    expect(evidence.requests[0]?.receivedAt).toEqual(expect.any(Number));
    expect(evidence.requests[0]?.answeredAt).toBeUndefined();
    expect(evidence.requests[0]?.status).toBeUndefined();
    expect((await answer).status).toBe(429);
    evidence = await requestsSeen();
    const recorded = evidence.requests[0];
    expect(recorded?.status).toBe(429);
    expect(recorded?.answer).toContain('"message":""');
    expect((recorded?.answeredAt ?? 0) - (recorded?.receivedAt ?? Infinity)).toBeGreaterThanOrEqual(
      250
    );

    // A delayed answer belongs to the request object of the old state, not the reset's list.
    const oldAnswer = post("/chat/completions", { messages: [], model: "before-reset" });
    await eventually("the second call to arrive before reset", async () => {
      const seen = await requestsSeen();
      return seen.requests.length === 2;
    });
    expect((await put("/__fixture/reset", {})).ok).toBe(true);
    expect((await oldAnswer).status).toBe(429);
    const reset = await requestsSeen();
    expect(reset.requests).toEqual([]);
    const unscripted = await post("/v1/messages", { messages: [], model: "after-reset" });
    expect(unscripted.status).toBe(500);
    const fresh = await requestsSeen();
    expect(fresh.requests).toHaveLength(1);
    expect(fresh.requests[0]?.status).toBe(500);
    expect(fresh.requests[0]?.answeredAt).toEqual(expect.any(Number));
    expect(fresh.requests[0]?.answer).toContain("the stand-in model has no reply scripted");
  },
  rowLimit("short")
);

/** Posts a streamed request for `model` and answers the text of each delta of the reply, in
 *  either protocol, and how many milliseconds after the request each one arrived. */
async function streamedPieces(
  path: string,
  model: string
): Promise<{ readonly pieces: string[]; readonly arrived: number[] }> {
  const sent = performance.now();
  const response = await post(path, {
    max_tokens: 100,
    messages: [{ content: "Rewrite this.", role: "user" }],
    model,
    stream: true,
  });
  const reader = (response.body as ReadableStream<Uint8Array>).getReader();
  const decoder = new TextDecoder();
  const pieces: string[] = [];
  const arrived: number[] = [];
  let buffered = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    const at = performance.now() - sent;
    buffered += decoder.decode(value, { stream: true });
    const events = buffered.split("\n\n");
    buffered = events.pop() ?? "";
    for (const event of events) {
      const data = /^data: (.*)$/m.exec(event)?.[1];
      if (data === undefined || data === "[DONE]") continue;
      const parsed = JSON.parse(data) as {
        readonly type?: string;
        readonly delta?: { readonly text?: string };
        readonly choices?: readonly { readonly delta?: { readonly content?: string } }[];
      };
      const piece =
        parsed.type === "content_block_delta"
          ? parsed.delta?.text
          : parsed.choices?.length === 1
            ? parsed.choices[0]?.delta?.content
            : undefined;
      if (piece === undefined) continue;
      pieces.push(piece);
      arrived.push(at);
    }
  }
  return { arrived, pieces };
}

// The stand-in runs in a process of its own, so its pace is read on the platform clock. A piece can
// only arrive after it was sent, so a piece's arrival measured from the request is a bound the
// stand-in's pace sets, whatever the machine's load.
test(
  "a reply with chunkMs streams its text in pieces of 20 characters, each that long after the one before",
  async () => {
    const every = 150;
    const text = `${"a".repeat(19)}é${"b".repeat(20)}ccccc`;
    expect((await put("/__fixture/reset", {})).ok).toBe(true);
    const rules: FakeModelRule[] = [
      { model: "slow", reply: { chunkMs: every, text } },
      { model: "fast", reply: { text } },
    ];
    expect((await put("/__fixture/rules", rules)).ok).toBe(true);
    const want = [`${"a".repeat(19)}é`, "b".repeat(20), "ccccc"];
    for (const path of ["/v1/messages", "/chat/completions"]) {
      const slow = await streamedPieces(path, "slow");
      expect(slow.pieces, path).toEqual(want);
      slow.arrived.forEach((at, i) => {
        expect(at, `${path}: piece ${i + 1}`).toBeGreaterThanOrEqual(i * every);
      });
      expect(slow.arrived[0], `${path}: the first piece before the last was sent`).toBeLessThan(
        (want.length - 1) * every
      );
      expect((await streamedPieces(path, "fast")).pieces, `${path} with no chunkMs`).toEqual([
        text,
      ]);
    }
    // The record of a slow call holds its whole answer once its last piece is sent.
    await eventually("the slow calls' whole answers to be recorded", async () => {
      const { requests } = await requestsSeen();
      return requests.filter((request) => request.answer?.includes("ccccc")).length === 4;
    });
  },
  rowLimit("short")
);
