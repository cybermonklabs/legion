import { describe, expect, test } from "bun:test";
import {
  type Bench,
  MINUTE,
  NEXT_SESSION,
  OTHER_SESSION,
  REVIEWER,
  rightsTo,
  SESSION,
} from "../../test/native/role-bench";
import {
  free,
  held,
  holdOf,
  newBench,
  runTo,
  THIRD_SESSION,
  told,
} from "../../test/native/role-cases";

const HOUR = 60 * MINUTE;
const BEAT = 90;
const isOurs = (bench: Bench) => {
  const hold = holdOf(bench);
  return hold?.session === SESSION && !hold.handedBack;
};
const about = (seconds: readonly number[]) => seconds.map((at) => expect.closeTo(at, 0));
const after = (from: number, step: number, count: number) =>
  Array.from({ length: count }, (_, i) => from + step * (i + 1));

const GIVEN_UP = {
  "has released": (bench: Bench) => void bench.program.mail.release(REVIEWER, "release"),
  "has handed back": (bench: Bench) => void bench.program.mail.release(REVIEWER, "hand_back"),
  "has lost": (bench: Bench) => void bench.service.give("reviewer", OTHER_SESSION),
  "is denied": (bench: Bench) => bench.program.signInAgain(rightsTo("OTHER")),
} as const;
const RUNS = { "has released": 1, "has handed back": 1, "has lost": 2, "is denied": 3 } as const;

async function givenUp(how: keyof typeof GIVEN_UP) {
  const bench = await held();
  const before = holdOf(bench);
  if (before === undefined) throw new Error("the role is not held");
  GIVEN_UP[how](bench);
  await runTo(bench, 15 * MINUTE);
  bench.hears();
  const last = bench.askedAt("read").at(-1) ?? 0;
  bench.forgetAsked();
  bench.logged.length = 0;
  return { bench, before, last };
}

