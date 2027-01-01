import { expect, test } from "bun:test";
import { NO_ROUTE_RETRY_LONGEST_MS } from "@legion/contracts";
import { settled, until } from "@legion/test-fixtures/wait";
import { DIRECT_POST, directReplyStandIn } from "../../test/direct-reply-stand-in";
import { manualClock } from "../../test/manual-clock";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";
import type { NativeClock } from "../native/clock";

const input = { body: "the answer", attempt: 1, actor: { kind: "session" as const, id: "ses_fixture" } };
const makeClient = (clock: NativeClock, fetchImpl: typeof fetch, deadlineMs = 10_000) =>
  new DispatchClient("http://dispatch.test", bearerCredential("fixture"), fetchImpl, { clock, deadlineMs });

const stopped = (call: Promise<unknown>) => call.then(
  () => { throw new Error("the call unexpectedly succeeded"); },
  (error: Error) => error,
);

test("the ten-second pacing budget cuts the fourth pause without sending a fifth try", async () => {
  const clock = manualClock({ start: 0 });
  const standIn = directReplyStandIn(() => "unavailable");
  const call = stopped(makeClient(clock.scope("a"), standIn.fetchImpl).directReply(DIRECT_POST, input));
  await until("the first response", () => standIn.tries.length === 1);
  const pause = clock.pending().find(({ name }) => name === "Dispatch pacing budget");
  expect(pause).toMatchObject({ owner: "a/dispatch", due: 10_000, keepsAlive: false });
  const pending = await clock.armed("Dispatch write pause", { due: 1000 });
  expect(pending.owner).toMatch(/^a\/dispatch:.+/);
  let ended = false;
  void call.then(() => { ended = true; });
  await clock.advanceUntil("the write to end", () => ended, { owner: pending.owner, within: 10_000 });
  expect(clock.now()).toBe(10_000);
  expect(standIn.tries).toHaveLength(4);
  expect((await call).message).toContain("deadline ended it");
});

test("route recovery waits carry the write's own key", async () => {
  const clock = manualClock({ start: 0 });
  const standIn = directReplyStandIn((attempt) => attempt === 1 ? "older build" : "stored");
  const client = makeClient(clock.scope("route"), standIn.fetchImpl);
  const call = client.directReply(DIRECT_POST, input);
  let ended = false;
  void call.then(() => { ended = true; }, () => { ended = true; });
  await until("the older build response", () => standIn.tries.length === 1);
  expect(clock.pending().some(({ name }) => name === "Dispatch pacing budget")).toBe(true);
  const route = await clock.armed("Dispatch route wait");
  expect(route.owner).toMatch(/^route\/dispatch:.+/);
  await clock.advanceUntil("the route to answer", () => ended, { owner: route.owner, within: NO_ROUTE_RETRY_LONGEST_MS });
  expect(standIn.tries).toHaveLength(2);
  await call;
});

test.each([false, true])("another owner's drive leaves the held request live, then cuts retries: %s", async (retry) => {
  const clock = manualClock({ start: 0 });
  const hold = Promise.withResolvers<void>();
  const bStarted = Promise.withResolvers<AbortSignal | undefined>();
  const b = directReplyStandIn(() => retry ? "unavailable" : "stored");
  const bFetch = Object.assign(async (input: RequestInfo | URL, init?: RequestInit) => {
    bStarted.resolve(init?.signal ?? undefined);
    await hold.promise;
    init?.signal?.throwIfAborted();
    return b.fetchImpl(input, init);
  }, { preconnect: b.fetchImpl.preconnect });
  const result = makeClient(clock.scope("b"), bFetch, 500).directReply(DIRECT_POST, input);
  void result.catch(() => undefined);
  try {
    const signal = await settled("the held request to reach the transport", bStarted.promise);
    expect(signal).toBeDefined();
    expect(clock.pending()).toContainEqual(expect.objectContaining({ owner: "b/dispatch", due: 500 }));
    const a = directReplyStandIn((attempt) => attempt >= 2 ? "stored" : "unavailable");
    const first = makeClient(clock.scope("a"), a.fetchImpl).directReply(DIRECT_POST, input);
    let aDone = false;
    void first.then(() => { aDone = true; }, () => { aDone = true; });
    const pause = await clock.armed("Dispatch write pause", { owner: "a/dispatch:" });
    await clock.advanceUntil("client a to finish", () => aDone, { within: 20_000, owner: pause.owner });
    await first;
    expect(signal?.aborted).toBe(false);
    hold.resolve();
    if (retry) expect((await stopped(result)).message).toContain("deadline ended it");
    else await result;
    expect(b.tries).toHaveLength(1);
  } finally {
    hold.resolve();
  }
});
