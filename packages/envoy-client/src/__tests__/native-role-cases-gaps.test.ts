import { describe, expect, test } from "bun:test";
import { type Bench, MINUTE, names } from "../../test/native/role-bench";
import { held } from "../../test/native/role-cases";

const SLOW = { request: { lateBy: 500 } };
const roleOf = (bench: Bench) => bench.service.role("reviewer");
const placeOf = (bench: Bench) => Number(roleOf(bench).mail[0]?.copy.seq ?? 0n) - 1;
const numbered = (name: string, count: number) =>
  Array.from({ length: count }, (_, at) => `${name}${at + 1}`);

function stored(bench: Bench, texts: readonly string[]): void {
  for (const text of texts) bench.service.store(text, { push: false });
}

function mailboxLost(bench: Bench, gapAt: number, mail: Readonly<Record<string, number>>): void {
  const role = roleOf(bench);
  role.mail = [];
  stored(bench, Object.keys(mail));
  const seqs = Object.values(mail);
  role.mail = role.mail.map((one, at) => ({
    ...one,
    copy: { ...one.copy, seq: BigInt(seqs[at] ?? 0) },
  }));
  role.gapAt = gapAt;
}

const fromOne = (texts: readonly string[]) =>
  Object.fromEntries(texts.map((text, at) => [text, at + 1]));
const readsFromStart = (bench: Bench) =>
  bench.asked("catchup").filter((text) => text.endsWith(" after 0"));

async function betweenTwoPages(pageSize: number, open?: string) {
  const bench = await held();
  bench.host = (what) => (what === open ? "open" : "handled");
  bench.service.pageSize = pageSize;
  stored(bench, numbered("old", pageSize + 1));
  const place = placeOf(bench) + pageSize;
  bench.service.plan("catchup", {}, SLOW);
  bench.service.push("reviewer");
  await bench.run(0.3);
  expect(bench.hears()).toEqual(numbered("old", pageSize));
  bench.forgetAsked();
  return { bench, place };
}

describe("a page that shows a new gap", () => {
  test("the mailbox is lost between two pages, one message is stored below the place and two above it, and the host gets the gap and the three in order", async () => {
    const { bench, place } = await betweenTwoPages(2);
    mailboxLost(bench, 100, { m1: 1, m2: place + 1, m3: place + 2 });
    await bench.run(5);
    expect(bench.hears()).toEqual(["gap 100", "m1", "m2", "m3"]);
    expect(readsFromStart(bench)).toHaveLength(1);
  });

  test("the mailbox is lost before a push, and the host gets the gap and the three in order", async () => {
    const bench = await held("old1", "old2");
    mailboxLost(bench, 100, { m1: 1, m2: 8, m3: 9 });
    bench.service.push("reviewer");
    await bench.run(5);
    expect(bench.hears()).toEqual(["gap 100", "m1", "m2", "m3"]);
  });

  test("the host takes a minute to save the gap before 250 messages, and one read goes from the start", async () => {
    const { bench } = await betweenTwoPages(100);
    bench.host = (what) => (what.startsWith("gap") ? "open" : "handled");
    mailboxLost(bench, 100, fromOne(names(1, 250)));
    await bench.run(MINUTE);
    expect(readsFromStart(bench)).toHaveLength(1);
    bench.answer("gap 100", "handled");
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(["gap 100", ...names(1, 250)]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("a message with a high number still waits when the mailbox is lost, and the host gets it, then the gap, then the new ones", async () => {
    const bench = await held(...numbered("old", 20));
    bench.host = () => "not-now";
    bench.service.store("late");
    await bench.run(1);
    expect(bench.hears()).toEqual(["late"]);
    bench.host = () => "handled";
    mailboxLost(bench, 100, fromOne(names(1, 3)));
    bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual(["late", "gap 100", "m1", "m2", "m3"]);
  });

  test("four messages wait when the mailbox is lost, the next page begins at the 21st of 25 new ones, and the host gets the four, the gap and the 25 in order", async () => {
    const bench = await held();
    bench.host = () => "open";
    bench.service.pageSize = 20;
    stored(bench, numbered("old", 30));
    const first = placeOf(bench) + 1;
    roleOf(bench).mail = roleOf(bench).mail.map((one) => ({
      ...one,
      copy: { ...one.copy, seq: one.copy.seq - BigInt(first - 1) },
    }));
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(numbered("old", 16));
    mailboxLost(bench, 100, fromOne(names(1, 25)));
    bench.host = () => "handled";
    for (const text of numbered("old", 16)) bench.answer(text, "handled");
    await bench.run(5);
    expect(bench.hears()).toEqual([...numbered("old", 20).slice(16), "gap 100", ...names(1, 25)]);
  });

  test("the mailbox is lost while the library holds four messages, the connection breaks before the host has taken them, and the host hears of the gap on the new one", async () => {
    const bench = await held();
    bench.host = () => "open";
    bench.service.pageSize = 20;
    stored(bench, numbered("old", 20));
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(numbered("old", 16));
    mailboxLost(bench, 100, fromOne(names(1, 3)));
    bench.program.loseConnection();
    bench.host = () => "handled";
    await bench.run(5);
    for (const text of numbered("old", 16)) bench.answer(text, "handled");
    await bench.run(5);
    expect(bench.hears()).toEqual(["gap 100", "m1", "m2", "m3"]);
  });

  test("a message is put off while the page that shows the gap is out, and the host gets it again, then the gap, then the new ones", async () => {
    const { bench } = await betweenTwoPages(2, "old2");
    mailboxLost(bench, 100, fromOne(names(1, 3)));
    bench.host = () => "handled";
    bench.answer("old2", "not-now");
    await bench.run(10);
    expect(bench.hears()).toEqual(["old2", "gap 100", "m1", "m2", "m3"]);
    expect(readsFromStart(bench)).toHaveLength(1);
  });

  test("rule 10: page after page shows a new gap, the first read from the start goes at once, the next ones after 5 and 10 seconds, and at once again after a quiet minute", async () => {
    const bench = await held();
    bench.service.pageSize = 2;
    const waits: number[] = [];
    for (const [gapAt, quiet] of [
      [100, 0],
      [200, 0],
      [300, 0],
      [400, MINUTE],
    ] as const) {
      await bench.run(quiet);
      stored(bench, numbered(`after ${gapAt}, `, 4));
      bench.forgetAsked();
      bench.service.plan("catchup", {}, SLOW);
      bench.service.push("reviewer");
      await bench.run(0.3);
      roleOf(bench).gapAt = gapAt;
      await bench.run(20);
      expect(readsFromStart(bench)).toHaveLength(2);
      const [, dropped = 0, again = 0] = bench.askedAt("catchup");
      waits.push(again - dropped - 0.5);
    }
    const [once, second, third, later] = waits;
    expect([once, later]).toEqual([expect.closeTo(0, 1), expect.closeTo(0, 1)]);
    expect(second).toBeWithin(5, 6.3);
    expect(third).toBeWithin(10, 12.6);
  });
});