describe("a role that the host has given up, after the 12 minutes of looks", () => {
  for (const how of Object.keys(GIVEN_UP) as (keyof typeof GIVEN_UP)[]) {
    test(`K24, 5: one that it ${how} gets one look each fourth heartbeat, and the host hears of no holder`, async () => {
      const { bench, last } = await givenUp(how);
      for (const session of [NEXT_SESSION, THIRD_SESSION, OTHER_SESSION]) {
        bench.service.give("reviewer", session);
        await bench.run(20 * MINUTE);
        free(bench);
        await bench.run(10 * MINUTE);
      }
      expect(bench.askedAt("read").slice(0, 14)).toEqual(about(after(last, 4 * BEAT, 14)));
      expect(bench.asked("claim", "release")).toEqual([]);
      expect([bench.hears(), bench.logged]).toEqual([[], []]);
    });

    for (const [when, back] of [
      ["an hour", HOUR],
      ["six hours", 6 * HOUR],
    ] as const) {
      test(`K24, ${RUNS[how]}: one that it ${how} is this session's again after ${when}, and is given up within seven minutes as the host last said`, async () => {
        const { bench, before } = await givenUp(how);
        await bench.run(back);
        bench.service.role("reviewer").restore(before);
        await bench.run(6 * MINUTE + 1);
        expect(isOurs(bench)).toBe(false);
        const mode = how === "has handed back" ? "hand_back" : "release";
        expect(bench.asked("claim", "release")).toEqual([
          `release reviewer ${mode} ${before.epoch}`,
        ]);
        expect([bench.hears(), bench.logged]).toEqual([[], []]);
      });
    }
  }

  for (const mode of ["release", "hand_back"] as const) {
    test(`K24, seventh run: each connection lasts 80 seconds, and a role that the host gave up by ${mode} is given up again within seven minutes`, async () => {
      const bench = await held();
      const before = holdOf(bench);
      if (before === undefined) throw new Error("the role is not held");
      const connections = async (count: number) => {
        for (let nth = 0; nth < count; nth += 1) {
          await bench.run(80);
          bench.program.loseConnection();
        }
      };
      void bench.program.mail.release(REVIEWER, mode);
      await connections(56);
      bench.forgetAsked().service.role("reviewer").restore(before);
      await connections(5);
      expect(isOurs(bench)).toBe(false);
      expect(bench.asked("claim", "release")).toEqual([`release reviewer ${mode} ${before.epoch}`]);
      expect(bench.hears()).toEqual([]);
    });
  }

  test("K24, 4: a look crosses the release and says nobody late, the lease goes back just after it, and the role is given up within seven minutes", async () => {
    const bench = await held();
    const before = holdOf(bench);
    if (before === undefined) throw new Error("the role is not held");
    await runTo(bench, 15 * MINUTE + 20);
    bench.random = 0.999;
    bench.forgetAsked().service.plan("release", { answer: { lateBy: 6_500 } });
    bench.service.plan("read", { answer: { lateBy: 2_000 } });
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(0.1);
    void bench.program.mail.holder(REVIEWER);
    while (bench.asked("read").length === 0) await bench.run(0.05);
    expect(holdOf(bench)).toBeUndefined();
    bench.service.role("reviewer").restore(before);
    await bench.run(7 * MINUTE);
    expect(isOurs(bench)).toBe(false);
    expect([bench.hears(), bench.logged]).toEqual([[], []]);
  });

  test("rule 11: a claim has won unseen before another session took the role, that lease is back after an hour, and it is released", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    await bench.run(1);
    bench.service.plan("claim", { answer: "lost" });
    bench.program.mail.want(REVIEWER);
    await bench.run(0.1);
    const unseen = holdOf(bench);
    if (unseen?.session !== SESSION) throw new Error("the claim has not won");
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(HOUR);
    expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
    bench.service.role("reviewer").restore(unseen);
    await bench.run(6 * MINUTE + 1);
    expect(isOurs(bench)).toBe(false);
    expect(bench.hears()).toEqual([]);
  });

  for (const how of ["has released", "has lost", "is denied"] as const) {
    test(`K24, 6: the looks at one that it ${how} have no answer for an hour, one goes with each heartbeat, and the host hears no silent`, async () => {
      const { bench, last } = await givenUp(how);
      bench.service.isSilentTo = (text) => text.startsWith("read");
      await bench.run(HOUR);
      const first = last + 4 * BEAT;
      const { length } = after(first, BEAT, Math.floor((bench.now - first) / BEAT));
      expect(bench.askedAt("read")).toEqual(about([first, ...after(first, BEAT, length)]));
      expect([bench.hears(), bench.logged]).toEqual([[], []]);
      bench.service.isSilentTo = () => false;
      bench.forgetAsked();
      await bench.run(16 * MINUTE);
      const [again = 0] = bench.askedAt("read");
      expect(again - first).toBeCloseTo((length + 1) * BEAT, 0);
      expect(bench.askedAt("read")).toEqual(about([again, ...after(again, 4 * BEAT, 2)]));
    });
  }

  test("rule 5: a look is told to wait 20 minutes, the next one goes with the first heartbeat after them, and the host hears no silent", async () => {
    const { bench, last } = await givenUp("has released");
    bench.service.plan("read", told(20 * MINUTE));
    await bench.run(40 * MINUTE);
    const first = last + 4 * BEAT;
    expect(bench.askedAt("read").slice(0, 3)).toEqual(
      about([first, first + 14 * BEAT, first + 18 * BEAT])
    );
    expect([bench.hears(), bench.logged]).toEqual([[], []]);
  });

  test("rule 11: the connection is lost before a look has its answer, and the heartbeat of the new one brings the next", async () => {
    const { bench, last } = await givenUp("has released");
    bench.service.plan("read", { answer: "lost" });
    await runTo(bench, last + 4 * BEAT + 1);
    bench.program.loseConnection();
    await bench.run(30);
    bench.program.loseConnection();
    await bench.run(5 * MINUTE);
    const first = last + 4 * BEAT;
    expect(bench.askedAt("read")).toEqual(about([first, first + 1]));
  });

  test("rule 11: the host asks who has the role, it hears of the holder, and the next look goes 5 minutes after that answer", async () => {
    const { bench } = await givenUp("has lost");
    bench.service.give("reviewer", THIRD_SESSION);
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual([`reviewer lost to ${THIRD_SESSION}`]);
    await bench.run(12 * MINUTE);
    const [asked = 0, next = 0] = bench.askedAt("read");
    expect(next - asked).toBeGreaterThanOrEqual(5 * MINUTE);
    expect(next - asked).toBeLessThan(5 * MINUTE + BEAT);
  });

  test("rule 11: a look finds this session's lease, the host claims the role before its answer comes, and holds it in the end", async () => {
    const { bench, before, last } = await givenUp("has released");
    bench.service.role("reviewer").restore(before);
    bench.service.plan("read", { answer: { lateBy: 2_000 } });
    await runTo(bench, last + 4 * BEAT + 1);
    bench.program.mail.want(REVIEWER);
    await bench.run(2 * MINUTE);
    expect(isOurs(bench)).toBe(true);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("rule 11: no release is answered, a new connection sends it twice around the heartbeat that a look is due with, and the look follows within 10 seconds", async () => {
    const bench = await held();
    await runTo(bench, 14 * BEAT);
    bench.service.isSilentTo = (text) => text.startsWith("release");
    void bench.program.mail.release(REVIEWER, "release");
    const beat = 18 * BEAT;
    await runTo(bench, beat - 4);
    bench.forgetAsked().program.break();
    bench.program.comeBack();
    await runTo(bench, beat + 10);
    expect(bench.askedAt("release")).toEqual(about([beat - 4, beat + 1]));
    expect(bench.askedAt("read")).toEqual(about([beat + 6]));
  });

  test("rule 11: a role that the host has only asked about gets no look of its own", async () => {
    const bench = newBench();
    bench.start({ roles: [] });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(HOUR);
    expect(bench.asked("read")).toHaveLength(1);
  });
});
