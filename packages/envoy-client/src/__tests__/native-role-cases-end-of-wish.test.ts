import { describe, expect, test } from "bun:test";
import { encodeRoleClaimAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
import {
  type Bench,
  MINUTE,
  OTHER_SESSION,
  REVIEWER,
  rightsTo,
  SESSION,
} from "../../test/native/role-bench";
import {
  forced,
  free,
  HARD,
  HELD,
  held,
  hiddenHolder,
  holdOf,
  idle,
  LOST,
  LOST_TO_B,
  losses,
  NAMELESS,
  newBench,
  PENDING,
  runTo,
  SOFT,
  THIRD_SESSION,
  takeOver,
  told,
} from "../../test/native/role-cases";

describe("a claim of this process that is younger than 5 seconds and has no answer", () => {
  const LATE = { request: { lateBy: 3_000 } };
  const LOOK = "read reviewer";
  const want = ({ program }: Bench) => program.mail.want(REVIEWER);

  async function comesBack(bench: Bench): Promise<void> {
    bench.program.break();
    await bench.run(0.1);
    bench.program.comeBack();
    await bench.run(0.2);
  }

  async function wantedOverABreak(next: ReturnType<typeof told> | object, words = 1) {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", LATE, next);
    for (let word = 0; word < words; word += 1) {
      want(bench);
      await bench.run(0.4);
    }
    await comesBack(bench);
    return bench;
  }

  async function takenOverABreak() {
    const bench = await idle();
    hiddenHolder(bench);
    bench.service.plan("claim", {}, LATE);
    bench.program.mail.take(REVIEWER);
    await bench.run(0.4);
    expect(bench.asked("claim", "read")).toEqual([LOOK, SOFT, HARD]);
    bench.service.give("reviewer", OTHER_SESSION);
    await comesBack(bench);
    return bench;
  }

  async function forcedOverABreak() {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", LATE, told(120));
    bench.program.mail.take(REVIEWER, epoch);
    await bench.run(0.4);
    bench.service.give("reviewer", OTHER_SESSION);
    await comesBack(bench);
    expect(new Set(bench.asked("claim"))).toEqual(new Set([forced(epoch)]));
    return lookedAt(bench);
  }

  async function lookedAt(bench: Bench): Promise<Bench> {
    void bench.program.mail.holder(REVIEWER);
    await bench.run(0.1);
    return bench;
  }

  const courses = [
    [
      4,
      "from the connection before, and a look names B",
      async () => lookedAt(await wantedOverABreak(told(120))),
      [SOFT, SOFT, LOOK],
    ],
    [
      4,
      "from the host's word before, and a look names B",
      async () => lookedAt(await wantedOverABreak(told(120), 2)),
      [SOFT, SOFT, LOOK],
    ],
    [
      4,
      "from the rights before, and a look names B",
      async () => {
        const bench = await idle();
        bench.service.give("reviewer", OTHER_SESSION);
        bench.service.plan("claim", LATE, told(120));
        want(bench);
        await bench.run(0.4);
        bench.program.signInAgain(rightsTo("ACME", "OPS"));
        await bench.run(0.3);
        return lookedAt(bench);
      },
      [SOFT, SOFT, LOOK],
    ],
    [
      5,
      "from the connection before, and the next claim is refused in B's name",
      () => wantedOverABreak({}),
      [SOFT, SOFT],
    ],
    [
      5,
      "from the connection before, and the next claim is refused without a name",
      () => wantedOverABreak({ answer: { raw: NAMELESS } }),
      [SOFT, SOFT],
    ],
    [4, "by force without an epoch, and a look names B", takenOverABreak, [LOOK, SOFT, HARD, LOOK]],
    [
      4,
      "by force with an epoch, and a look names B with a higher one",
      forcedOverABreak,
      undefined,
    ],
  ] as const;

  for (const [run, what, course, asked] of courses) {
    test(`K23, ${run}: it is ${what}, B lets go, and the host has the role that this claim wins`, async () => {
      const bench = await course();
      const before = bench.asked("claim", "read");
      if (asked !== undefined) expect(before).toEqual([...asked]);
      free(bench);
      await bench.run(6);
      expect(bench.hears()).toEqual([HELD]);
      expect(bench.asked("claim", "read")[before.length]).toBe(LOOK);
      expect(bench.asked("release")).toEqual([]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  for (const [, what, course, asked] of courses.filter(([, , , asked]) => asked?.[0] === SOFT)) {
    test(`rule 2: it is ${what}, B keeps the role, and one look after the 5 seconds tells the host`, async () => {
      const bench = await course();
      await bench.run(3.8);
      expect(bench.hears()).toEqual([]);
      await bench.run(1.5);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      await bench.run(MINUTE);
      expect(bench.asked("claim", "read")).toEqual([...(asked ?? []), LOOK]);
      expect(bench.hears()).toEqual([]);
    });
  }

  test("rule 2: it is from the connection before, a look names B, the host claims by force without an epoch, the look for that names B again, and the next goes when the 5 seconds are over and tells the host", async () => {
    const bench = await lookedAt(await wantedOverABreak(told(120)));
    const [silentAt = 0] = bench.askedAt("claim");
    await runTo(bench, silentAt + 4.5);
    bench.forgetAsked().program.mail.take(REVIEWER);
    await runTo(bench, silentAt + 4.9);
    expect(bench.asked("claim", "read")).toEqual([LOOK]);
    expect(bench.hears()).toEqual([]);
    await runTo(bench, silentAt + 5.5);
    expect(bench.asked("claim", "read")).toEqual([LOOK, LOOK]);
    expect(bench.hears()).toEqual([LOST_TO_B]);
  });

  test("rule 2: it is from the connection before, the next claim is refused in B's name and that answer comes more than 5 seconds after this claim, B lets go, and the host has the role that this claim wins", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: { lateBy: 4_200 } }, { answer: { lateBy: 4_600 } });
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT]);
    free(bench);
    await bench.run(MINUTE);
    expect(bench.asked("claim", "read").slice(0, 3)).toEqual([SOFT, SOFT, LOOK]);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const isFreed of [true, false]) {
    test(`rule 2: it is from the connection before, the next claim is held with an epoch that was over before it went, B takes the role, and ${isFreed ? "the host has the role that this claim wins" : "one look after the 5 seconds tells the host"}`, async () => {
      const bench = await held();
      const before = holdOf(bench);
      if (before === undefined) throw new Error("the role is not held");
      takeOver(bench);
      await bench.run(1);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      bench.service.role("reviewer").restore(before);
      bench.forgetAsked().service.plan("claim", LATE);
      bench.service.plan("release", { request: { lateBy: 200 } });
      want(bench);
      await bench.run(0.4);
      await comesBack(bench);
      bench.service.give("reviewer", OTHER_SESSION);
      await bench.run(0.5);
      expect(bench.asked("claim", "release")).toEqual([
        SOFT,
        SOFT,
        `release reviewer release ${before.epoch}`,
        SOFT,
      ]);
      if (isFreed) free(bench);
      await bench.run(3.3);
      expect(bench.hears()).toEqual([]);
      await bench.run(1);
      expect(bench.hears()).toEqual([isFreed ? HELD : LOST_TO_B]);
      await bench.run(MINUTE);
      expect(bench.hears()).toEqual([]);
      expect(holdOf(bench)?.session).toBe(isFreed ? SESSION : OTHER_SESSION);
    });
  }

  async function lostToBAndWanted(first: object, next: object) {
    const bench = await held();
    const before = holdOf(bench);
    takeOver(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    bench.service.give("reviewer", THIRD_SESSION);
    bench.forgetAsked().service.plan("claim", first, next);
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT]);
    return { bench, before };
  }

  for (const isFreed of [true, false]) {
    test(`rule 2: the host knows the role as lost to B, the next claim is refused in C's name, and ${isFreed ? "the host has the role that this claim wins" : "one look after the 5 seconds tells the host"}`, async () => {
      const { bench } = await lostToBAndWanted(LATE, {});
      if (isFreed) free(bench);
      await bench.run(3.8);
      expect(bench.hears()).toEqual([]);
      await bench.run(1.5);
      expect(bench.hears()).toEqual([isFreed ? HELD : `${LOST}${THIRD_SESSION}`]);
      expect(bench.asked("claim", "read").slice(0, 3)).toEqual([SOFT, SOFT, LOOK]);
    });
  }

  test("rule 2: the host knows the role as lost to B, C is known by then, and the host hears of neither with its next word", async () => {
    const { bench } = await lostToBAndWanted(LATE, {});
    bench.service.plan("read", { answer: { lateBy: 1_000 } });
    bench.program.mail.take(REVIEWER);
    await bench.run(0.5);
    expect(bench.hears()).toEqual([]);
    free(bench);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const isNamed of [true, false]) {
    test(`rule 2: the next claim is refused ${isNamed ? "in C's name" : "without a name"}, the look after the 5 seconds names an epoch of this process that is over, and the host has the role in the end`, async () => {
      const { bench, before } = await lostToBAndWanted(
        { request: "lost" },
        isNamed ? {} : { answer: { raw: NAMELESS } }
      );
      if (before === undefined) throw new Error("the first claim won no hold");
      bench.service.role("reviewer").restore(before);
      await bench.run(MINUTE);
      expect(bench.asked("release")).toEqual([`release reviewer release ${before.epoch}`]);
      expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK, SOFT]);
      expect(bench.hears()).toEqual([HELD]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  async function lostToBWithinTheWish() {
    const bench = await held();
    const before = holdOf(bench);
    bench.service.plan("claim", { request: "lost" }, told(120));
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    bench.service.give("reviewer", OTHER_SESSION);
    await lookedAt(bench);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    bench.service.give("reviewer", THIRD_SESSION);
    await lookedAt(bench);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK, LOOK]);
    return { bench, before };
  }

  test("rule 2: the host has lost its old hold to B since it asked again, a look names C, and the host hears of C after the 5 seconds", async () => {
    const { bench } = await lostToBWithinTheWish();
    await bench.run(3.5);
    expect(bench.hears()).toEqual([]);
    await bench.run(1.5);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK, LOOK, LOOK]);
  });

  test("rule 2: the host has lost its old hold to B since it asked again, the look after the 5 seconds names an epoch of this process that is over, and the host hears nothing of C", async () => {
    const { bench, before } = await lostToBWithinTheWish();
    if (before === undefined) throw new Error("the first claim won no hold");
    bench.service.role("reviewer").restore(before);
    await bench.run(3 * MINUTE);
    expect(bench.asked("release")).toEqual([`release reviewer release ${before.epoch}`]);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("section 2: a claim from before the host's last word is refused in B's name, B lets go, and the host hears of its hold alone", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan(
      "claim",
      { request: "lost" },
      { answer: { lateBy: 500 } },
      { answer: "lost" }
    );
    want(bench);
    await bench.run(0.4);
    await comesBack(bench);
    want(bench);
    await bench.run(1);
    expect(bench.hears()).toEqual([]);
    free(bench);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K23, 12: by force, the connection breaks at once, the next claim is refused in B's name, and the host hears of B with the look 5 seconds after the silent claim", async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" });
    bench.program.mail.take(REVIEWER, epoch - 1n);
    await bench.run(0.1);
    const [silentAt = 0] = bench.askedAt("claim");
    await comesBack(bench);
    expect(bench.asked("claim")).toHaveLength(2);
    while (bench.now < silentAt + 5) {
      expect(bench.hears()).toEqual([]);
      await bench.run(0.1);
    }
    await bench.run(0.2);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    await bench.run(10 * MINUTE);
    expect(bench.asked("claim")).toHaveLength(2);
  });

  for (const isQuick of [false, true]) {
    test(`K23, 7: each claim is told to wait a second, and ${isQuick ? "the looks are answered at once: the host hears of B, and no claim goes any more" : "one look from before the last forty names B a minute late: the wish stays open"}`, async () => {
      const bench = await idle();
      bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", ...Array(150).fill(told(1)));
      const { isSilentTo } = bench.service;
      if (!isQuick) bench.service.plan("read", { answer: { lateBy: MINUTE * 1_000 } });
      want(bench);
      await bench.run(0.5);
      void bench.program.mail.holder(REVIEWER);
      if (!isQuick) {
        while (bench.asked("read").length === 0) await bench.run(0.05);
        const [askedAt = 0] = bench.askedAt("read");
        bench.service.isSilentTo = (text) => text.startsWith("read");
        await runTo(bench, askedAt + 59.9);
        expect(bench.asked("claim").length).toBeGreaterThan(40);
        await bench.run(1);
        expect(losses(bench.hears())).toEqual([]);
        bench.service.isSilentTo = isSilentTo;
        free(bench);
        await bench.run(4 * MINUTE);
        expect(losses(bench.hears())).toEqual([]);
        expect(holdOf(bench)?.session).toBe(SESSION);
        return;
      }
      await bench.run(3 * MINUTE);
      expect(bench.hears()).toEqual([LOST_TO_B]);
      const { length } = bench.asked("claim");
      await bench.run(10 * MINUTE);
      expect(bench.asked("claim")).toHaveLength(length);
    });
  }

  test("K23, 7: each claim is told to wait a second, and the look that names B is answered 23 seconds late, just before its repeat: the wish stays open", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", ...Array(150).fill(told(1)));
    const lost = { request: "lost" } as const;
    bench.service.plan("read", lost, lost, lost, { answer: { lateBy: 23_000 } });
    want(bench);
    await bench.run(0.5);
    void bench.program.mail.holder(REVIEWER);
    while (bench.asked("read").length < 4) await bench.run(0.05);
    const before = bench.asked("claim").length;
    await bench.run(22.9);
    expect(bench.asked("claim").length - before).toBeGreaterThan(15);
    await bench.run(0.3);
    expect(bench.asked("read")).toHaveLength(4);
    expect(losses(bench.hears())).toEqual([]);
  });

  async function refusedWhileItsLookIsOut(bench: Bench) {
    bench.service.plan("claim", { request: "lost" }, { answer: { lateBy: 5_500 } });
    bench.service.plan("read", { request: { lateBy: 1_000 } });
    want(bench);
    await bench.run(0.1);
    await comesBack(bench);
    void bench.program.mail.holder(REVIEWER);
    while (bench.asked("read").length === 0) await bench.run(0.05);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT, LOOK]);
  }

  for (const [who, gives] of [
    ["without a name", hiddenHolder],
    ["in B's name", (bench: Bench) => bench.service.give("reviewer", OTHER_SESSION)],
  ] as const) {
    test(`K23, fourteenth run: the next claim is refused ${who} while the look 5 seconds later is out, that look finds no lease, and the host has the role that one more claim wins`, async () => {
      const bench = await idle();
      gives(bench);
      await refusedWhileItsLookIsOut(bench);
      bench.service.loseLeases();
      await bench.run(10);
      expect(bench.hears()).toEqual([HELD]);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(bench.asked("claim")).toHaveLength(3);
    });
  }

  test("K23, fourteenth run: a session that the service does not name keeps the role, and the host hears of the loss only with the answer to one more claim", async () => {
    const bench = await idle();
    hiddenHolder(bench);
    await refusedWhileItsLookIsOut(bench);
    while (bench.asked("claim").length < 3) {
      expect([bench.now < 30, bench.hears()]).toEqual([true, []]);
      await bench.run(0.05);
    }
    await bench.run(0.1);
    expect(bench.hears()).toEqual(["reviewer lost to nobody known"]);
    await bench.run(10 * MINUTE);
    expect(bench.asked("claim")).toHaveLength(3);
  });

  test("K23, 6: its repeat 5 seconds later is refused in B's name, and the host hears it at once", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" });
    want(bench);
    while (bench.asked("claim").length < 2) await bench.run(0.05);
    await bench.run(0.05);
    expect(bench.hears()).toEqual([LOST_TO_B]);
    expect(bench.asked("claim", "read")).toEqual([SOFT, SOFT]);
  });

  test("rule 2: it is from the connection before, the next claim is not allowed, and the host hears it at once", async () => {
    const bench = await wantedOverABreak({
      answer: { raw: '{"protocol":1,"result":"refused","reason":"not_allowed"}' },
    });
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
  });
});

