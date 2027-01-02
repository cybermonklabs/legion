import { describe, expect, test } from "bun:test";
import { encodeRoleClaimAnswer, encodeRoleLeaseRead } from "@legion/contracts/envoy-native";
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
  again,
  FOURTH_SESSION,
  forced,
  free,
  HARD,
  HELD,
  held,
  heldWithOpen,
  hiddenHolder,
  holdOf,
  idle,
  LOST,
  losses,
  newBench,
  PENDING,
  runTo,
  SOFT,
  THIRD_SESSION,
  told,
  waits,
} from "../../test/native/role-cases";

const DAY = 24 * 60 * MINUTE;
const NAMELESS_LOSS = `${LOST}nobody known`;
const SUPERSEDED = '{"protocol":1,"result":"superseded"}';
const holderIs = (session: string) =>
  ({
    session,
    client_instance_id: "other",
    holder_state: "live",
    last_seen: null,
    handed_back: false,
  }) as const;
const looksSay = (bench: Bench) =>
  bench.service.asked
    .filter(({ verb, saidAt }) => verb === "read" && saidAt !== undefined)
    .sort((one, other) => (one.saidAt ?? 0) - (other.saidAt ?? 0))
    .map(({ said }) => {
      const { result, holder } = JSON.parse(said ?? "{}");
      return result === "lease" ? (holder?.session ?? "nobody") : result;
    });

async function knowsB(): Promise<{ bench: Bench; epoch: bigint }> {
  const bench = await idle();
  bench.random = 0.99;
  const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
  void bench.program.mail.holder(REVIEWER);
  await bench.run(1);
  return { bench: bench.forgetAsked(), epoch };
}

