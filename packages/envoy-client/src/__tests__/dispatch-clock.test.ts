import { expect, spyOn, test } from "bun:test";
import { NO_ROUTE_RETRY_LONGEST_MS } from "@legion/contracts";
import { settled, until } from "@legion/test-fixtures/wait";
import { DIRECT_POST, directReplyStandIn } from "../../test/direct-reply-stand-in";
import { hang } from "../../test/keyed-layer";
import { manualClock } from "../../test/manual-clock";
import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient } from "../dispatch-http";
import type { NativeClock } from "../native/clock";

const input = {
  body: "the answer",
  attempt: 1,
  actor: { kind: "session" as const, id: "ses_fixture" },
};
const makeClient = (clock: NativeClock, fetchImpl: typeof fetch, deadlineMs = 10_000) =>
  new DispatchClient("http://dispatch.test", bearerCredential("fixture"), fetchImpl, {
    clock,
    deadlineMs,
  });

const stopped = (call: Promise<unknown>) =>
  call.then(
    () => {
      throw new Error("the call unexpectedly succeeded");
    },
    (error: Error) => error
  );

test("the ten-second pacing budget cuts the fourth pause without sending a fifth try", async () => {
  const clock = manualClock({ start: 0 });
  const standIn = directReplyStandIn(() => "unavailable");
  const call = stopped(
    makeClient(clock.scope("a"), standIn.fetchImpl).directReply(DIRECT_POST, input)
  );
  await until("the first response", () => standIn.tries.length === 1);
  const pause = clock.pending().find(({ name }) => name === "Dispatch pacing budget");
  expect(pause).toMatchObject({ owner: "a/dispatch", due: 10_000, keepsAlive: false });
  const pending = await clock.armed("Dispatch write pause", { due: 1000 });
  expect(pending.owner).toMatch(/^a\/dispatch:.+/);
  let ended = false;
  void call.then(() => {
    ended = true;
  });
  await clock.advanceUntil("the write to end", () => ended, {
    owner: pending.owner,
    within: 10_000,
  });
  expect(clock.now()).toBe(10_000);
  expect(standIn.tries).toHaveLength(4);
  expect((await call).message).toContain("deadline ended it");
});

test("route recovery waits carry the write's own key", async () => {
  const clock = manualClock({ start: 0 });
  const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "older build" : "stored"));
  const client = makeClient(clock.scope("route"), standIn.fetchImpl);
  const call = client.directReply(DIRECT_POST, input);
  let ended = false;
  void call.then(
    () => {
      ended = true;
    },
    () => {
      ended = true;
    }
  );
  await until("the older build response", () => standIn.tries.length === 1);
  expect(clock.pending().some(({ name }) => name === "Dispatch pacing budget")).toBe(true);
  const route = await clock.armed("Dispatch route wait");
  expect(route.owner).toMatch(/^route\/dispatch:.+/);
  await clock.advanceUntil("the route to answer", () => ended, {
    owner: route.owner,
    within: NO_ROUTE_RETRY_LONGEST_MS,
  });
  expect(standIn.tries).toHaveLength(2);
  await call;
});

test.each([false, true])(
  "another owner's drive leaves the held request live, then cuts retries: %s",
  async (retry) => {
    const clock = manualClock({ start: 0 });
    const hold = Promise.withResolvers<void>();
    const bStarted = Promise.withResolvers<AbortSignal | undefined>();
    const b = directReplyStandIn(() => (retry ? "unavailable" : "stored"));
    const bFetch = Object.assign(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        bStarted.resolve(init?.signal ?? undefined);
        await hold.promise;
        init?.signal?.throwIfAborted();
        return b.fetchImpl(input, init);
      },
      { preconnect: b.fetchImpl.preconnect }
    );
    const result = makeClient(clock.scope("b"), bFetch, 500).directReply(DIRECT_POST, input);
    void result.catch(() => undefined);
    try {
      const signal = await settled("the held request to reach the transport", bStarted.promise);
      expect(signal).toBeDefined();
      expect(clock.pending()).toContainEqual(
        expect.objectContaining({ owner: "b/dispatch", due: 500 })
      );
      const a = directReplyStandIn((attempt) => (attempt >= 2 ? "stored" : "unavailable"));
      const first = makeClient(clock.scope("a"), a.fetchImpl).directReply(DIRECT_POST, input);
      let aDone = false;
      void first.then(
        () => {
          aDone = true;
        },
        () => {
          aDone = true;
        }
      );
      const pause = await clock.armed("Dispatch write pause", { owner: "a/dispatch:" });
      await clock.advanceUntil("client a to finish", () => aDone, {
        within: 20_000,
        owner: pause.owner,
      });
      await first;
      expect(signal?.aborted).toBe(false);
      hold.resolve();
      if (retry) expect((await stopped(result)).message).toContain("deadline ended it");
      else await result;
      expect(b.tries).toHaveLength(1);
    } finally {
      hold.resolve();
    }
  }
);

