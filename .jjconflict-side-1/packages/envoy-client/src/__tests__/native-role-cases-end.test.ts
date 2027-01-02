import { describe, expect, test } from "bun:test";
import { encodeRoleCatchupAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
import {
  type Bench,
  MINUTE,
  names,
  OTHER_SESSION,
  REVIEWER,
  rightsTo,
  SESSION,
  TESTER,
} from "../../test/native/role-bench";
import {
  epochOf,
  held,
  heldWithOpen,
  holdOf,
  idle,
  isFree,
  isKept,
  newBench,
  runTo,
  THIRD_SESSION,
  told,
} from "../../test/native/role-cases";

const UNAVAILABLE = '{"protocol":1,"result":"unavailable","retry_after_ms":60000}';
describe("the end", () => {
  test("E1: a bounded end confirms completed work ends presence and retains both roles", async () => {
    for (const [within, wordAt, firstEndIs] of [
      [undefined, 2, "lost"],
      [undefined, undefined, "lost"],
      [1_000, undefined, "lost"],
      [1_000, undefined, { refusal: { code: "unavailable", retry_after_ms: 20_000 } }],
    ] as const) {
      const bench = newBench();
      bench.host = () => "open";
      bench.start({ roles: [REVIEWER, TESTER] });
      await bench.run(1);
      bench.service.store("m1");
      await bench.run(87);
      bench.forgetAsked().service.plan("end", { answer: firstEndIs });
      const start = bench.now;
      const closed = bench.program.mail.close(within);
      if (wordAt !== undefined) {
        await bench.run(wordAt);
        bench.answer("m1", "handled");
      }
      await bench.run(10);
      await closed;
      const asked = bench.asked();
      const lastEnd = Math.max(...bench.askedAt("end"));
      expect(lastEnd - start).toBeLessThan((within ?? 10_000) / 1_000);
      expect(asked.slice(asked.indexOf("end"))).toEqual(["end", "end"]);
      expect(bench.asked("release")).toEqual([]);
      expect(bench.asked("receipt")).toHaveLength(wordAt === undefined ? 0 : 1);
      expect(isFree(bench)).toBe(false);
      expect(bench.service.isLive(SESSION, "process-1")).toBe(false);
    }
  });

  test("E1: a second end with one second comes while the first has twenty, and nothing is answered", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.isSilentTo = () => true;
    const first = bench.program.mail.close(20_000);
    await bench.run(1);
    const from = bench.now;
    const endedAt: number[] = [];
    const second = bench.program.mail.close(1_000);
    for (const end of [first, second]) void end.then(() => endedAt.push(bench.now));
    await bench.run(30);
    expect(endedAt).toHaveLength(2);
    expect(Math.max(...endedAt) - from).toBeLessThanOrEqual(1.01);
    const ends = bench.askedAt("end");
    expect(ends.length).toBeGreaterThan(0);
    for (const at of ends) expect(at - from).toBeLessThanOrEqual(1);
    expect(bench.asked("release")).toEqual([]);
  });

  test("E1: an end that takes longer than the pause between two tries", async () => {
    const bench = await held();
    await bench.run(1);
    const late = { answer: { lateBy: 300 } };
    bench.forgetAsked().service.plan("end", late, late, late);
    const start = bench.now;
    let endedAt: number | undefined;
    void bench.program.mail.close().then(() => {
      endedAt = bench.now;
    });
    await bench.run(10);
    expect((endedAt ?? Infinity) - start).toBeLessThan(1);
    expect(bench.asked("end").length).toBeLessThan(4);
    expect(bench.service.isLive(SESSION, "process-1")).toBe(false);
  });

  test("E1: an end while the last heartbeat has no answer yet", async () => {
    for (const lateBy of [100, 500, 3_000]) {
      const bench = newBench();
      bench.start();
      await bench.run(89.9);
      bench.forgetAsked().service.plan("heartbeat", { request: { lateBy } });
      while (bench.asked("heartbeat").length === 0) await bench.run(0.005);
      const from = bench.now;
      const closed = bench.program.mail.close();
      await bench.run(10);
      await closed;
      expect(bench.asked("heartbeat", "end")).toEqual(["heartbeat", "end", "end"]);
      expect(bench.askedAt("end").at(-1)).toBeCloseTo(from + Math.max(lateBy, 250) / 1_000, 1);
      expect(bench.service.isLive(SESSION, "process-1")).toBe(false);
    }
  });

  test("E2: a definite release answer ends the hold and unavailable does not", async () => {
    for (const answer of ["done", "superseded", "claim_again", "unavailable"]) {
      const bench = await held();
      if (answer === "superseded") bench.service.give("reviewer", OTHER_SESSION);
      if (answer === "claim_again") bench.service.loseLeases();
      if (answer === "unavailable") {
        bench.service.plan("release", { answer: { raw: UNAVAILABLE } });
      }
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(20 * MINUTE);
      const other = bench.service.role("reviewer").hold?.session === OTHER_SESSION;
      expect(isFree(bench) || other).toBe(true);
      expect(bench.asked("release")).toHaveLength(answer === "unavailable" ? 2 : 1);
      expect(bench.asked("claim", "catchup")).toEqual([]);
    }
  });

  test("E3: a release waits for open host calls and receipts within its bound", async () => {
    const bench = await heldWithOpen(...names(1, 5));
    bench.service.plan("receipt", { request: "lost" }, { request: "lost" });
    bench.answer("m1", "handled");
    bench.answer("m2", "handled");
    await bench.run(2);
    void bench.program.mail.release(REVIEWER, "release");
    bench.service.store("m6");
    await bench.run(1);
    expect(bench.asked("release", "catchup")).toEqual([]);
    for (const name of names(3, 5)) bench.answer(name, "handled");
    await bench.run(1);
    expect(bench.asked("release")).toEqual([]);
    await bench.run(5);
    const ends = bench.asked("receipt", "release").map((text) => text.split(" ").at(-1));
    expect(ends).toEqual([...names(1, 5), "m1", "m2", String(epochOf(bench))]);
    expect([bench.hears(), bench.service.waiting()]).toEqual([[], 1]);

    const stuck = await heldWithOpen("m1");
    const taken = stuck.program.mail.release(REVIEWER, "release");
    await stuck.run(9);
    expect(isFree(stuck)).toBe(false);
    await stuck.run(3);
    expect(isFree(stuck)).toBe(true);
    expect(await taken).toBe("taken");
  });

  const between: Readonly<Record<string, (bench: Bench) => Promise<unknown>>> = {
    "at once": async () => {},
    "over a break": async (bench) => {
      bench.program.break();
      await bench.run(1);
      bench.program.comeBack();
    },
    "under new rights": async (bench) => bench.program.signInAgain(rightsTo("ACME", "OPS")),
  };
  for (const [when, happens] of Object.entries(between)) {
    test(`E3: the host wants a role again whose release has not gone out, ${when}`, async () => {
      for (const isHandled of [true, false]) {
        for (const wish of ["softly", "by force", "by force, blind"]) {
          const bench = await heldWithOpen("m1");
          const epoch = epochOf(bench);
          bench.service.plan("receipt", { answer: { raw: UNAVAILABLE } });
          if (isHandled) bench.answer("m1", "handled");
          void bench.program.mail.release(REVIEWER, "release");
          await bench.run(1);
          await happens(bench);
          bench.forgetAsked();
          if (wish === "softly") bench.program.mail.want(REVIEWER);
          else bench.program.mail.take(REVIEWER, wish === "by force" ? epoch : undefined);
          await bench.run(1);
          const call = wish === "by force, blind" ? "read reviewer" : "claim reviewer soft";
          expect(bench.asked("claim", "read")[0]).toBe(call);
          expect(bench.asked("claim")).not.toContain("claim reviewer hard");
          expect(bench.hears()).toEqual(["reviewer held"]);
          if (!isHandled) bench.answer("m1", "handled");
          await bench.run(3 * MINUTE);
          expect([isHandled, wish, ...bench.asked("release"), ...bench.hears()]).toEqual([
            isHandled,
            wish,
          ]);
          expect([epochOf(bench), isKept(bench), bench.service.waiting()]).toEqual([
            epoch,
            true,
            0,
          ]);
        }
      }
    });
  }

  test("E3: a release that is taken back and said again without a connection", async () => {
    const bench = await heldWithOpen("m1", "m2");
    bench.service.plan("receipt", { request: "lost" }, { request: "lost" });
    bench.answer("m1", "handled");
    bench.answer("m2", "handled");
    await bench.run(1);
    bench.program.break();
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.forgetAsked().program.comeBack();
    await bench.run(3);
    const calls = bench.asked("receipt", "release", "claim").map((text) => text.split(" ")[0]);
    expect(calls).toEqual(["receipt", "receipt", "release"]);
    expect([isFree(bench), bench.service.waiting()]).toEqual([true, 0]);
  });

  test("E3: a release while the read for the host's question has no answer", async () => {
    const bench = await held();
    bench.service.isSilentTo = (text) => text.startsWith("read");
    void bench.program.mail.holder(REVIEWER);
    await bench.run(80);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(5);
    expect(isFree(bench)).toBe(true);
  });

  test("E3: a release while the claim after lost leases has won, and its answer is lost", async () => {
    for (const isReadOpen of [false, true]) {
      const bench = await heldWithOpen("m1");
      const step = async (verb: "read" | "claim") => {
        bench.forgetAsked();
        while (bench.asked(verb).length === 0) await bench.run(0.001);
      };
      bench.service.loseLeases();
      bench.service.plan("claim", { answer: "lost" });
      await step("read");
      if (isReadOpen) {
        void bench.program.mail.holder(REVIEWER);
        await bench.run(0.012);
        bench.service.give("reviewer", SESSION, "process-1");
        bench.service.plan("read", { answer: { lateBy: 1_000 } });
        await step("read");
      } else await step("claim");
      await bench.run(0.05);
      const won = epochOf(bench);
      const taken = bench.program.mail.release(REVIEWER, "release");
      bench.forgetAsked();
      await bench.run(7);
      expect(bench.asked("release", "receipt")).toEqual([]);
      bench.answer("m1", "handled");
      await bench.run(1);
      expect(bench.asked("receipt", "release").map((text) => text.split(" ")[0])).toEqual([
        "receipt",
        "release",
      ]);
      expect(bench.asked("release")[0]).toContain(String(won));
      expect([await taken, isFree(bench), bench.service.waiting()]).toEqual(["taken", true, 0]);
    }
  });

  for (const way of ["claims by force", "is told to wait", "has a receipt under way"] as const) {
    for (const when of ["before", "after"] as const) {
      test(`E3: lost leases, a won claim without an answer, a host that ${way}, and a message handled ${when} the release`, async () => {
        for (const late of way === "has a receipt under way" ? [1.5, 3, 4.5] : [0]) {
          const bench = await heldWithOpen("m1", "m2");
          bench.service.loseLeases();
          const raw = encodeRoleCatchupAnswer({ result: "unavailable", retry_after_ms: 60_000 });
          bench.service.plan("claim", { answer: "lost" }, { answer: { raw } });
          bench.forgetAsked();
          while (bench.asked("read").length === 0) await bench.run(0.001);
          if (late > 0) bench.service.plan("receipt", { request: { lateBy: late * 1_000 } });
          if (late > 0) bench.answer("m1", "handled");
          while (bench.asked("claim").length === 0) await bench.run(0.001);
          await bench.run(way === "is told to wait" ? 5.1 : Math.max(late, 0.1) + 0.05);
          if (way === "claims by force") bench.program.mail.take(REVIEWER);
          if (late === 0) bench.answer("m1", "handled");
          if (when === "before") bench.answer("m2", "handled");
          void bench.program.mail.release(REVIEWER, "release");
          await bench.run(6);
          const won = epochOf(bench);
          expect(bench.asked("release").length).toBe(when === "before" ? 1 : 0);
          if (when === "after") bench.answer("m2", "handled");
          await bench.run(1);
          expect(bench.asked("release")).toEqual([`release reviewer release ${won}`]);
          expect([isFree(bench), bench.service.waiting()]).toEqual([true, 0]);
        }
      });
    }
  }

  for (const word of ["handled", "never"] as const) {
    for (const when of ["before", "after"] as const) {
      test(`E3: no read is answered after a superseded, the host hears that the role is gone, and a later look names the session, with m2 ${word} ${when} that look`, async () => {
        const bench = await heldWithOpen("m1", "m2");
        const before = epochOf(bench);
        bench.service.loseLeases();
        const raw = encodeRoleCatchupAnswer({ result: "unavailable", retry_after_ms: 60_000 });
        bench.service.plan("claim", { answer: "lost" }, { answer: { raw } });
        bench.service.plan("receipt", { request: { lateBy: 1_500 } });
        bench.forgetAsked();
        while (bench.asked("read").length === 0) await bench.run(0.001);
        bench.answer("m1", "handled");
        while (bench.asked("claim").length === 0) await bench.run(0.001);
        bench.service.isSilentTo = (text) => text.startsWith("read");
        await bench.run(8);
        expect(bench.hears()).toEqual(["reviewer lost to nobody known"]);
        const won = epochOf(bench);
        expect(won).toBeGreaterThan(before);
        expect(isFree(bench)).toBe(false);
        if (when === "before") bench.answer("m2", word);
        bench.service.isSilentTo = () => false;
        bench.forgetAsked();
        for (let i = 0; i < 120 && bench.asked("receipt").length === 0; i += 1) await bench.run(1);
        await bench.run(5);
        if (when === "after") {
          expect(bench.asked("release")).toEqual([]);
          bench.answer("m2", word);
          await bench.run(1);
        }
        const end =
          word === "handled"
            ? `receipt reviewer ${won} m2`
            : `refuse reviewer ${won} m2 host_refused`;
        expect(bench.asked("receipt", "refuse", "release")).toEqual([
          `receipt reviewer ${won} m1`,
          end,
          `release reviewer release ${won}`,
        ]);
        expect([isFree(bench), bench.service.waiting(), bench.hears()]).toEqual([true, 0, []]);
      });
    }
  }

  test("E3: after a renewal that is under way the host's new wish still gets a claim of its own", async () => {
    const bench = await heldWithOpen("m1");
    bench.program.break();
    await bench.run(1);
    bench.service.plan("claim", { answer: { lateBy: 3_000 } });
    bench.program.comeBack();
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    await bench.run(2);
    expect(bench.asked("claim", "release")).toEqual(["claim reviewer soft", "claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("E3: by force from a holder that the host saw, the claim names that holder's epoch", async () => {
    const bench = await heldWithOpen("m1");
    void bench.program.mail.release(REVIEWER, "release");
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.program.mail.take(REVIEWER, other.epoch);
    await bench.run(1);
    expect(bench.asked("claim")).toEqual([`claim reviewer hard seen ${other.epoch}`]);
    expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
  });

  test("E3: a claim by force without an epoch, after a soft one, finds the role still held", async () => {
    const bench = await heldWithOpen("m1");
    void bench.program.mail.release(REVIEWER, "release");
    bench.service.plan("claim", { request: "lost" }, { request: "lost" });
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE / 2);
    expect(bench.asked("claim", "read")).toContain("read reviewer");
    expect(bench.hears()).toEqual(["reviewer held", "reviewer held"]);
  });

  const lostOrTold = {
    "whose request is lost": { request: "lost" },
    "whose answer is lost": { answer: "lost" },
    "that is told to wait": { answer: { raw: UNAVAILABLE } },
  } as const;
  for (const [what, fault] of Object.entries(lostOrTold)) {
    test(`K18: a release ${what} goes again with the host's last word`, async () => {
      for (const [first, last] of [
        ["release", "hand_back"],
        ["hand_back", "release"],
      ] as const) {
        const bench = await heldWithOpen();
        const epoch = epochOf(bench);
        bench.service.plan("release", fault);
        void bench.program.mail.release(REVIEWER, first);
        await bench.run(1);
        void bench.program.mail.release(REVIEWER, last);
        await bench.run(2 * MINUTE);
        expect(bench.asked("release")).toEqual([
          `release reviewer ${first} ${epoch}`,
          `release reviewer ${last} ${epoch}`,
        ]);
      }
    });
  }

  test("K18: the host's last word on a release holds, also once the host wants the role again", async () => {
    for (const lost of [{ request: "lost" }, { answer: "lost" }] as const) {
      for (const [first, last] of [
        ["release", "hand_back"],
        ["hand_back", "release"],
      ] as const) {
        const bench = await held();
        const epoch = epochOf(bench);
        bench.service.plan("release", lost);
        void bench.program.mail.release(REVIEWER, first);
        await bench.run(1);
        void bench.program.mail.release(REVIEWER, last);
        await bench.run(1);
        bench.program.mail.want(REVIEWER);
        await bench.run(MINUTE);
        expect(bench.asked("release")).toEqual([
          `release reviewer ${first} ${epoch}`,
          `release reviewer ${last} ${epoch}`,
        ]);
        expect(epochOf(bench)).toBeGreaterThan(epoch);
      }
    }
  });

  test("A1: a role that was handed back goes by release once a claim is answered not_allowed", async () => {
    const bench = await held();
    const epoch = epochOf(bench);
    bench.service.plan("release", { answer: { raw: UNAVAILABLE } });
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(5);
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(5);
    bench.program.mail.want(REVIEWER);
    await bench.run(2 * MINUTE);
    expect(bench.asked("release")).toEqual([
      `release reviewer hand_back ${epoch}`,
      `release reviewer release ${epoch}`,
    ]);
  });

  test("E3: on a new connection a release waits for the receipts that go before it", async () => {
    const plays = [
      { deadFor: 15, receipts: { request: { lateBy: 1_000 } }, goesAfter: 1 },
      { deadFor: 9, receipts: { request: { lateBy: 4_000 } }, goesAfter: 4 },
      { deadFor: 15, receipts: { request: "lost" }, goesAfter: 5 },
    ] as const;
    for (const { deadFor, receipts, goesAfter } of plays) {
      const bench = await heldWithOpen("m1", "m2");
      bench.program.break();
      bench.answer("m1", "handled");
      bench.answer("m2", "handled");
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(deadFor);
      bench.service.plan("receipt", receipts, receipts);
      bench.forgetAsked().program.comeBack();
      await bench.run(8);
      expect(isFree(bench)).toBe(true);
      const [release = 0] = bench.askedAt("release");
      const [receipt = 0] = bench.askedAt("receipt");
      expect(Math.round(release - receipt)).toBe(goesAfter);
      if (receipts.request !== "lost") expect(bench.service.waiting()).toBe(0);
    }
  });

  test("E3, eighth run: the host wants the role again, and on a new connection the repeated release waits for the receipt that goes before it", async () => {
    const LATE = { request: { lateBy: 4_000 } } as const;
    const LOST = { request: "lost" } as const;
    const plays = [
      { receipts: [{ request: { lateBy: 1_000 } }], goesAfter: 1 },
      { receipts: [LATE], goesAfter: 4 },
      { receipts: [LOST, LOST], goesAfter: 5 },
      { receipts: [{ answer: { raw: "{" } }], goesAfter: 5 },
      { receipts: [LATE], goesAfter: 4, isTakenBack: true },
      { receipts: [LOST, LOST], goesAfter: 5, isTakenBack: true },
    ] as const;
    for (const mode of ["release", "hand_back"] as const) {
      for (const { receipts, goesAfter, ...play } of plays) {
        const isTakenBack = "isTakenBack" in play;
        const bench = await heldWithOpen("m1");
        const before = epochOf(bench);
        bench.service.isSilentTo = () => true;
        bench.answer("m1", "handled");
        void bench.program.mail.release(REVIEWER, mode);
        await bench.run(11);
        expect(bench.asked("release")).toHaveLength(1);
        bench.program.break();
        bench.program.mail.want(REVIEWER);
        bench.service.isSilentTo = () => false;
        bench.service.plan("receipt", ...receipts);
        bench.forgetAsked().program.comeBack();
        await bench.run(1);
        if (isTakenBack) void bench.program.mail.release(REVIEWER, mode);
        await bench.run(14);
        const [releasedAt = 0] = bench.askedAt("release");
        const [receiptAt = 0] = bench.askedAt("receipt");
        expect([mode, Math.round(releasedAt - receiptAt)]).toEqual([mode, goesAfter]);
        expect(bench.asked("claim")).toHaveLength(isTakenBack ? 0 : 1);
        expect(isKept(bench)).toBe(!isTakenBack);
        expect(epochOf(bench) > before).toBe(!isTakenBack);
        await bench.run(MINUTE);
        expect(bench.service.waiting()).toBe(isTakenBack && goesAfter === 5 ? 1 : 0);
        expect(bench.hears()).toEqual(isTakenBack ? [] : ["reviewer held"]);
      }
    }
  });

  test("E3: a release is told to wait, the host claims again, and a later release waits for the open message", async () => {
    const bench = await held();
    bench.service.plan("release", { answer: { raw: UNAVAILABLE } });
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held"]);
    bench.host = () => "open";
    bench.service.store("m1");
    await bench.run(60);
    expect(bench.hears()).toEqual(["m1"]);
    bench.forgetAsked();
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(5);
    expect(bench.asked("release")).toEqual([]);
    bench.answer("m1", "handled");
    await bench.run(1);
    const { epoch } = bench.service.role("reviewer");
    expect(bench.asked("receipt", "release")).toEqual([
      `receipt reviewer ${epoch} m1`,
      `release reviewer release ${epoch}`,
    ]);
    expect([isFree(bench), bench.service.waiting()]).toEqual([true, 0]);
  });

  test("E3: the library's own claim has won late, the host has heard lost, and a receipt has no answer when a look names the session", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.loseLeases();
    const raw = encodeRoleCatchupAnswer({ result: "unavailable", retry_after_ms: 60_000 });
    bench.service.plan("claim", { answer: "lost" }, { answer: { raw } });
    bench.service.plan("receipt", { request: { lateBy: 1_500 } });
    bench.forgetAsked();
    while (bench.asked("read").length === 0) await bench.run(0.001);
    bench.answer("m1", "handled");
    while (bench.asked("claim").length === 0) await bench.run(0.001);
    bench.service.isSilentTo = (text) => text.startsWith("read");
    await bench.run(8);
    expect(bench.hears()).toEqual(["reviewer lost to nobody known"]);
    const won = epochOf(bench);
    bench.service.isSilentTo = (text) => text.startsWith("receipt");
    bench.forgetAsked();
    while (bench.asked("receipt").length === 0) await bench.run(0.01);
    const learned = bench.now;
    expect(bench.asked("receipt")).toEqual([`receipt reviewer ${won} m1`]);
    await bench.run(4);
    expect(bench.asked("release")).toEqual([]);
    await bench.run(20);
    expect(bench.asked("release")).toEqual([`release reviewer release ${won}`]);
    expect((bench.askedAt("release")[0] ?? Infinity) - learned).toBeLessThanOrEqual(10);
    expect(isFree(bench)).toBe(true);
    expect(bench.hears()).toEqual([]);
  });

  for (const isAnswered of [true, false]) {
    test(`E3: a look names a newer epoch after the bound of the release is over, and the receipt under it has ${isAnswered ? "a slow answer" : "no answer"}`, async () => {
      const bench = await heldWithOpen("m1");
      bench.service.loseLeases();
      bench.service.plan("claim", { answer: "lost" });
      bench.program.mail.want(REVIEWER);
      await bench.run(0.5);
      const won = epochOf(bench);
      bench.service.plan("receipt", { answer: { lateBy: 1_500 } });
      bench.service.plan("read", ...Array(9).fill({ answer: { lateBy: 12_000 } }));
      bench.answer("m1", "handled");
      await bench.run(0.1);
      void bench.program.mail.release(REVIEWER, "release");
      const letGoAt = bench.now;
      await bench.run(5);
      expect(bench.asked("release")).toEqual([]);
      bench.service.plan("receipt", { answer: isAnswered ? { lateBy: 4_000 } : "lost" });
      bench.forgetAsked();
      while (bench.asked("receipt").length === 0) await bench.run(0.01);
      const learned = bench.now;
      expect(learned - letGoAt).toBeGreaterThan(10);
      if (!isAnswered) bench.service.isSilentTo = (text) => text.startsWith("receipt");
      await bench.run(MINUTE);
      expect(bench.asked("receipt")[0]).toBe(`receipt reviewer ${won} m1`);
      expect(bench.asked("release")).toEqual([`release reviewer release ${won}`]);
      expect((bench.askedAt("release")[0] ?? 0) - learned).toBeCloseTo(isAnswered ? 4 : 10, 0);
      expect(isFree(bench)).toBe(true);
    });
  }

  test("E3: a release that the service named a wait for", async () => {
    const bench = await held();
    bench.service.plan("release", { answer: { raw: UNAVAILABLE } });
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(20);
    bench.program.signInAgain(rightsTo("ACME", "OPS"));
    await bench.run(39);
    expect(bench.askedAt("release")).toHaveLength(1);
    await bench.run(2);
    expect(bench.askedAt("release")).toHaveLength(2);
  });

  test("E3: a release while the service named a wait for the read", async () => {
    for (const mode of ["release", "hand_back"] as const) {
      const bench = await held();
      const raw = encodeRoleLeaseRead({ result: "unavailable", retry_after_ms: 300_000 });
      bench.service.plan("read", { answer: { raw } });
      while (bench.asked("read").length === 0) await bench.run(1);
      await bench.run(1);
      bench.forgetAsked();
      void bench.program.mail.release(REVIEWER, mode);
      await bench.run(0.1);
      expect(bench.asked()).toEqual([`release reviewer ${mode} ${epochOf(bench)}`]);
    }
  });

  for (const within of [5, 60]) {
    for (const isToldBefore of [false, true]) {
      test(`E5, 11: the second try is refused ${isToldBefore ? "before" : "after"} the end begins, the first one wins a second later, and that epoch is released, with ${within} seconds`, async () => {
        const bench = await heldWithOpen("m1");
        bench.service.isSilentTo = (text) => text.startsWith("receipt");
        bench.answer("m1", "handled");
        await bench.run(0.1);
        bench.service.plan("claim", { request: { lateBy: 6_100 } }, { answer: { lateBy: 100 } });
        bench.program.mail.want(REVIEWER);
        const wonAt = bench.now + 6.1;
        await bench.run(1);
        bench.service.give("reviewer", THIRD_SESSION);
        while (bench.asked("claim").length < 2) await bench.run(0.01);
        if (isToldBefore) await bench.run(0.2);
        const from = bench.now;
        const isLost = [`reviewer lost to ${THIRD_SESSION}`];
        expect(bench.hears()).toEqual(isToldBefore ? isLost : []);
        let endedAt = Number.POSITIVE_INFINITY;
        bench.service.plan("read", { answer: { lateBy: 500 } });
        void bench.program.mail.close(within * 1_000).then(() => {
          endedAt = bench.now;
        });
        await runTo(bench, wonAt - 0.7);
        expect(bench.hears()).toEqual(isToldBefore ? [] : isLost);
        bench.service.role("reviewer").hold = undefined;
        await runTo(bench, wonAt + 0.01);
        bench.service.isSilentTo = () => false;
        const won = epochOf(bench);
        expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
        await runTo(bench, from + within + 1);
        expect(endedAt - from).toBeLessThanOrEqual(within);
        expect(isFree(bench)).toBe(true);
        expect(bench.asked("receipt", "release").at(-1)).toBe(`release reviewer release ${won}`);
        expect(bench.hears()).toEqual([]);
      });
    }

    test(`E5, 12: nothing is owed and the host still wants the role, and the end waits for no open claim, with ${within} seconds`, async () => {
      const bench = newBench();
      bench.service.plan("claim", { request: { lateBy: 8_000 } }, { answer: { lateBy: 900 } });
      bench.start();
      while (bench.asked("claim").length < 2) await bench.run(0.01);
      const from = bench.now;
      const closed = bench.program.mail.close(within * 1_000);
      await bench.run(1);
      await closed;
      expect(bench.askedAt("end")).toEqual([expect.closeTo(from, 1)]);
      expect(bench.asked("release")).toEqual([]);
    });
  }

  for (const [what, before, reads] of [
    ["from before the end has shown no lease, and the end asks nothing", 0.5, 0],
    ["that goes as the end begins shows no lease, and the end asks once itself", 0, 2],
  ] as const) {
    test(`rule 15: the only claim is told to wait, a look ${what}`, async () => {
      const bench = newBench();
      bench.service.plan("claim", told(60));
      bench.start();
      await bench.run(0.5);
      if (before > 0) void bench.program.mail.release(REVIEWER, "release");
      await bench.run(before);
      expect(bench.asked("claim", "read")).toEqual([
        "claim reviewer soft",
        ...(before > 0 ? ["read reviewer"] : []),
      ]);
      bench.forgetAsked();
      void bench.program.mail.release(REVIEWER, "release");
      const from = bench.now;
      let endedAt = Number.POSITIVE_INFINITY;
      void bench.program.mail.close(MINUTE * 1_000).then(() => {
        endedAt = bench.now;
      });
      await bench.run(20);
      expect(bench.asked("read")).toHaveLength(reads);
      expect(endedAt - from).toBeLessThan(1);
    });
  }

  for (const within of [1, 5, 60]) {
    test(`rule 15: a look has settled the claim that was told to wait, the next one wins and its answer is lost, and the end needs one look, with ${within} seconds`, async () => {
      const bench = await idle();
      bench.service.plan("claim", told(1), { answer: "lost" });
      bench.program.mail.want(REVIEWER);
      await bench.run(0.2);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(1.1);
      expect(holdOf(bench)?.session).toBe(SESSION);
      bench.forgetAsked();
      void bench.program.mail.release(REVIEWER, "release");
      const from = bench.now;
      let endedAt = Number.POSITIVE_INFINITY;
      void bench.program.mail.close(within * 1_000).then(() => {
        endedAt = bench.now;
      });
      await bench.run(20);
      expect(bench.asked("read")).toHaveLength(1);
      expect(endedAt - from).toBeLessThan(0.5);
      expect(isFree(bench)).toBe(true);
    });
  }

  for (const within of [1, 5, 60]) {
    const ending = async (bench: Bench) => {
      const from = bench.now;
      let endedAt = Number.POSITIVE_INFINITY;
      void bench.program.mail.close(within * 1_000).then(() => {
        endedAt = bench.now;
      });
      await runTo(bench, 80);
      expect(endedAt - from).toBeLessThanOrEqual(within);
      expect(bench.askedAt("end").length).toBeGreaterThan(0);
      if (within === 60) expect(isFree(bench)).toBe(true);
      else expect(endedAt - from).toBeGreaterThan(within / 2);
    };

    test(`E5: two reads of the end overtake each other, and one names the first of two claims, with ${within} seconds`, async () => {
      const bench = newBench();
      bench.service.plan(
        "claim",
        { answer: "lost" },
        { request: { lateBy: 9_500 }, answer: "lost" }
      );
      bench.service.isSilentTo = (text) => text.startsWith("read");
      bench.start();
      await runTo(bench, 7);
      void bench.program.mail.release(REVIEWER, "release");
      await runTo(bench, 11.04);
      expect(bench.asked("claim")).toHaveLength(2);
      bench.service.isSilentTo = () => false;
      const pause = Math.min(1_000, within * 250);
      bench.service.plan("read", { request: { lateBy: pause + 50 } }, { answer: { lateBy: 80 } });
      const asked = bench.asked("read").length + 2;
      const over = ending(bench);
      while (bench.asked("read").length < asked) await bench.run(0.005);
      const first = epochOf(bench);
      bench.service.loseLeases();
      await over;
      expect(bench.asked("release")[0]).toBe(`release reviewer release ${first}`);
    });

    test(`E5: the read of the end names the first of two claims, with ${within} seconds`, async () => {
      const bench = newBench();
      bench.service.plan(
        "claim",
        { answer: "lost" },
        { request: { lateBy: 9_500 }, answer: "lost" }
      );
      bench.service.isSilentTo = (text) => text.startsWith("read");
      bench.start();
      await runTo(bench, 7);
      const first = epochOf(bench);
      void bench.program.mail.release(REVIEWER, "release");
      await runTo(bench, 11.04);
      expect(bench.asked("claim")).toHaveLength(2);
      bench.service.isSilentTo = () => false;
      await ending(bench);
      expect(bench.asked("release")[0]).toBe(`release reviewer release ${first}`);
    });

    for (const isAsked of [true, false]) {
      test(`E5: a look ${isAsked ? "goes" : "does not go"} five seconds after the first of two claims, and a later one names its epoch, with ${within} seconds`, async () => {
        const bench = newBench();
        bench.random = 0.5;
        bench.service.plan(
          "claim",
          { request: { lateBy: 9_000 }, answer: "lost" },
          { request: { lateBy: 9_500 }, answer: "lost" }
        );
        bench.start();
        await runTo(bench, 5.05);
        if (isAsked) void bench.program.mail.holder(REVIEWER);
        await runTo(bench, 7);
        void bench.program.mail.release(REVIEWER, "release");
        await runTo(bench, 10.5);
        void bench.program.mail.holder(REVIEWER);
        await runTo(bench, 11.5);
        expect(bench.asked("claim", "read", "release")).toEqual([
          "claim reviewer soft",
          ...(isAsked ? ["read reviewer"] : []),
          "claim reviewer soft",
          "read reviewer",
          `release reviewer release ${epochOf(bench)}`,
        ]);
        await ending(bench);
      });
    }
  }
});