describe("messages that the host puts off", () => {
  test("R19, 2: both answers come from inside the call for the 16th, and the 17th comes after all that are put off", async () => {
    const bench = newBench();
    let isFirst = true;
    bench.host = (what) => {
      if (!isFirst || what !== "m16") return "open";
      isFirst = false;
      bench.answer("m1", "handled");
      for (const name of names(2, 15)) bench.answer(name, "not-now");
      return "not-now";
    };
    for (const name of names(1, 17)) bench.service.store(name);
    bench.start();
    await bench.run(4);
    expect(bench.hears()).toEqual([HELD, ...again(names(1, 16))]);
    await bench.run(2);
    expect(bench.hears()).toEqual(again(names(2, 17)));
    for (const name of names(2, 17)) bench.answer(name, "handled");
    await bench.run(1);
    expect(bench.service.waiting()).toBe(0);
  });

  test("R20, 2: the host fails at the second after it has taken it, the third is out by then, and both come again in order", async () => {
    const bench = await held();
    const failure = Promise.withResolvers<never>();
    bench.host = (what) => {
      if (what === "m2") return failure.promise;
      return what === "m3" ? "open" : "handled";
    };
    for (const name of names(1, 3)) bench.service.store(name);
    await bench.run(1);
    expect(bench.hears()).toEqual(["m1", "m2", "m3"]);
    failure.reject(new Error("the page is closed"));
    await bench.run(0.1);
    bench.answer("m3", "not-now");
    bench.host = () => "handled";
    await bench.run(4);
    expect(bench.hears()).toEqual([]);
    await bench.run(2);
    expect(bench.hears()).toEqual(["m2", "m3"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("H2, 3: the connection changes every 50 seconds, and after two minutes one line names the time of the first not now", async () => {
    const bench = await held();
    bench.host = () => "not-now";
    bench.service.store("m1");
    const first = new Date(bench.clock.now()).toISOString().slice(0, 19);
    const lines = () => bench.logged.filter((line) => line.includes("its host"));
    for (const seconds of [50, 50, 19]) {
      await bench.run(seconds);
      if (seconds === 50) bench.program.loseConnection();
    }
    expect(lines()).toEqual([]);
    await bench.run(3);
    expect(lines()).toEqual([expect.stringContaining(`waits for its host since ${first}`)]);
    await bench.run(28);
    bench.program.loseConnection();
    await bench.run(50);
    bench.program.loseConnection();
    await bench.run(40);
    expect(lines()).toHaveLength(1);
    bench.host = () => "handled";
    await bench.run(6);
    expect(lines().slice(1)).toEqual([expect.stringContaining("moves again")]);
  });
});

describe("a claim by force", () => {
  for (const isKnown of [true, false]) {
    test(`K3, 8: the service goes back to the epoch that this session has released, ${isKnown ? "though a newer one is known" : "and no newer one is known"}, and the claim names it`, async () => {
      const bench = await held();
      const before = holdOf(bench);
      if (before === undefined) throw new Error("the role is not held");
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(1);
      bench.service.give("reviewer", FOURTH_SESSION);
      if (isKnown) void bench.program.mail.holder(REVIEWER);
      await bench.run(1);
      bench.forgetAsked();
      bench.service.plan("read", { request: "lost" });
      bench.program.mail.take(REVIEWER);
      await bench.run(1);
      bench.service.role("reviewer").restore(before);
      free(bench);
      await bench.run(5 * MINUTE);
      expect(bench.asked("claim")).toEqual([forced(before.epoch)]);
      expect(bench.hears()).toEqual([HELD]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  for (const whose of ["this session", "another session"]) {
    test(`K4, 3: without an epoch its answer is lost, the next look shows a lease that ${whose} has released, and the host holds the role`, async () => {
      const bench = await idle();
      const isOwn = whose === "this session";
      hiddenHolder(bench);
      bench.service.plan("claim", {}, isOwn ? { answer: "lost" } : { request: "lost" });
      bench.program.mail.take(REVIEWER);
      await bench.run(1);
      if (!isOwn) bench.service.give("reviewer", OTHER_SESSION);
      free(bench);
      await bench.run(2 * MINUTE);
      expect(looksSay(bench).slice(0, 2)).toEqual(["no_lease", "nobody"]);
      expect(bench.asked("claim")).toEqual([SOFT, HARD, SOFT]);
      expect(bench.hears()).toEqual([HELD]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  for (const [who, session, how, comes] of [
    ["C", THIRD_SESSION, "has gone", "goesAway"],
    ["C", THIRD_SESSION, "has handed the role back", "handBack"],
    ["B", OTHER_SESSION, "has gone", "goesAway"],
    ["B", OTHER_SESSION, "has handed the role back", "handBack"],
    ["the program's last session", FOURTH_SESSION, "is live", undefined],
  ] as const) {
    test(`K22, 6: by force with B's epoch, a look shows a higher one of ${who}, who ${how}, and one soft claim wins after the wait`, async () => {
      const bench = await idle();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
      const isLast = session === FOURTH_SESSION;
      const previous = isLast ? ` after ${FOURTH_SESSION}` : "";
      if (isLast) bench.program.mail.want(REVIEWER, FOURTH_SESSION);
      await bench.run(1);
      bench.hears();
      bench.forgetAsked().service.plan("claim", told(30 * MINUTE));
      bench.program.mail.take(REVIEWER, epoch);
      await bench.run(1);
      bench.service.give("reviewer", session, isLast ? "process-1" : "other");
      if (comes === "goesAway") bench.service.goesAway(session);
      if (comes === "handBack") bench.service.handBack("reviewer");
      await runTo(bench, 29 * MINUTE);
      const first = `${HARD}${previous} seen ${epoch}`;
      expect(losses(bench.hears())).toEqual([]);
      expect(bench.asked("claim")).toEqual([first]);
      await runTo(bench, 32 * MINUTE);
      expect(bench.asked("claim")).toEqual([first, `${SOFT}${previous}`]);
      expect(bench.hears()).toContain(HELD);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  for (const answer of [{ lateBy: 7_000 }, "lost"] as const) {
    const isLost = answer === "lost";
    test(`K15, ${isLost ? 2 : 1}: behind a hidden holder the claim names no epoch, the host hears lost without a name, and then held though the answer is ${isLost ? "lost" : "late"}`, async () => {
      const bench = await heldWithOpen("m1");
      bench.service.plan("receipt", { answer: { raw: SUPERSEDED, lateBy: 1_000 } });
      bench.answer("m1", "handled");
      await bench.run(0.1);
      bench.service.loseLeases();
      hiddenHolder(bench);
      bench.service.plan("claim", {}, { answer });
      bench.service.plan("read", {}, ...Array(2).fill({ answer: "lost" }));
      bench.program.mail.take(REVIEWER);
      await bench.run(6.5);
      expect(bench.hears()).toEqual([NAMELESS_LOSS]);
      expect(bench.asked("claim")).toEqual([SOFT, HARD]);
      await bench.run(5 * MINUTE);
      expect(bench.hears()).toEqual([HELD, "m1, maybe again"]);
      expect(bench.asked("claim")).toEqual(isLost ? [SOFT, HARD, SOFT] : [SOFT, HARD]);
      expect(bench.asked("release")).toEqual([]);
      expect(holdOf(bench)?.session).toBe(SESSION);
      expect(bench.service.waiting()).toBe(0);
    });

    test(`K15, ${isLost ? 2 : 1}: it is the soft claim after no_lease, the host hears lost without a name, and then held though the answer is ${isLost ? "lost" : "late"}`, async () => {
      const bench = await heldWithOpen("m1");
      bench.service.plan("receipt", { answer: { raw: SUPERSEDED, lateBy: 1_000 } });
      bench.answer("m1", "handled");
      await bench.run(0.1);
      bench.service.loseLeases();
      bench.service.plan("claim", { answer });
      bench.service.plan("read", {}, ...Array(2).fill({ answer: "lost" }));
      bench.program.mail.take(REVIEWER);
      await bench.run(5 * MINUTE);
      expect(bench.hears()).toEqual([NAMELESS_LOSS, HELD]);
      expect(bench.asked("claim", "release")).toEqual([SOFT, SOFT]);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }
});

describe("answers that cross", () => {
  for (const isLive of [true, false]) {
    test(`K13, 16: a look names B, who ${isLive ? "is live, while the claim has no answer" : "has gone, while the claim waits"}, an older one says nobody with that epoch, and the host holds the role in the end`, async () => {
      const bench = await idle();
      bench.service.give("reviewer", OTHER_SESSION);
      if (!isLive) bench.service.goesAway(OTHER_SESSION);
      if (isLive) bench.service.plan("claim", ...Array(3).fill({ request: "lost" }));
      else bench.service.plan("claim", told(10 * MINUTE));
      bench.service.plan("read", { request: { lateBy: 11_000 } });
      void bench.program.mail.holder(REVIEWER);
      await bench.run(5.5);
      void bench.program.mail.holder(REVIEWER);
      bench.program.mail.want(REVIEWER);
      await bench.run(4);
      free(bench);
      await bench.run(3);
      expect(looksSay(bench)).toEqual([OTHER_SESSION, OTHER_SESSION, "nobody"]);
      expect(bench.hears()).toEqual([]);
      await bench.run(15 * MINUTE);
      expect(losses(bench.hears())).toEqual([]);
      expect(new Set(bench.asked("claim"))).toEqual(new Set([SOFT]));
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  test("K13, 17: the claim is refused in C's name, and a look that says that B holds an older epoch comes after it", async () => {
    const { bench, epoch } = await knowsB();
    const refusal = encodeRoleClaimAnswer({
      result: "refused",
      reason: "held_by_other",
      holder: holderIs(THIRD_SESSION),
    });
    const old = encodeRoleLeaseRead({
      result: "lease",
      holder: holderIs(OTHER_SESSION),
      holder_epoch: epoch - 1n,
    });
    const late = { raw: old, lateBy: 1_500 };
    bench.service.plan("claim", { answer: { raw: refusal, lateBy: 5_800 } });
    bench.service.plan("read", { answer: late });
    bench.program.mail.want(REVIEWER);
    await bench.run(0.5);
    void bench.program.mail.holder(REVIEWER);
    const third = bench.service.give("reviewer", THIRD_SESSION);
    await bench.run(5 * MINUTE);
    expect(bench.asked("claim", "read").slice(0, 2)).toEqual([SOFT, "read reviewer"]);
    expect(looksSay(bench)[1]).toBe(OTHER_SESSION);
    expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
    expect(bench.asked("claim")).toEqual([SOFT]);
    expect(holdOf(bench)).toBe(third);
  });

  for (const isAnswered of [true, false]) {
    test(`K13, 18: a look from before a held claim says no_lease after a superseded, the look after that ${isAnswered ? "says so too" : "has no answer"}, and no claim goes`, async () => {
      const bench = await heldWithOpen("m1");
      bench.service.plan(
        "read",
        { answer: { raw: encodeRoleLeaseRead({ result: "no_lease" }), lateBy: 6_000 } },
        ...(isAnswered ? [] : Array(3).fill({ answer: "lost" }))
      );
      void bench.program.mail.holder(REVIEWER);
      await bench.run(0.5);
      bench.program.mail.want(REVIEWER);
      await bench.run(5);
      expect(bench.asked("claim")).toEqual([SOFT]);
      bench.service.give("reviewer", OTHER_SESSION);
      bench.service.loseLeases();
      bench.service.plan("receipt", { answer: { raw: SUPERSEDED } });
      bench.hears();
      bench.answer("m1", "handled");
      await bench.run(16 * MINUTE);
      expect(bench.hears()).toEqual([NAMELESS_LOSS]);
      expect(bench.asked("claim")).toEqual([SOFT]);
      expect(holdOf(bench)).toBeUndefined();
    });
  }

  test("K13, 19: the claim goes before the second look, which says nobody, the first look and the refusal name B after it, and one soft claim goes", async () => {
    const { bench } = await knowsB();
    bench.service.plan("read", { answer: { lateBy: 10_400 } });
    bench.service.plan("claim", { answer: { lateBy: 5_800 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(0.5);
    bench.program.mail.want(REVIEWER);
    await bench.run(7);
    free(bench);
    await bench.run(3 * MINUTE);
    expect(bench.asked("claim", "read").slice(0, 4)).toEqual([
      "read reviewer",
      SOFT,
      "read reviewer",
      SOFT,
    ]);
    expect(looksSay(bench).slice(1, 3)).toEqual(["nobody", OTHER_SESSION]);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  test("K13, 19: the claim goes five seconds after the second look, which says nobody, the first look and the refusal name B after it, and one soft claim goes", async () => {
    const { bench } = await knowsB();
    bench.service.plan("read", { answer: { lateBy: 12_500 } }, { request: { lateBy: 5_500 } });
    bench.service.plan("claim", { answer: { lateBy: 2_000 } });
    void bench.program.mail.holder(REVIEWER);
    await bench.run(6.4);
    bench.program.mail.want(REVIEWER);
    await bench.run(5);
    free(bench);
    await bench.run(3 * MINUTE);
    expect(bench.asked("claim", "read").slice(0, 4)).toEqual([
      "read reviewer",
      "read reviewer",
      SOFT,
      SOFT,
    ]);
    expect(looksSay(bench).slice(1, 3)).toEqual(["nobody", OTHER_SESSION]);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(bench.hears()).toEqual([HELD]);
    expect(holdOf(bench)?.session).toBe(SESSION);
  });

  for (const isLookFirst of [false, true]) {
    test(`K13, 22: the leases are lost, ${isLookFirst ? "the claim that follows no_lease never arrives" : "the look for a claim by force waits for an older claim"}, and the refusal of that older claim ends no wish by force`, async () => {
      const bench = newBench();
      bench.random = 0.99;
      bench.service.give("reviewer", OTHER_SESSION);
      const lateBy = isLookFirst ? 5_600 : 3_000;
      bench.service.plan("claim", { answer: { lateBy } });
      if (isLookFirst) bench.service.plan("claim", { request: "lost" });
      bench.start();
      await bench.run(1);
      free(bench);
      bench.service.loseLeases();
      bench.program.mail.take(REVIEWER);
      await runTo(bench, lateBy / 1_000);
      const first = isLookFirst ? ["read reviewer", SOFT] : [];
      expect(bench.asked("claim", "read")).toEqual([SOFT, ...first]);
      expect(bench.hears()).toEqual([]);
      await bench.run(5 * MINUTE);
      expect(bench.asked("claim")).toEqual([SOFT, SOFT, ...(isLookFirst ? [SOFT] : [])]);
      expect(looksSay(bench)[0]).toBe("no_lease");
      expect(looksSay(bench).length).toBeGreaterThan(isLookFirst ? 1 : 0);
      expect(bench.hears().at(-1)).toBe(HELD);
      expect(holdOf(bench)?.session).toBe(SESSION);
    });
  }

  test("K14, 6: a superseded comes while the host's claim is open, nobody says who has the role, and the claim is then refused in B's name", async () => {
    const bench = await heldWithOpen("m1");
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("claim", { request: "lost" }, { answer: { lateBy: 2_000 } });
    bench.service.plan("read", ...Array(3).fill({ answer: "lost" }));
    bench.program.mail.want(REVIEWER);
    await bench.run(0.5);
    bench.answer("m1", "handled");
    await bench.run(6);
    expect(bench.hears()).toEqual([NAMELESS_LOSS]);
    await bench.run(16 * MINUTE);
    expect(bench.hears()).toEqual([`${LOST}${OTHER_SESSION}`]);
    expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
    expect(holdOf(bench)).toBe(other);
  });

  for (const wasHeld of [true, false]) {
    test(`A1, second run besides: a look from a minute before the not_allowed has named another process, the rights come back, and ${wasHeld ? "the former holder" : "a host without a hold"} hears pending only with the claim's answer`, async () => {
      const bench = newBench();
      if (!wasHeld) bench.service.give("reviewer", SESSION, "process-0");
      bench.start();
      await runTo(bench, 25);
      if (wasHeld) bench.service.give("reviewer", SESSION, "process-0");
      void bench.program.mail.holder(REVIEWER);
      await runTo(bench, 85);
      expect(bench.hears()).toContain(PENDING);
      bench.service.plan("read", ...Array(4).fill({ answer: "lost" }));
      bench.program.signInAgain(rightsTo("OTHER"));
      await bench.run(1.15);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
      bench.service.plan("claim", { answer: { lateBy: 2_000 } });
      bench.program.signInAgain(rightsTo("ACME"));
      await bench.run(1.9);
      expect(bench.hears()).toEqual([]);
      await bench.run(1);
      expect(bench.hears()).toEqual([PENDING]);
    });
  }
});

describe("waits and the end", () => {
  for (const days of [1, 30]) {
    test(`P4, ${days} ${days === 1 ? "day" : "days"}: a claim and a page that are told to wait so long go after 24 hours, also over a new connection and under new rights`, async () => {
      for (const comes of ["nothing", "a connection", "new rights"]) {
        const bench = await held();
        bench.random = 0.99;
        for (const verb of ["claim", "catchup"] as const)
          bench.service.plan(verb, told(days * DAY));
        bench.program.mail.want(TESTER);
        bench.service.push("reviewer");
        await bench.run(60 * MINUTE);
        if (comes === "a connection") bench.program.loseConnection();
        if (comes === "new rights") bench.program.signInAgain(rightsTo("ACME", "OPS"));
        await bench.run(DAY);
        for (const call of ["claim tester", "catchup reviewer"]) {
          const times = bench.service.asked.filter(({ text }) => text.startsWith(call));
          const [wait] = waits(times.slice(-2).map(({ at }) => at / 1_000));
          expect([comes, call, wait]).toEqual([comes, call, expect.closeTo(DAY, 0)]);
        }
      }
    });
  }

  test("E4: the line about a refused end names the reason and the 300 seconds, and the end goes on", async () => {
    const bench = await held();
    bench.service.plan("end", { answer: { refusal: { code: "bad_request" } } });
    const from = bench.now;
    const closed = bench.program.mail.close(10_000);
    let endedAt: number | undefined;
    void closed.then(() => {
      endedAt = bench.now;
    });
    await bench.run(20);
    expect(bench.asked("end")).toEqual(["end"]);
    expect(bench.logged).toEqual([
      expect.stringMatching(/^warn: .*\(bad_request\).* look alive for 300 seconds$/),
    ]);
    expect((endedAt ?? Number.POSITIVE_INFINITY) - from).toBeLessThan(1);
  });
});
