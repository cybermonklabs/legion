import { expect, test } from "bun:test";
import { decodeHeartbeatRequest, decodeSessionListRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

const id = (n: number) => n.toString(16).padStart(64, "0");

const listEnds = (bench: Bench) =>
  bench.calls("list").filter(({ request }) => "end" in decodeSessionListRequest(request.body))
    .length;

const presenceEnds = (bench: Bench) =>
  bench.sent.filter(
    ({ subject, data }) =>
      subject.startsWith("envoy.catchup.v1.heartbeat.") &&
      "end" in decodeHeartbeatRequest(data, SESSION)
  ).length;

async function opened() {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(100);
  expect(bench.service.list(SESSION)).toBeDefined();
  return { bench, mail };
}

test("an end after a finished stop is refused, and the session's list stays", async () => {
  const { bench, mail } = await opened();
  const closed = mail.close(5_000);
  await bench.run(5_000);
  await closed;
  await expect(mail.end(5_000)).rejects.toThrow("has finished, so it can no longer end");
  await bench.run(10_000);
  expect(listEnds(bench)).toBe(0);
  expect(bench.service.list(SESSION)).toBeDefined();
});

test("an end while the stop waits for an open message ends the session, and gives what was handled", async () => {
  const { bench, mail } = await opened();
  bench.hold = "session";
  bench.service.plan("receipt", ...Array.from({ length: 20 }, () => ({ answer: "lost" as const })));
  for (const n of [1, 2]) bench.store(n);
  await bench.run(100);
  bench.answer("m1", "handled");
  const closed = mail.close(5_000);
  await bench.run(200);
  const ended = mail.end(5_000);
  await bench.run(5_000);
  await closed;
  expect(await ended).toEqual({ handled: [id(1)] });
  expect(bench.service.list(SESSION)).toBeUndefined();
});

test("an end is still taken after the stop has sent the presence's end and waits for its answer", async () => {
  const { bench, mail } = await opened();
  bench.service.plan("heartbeat", { answer: { lateBy: 200 } });
  bench.service.plan("list", { request: "lost" });
  let isClosed = false;
  const closed = mail.close(5_000).then(() => {
    isClosed = true;
  });
  await bench.run(100);
  expect(presenceEnds(bench)).toBe(1);
  expect(isClosed).toBe(false);
  const ended = mail.end(5_000);
  await bench.run(5_000);
  await closed;
  expect(await ended).toEqual({ handled: [] });
  expect(bench.service.list(SESSION)).toBeUndefined();
});

test("a second end gives what the first gave, also when all is over", async () => {
  const { bench, mail } = await opened();
  bench.service.plan("receipt", ...Array.from({ length: 20 }, () => ({ answer: "lost" as const })));
  bench.store(1);
  await bench.run(100);
  const first = mail.end(5_000);
  const second = mail.end(5_000);
  await bench.run(5_000);
  expect(await first).toEqual({ handled: [id(1)] });
  expect(await second).toEqual({ handled: [id(1)] });
  expect(await mail.end()).toEqual({ handled: [id(1)] });
  expect(listEnds(bench)).toBeGreaterThan(0);
  await mail.close();
});

test("EN1: a presence whose end is answered later than its next try goes out ends with the first answer", async () => {
  const { bench, mail } = await opened();
  bench.service.plan(
    "heartbeat",
    ...Array.from({ length: 9 }, () => ({ answer: { lateBy: 300 } }))
  );
  const from = bench.clock.now();
  let closedAt = 0;
  const closed = mail.close(5_000).then(() => {
    closedAt = bench.clock.now();
  });
  await bench.run(5_000);
  await closed;
  expect(presenceEnds(bench)).toBeGreaterThan(1);
  expect(closedAt - from).toBeLessThan(350);
  expect(bench.service.list(SESSION)).toBeDefined();
});

test("an end runs to the bound that the host gave it, and takes the host's word until then", async () => {
  const { bench, mail } = await opened();
  const lost = Array.from({ length: 40 }, () => ({ answer: "lost" as const }));
  for (const verb of ["list", "receipt"] as const) bench.service.plan(verb, ...lost);
  bench.hold = "session";
  bench.store(1);
  await bench.run(100);
  const from = bench.clock.now();
  let endedAt: number | undefined;
  const ended = mail.end(20_000).finally(() => {
    endedAt = bench.clock.now();
  });
  await bench.run(12_000);
  expect(endedAt).toBeUndefined();
  bench.answer("m1", "handled");
  await bench.run(8_000);
  expect(await ended).toEqual({ handled: [id(1)] });
  expect((endedAt ?? 0) - from).toBe(20_000);
});

test.each([
  { verb: "receipt", word: "handled" },
  { verb: "refuse", word: "never" },
] as const)(
  "rule 14: a stop whose first $verb hears an answer that cannot be read waits for the second, and the next program gets neither message",
  async ({ verb, word }) => {
    const { bench, mail } = await opened();
    bench.hold = "session";
    for (const n of [1, 2]) bench.store(n);
    await bench.run(100);
    expect(bench.seen).toEqual(["m1", "m2"]);
    const from = bench.clock.now();
    let closedAt = 0;
    const closed = mail.close(10_000).then(() => {
      closedAt = bench.clock.now() - from;
    });
    await bench.run(4_000);
    const count = bench.calls(verb).length;
    const unread = { answer: { raw: "no JSON" } };
    bench.service.plan(verb, ...(verb === "receipt" ? [unread] : [unread, unread]));
    for (const text of ["m1", "m2"]) bench.answer(text, word);
    await bench.run(6_000);
    await closed;
    expect(bench.calls(verb).length).toBeGreaterThan(count + 1);
    expect(closedAt).toBeGreaterThanOrEqual(7_000);
    expect(closedAt).toBeLessThan(8_000);
    expect(presenceEnds(bench)).toBe(1);
    bench.seen.length = 0;
    bench.saved = { isNew: false };
    const next = bench.session();
    await bench.run(1_000);
    expect(bench.seen).toEqual([]);
    bench.store(3);
    await bench.run(1_000);
    expect(bench.seen).toEqual(["m3"]);
    await next.close(0);
  }
);