describe("a word from before the host's wish", () => {
  test("K13, 21: a slow look names B, who has let the role go, while the claim by force waits, and the host holds the role in the end", async () => {
    const bench = await idle();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("read", { answer: { lateBy: 9_000 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(1);
    bench.service.loseLeases();
    bench.service.plan("claim", told(30));
    bench.program.mail.take(REVIEWER);
    await bench.run(5 * MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K23, 1: a claim from before the host's last word is refused in B's name with handed_back, an older look names B, and the wish stays open", async () => {
    const bench = await idle();
    bench.random = 0.99;
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" }, { answer: { lateBy: 700 } }, told(1));
    bench.service.plan("read", { answer: { lateBy: 5_050 } });
    bench.program.mail.want(REVIEWER);
    await bench.run(0.2);
    void bench.program.mail.holder(REVIEWER);
    while (bench.asked("read").length === 0) await bench.run(0.05);
    bench.service.handBack("reviewer");
    while (bench.asked("claim").length < 2) await bench.run(0.05);
    bench.program.mail.want(REVIEWER);
    await bench.run(6);
    expect(losses(bench.hears())).toEqual([]);
    free(bench);
    await bench.run(6 * MINUTE);
    expect(bench.hears().at(-1)).toBe(HELD);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K13, 22: the refusal of an older claim ends no wish by force, and the host holds the role in the end", async () => {
    const bench = newBench();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { answer: { lateBy: 3_000 } });
    bench.start();
    await bench.run(1);
    free(bench);
    bench.service.plan("read", { answer: { lateBy: 4_000 } });
    bench.program.mail.take(REVIEWER);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });
});

describe("answers that contradict each other after a role's lease has gone back", () => {
  const LOST_TO_C = `${LOST}${THIRD_SESSION}`;
  const live = (session: string) => ({
    session,
    client_instance_id: "other",
    holder_state: "live" as const,
    last_seen: null,
    handed_back: false,
  });

  for (const [who, word] of [
    ["B", undefined],
    ["C", LOST_TO_C],
    ["nobody", undefined],
  ] as const) {
    test(`K23, 13: a look says nobody, the claim is refused in C's name, a look names B and an older one says nobody, and what the next look says counts: ${who}`, async () => {
      const bench = await idle();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      const says = (session?: string) => ({
        raw: encodeRoleLeaseRead({
          result: "lease",
          holder: session === undefined ? null : live(session),
          holder_epoch: epoch,
        }),
      });
      bench.service.plan(
        "read",
        { answer: says() },
        { answer: { ...says(), lateBy: 7_000 } },
        { answer: says(OTHER_SESSION) }
      );
      const raw = encodeRoleClaimAnswer({
        result: "refused",
        reason: "held_by_other",
        holder: live(THIRD_SESSION),
      });
      bench.service.plan("claim", { answer: { raw } });
      const since = bench.now;
      void bench.program.mail.holder(REVIEWER);
      await bench.run(0.2);
      bench.program.mail.want(REVIEWER);
      await runTo(bench, since + 5.2);
      void bench.program.mail.holder(REVIEWER);
      await runTo(bench, since + 13);
      expect(bench.asked("read")).toHaveLength(3);
      expect(bench.hears()).toEqual([LOST_TO_C, LOST_TO_B]);
      if (who === "C") {
        const role = bench.service.role("reviewer");
        role.hold = { ...bench.service.give("reviewer", THIRD_SESSION), epoch };
        role.epoch = epoch;
      }
      if (who === "nobody") free(bench);
      void bench.program.mail.holder(REVIEWER);
      await bench.run(1);
      expect(bench.hears()).toEqual(word === undefined ? [] : [word]);
      bench.program.mail.want(REVIEWER);
      await bench.run(1);
      const end = { B: LOST_TO_B, C: LOST_TO_C, nobody: HELD }[who];
      expect(bench.hears()).toEqual([end]);
    });
  }
});

describe("claims that are refused in one way for ten minutes", () => {
  const refusals = [
    ["a live B", OTHER_SESSION, "live", false, LOST_TO_B],
    ["a B that has gone", OTHER_SESSION, "gone", false, LOST_TO_B],
    ["a live B that has handed the role back", OTHER_SESSION, "live", true, PENDING],
    ["another process of this session", SESSION, "live", false, PENDING],
  ] as const;

  for (const [who, session, state, isHandedBack, word] of refusals) {
    for (const isForced of [false, true]) {
      for (const inTurn of [false, true]) {
        test(`K23, 11: ${isForced ? "by force" : "softly"}, in the name of ${who}${inTurn ? ", each second one has no answer" : ""}, and the host hears a word soon and few claims go`, async () => {
          const bench = await idle();
          const isOurs = session === SESSION;
          const id = isOurs ? "process-0" : "other";
          const { epoch } = bench.service.give("reviewer", session, id);
          if (isHandedBack) bench.service.handBack("reviewer");
          const refusal = {
            answer: {
              raw: encodeRoleClaimAnswer({
                result: "refused",
                reason: "held_by_other",
                holder: {
                  session,
                  client_instance_id: id,
                  holder_state: state,
                  last_seen: null,
                  handed_back: isHandedBack,
                },
              }),
            },
          };
          const lost = { answer: "lost" } as const;
          bench.service.plan(
            "claim",
            ...Array(100)
              .fill([refusal, inTurn ? lost : refusal])
              .flat()
          );
          if (isForced) bench.program.mail.take(REVIEWER, epoch);
          else bench.program.mail.want(REVIEWER);
          await bench.run(8);
          expect(bench.hears()[0]).toStartWith(word);
          await bench.run(10 * MINUTE);
          expect(bench.asked("claim").length).toBeLessThanOrEqual(40);
        });
      }
    }
  }
});
