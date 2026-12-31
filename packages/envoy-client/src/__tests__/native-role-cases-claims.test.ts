import { describe, expect, test } from "bun:test";
import { encodeRoleCatchupAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
import {
  type Bench,
  MINUTE,
  NEXT_SESSION,
  OTHER_SESSION,
  PLANNER,
  REVIEWER,
  rightsTo,
  SESSION,
  TESTER,
} from "../../test/native/role-bench";
import {
  again,
  epochOf,
  FOURTH_SESSION,
  free,
  held,
  heldWithOpen,
  hiddenHolder,
  isFree,
  isKept,
  newBench,
  runTo,
  THIRD_SESSION,
  takeOver,
  waits,
} from "../../test/native/role-cases";

const HOUR = 60 * MINUTE;
const LOST = "reviewer lost to ";
const UNAVAILABLE = '{"protocol":1,"result":"unavailable","retry_after_ms":60000}';
describe("claims", () => {
  test("K1: three roles stand alone and a refusal names the holder when known", async () => {
    const nameless = '{"protocol":1,"result":"refused","reason":"held_by_other"}';
    for (const answer of [undefined, nameless]) {
      const bench = newBench();
      bench.service.give("tester", OTHER_SESSION);
      if (answer !== undefined) bench.service.plan("claim", {}, { answer: { raw: answer } });
      bench.start({ roles: [REVIEWER, TESTER, PLANNER] });
      await bench.run(1);
      const holder = answer === undefined ? OTHER_SESSION : "nobody known";
      expect(bench.hears().sort()).toEqual([
        "planner held",
        "reviewer held",
        `tester lost to ${holder}`,
      ]);
      expect(bench.service.asked[0]?.verb).toBe("heartbeat");
    }
  });

  test("K2: a live earlier process is pending until its live window ends", async () => {
    const bench = newBench();
    bench.service.give("reviewer", SESSION, "process-0");
    bench.service.beat(SESSION, "process-0");
    bench.service.store("m1");
    bench.start();
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer pending", "reviewer held", ...again(["m1"])]);
    expect(waits(bench.askedAt("claim"))).toEqual(
      [5, 10, 20, 40, 60, 60, 60, 60].map((wait) => expect.closeTo(wait, 0))
    );
  });

  test("K3: lost leases are reclaimed softly without a lost notice", async () => {
    const bench = await held();
    bench.service.loseLeases();
    await bench.run(95);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(isFree(bench)).toBe(false);
    expect(bench.hears()).toEqual([]);
  });

  test("K3: a page says superseded while the answer to the library's own claim is lost", async () => {
    const lost = [{ answer: "lost" }, { request: "lost" }] as const;
    const runs = [true, false].flatMap((isBreak) =>
      [1, 1_000, 3_000].flatMap((saidAfter) =>
        [0, 4_000].flatMap((readTakes) =>
          [[], ...lost.flatMap((fault) => [[fault], [fault, fault]])].map((then) => ({
            isBreak,
            saidAfter,
            readTakes,
            then,
          }))
        )
      )
    );
    expect(runs).toHaveLength(60);
    for (const { isBreak, saidAfter, readTakes, then } of runs) {
      const bench = await held();
      bench.service.loseLeases();
      bench.service.plan("claim", { answer: "lost" }, ...then);
      bench.service.plan("catchup", { answer: { lateBy: saidAfter } });
      bench.service.plan("read", { answer: { lateBy: readTakes } });
      if (isBreak) {
        bench.program.break();
        await bench.run(0.5);
        bench.program.comeBack();
      } else bench.program.loseConnection();
      await bench.run(5 * MINUTE);
      const at = bench.service.asked.filter(({ verb }) => verb === "read")[0]?.at ?? 0;
      const page = bench.service.asked.find(({ said }) => said?.includes("superseded"));
      expect(at - (page?.saidAt ?? 0)).toBeLessThan(100);
      expect(bench.asked("claim", "release")).toEqual(
        Array.from({ length: 2 + then.length }, () => "claim reviewer soft")
      );
      expect(isKept(bench)).toBe(true);
      expect(bench.hears().filter((word) => word.startsWith(LOST))).toEqual([]);
    }
  });

  test("K4: a hard claim repeats only with its seen epoch and cannot steal a later hold", async () => {
    for (const [isSeen, calls] of [
      [true, ["claim reviewer hard seen", "claim reviewer hard seen"]],
      [false, ["read reviewer", "claim reviewer hard seen", "read reviewer"]],
    ] as const) {
      const bench = newBench();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      if (!isSeen) free(bench);
      bench.start({ roles: [] });
      await bench.run(1);
      bench.service.plan("claim", { answer: "lost" });
      bench.program.mail.take(REVIEWER, isSeen ? epoch : undefined);
      await bench.run(1);
      const third = bench.service.give("reviewer", NEXT_SESSION);
      await bench.run(10);
      const asked = bench.asked("claim", "read").map((text) => text.replace(` ${epoch}`, ""));
      expect(asked).toEqual([...calls]);
      await bench.run(20 * MINUTE);
      expect(bench.asked("claim")).toHaveLength(isSeen ? 2 : 1);
      expect(bench.service.role("reviewer").hold).toBe(third);
      expect(bench.hears()).toEqual([LOST + NEXT_SESSION]);
    }
  });

  test("K4: a claim by force that names no epoch gets no answer, and nobody holds the role", async () => {
    for (const fault of [{ request: "lost" }, { answer: { raw: UNAVAILABLE } }] as const) {
      const bench = await held();
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(1);
      bench.service.plan("claim", fault);
      bench.hears();
      bench.program.mail.take(REVIEWER);
      await bench.run(5 * MINUTE);
      expect(bench.hears()).toEqual(["reviewer held"]);
      expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
    }
  });

  test("K5: a claim waits for the release answer before taking a new epoch", async () => {
    const bench = await held();
    bench.service.plan("release", { answer: { lateBy: 2_000 } });
    void bench.program.mail.release(REVIEWER, "release");
    bench.program.mail.want(REVIEWER);
    await bench.run(1.9);
    expect(bench.asked("claim", "release")).toHaveLength(1);
    await bench.run(1);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(isFree(bench)).toBe(false);
  });

  const TOLD = { answer: { raw: UNAVAILABLE } } as const;
  const MODES = ["release", "hand_back"] as const;

  test("K5: the claim waits while a try of the release can still arrive", async () => {
    for (const mode of MODES) {
      for (const [breaks, second] of [
        [false, []],
        [true, []],
        [false, [TOLD]],
        [true, [TOLD]],
      ] as const) {
        const bench = await held();
        const before = epochOf(bench);
        bench.service.plan("release", { request: { lateBy: 26_000 } }, ...second);
        void bench.program.mail.release(REVIEWER, mode);
        if (breaks) {
          bench.program.break();
          await bench.run(1);
          bench.program.comeBack();
        }
        await bench.run(5);
        bench.program.mail.want(REVIEWER);
        await bench.run(5 * MINUTE);
        expect([mode, breaks, second.length, isKept(bench)]).toEqual([
          mode,
          breaks,
          second.length,
          true,
        ]);
        expect(epochOf(bench)).toBeGreaterThan(before);
        expect(bench.hears()).toEqual(["reviewer held"]);
      }
    }
  });

  test("K5: a late first release still blocks the wish after a repeat was told to wait", async () => {
    const bench = await held();
    bench.service.plan("release", { request: { lateBy: 26_000 } }, TOLD);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(11);
    bench.program.mail.want(REVIEWER);
    await bench.run(14);
    expect(bench.asked("claim")).toEqual([]);
    await bench.run(2);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(isKept(bench)).toBe(true);
  });

  const refusals: Readonly<Record<string, (bench: Bench) => Promise<void>>> = {
    "and nothing else happens": async () => {},
    "over a break": async (bench) => {
      bench.program.break();
      await bench.run(1);
      bench.program.comeBack();
    },
    "under new rights": async (bench) => bench.program.signInAgain(rightsTo("ACME", "OPS")),
    "twice within the wait": async (bench) => {
      bench.program.mail.want(REVIEWER);
      await bench.run(1);
      expect(bench.hears()).toEqual(["reviewer held"]);
      void bench.program.mail.release(REVIEWER, "release");
      bench.forgetAsked();
    },
  };
  for (const [when, happens] of Object.entries(refusals)) {
    test(`K5: a release told to wait at every try holds no claim back, ${when}`, async () => {
      for (const mode of MODES) {
        for (const isForced of [false, true]) {
          const bench = await held();
          bench.service.plan("release", TOLD);
          void bench.program.mail.release(REVIEWER, mode);
          await bench.run(1);
          expect(bench.asked("release")).toHaveLength(1);
          await happens(bench);
          await bench.run(1);
          bench.forgetAsked();
          if (isForced) bench.program.mail.take(REVIEWER, epochOf(bench));
          else bench.program.mail.want(REVIEWER);
          await bench.run(1);
          expect(bench.asked("claim")).toHaveLength(1);
          await bench.run(5 * MINUTE);
          expect(bench.asked("release")).toEqual([]);
          expect(isKept(bench)).toBe(true);
          expect(bench.hears()).toEqual(["reviewer held"]);
        }
      }
    });
  }

  test("K5: the release of a role that came by a late claim holds no claim back either", async () => {
    const bench = newBench();
    bench.service.plan("claim", { request: { lateBy: 20_000 }, answer: "lost" });
    bench.start();
    await bench.run(6);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(16);
    bench.forgetAsked().hears();
    bench.service.plan("release", TOLD);
    await bench.run(70);
    expect(bench.asked("release")).toHaveLength(1);
    bench.forgetAsked();
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.asked("claim", "release")).toEqual(["claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K5: after such a claim, a new release goes when its own wait is over", async () => {
    const told90 = { raw: '{"protocol":1,"result":"unavailable","retry_after_ms":90000}' };
    for (const claims of [[], [{ answer: told90 }]]) {
      const bench = await held();
      bench.service.plan("release", TOLD);
      bench.service.plan("claim", ...claims);
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(1);
      bench.program.mail.want(REVIEWER);
      await bench.run(4);
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(54);
      expect(bench.asked("release")).toHaveLength(1);
      await bench.run(18);
      expect([claims.length, isFree(bench)]).toEqual([claims.length, true]);
      expect(bench.asked("claim")).toHaveLength(1);
    }
  });

  test("K5: such a claim that gets no answer goes on, and no mail comes before the role is held", async () => {
    for (const seen of ["seen", "blind"]) {
      const bench = await held();
      bench.service.plan("release", TOLD);
      bench.service.plan("claim", { request: "lost" });
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(1);
      bench.service.store("m1");
      bench.program.mail.take(REVIEWER, seen === "seen" ? epochOf(bench) : undefined);
      await bench.run(MINUTE / 2);
      expect([seen, ...bench.hears()]).toEqual([seen, "reviewer held", "m1"]);
      expect(bench.asked("release")).toHaveLength(1);
    }
  });

  test("K5: such a claim under rights that no longer allow the role frees it", async () => {
    const bench = await held();
    bench.service.plan("release", TOLD);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(2 * MINUTE);
    expect(isFree(bench)).toBe(true);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
  });

  test("K5: such a claim gives the host no message again whose receipt waits", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.plan("receipt", TOLD);
    bench.service.plan("release", TOLD);
    bench.answer("m1", "handled");
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(12);
    bench.program.mail.want(REVIEWER);
    await bench.run(5 * MINUTE);
    expect(bench.asked("release")).toHaveLength(1);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("K6: a late superseded for an old epoch leaves the new hold alone", async () => {
    const bench = await heldWithOpen("m1", "m2");
    const before = epochOf(bench);
    bench.service.plan("receipt", { request: { lateBy: 3_000 } });
    bench.answer("m1", "handled");
    bench.service.loseLeases();
    bench.answer("m2", "handled");
    await bench.run(10);
    bench.service.store("m3");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m3"]);
    expect(epochOf(bench)).toBeGreaterThan(before);
    expect(bench.asked("claim")).toHaveLength(1);
  });

  test("K7: a claim after hand-back gets a new epoch and reads its mail", async () => {
    const bench = await held();
    const before = epochOf(bench);
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(1);
    expect(bench.service.role("reviewer").hold?.handedBack).toBe(true);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1);
    expect(epochOf(bench)).toBeGreaterThan(before);
    expect(bench.hears()).toEqual(["reviewer held", "m1"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("K8: each claim names the previous session until the first hold alone", async () => {
    const bench = newBench();
    const last = bench.service.give("reviewer", SESSION, "process-1");
    bench.service.plan("claim", { request: "lost" }, { request: "lost" });
    bench.start({ session: NEXT_SESSION, previous: SESSION });
    await bench.run(20);
    const naming = `claim reviewer soft after ${SESSION}`;
    expect(bench.asked("claim")).toEqual([naming, naming, naming]);
    expect(epochOf(bench)).toBeGreaterThan(last.epoch);
    bench.service.loseLeases();
    await bench.forgetAsked().run(100);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K8: a new session owes the latest unsaved gap rather than the ended session's old queue", async () => {
    const bench = await held();
    bench.host = () => "open";
    for (const at of [100, 200]) {
      bench.service.role("reviewer").gapAt = at;
      bench.service.push("reviewer");
      await bench.run(1);
      expect(bench.hears()).toEqual([`gap ${at}`]);
    }
    bench.program.crash();
    bench.start({ session: NEXT_SESSION, previous: SESSION });
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "gap 200"]);
    bench.answer("gap 200", "not-now");
    await bench.run(6);
    expect(bench.hears()).toEqual(["gap 200"]);
    bench.answer("gap 200", "handled");
    bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual([]);
  });

  test("K9: late claims are found after releases and repeated reconnects", async () => {
    for (const stored of [["m1"], []]) {
      const bench = newBench();
      bench.host = () => "not-now";
      for (const name of stored) bench.service.store(name);
      bench.service.plan("claim", { request: { lateBy: 20_000 }, answer: "lost" });
      bench.start();
      await bench.run(6);
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(5);
      expect(isFree(bench)).toBe(true);
      await bench.run(10);
      expect(isFree(bench)).toBe(false);
      await bench.run(75);
      expect(isFree(bench)).toBe(true);
      bench.start({ session: OTHER_SESSION, process: "other" });
      await bench.run(1);
      expect(bench.service.role("reviewer").hold?.session).toBe(OTHER_SESSION);
    }
    const again = newBench();
    again.service.plan("claim", { request: { lateBy: 20_000 }, answer: "lost" });
    again.start();
    await again.run(6);
    void again.program.mail.release(REVIEWER, "release");
    await again.run(20);
    again.program.mail.want(REVIEWER);
    await again.run(5 * MINUTE);
    expect(isFree(again)).toBe(false);
    expect(again.hears()).toEqual(["reviewer held", "reviewer held"]);

    for (const [lateBy, breaksEvery] of [
      [599, undefined],
      [300, 80],
      [599, 80],
    ] as const) {
      for (const start of [1, 20, 40, 60, 80]) {
        const late = newBench();
        const { mail, ...program } = late.start({ roles: [] });
        await late.run(start);
        late.service.plan("claim", { request: { lateBy: lateBy * 1_000 }, answer: "lost" });
        mail.want(REVIEWER);
        await late.run(6);
        void mail.release(REVIEWER, "release");
        const until = late.now + 15 * MINUTE;
        while (late.now < until) {
          await late.run(breaksEvery ?? MINUTE);
          if (breaksEvery === undefined) continue;
          program.break();
          await late.run(1);
          program.comeBack();
        }
        expect([lateBy, breaksEvery, start, isFree(late)]).toEqual([
          lateBy,
          breaksEvery,
          start,
          true,
        ]);
      }
    }
  });

  test("K9: the claim of a role that was handed back twice arrives after the read", async () => {
    const bench = await held();
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(1);
    bench.service.plan("claim", { request: { lateBy: 10_000 }, answer: "lost" });
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(10);
    expect(isKept(bench)).toBe(true);
    await bench.run(2 * MINUTE);
    expect(isKept(bench)).toBe(false);
  });

  test("K9: the epoch of a late claim is given up as the host last said", async () => {
    for (const [fault, after] of [
      [{ request: { lateBy: 5 * MINUTE * 1_000 } }, 6],
      [{ request: { lateBy: 20_000 } }, 1],
      [{ answer: "lost" }, 5],
    ] as const) {
      for (const words of [["release"], ["hand_back"], ["hand_back", "want", "release"]] as const) {
        const bench = newBench();
        bench.service.plan("claim", fault);
        bench.start();
        await bench.run(after);
        for (const word of words) {
          if (word === "want") bench.program.mail.want(REVIEWER);
          else void bench.program.mail.release(REVIEWER, word);
        }
        await bench.run(8 * MINUTE);
        const hold = bench.service.role("reviewer").hold;
        const isHandedBack = words.at(-1) === "hand_back";
        expect([after, words, hold === undefined, hold?.handedBack ?? false]).toEqual([
          after,
          words,
          !isHandedBack,
          isHandedBack,
        ]);
      }
    }
  });

  test("K9: a wish after the hand back counts, also under rights that lack the role", async () => {
    const bench = newBench();
    bench.service.plan("claim", { request: { lateBy: 20_000 } });
    bench.start();
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "hand_back");
    bench.program.mail.want(REVIEWER);
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(3 * MINUTE);
    expect(bench.asked("release")).toEqual([`release reviewer release ${String(epochOf(bench))}`]);
  });

  test("A1: a role that the rights refuse goes by release, and by the hand-back that the host says after that", async () => {
    const bench = await held();
    bench.service.plan("release", { request: "lost" });
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(MINUTE);
    const epoch = String(epochOf(bench));
    expect(bench.asked("release")).toEqual([
      `release reviewer release ${epoch}`,
      `release reviewer hand_back ${epoch}`,
    ]);
  });

  for (const [what, isTold] of [
    ["none of its repeats is answered", false],
    ["its repeat is told to wait an hour", true],
  ] as const) {
    test(`K23, 8: a claim has won and its answer is lost, ${what}, no look is answered for half an hour, and the host hears held and no lost once one names this session`, async () => {
      const bench = newBench();
      const raw = '{"protocol":1,"result":"unavailable","retry_after_ms":3600000}';
      bench.service.plan("claim", { answer: "lost" }, ...(isTold ? [{ answer: { raw } }] : []));
      const isRepeat = () => !isTold && bench.asked("claim").length > 1;
      bench.service.isSilentTo = (text) =>
        text.startsWith("read") || (text.startsWith("claim") && isRepeat());
      bench.start();
      await bench.run(30 * MINUTE);
      expect(isKept(bench)).toBe(true);
      bench.service.isSilentTo = (text) => text.startsWith("claim");
      await bench.run(2 * MINUTE);
      expect(bench.hears()).toEqual(["reviewer silent", "reviewer held"]);
    });
  }

  test("K23, 8: a claim has won and its answer is lost, its repeat is told to wait an hour, no look is answered for half an hour, then one names another session, and the host hears of its loss with it", async () => {
    const bench = newBench();
    const raw = '{"protocol":1,"result":"unavailable","retry_after_ms":3600000}';
    bench.service.plan("claim", { answer: "lost" }, { answer: { raw } });
    bench.service.isSilentTo = (text) => text.startsWith("read");
    bench.start();
    await bench.run(30 * MINUTE);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.isSilentTo = () => false;
    await bench.run(2 * MINUTE);
    const lost = `reviewer lost to ${OTHER_SESSION}`;
    expect(bench.hears()).toEqual(["reviewer silent", lost, "reviewer answers"]);
    await bench.run(HOUR);
    expect(bench.asked("claim")).toHaveLength(2);
  });

  test("K9: a claim that arrives in an outage which outlasts the 12 minutes", async () => {
    for (const isUnavailable of [false, true]) {
      const bench = newBench();
      bench.service.plan("claim", { request: { lateBy: 600_000 } });
      bench.start();
      await bench.run(10);
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(580);
      bench.program.break();
      await bench.run(150);
      expect(isFree(bench)).toBe(false);
      if (isUnavailable) bench.service.plan("read", { answer: { raw: UNAVAILABLE } });
      bench.forgetAsked().program.comeBack();
      await bench.run(5 * MINUTE);
      expect(isFree(bench)).toBe(true);
      expect(bench.asked("read").length).toBeLessThan(isUnavailable ? 4 : 3);
      await bench.forgetAsked().run(HOUR);
      expect(Math.min(...waits(bench.askedAt("read")))).toBeGreaterThanOrEqual(5 * MINUTE);
    }
  });

  test("K10: repeated lease losses use growing pauses and reset after a quiet minute", async () => {
    for (const [random, expected] of [
      [0, [0, 5, 10, 20, 40, 60, 60]],
      [1, [0, 6.25, 12.5, 25, 50, 75, 75]],
    ] as const) {
      const bench = newBench();
      bench.random = random;
      const lost = encodeRoleCatchupAnswer({ result: "claim_again" });
      bench.service.instead = (verb) => {
        if (verb !== "catchup") return undefined;
        bench.service.loseLeases();
        return lost;
      };
      bench.start();
      await bench.run(5 * MINUTE);
      expect(waits(bench.askedAt("claim")).slice(0, 7)).toEqual(
        expected.map((wait) => expect.closeTo(wait, 0))
      );
      bench.service.instead = undefined;
      await bench.run(3 * MINUTE);
      bench.forgetAsked().service.push("reviewer");
      bench.service.loseLeases();
      await bench.run(0.1);
      expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    }
  });

  test("K11: letting a role go cancels pending claims and releases late grants", async () => {
    const open = newBench();
    open.service.plan("claim", { answer: { lateBy: 2_000 } });
    open.start();
    const waiting = newBench();
    waiting.service.plan("claim", { answer: { raw: UNAVAILABLE } });
    waiting.start();
    const pending = newBench();
    const process0 = pending.service.give("reviewer", SESSION, "process-0");
    pending.start();
    for (const bench of [open, waiting, pending]) {
      await bench.run(1);
      void bench.program.mail.release(REVIEWER, "release");
      bench.hears();
      await bench.run(20 * MINUTE);
      expect(bench.asked("claim")).toHaveLength(1);
      expect(bench.hears()).toEqual([]);
    }
    expect([isFree(open), isFree(waiting)]).toEqual([true, true]);
    expect(pending.service.role("reviewer").hold).toBe(process0);
  });

  test("K11: the connection breaks after the release, before the claim goes again", async () => {
    const bench = newBench();
    bench.service.plan("claim", { request: { lateBy: 7_000 } });
    bench.start();
    await bench.run(2);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.break();
    await bench.run(0.5);
    bench.forgetAsked().program.comeBack();
    await bench.run(1);
    expect(bench.asked("claim", "read")).toEqual(["read reviewer"]);
    await bench.run(2 * MINUTE);
    expect(isFree(bench)).toBe(true);
  });

  test("K12: a late claim again receipt cannot revive a released wish", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.plan("receipt", { request: { lateBy: 2_000 } });
    bench.answer("m1", "handled");
    void bench.program.mail.release(REVIEWER, "release");
    bench.service.loseLeases();
    await bench.run(20 * MINUTE);
    expect(bench.asked("receipt")).not.toEqual([]);
    expect(bench.asked("claim")).toEqual([]);
  });

  test("K13: a hard claim waits for the open holder read", async () => {
    const bench = newBench();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.start({ roles: [] });
    await bench.run(1);
    bench.service.plan("read", { answer: { lateBy: 2_000 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(0.9);
    expect(bench.asked("claim")).toEqual([]);
    await bench.run(MINUTE);
    expect(bench.asked("claim")).toEqual([`claim reviewer hard seen ${epoch}`]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  for (const look of ["late", "lost"] as const) {
    test(`K13: a look from before a refused claim names the holder before, its answer is ${look}`, async () => {
      const bench = newBench();
      bench.start();
      await runTo(bench, 10);
      takeOver(bench);
      await runTo(bench, 80);
      bench.service.plan("read", { answer: look === "lost" ? "lost" : { lateBy: 14_000 } });
      bench.forgetAsked();
      await runTo(bench, 92);
      bench.service.give("reviewer", THIRD_SESSION);
      await runTo(bench, 93);
      bench.program.mail.want(REVIEWER);
      await runTo(bench, 170);
      expect(bench.hears()).toEqual([
        "reviewer held",
        `${LOST}${OTHER_SESSION}`,
        `${LOST}${THIRD_SESSION}`,
      ]);
      expect(bench.asked("claim", "read", "release")).toEqual([
        "read reviewer",
        "claim reviewer soft",
      ]);
    });
  }

  for (const refusal of ["late", "lost"] as const) {
    test(`K13: the first try is refused after its repeat went out, which wins, and the refusal is ${refusal}`, async () => {
      const bench = newBench();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.start({ roles: [] });
      await bench.run(1);
      void bench.program.mail.holder(REVIEWER);
      await runTo(bench, 10);
      expect(bench.asked("read")).toEqual(["read reviewer"]);
      bench.forgetAsked();
      bench.service.plan(
        "claim",
        { answer: refusal === "lost" ? "lost" : { lateBy: 7_000 } },
        { answer: { lateBy: 4_000 } }
      );
      bench.program.mail.want(REVIEWER);
      await runTo(bench, 13);
      free(bench);
      await runTo(bench, 80);
      expect(bench.hears()).toEqual(["reviewer held"]);
      expect(bench.asked("claim", "read", "release")).toEqual([
        "claim reviewer soft",
        "claim reviewer soft",
      ]);
      expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
    });
  }

  test("K13: the last try is refused, and the first one wins before that answer comes", async () => {
    const bench = newBench();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: { lateBy: 8_000 } }, { answer: { lateBy: 5_000 } });
    bench.start();
    await runTo(bench, 6.5);
    free(bench);
    await runTo(bench, 80);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      "claim reviewer soft",
    ]);
    expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
  });

  test("K13: the refusal of the last try says that the role is lost, though a slow held came before it", async () => {
    const bench = await held();
    await runTo(bench, 10);
    bench.service.plan("claim", { answer: { lateBy: 8_000 } }, { answer: { lateBy: 4_000 } });
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 13);
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 18.5);
    expect(bench.hears()).toEqual([]);
    await runTo(bench, 19.1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    await runTo(bench, 80);
    expect(bench.hears()).toEqual([]);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      "claim reviewer soft",
    ]);
  });

  test("K13: a look from before a held claim names a higher epoch of another session", async () => {
    const bench = newBench();
    bench.start();
    await runTo(bench, 10);
    bench.service.plan("read", { request: { lateBy: 14_000 } });
    takeOver(bench);
    await runTo(bench, 14);
    free(bench);
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 20);
    expect(bench.hears()).toEqual(["reviewer held", `${LOST}nobody known`, "reviewer held"]);
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 24.1);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      "read reviewer",
      "claim reviewer soft",
    ]);
  });

  for (const [when, lateBy] of [
    ["before", 5_000],
    ["after", 100],
  ] as const) {
    for (const refusal of ["late", "lost"] as const) {
      test(`K13: the first try of a claim for a held role is refused ${when} the repeat's held, and the refusal is ${refusal}`, async () => {
        const bench = await held();
        await runTo(bench, 10);
        bench.service.plan(
          "claim",
          { request: { lateBy: 8_000 }, ...(refusal === "lost" && { answer: "lost" }) },
          { answer: { lateBy } }
        );
        bench.program.mail.want(REVIEWER);
        await runTo(bench, 16);
        bench.service.give("reviewer", OTHER_SESSION);
        await runTo(bench, 18.1);
        const isKnown = refusal === "late";
        expect(bench.hears()).toEqual(isKnown ? [`${LOST}${OTHER_SESSION}`] : []);
        expect(bench.asked("read")).toHaveLength(isKnown ? 1 : 0);
        await runTo(bench, 95);
        expect(bench.hears()).toEqual(isKnown ? [] : [`${LOST}${OTHER_SESSION}`]);
        expect(bench.asked("claim", "release")).toEqual([
          "claim reviewer soft",
          "claim reviewer soft",
        ]);
      });
    }
  }

  test("K13: a look from before a refused claim names a higher epoch than any known", async () => {
    const bench = newBench();
    bench.start();
    await runTo(bench, 10);
    takeOver(bench);
    await runTo(bench, 80);
    bench.service.give("reviewer", FOURTH_SESSION);
    bench.service.plan("read", { answer: { lateBy: 14_000 } });
    await runTo(bench, 92);
    bench.service.give("reviewer", THIRD_SESSION);
    await runTo(bench, 93);
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 170);
    expect(bench.hears()).toEqual([
      "reviewer held",
      `${LOST}${OTHER_SESSION}`,
      `${LOST}${THIRD_SESSION}`,
      `${LOST}${FOURTH_SESSION}`,
    ]);
  });

  test("K13: a look that went out after the refused claim finds the old hold before the refusal comes", async () => {
    const bench = newBench();
    bench.random = 0.99;
    bench.start();
    await runTo(bench, 10);
    bench.hears();
    bench.forgetAsked();
    bench.service.plan("claim", { request: { lateBy: 5_600 } });
    bench.program.mail.want(REVIEWER);
    await runTo(bench, 11);
    void bench.program.mail.holder(REVIEWER);
    await runTo(bench, 15.3);
    bench.service.give("reviewer", OTHER_SESSION);
    await runTo(bench, 15.7);
    expect(bench.asked("claim", "read", "release")).toEqual([
      "claim reviewer soft",
      "read reviewer",
    ]);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
  });

  test("K14: a lost role stays lost through reconnects rights changes and late claims", async () => {
    for (const again of ["connection", "rights"] as const) {
      const bench = newBench();
      bench.service.give("reviewer", OTHER_SESSION);
      const { mail, ...program } = bench.start();
      await bench.run(1);
      expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
      bench.service.loseLeases();
      await bench.run(20 * MINUTE);
      bench.forgetAsked();
      if (again === "rights") program.signInAgain(rightsTo("ACME", "OPS"));
      else {
        program.break();
        await bench.run(1);
        program.comeBack();
      }
      await bench.run(20 * MINUTE);
      expect(bench.asked("claim")).toEqual([]);
      expect(bench.hears()).toEqual([]);
      mail.want(REVIEWER);
      await bench.run(1);
      expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
      expect(bench.hears()).toEqual(["reviewer held"]);
    }
    const bench = newBench();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: { lateBy: 2 * MINUTE * 1_000 }, answer: "lost" });
    const { mail } = bench.start();
    await bench.run(10);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    bench.service.loseLeases();
    bench.forgetAsked();
    await bench.run(2 * MINUTE);
    const late = epochOf(bench);
    expect(isFree(bench)).toBe(false);
    await bench.run(20 * MINUTE);
    expect(bench.asked("claim", "release")).toEqual([`release reviewer release ${late}`]);
    expect(isFree(bench)).toBe(true);
    expect(bench.hears()).toEqual([]);
    mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K15: a hard wish survives lost while the library's own renewal does not", async () => {
    for (const [isSeen, answer, calls] of [
      [true, { lateBy: 8_000 }, ["hard", "hard"]],
      [false, { lateBy: 8_000 }, ["hard"]],
      [true, "lost", ["hard", "hard", "soft"]],
      [false, "lost", ["hard", "soft"]],
    ] as const) {
      const bench = await heldWithOpen("m1");
      const other = bench.service.give("reviewer", OTHER_SESSION);
      if (!isSeen) free(bench);
      bench.service.plan("claim", { answer }, { answer });
      bench.service.plan("read", ...(isSeen ? [] : [{}]), { answer: { lateBy: 6_000 } });
      bench.program.mail.take(REVIEWER, isSeen ? other.epoch : undefined);
      await bench.run(1);
      bench.answer("m1", "handled");
      await bench.run(20 * MINUTE);
      const losses = isSeen ? [`${LOST}nobody known`] : [];
      expect(bench.hears()).toEqual([...losses, "reviewer held"]);
      expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
      expect(bench.asked("release")).toEqual([]);
      const seen = ` seen ${other.epoch}`;
      expect(bench.asked("claim").slice(0, calls.length)).toEqual(
        calls.map((mode) => `claim reviewer ${mode}${mode === "hard" ? seen : ""}`)
      );
    }
    const late = await heldWithOpen("m1");
    const { epoch } = late.service.give("reviewer", OTHER_SESSION);
    late.service.plan("claim", { answer: "lost" });
    late.service.plan("read", { answer: { lateBy: 4_000 } });
    late.program.mail.take(REVIEWER, epoch);
    await late.run(1);
    late.answer("m1", "handled");
    await late.run(20 * MINUTE);
    expect(late.hears()).toEqual(["reviewer held"]);
    expect(late.asked("claim")).toEqual([
      `claim reviewer hard seen ${epoch}`,
      "claim reviewer soft",
    ]);
    expect(late.asked("release")).toEqual([]);
    const own = await heldWithOpen("m1");
    own.program.break();
    await own.run(1);
    own.service.plan("claim", { request: { lateBy: 8_000 } }, { request: "lost" });
    own.program.comeBack();
    await own.run(0.5);
    own.service.give("reviewer", OTHER_SESSION);
    own.service.plan("read", { answer: "lost" });
    own.answer("m1", "handled");
    await own.run(7);
    own.service.loseLeases();
    await own.run(20 * MINUTE);
    expect(own.hears()).toEqual([`${LOST}nobody known`]);
    expect(own.asked("release")).toHaveLength(1);
    expect(isFree(own)).toBe(true);
  });

  test("K16: a soft wish replaces a hard wish without stealing another holder", async () => {
    for (const names of [true, false]) {
      const bench = newBench();
      if (!names) hiddenHolder(bench);
      bench.service.plan("claim", ...(names ? [] : [{}]), { request: "lost" });
      bench.start({ roles: [] });
      await bench.run(1);
      if (!names) bench.program.mail.take(REVIEWER);
      await bench.run(1);
      const other = bench.service.give("reviewer", OTHER_SESSION);
      if (names) bench.program.mail.take(REVIEWER, other.epoch);
      await bench.run(1);
      void bench.program.mail.release(REVIEWER, "release");
      bench.program.mail.want(REVIEWER);
      await bench.run(2 * MINUTE);
      const claims = bench.asked("claim").slice(names ? 0 : 1);
      const forced = `claim reviewer hard${names ? ` seen ${other.epoch}` : ""}`;
      expect(claims).toEqual([forced, "claim reviewer soft"]);
      expect(bench.service.role("reviewer").hold).toBe(other);
      expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
    }
  });

  test("K16: the host gives up a role that it claimed by force, and its rights change", async () => {
    const bench = newBench();
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" });
    bench.start({ roles: [] });
    await bench.run(1);
    bench.program.mail.take(REVIEWER, other.epoch);
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "hand_back");
    bench.program.signInAgain(rightsTo("ACME", "OPS"));
    await bench.run(2 * MINUTE);
    expect(bench.asked("claim")).toHaveLength(1);
    expect(bench.service.role("reviewer").hold).toBe(other);
  });

  test("K17: an old holder read cannot hide a later superseded", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.plan("read", { answer: { lateBy: 4_000 } });
    bench.forgetAsked();
    while (bench.asked("read").length === 0) await bench.run(0.1);
    bench.service.give("reviewer", OTHER_SESSION);
    bench.answer("m1", "handled");
    await bench.run(1);
    bench.service.role("reviewer").hold = undefined;
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([expect.stringMatching(/^reviewer lost to /)]);
    expect(bench.asked("claim")).toEqual([]);
  });

  test("K19: no held notice follows a release made before that notice arrived", async () => {
    for (const mode of ["release", "hand_back"] as const) {
      const again = await held();
      again.program.mail.want(REVIEWER);
      void again.program.mail.release(REVIEWER, mode);
      const first = newBench();
      first.start();
      while (first.asked("claim").length === 0) await first.run(0.001);
      void first.program.mail.release(REVIEWER, mode);
      for (const bench of [again, first]) {
        await bench.run(MINUTE);
        expect(bench.hears()).toEqual([]);
        expect(bench.asked("release")).toEqual([`release reviewer ${mode} ${epochOf(bench)}`]);
      }
    }
  });

  test("K20, 4: a hold ends without a look that is answered, the claim by force has no epoch, and the rights end before a look names the holder", async () => {
    const bench = await held();
    bench.service.isSilentTo = (text) => text.startsWith("read");
    takeOver(bench);
    await bench.run(1);
    bench.program.mail.take(REVIEWER);
    await bench.run(6);
    expect(bench.hears()).toEqual(["reviewer lost to nobody known"]);
    bench.service.isSilentTo = () => false;
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(HOUR);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    free(bench);
    bench.forgetAsked().program.signInAgain(rightsTo("ACME"));
    await bench.run(1);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K20, 5: the host has heard who has the role, and rights that end and come back bring no claim", async () => {
    const bench = await held();
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(MINUTE);
    free(bench);
    bench.forgetAsked().program.signInAgain(rightsTo("ACME"));
    await bench.run(HOUR);
    expect(bench.asked("claim")).toEqual([]);
    expect(bench.hears()).toEqual([]);
  });

  test("K21, 8: the host claims, releases and claims by force without an epoch, the look names another session, and the host hears of that one, and then of its hold by that epoch", async () => {
    const bench = await held();
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.hears();
    bench.forgetAsked();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
    expect(bench.asked("claim")).toEqual([]);
    expect(bench.service.role("reviewer").hold?.session).toBe(OTHER_SESSION);
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(epochOf(bench)).toBeGreaterThan(epoch);
  });

  test("K21, 8: a look from before a claim by force names this session, and another session has the role by then", async () => {
    const bench = await held();
    const own = epochOf(bench);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.hears();
    const raw = encodeRoleLeaseRead({
      result: "lease",
      holder: {
        session: SESSION,
        client_instance_id: "process-1",
        holder_state: "live",
        last_seen: null,
        handed_back: false,
      },
      holder_epoch: own,
    });
    bench.service.plan("read", { answer: { raw, lateBy: 2_000 } });
    bench.forgetAsked();
    void bench.program.mail.holder(REVIEWER);
    await bench.run(0.5);
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(MINUTE);
    expect(bench.asked("claim")).toEqual([`claim reviewer hard seen ${epoch}`]);
    expect(bench.service.role("reviewer").hold?.session).toBe(SESSION);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("K20: rights returning after not allowed revive only a soft wish", async () => {
    for (const isHeld of [true, false]) {
      const bench = newBench();
      if (isHeld) bench.service.give("reviewer", OTHER_SESSION);
      bench.start({ rights: rightsTo("OPS"), roles: [] });
      await bench.run(1);
      bench.program.mail.take(REVIEWER, bench.service.role("reviewer").hold?.epoch);
      await bench.run(HOUR);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
      bench.forgetAsked().program.signInAgain(rightsTo("ACME"));
      await bench.run(MINUTE);
      expect(new Set(bench.asked("claim"))).toEqual(new Set(["claim reviewer soft"]));
      expect(bench.hears()).toEqual([
        isHeld ? expect.stringMatching(/^reviewer lost to /) : "reviewer held",
      ]);
    }
  });
});
