import { expect, test } from "bun:test";
import { tokenAnswerContextId } from "@legion/contracts/envoy-native";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { MemoryHub } from "../../test/native/memory-nats";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { Program } from "../../test/native/session-mail/bench";
import { MailLinks } from "../native/mail-links";
import type { SessionUnder } from "../native/session-rights";

async function contended() {
  const bench = new Bench();
  const tokens: ReturnType<typeof Promise.withResolvers<boolean>>[] = [];
  bench.refresh = () => {
    const token = Promise.withResolvers<boolean>();
    tokens.push(token);
    return token.promise;
  };
  bench.start();
  await bench.run(100);
  const other = new Program(bench.service, bench.clock, "p2", rightsTo("ACME", "OPS"));
  const { log_id, list_seq } = await other.known();
  if (list_seq === null) throw new Error("no list");
  await other.stored({ base: { log_id, list_seq } });
  const before = bench.calls("list").length;
  bench.mail.change([{ id: "x", topic: "notifications.dispatch.ACME-1.>", kind: "follow" }]);
  await bench.run(100);
  return { bench, tokens, before };
}

test("S3 rights link U1: a list under other rights waits for a new token, then goes out alone", async () => {
  const { bench, tokens, before } = await contended();
  expect(bench.calls("list")).toHaveLength(before + 1);
  expect(tokens).toHaveLength(1);
  tokens[0]?.resolve(true);
  await bench.run(100);
  expect(bench.calls("list")).toHaveLength(before + 3);
  expect(tokens).toHaveLength(1);
  expect(bench.news.some(({ answered }) => answered.includes("x"))).toBe(true);
  expect(bench.broken()).toEqual([]);
  bench.mail.crash();
});

test("S3 rights link U2: mail is read and its receipt goes out while the token fails", async () => {
  const { bench, tokens } = await contended();
  const lists = bench.calls("list").length;
  const receipts = bench.calls("receipt").length;
  tokens[0]?.reject(new Error("no token"));
  await bench.run(100);
  bench.store(1);
  await bench.run(90_000);
  expect(bench.seen).toEqual(["m1"]);
  expect(bench.calls("receipt").length).toBeGreaterThan(receipts);
  expect(bench.calls("list")).toHaveLength(lists);
  bench.mail.crash();
});

test("S3 rights link U3: both times are those at which the heartbeat went out", async () => {
  const bench = new Bench();
  bench.start();
  await bench.run(100);
  bench.service.plan("heartbeat", { answer: { lateBy: 500 } });
  await bench.run(90_800);
  const status = bench.mail.status();
  expect(status?.listConfirmedAt).toBe(bench.startedAt + 90_000);
  expect(status?.nothingMissingAt.get(SESSION)).toBe(bench.startedAt + 90_000);
  bench.mail.crash();
});

test("S3 rights link U4: up and rights carry the context and the rights of the one connection", async () => {
  const clock = new Timeline(0, 30);
  const hub = new MemoryHub(clock);
  const heard: (readonly [string, SessionUnder])[] = [];
  let rights = rightsTo("ACME");
  let changed = () => {};
  const links = new MailLinks({
    session: SESSION,
    process: "p1",
    clock,
    random: () => 0,
    presence: () => HUB_PRESENCE,
    log: () => {},
    signIn: async () => {
      const stated = rights;
      return {
        connection: hub.connect(),
        rights: stated,
        current: () => stated === rights,
        follow: (tell) => {
          changed = tell;
          return () => {};
        },
      };
    },
  });
  links.start({
    up: (under) => heard.push(["up", under]),
    rights: (under) => heard.push(["rights", under]),
    down: () => {},
    rightsEnd: () => {},
    noRights: () => {},
    heartbeatUp: () => {},
    push: () => {},
  });
  await clock.runUntil(0);
  const first = rights;
  rights = rightsTo("ACME", "OPS");
  changed();
  await clock.runUntil(0);
  expect(heard).toEqual([
    ["up", { context_id: tokenAnswerContextId(first, SESSION), rights: first }],
    ["rights", { context_id: tokenAnswerContextId(rights, SESSION), rights }],
  ]);
  links.close();
});

test("S3 rights link U5: for an hour beside a program that writes its list every five minutes, each due list is stored within a minute", async () => {
  const MINUTE = 60_000;
  const bench = new Bench();
  let tokens = 0;
  bench.refresh = async () => {
    tokens += 1;
    return true;
  };
  bench.start();
  await bench.run(100);
  const other = new Program(bench.service, bench.clock, "p2", rightsTo("ACME", "OPS"));
  const waits: number[] = [];
  for (let round = 0; round < 12; round++) {
    const { log_id, list_seq } = await other.known();
    if (list_seq === null) throw new Error("no list");
    await other.stored({ start: round === 0, base: { log_id, list_seq } });
    const storedAt = bench.clock.now();
    bench.store(round + 1);
    while (bench.seen.length <= round) await bench.run(1_000);
    waits.push(bench.clock.now() - storedAt);
    await bench.run(storedAt + 5 * MINUTE - bench.clock.now());
  }
  const answers = bench.sent.flatMap(({ at, data }) => {
    const text = new TextDecoder().decode(data);
    const status = /"status":"(stored|changed)"/.exec(text)?.[1];
    return status === undefined ? [] : [{ at: at - bench.startedAt, status }];
  });
  const stored = answers.filter(({ status }) => status === "stored").map(({ at }) => at);
  const late = stored.slice(2).map((at, index) => at - (stored[index + 1] ?? 0) - 10 * MINUTE);
  expect(late).toHaveLength(5);
  expect(Math.max(...late)).toBeLessThan(MINUTE);
  expect(Math.min(...late)).toBeGreaterThanOrEqual(0);
  expect(tokens).toBeLessThanOrEqual(6);
  expect(Math.max(...waits)).toBeLessThanOrEqual(91_000);
  expect(bench.broken()).toEqual([]);
  bench.mail.crash();
});
