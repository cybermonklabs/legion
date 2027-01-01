import { describe, expect, test } from "bun:test";
import { encodeRoleClaimAnswer } from "@legion/contracts/envoy-native";
import {
  type Bench,
  NEXT_SESSION,
  OTHER_SESSION,
  type Program,
  REVIEWER,
  SESSION,
} from "../../test/native/role-bench";
import { newBench, THIRD_SESSION } from "../../test/native/role-cases";

const WITHIN_MS = 5_000;
const REFUSED_FOR_THE_FIRST = encodeRoleClaimAnswer({
  result: "refused",
  reason: "held_by_other",
  holder: {
    session: SESSION,
    client_instance_id: "process-1",
    holder_state: "live",
    last_seen: null,
    handed_back: false,
  },
});

const holderOf = (bench: Bench) => bench.service.role("reviewer").hold?.session;

function start(bench: Bench, session: string, previous?: string): Program {
  const isAnother = session === OTHER_SESSION;
  return bench.start({
    session,
    process: isAnother ? "process-9" : "process-1",
    ...(previous === undefined ? {} : { previous }),
  });
}

async function claimsEachSecond(bench: Bench, other: Program, seconds: number): Promise<void> {
  for (let nth = 0; nth < seconds; nth += 1) {
    other.mail.want(REVIEWER);
    await bench.run(1);
  }
}

describe("a program moves its role to a new session", () => {
  for (const isTaken of [false, true]) {
    test(`K8, 6: the new session signs in under another principal, its soft claim is refused in the old one's name, and its claim by force with that epoch ${isTaken ? "is refused, since another session has the role by then" : "has the role in one step"}`, async () => {
      const bench = newBench();
      start(bench, SESSION);
      await bench.run(1);
      const { epoch } = bench.service.role("reviewer");
      bench.hears();
      bench.forgetAsked();
      bench.service.plan("claim", { answer: { raw: REFUSED_FOR_THE_FIRST } });
      const next = start(bench, NEXT_SESSION, SESSION);
      await bench.run(1);
      expect(bench.hears()).toEqual([`reviewer lost to ${SESSION}`]);
      if (isTaken) bench.service.give("reviewer", OTHER_SESSION);
      next.mail.take(REVIEWER, epoch);
      await bench.run(1);
      expect(bench.asked("claim")).toEqual([
        `claim reviewer soft after ${SESSION}`,
        `claim reviewer hard after ${SESSION} seen ${epoch}`,
      ]);
      expect(bench.hears()).toEqual([
        isTaken ? `reviewer lost to ${OTHER_SESSION}` : "reviewer held",
      ]);
      expect(holderOf(bench)).toBe(isTaken ? OTHER_SESSION : NEXT_SESSION);
    });
  }

  test("K8, 3: the old session ends once the new one has had its word, and a session that claims each second never has the role", async () => {
    const bench = newBench();
    const old = start(bench, SESSION);
    await bench.run(1);
    const other = start(bench, OTHER_SESSION);
    await claimsEachSecond(bench, other, 3);
    bench.hears();
    start(bench, NEXT_SESSION, SESSION);
    await bench.run(0.5);
    expect(bench.hears()).toEqual(["reviewer held"]);
    void old.mail.close(WITHIN_MS);
    await claimsEachSecond(bench, other, 60);
    expect(holderOf(bench)).toBe(NEXT_SESSION);
    expect(new Set(bench.hears())).toEqual(new Set([`reviewer lost to ${NEXT_SESSION}`]));
  });

  test("K8, 4: the claim of the second session is two seconds late, and the third one claims after its word", async () => {
    const bench = newBench();
    const first = start(bench, SESSION);
    await bench.run(1);
    const other = start(bench, OTHER_SESSION);
    await bench.run(1);
    bench.hears();
    bench.service.plan("claim", { request: { lateBy: 2_000 } });
    const second = start(bench, NEXT_SESSION, SESSION);
    await bench.run(3);
    expect(bench.hears()).toEqual(["reviewer held"]);
    expect(holderOf(bench)).toBe(NEXT_SESSION);
    void first.mail.close(WITHIN_MS);
    other.mail.want(REVIEWER);
    await bench.run(0.5);
    start(bench, THIRD_SESSION, NEXT_SESSION);
    await bench.run(0.5);
    void second.mail.close(WITHIN_MS);
    await claimsEachSecond(bench, other, 60);
    expect(holderOf(bench)).toBe(THIRD_SESSION);
    expect(bench.hears().filter((word) => word === "reviewer held")).toHaveLength(1);
  });

  for (const isRefusedAgain of [false, true]) {
    test(`K8, 5: no connection stands for two moves, the third session is refused in the first one's name, and names it ${isRefusedAgain ? "in vain" : "at once"}`, async () => {
      const bench = newBench();
      const first = start(bench, SESSION);
      await bench.run(2);
      first.break();
      bench.service.plan("claim", { request: "lost" });
      const second = start(bench, NEXT_SESSION, SESSION);
      await bench.run(0.1);
      second.break();
      await bench.run(5);
      void first.mail.close(WITHIN_MS);
      void second.mail.close(WITHIN_MS);
      await bench.run(6);
      expect(holderOf(bench)).toBe(SESSION);
      bench.hears();
      bench.forgetAsked();
      if (isRefusedAgain) {
        bench.service.instead = (verb) => (verb === "claim" ? REFUSED_FOR_THE_FIRST : undefined);
      }
      const third = start(bench, THIRD_SESSION, NEXT_SESSION);
      await bench.run(0.5);
      expect(bench.hears()).toEqual([`reviewer lost to ${SESSION}`]);
      third.mail.want(REVIEWER, SESSION);
      await bench.run(60);
      expect(bench.asked("claim")).toEqual([
        `claim reviewer soft after ${NEXT_SESSION}`,
        `claim reviewer soft after ${SESSION}`,
      ]);
      expect(bench.hears()).toEqual(
        isRefusedAgain ? [`reviewer lost to ${SESSION}`] : ["reviewer held"]
      );
      expect(holderOf(bench)).toBe(isRefusedAgain ? SESSION : THIRD_SESSION);
    });
  }
});
