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

async function untilReadFromStart(bench: Bench, reads = 1, seconds = 5) {
  const until = bench.now + seconds;
  while (bench.now < until && readsFromStart(bench).length < reads) await bench.run(0.05);
  expect(readsFromStart(bench)).toHaveLength(reads);
}

async function heldWith(savedGap: number | null) {
  const bench = await held();
  roleOf(bench).gapAt = savedGap;
  bench.service.push("reviewer");
  await bench.run(1);
  expect(bench.hears()).toEqual(savedGap === null ? [] : [`gap ${savedGap}`]);
  return bench;
}

async function betweenTwoPages(pageSize: number, open?: string, savedGap: number | null = null) {
  const bench = await heldWith(savedGap);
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
  test("G5, 1: the mailbox is lost between two pages, one message is stored below the place and two above it, and the host gets the gap and the three in order", async () => {
    const { bench, place } = await betweenTwoPages(2);
    mailboxLost(bench, 100, { m1: 1, m2: place + 1, m3: place + 2 });
    await bench.run(5);
    expect(bench.hears()).toEqual(["gap 100", "m1", "m2", "m3"]);
    expect(readsFromStart(bench)).toHaveLength(1);
  });

  test("G5, 1: the host has saved a gap, the mailbox goes back to a time from before it between two pages, and the host gets the older gap and the three in order", async () => {
    const { bench, place } = await betweenTwoPages(2, undefined, 200);
    mailboxLost(bench, 100, { m1: 1, m2: place + 1, m3: place + 2 });
    await bench.run(5);
    expect(bench.hears()).toEqual(["gap 100", "m1", "m2", "m3"]);
    expect(readsFromStart(bench)).toHaveLength(1);
    roleOf(bench).gapAt = 200;
    bench.service.store("m4");
    await bench.run(5);
    expect(bench.hears()).toEqual(["m4"]);
  });

  test("G5, 2: the mailbox is lost before a push, and the host gets the gap and the three in order", async () => {
    const bench = await held("old1", "old2");
    mailboxLost(bench, 100, { m1: 1, m2: 8, m3: 9 });
    bench.service.push("reviewer");
    await bench.run(5);
    expect(bench.hears()).toEqual(["gap 100", "m1", "m2", "m3"]);
  });

  test("G5, 3: the host takes a minute to save the gap before 250 messages, and one read goes from the start", async () => {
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

  test("G5, 4: a message with a high number still waits when the mailbox is lost, and the host gets it, then the gap, then the new ones", async () => {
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

  test("G5, 5: four messages wait when the mailbox is lost, the next page begins at the 21st of 25 new ones, and the host gets the four, the gap and the 25 in order", async () => {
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

  for (const [before, savedGap] of [
    ["", null],
    ["the host has saved a gap of a later time, ", 200],
  ] as const) {
    for (const [run, what, word] of [
      [7, "while the host works on the gap", "open"],
      [8, "after the host has put the gap off", "not-now"],
    ] as const) {
      test(`G5, ${run}: ${before}the connection breaks before the read from the start is answered, ${what}, and the host gets each message once and in order`, async () => {
        const { bench } = await betweenTwoPages(2, undefined, savedGap);
        bench.host = (what) => (what.startsWith("gap") ? word : "handled");
        mailboxLost(bench, 100, fromOne(names(1, 5)));
        bench.service.plan("catchup", SLOW, { request: "lost" });
        await untilReadFromStart(bench);
        await bench.run(0.1);
        expect(bench.hears()).toEqual(["gap 100"]);
        bench.program.loseConnection();
        if (word === "open") bench.answer("gap 100", "handled");
        bench.host = () => "handled";
        await bench.run(MINUTE);
        expect(bench.hears()).toEqual([...(word === "open" ? [] : ["gap 100"]), ...names(1, 5)]);
        expect(bench.service.waiting()).toBe(0);
      });
    }

    test(`G5, 9: ${before}the connection breaks before the read from the start is answered, the host has 16 messages open and has not heard of the gap, and it gets the gap and each message once`, async () => {
      const bench = await heldWith(savedGap);
      bench.host = () => "open";
      bench.service.pageSize = 16;
      stored(bench, numbered("old", 20));
      bench.service.plan("catchup", {}, SLOW);
      bench.service.push("reviewer");
      await bench.run(0.3);
      expect(bench.hears()).toEqual(numbered("old", 16));
      bench.forgetAsked();
      mailboxLost(bench, 100, fromOne(names(1, 5)));
      bench.service.plan("catchup", { request: "lost" });
      await untilReadFromStart(bench);
      expect(bench.hears()).toEqual([]);
      bench.program.loseConnection();
      bench.host = () => "handled";
      await bench.run(1);
      for (const text of numbered("old", 16)) bench.answer(text, "handled");
      await bench.run(MINUTE);
      expect(bench.hears()).toEqual(["gap 100", ...names(1, 5)]);
      expect(bench.service.waiting()).toBe(0);
    });
  }

  for (const word of ["open", "not-now"] as const) {
    test(`G5, tenth run: the mailbox is restored twice, the second gap is put off, the connection breaks, the host ${word === "open" ? "still has the first gap open" : "then puts the first gap off"}, and all that it has not had comes in order`, async () => {
      const bench = await heldWith(null);
      const words = { "gap 100": "open", "gap 200": "not-now" } as const;
      bench.host = (what) => (what === "gap 100" || what === "gap 200" ? words[what] : "handled");
      mailboxLost(bench, 100, fromOne(names(1, 2)));
      bench.service.push("reviewer");
      await bench.run(1);
      expect(bench.hears()).toEqual(["gap 100", ...names(1, 2)]);
      mailboxLost(bench, 200, fromOne(names(3, 5)));
      bench.service.push("reviewer");
      await bench.run(1);
      expect(bench.hears()).toEqual(["gap 200"]);
      bench.program.loseConnection();
      if (word === "not-now") bench.answer("gap 100", word);
      bench.host = () => "handled";
      await bench.run(MINUTE);
      const again = word === "open" ? [] : ["gap 100"];
      expect(bench.hears()).toEqual([...again, "gap 200", ...names(3, 5)]);
      expect(bench.service.waiting()).toBe(0);
    });
  }

  test("G5, eleventh run: one message is open at the host, the mailbox is restored, the connection breaks, and the gap and the new messages come beside that message", async () => {
    const bench = await heldWith(null);
    bench.host = (what) => (what === "old1" ? "open" : "handled");
    stored(bench, ["old1"]);
    bench.service.push("reviewer");
    await bench.run(1);
    mailboxLost(bench, 100, fromOne(names(1, 3)));
    bench.program.loseConnection();
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(["old1", "gap 100", ...names(1, 3)]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("G5, 6: page after page shows a new gap, the first read from the start goes at once, the next ones after pauses that double up to a minute, and at once again after a quiet minute", async () => {
    const bench = await held();
    bench.service.pageSize = 2;
    const pauses = [0, 5, 10, 20, 40, 60, 60, 60, 0];
    for (const [nth, pause] of pauses.entries()) {
      const isLast = nth === pauses.length - 1;
      await bench.run(isLast ? MINUTE : 0);
      stored(bench, numbered(`after ${nth}, `, 4));
      bench.forgetAsked();
      bench.service.plan("catchup", {}, SLOW);
      bench.service.push("reviewer");
      await bench.run(0.3);
      roleOf(bench).gapAt = nth + 1;
      await untilReadFromStart(bench, 2, 2 * MINUTE);
      await bench.run(1);
      const [, dropped = 0, again = 0] = bench.askedAt("catchup");
      expect([nth, again - dropped - 0.5]).toEqual([nth, expect.closeTo(pause, 1)]);
    }
  });
});