test("credential acquisition uses the request's real deadline after seven seconds of manual pacing", async () => {
  const clock = manualClock({ start: 0 });
  const standIn = directReplyStandIn((attempt) => (attempt === 4 ? "stored" : "unavailable"));
  const token = bearerCredential("fixture");
  const bounds: { readonly ms: number; readonly at: number }[] = [];
  const timeout = spyOn(AbortSignal, "timeout");
  const started = performance.now();
  try {
    const client = new DispatchClient(
      "http://dispatch.test",
      {
        ...token,
        headers(method, url, session, signal) {
          const ms = timeout.mock.calls.at(-1)?.[0];
          if (ms === undefined) throw new Error("no native credential bound was armed");
          bounds.push({ ms, at: performance.now() });
          return token.headers(method, url, session, signal);
        },
      },
      standIn.fetchImpl,
      { clock, deadlineMs: 10_000 }
    );
    const writing = client.directReply(DIRECT_POST, input);
    void writing.catch(() => undefined);
    const first = await clock.armed("Dispatch write pause");
    await clock.advanceUntil("the fourth credential acquisition", () => bounds.length === 4, {
      owner: first.owner,
      within: 7_000,
    });
    await writing;
    expect(clock.now()).toBe(7_000);
    expect(standIn.tries).toHaveLength(4);
    const last = bounds[3];
    if (last === undefined) throw new Error("the fourth credential was not requested");
    expect(last.ms).toBeGreaterThan(9_000 - (last.at - started) - 50);
    expect(last.ms).toBeLessThanOrEqual(9_000);
  } finally {
    timeout.mockRestore();
  }
});

test("the upload's real byte receipt time governs attempt silence", async () => {
  const clock = manualClock({ start: 0 });
  const silenceMs = 2_000;
  const cut = new AbortController();
  const sized: number[] = [];
  const rearmed = Promise.withResolvers<number | "silent">();
  const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
    if (new URL(String(input)).pathname.endsWith("/received")) {
      const received = sized.length + 1;
      sized.push(received);
      return Response.json({ received, length: 2 << 20 });
    }
    return hang(init?.signal);
  }) as typeof fetch;
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("fixture"),
    fetchImpl,
    {
      clock,
      signal: cut.signal,
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        silenceMs,
        armSilence: (ms, fire) => {
          if (sized.length > 1) rearmed.resolve(ms);
          const timer = setTimeout(() => {
            rearmed.resolve("silent");
            fire();
          }, ms);
          return () => clearTimeout(timer);
        },
      },
    }
  );
  const writing = stopped(
    client.artifact("DSP-1", {
      name: "output.bin",
      file: new Blob([new Uint8Array(2 << 20)]),
      actor: input.actor,
    })
  );
  try {
    const ms = await settled(
      "increased receipt bytes to renew the real silence timer",
      rearmed.promise
    );
    expect(sized.length).toBeGreaterThanOrEqual(2);
    expect(typeof ms).toBe("number");
    expect(ms).toBeGreaterThan(0);
    expect(ms).toBeLessThan(silenceMs - 50);
    expect(clock.now()).toBe(0);
  } finally {
    cut.abort();
    await settled("the stopped upload to end", writing);
  }
});

test("read route recovery uses real sleep with a clock on the same client", async () => {
  const clock = manualClock({ start: 0 });
  const requests: string[] = [];
  const sleeps: number[] = [];
  const fetchImpl = (async (input: RequestInfo | URL) => {
    const path = new URL(String(input)).pathname;
    requests.push(path);
    if (requests.length === 1) {
      return Response.json(
        { code: "NOT_FOUND", error: `no route for GET ${path}` },
        { status: 404 }
      );
    }
    return Response.json({ items: [{ id: "handoff-1", phase: "implement" }], total: 1 });
  }) as typeof fetch;
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("fixture"),
    fetchImpl,
    {
      clock,
      sleep: async (ms) => {
        sleeps.push(ms);
      },
    }
  );
  const mark = clock.mark();
  expect(await settled("the read after its real sleep seam", client.listHandoffs("DSP-1"))).toEqual(
    [{ id: "handoff-1", phase: "implement" }]
  );
  expect(requests).toEqual(Array(2).fill("/api/v2/issues/DSP-1/handoffs"));
  expect(sleeps).toHaveLength(1);
  expect(sleeps[0]).toBeGreaterThanOrEqual(750);
  expect(sleeps[0]).toBeLessThanOrEqual(1_250);
  expect(clock.since(mark).armed).toEqual([]);
});
