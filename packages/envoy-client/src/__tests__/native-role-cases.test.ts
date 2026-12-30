import { afterEach, describe, expect, test } from "bun:test";
import {
  type CanonicalScope,
  type EnvoyPresence,
  encodeRoleCatchupAnswer,
  encodeRoleLeaseRead,
  encodeRoleRequestAuthority,
  ROLE_AUTHORITY_HEADER,
  roleCallSubject,
  roleServiceReplyPrefix,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { type ConnectionOptions, errors, headers } from "@nats-io/nats-core";
import { envelopeText } from "../../test/native/envelope-text";
import { randomFrom } from "../../test/native/random";
import {
  Bench,
  MINUTE,
  NEXT_SESSION,
  names,
  OTHER_SESSION,
  PLANNER,
  REVIEWER,
  rightsTo,
  SESSION,
  TESTER,
} from "../../test/native/role-bench";
import { StandInBroker } from "../../test/native/stand-in-broker";
import { brokerSignIn } from "../native/broker-sign-in";
import type { SignedIn } from "../native/role-links";

const again = (list: readonly string[]) => list.map((name) => `${name}, maybe again`);
const NEVER = { never: { kind: "host_refused" } } as const;
const HOUR = 60 * MINUTE;
const LOST = "reviewer lost to ";
const UNAVAILABLE = '{"protocol":1,"result":"unavailable","retry_after_ms":60000}';

const benches: Bench[] = [];
function newBench(): Bench {
  const bench = new Bench();
  benches.push(bench);
  return bench;
}

afterEach(() => {
  expect(benches.splice(0).flatMap(({ service }) => service.faults)).toEqual([]);
});

const epochOf = (bench: Bench, role = "reviewer") => bench.service.role(role).holder?.epoch ?? 0n;
const isFree = (bench: Bench) => bench.service.role("reviewer").holder?.released !== false;
const isKept = (bench: Bench) =>
  !isFree(bench) && bench.service.role("reviewer").holder?.handedBack === false;
const waits = (times: readonly number[]) =>
  times.slice(1).map((at, i) => Math.round((at - (times[i] ?? 0)) * 100) / 100);

async function held(...stored: readonly string[]): Promise<Bench> {
  const bench = newBench();
  bench.start();
  await bench.run(1);
  for (const name of stored) bench.service.store(name);
  await bench.run(1);
  expect(bench.hears()[0]).toBe("reviewer held");
  return bench.forgetAsked();
}

async function heldWithOpen(...stored: readonly string[]): Promise<Bench> {
  const bench = newBench();
  bench.host = () => "open";
  bench.start();
  await bench.run(1);
  for (const name of stored) bench.service.store(name);
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer held", ...stored]);
  return bench.forgetAsked();
}

describe("reading", () => {
  test("R1", async () => {
    const bench = newBench();
    for (const name of names(1, 250)) bench.service.store(name);
    bench.start();
    await bench.run(5);
    expect(bench.hears()).toEqual(["reviewer held", ...again(names(1, 250))]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("R2", async () => {
    const bench = await held("m1");
    bench.service.store("m2", { push: false });
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([]);
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m2"]);
    expect(bench.asked("catchup").at(-1)).toEndWith(" after 0");
  });

  test("R3", async () => {
    const bench = newBench();
    bench.service.pageSize = 2;
    for (const name of ["h1", "h2"]) bench.service.store(name, { about: "OPS" });
    bench.service.store("m3");
    bench.start();
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m3, maybe again"]);
  });

  test("R4", async () => {
    const bench = newBench();
    bench.service.pageSize = 2;
    for (const name of names(1, 3)) bench.service.store(name);
    const still = { protocol: 1, result: "page", next: 2, more: true, gap_at: null, copies: [] };
    bench.service.plan("catchup", {}, { answer: { raw: JSON.stringify(still) } });
    bench.start();
    await bench.run(10);
    const [, second = 0, third = 0] = bench.askedAt("catchup");
    expect(third - second).toBeGreaterThanOrEqual(5);
    expect(bench.said).toEqual(["reviewer held", ...again(names(1, 3))]);
  });

  test("R5", async () => {
    const bench = await heldWithOpen("m1", "m2");
    bench.service.plan("receipt", { answer: "lost" });
    bench.service.store("m3");
    await bench.run(1);
    bench.answer("m2", "handled");
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m3"]);
  });

  test("R6", async () => {
    const bench = newBench();
    bench.record.set("m1", "handled");
    for (const name of names(1, 2)) bench.service.store(name);
    bench.start();
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", ...again(names(1, 2))]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("R7", async () => {
    const bench = newBench();
    bench.service.store("m1");
    await bench.run(1);
    bench.start();
    await bench.run(1);
    bench.service.store("m2");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m1, maybe again", "m2"]);
  });

  test("R8", async () => {
    const bench = await held();
    const role = bench.service.role("reviewer");
    for (const at of [100, 100, 200]) {
      role.gapAt = at;
      bench.service.push("reviewer");
      await bench.run(1);
    }
    expect(bench.hears()).toEqual(["gap 100", "gap 200"]);
  });

  test("R9", async () => {
    const bench = newBench();
    bench.service.store("m1");
    bench.service.store("later", { body: '{"format":2}' });
    bench.service.store("m3");
    bench.start();
    await bench.run(1);
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "reviewer newer 2", ...again(["m1", "m3"])]);
    expect([bench.service.waiting(), bench.service.refused]).toEqual([1, []]);
  });

  test("R10", async () => {
    const bench = await held();
    bench.service.store("broken", { body: "{" });
    bench.service.store("m2");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m2"]);
    expect([bench.service.waiting(), bench.service.refused]).toEqual([0, ["unreadable"]]);
  });

  test("R11", async () => {
    const bench = await held();
    const origin = `notifications.legion.acme.input.v1.${SESSION}.instruction`;
    bench.service.store("an instruction", { origin });
    bench.service.store("from Dispatch", { body: envelopeText("from Dispatch", "dispatch") });
    await bench.run(1);
    expect(bench.hears()).toEqual(["from Dispatch"]);
    expect(bench.service.refused).toEqual(["agent_input_refused"]);
  });

  test("R12", async () => {
    const bench = newBench();
    bench.host = (what) => (what === "other" ? "handled" : "open");
    bench.start({ roles: [REVIEWER, TESTER] });
    await bench.run(1);
    for (const name of names(1, 3)) bench.service.store(name);
    await bench.run(1);
    bench.hears();
    bench.answer("m1", "handled");
    bench.answer("m2", "not-now");
    bench.answer("m3", "not-now");
    bench.service.store("m4");
    bench.service.store("other", { role: "tester" });
    await bench.run(4.9);
    expect(bench.hears()).toEqual(["other"]);
    await bench.run(0.2);
    expect(bench.hears()).toEqual(["m2", "m3", "m4"]);
    expect(bench.service.waiting()).toBe(3);
  });

  test("R13", async () => {
    const bench = newBench();
    for (const name of names(1, 1_000)) bench.service.store(name);
    bench.host = () => "not-now";
    bench.start();
    await bench.run(HOUR);
    expect(bench.asked("catchup")).toHaveLength(1);
    bench.hears();
    bench.host = () => "handled";
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(again(names(1, 1_000)));
    expect(bench.service.waiting()).toBe(0);
  });

  test("R14", async () => {
    const bench = await held();
    bench.service.plan("catchup", { answer: { lateBy: 2_000 } });
    bench.service.push("reviewer");
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1.5);
    expect(bench.hears()).toEqual(["m1"]);
    expect(bench.asked("catchup")).toHaveLength(2);
  });

  test("R15", async () => {
    const bench = newBench();
    bench.host = (what) => (what === "m2" ? NEVER : "handled");
    for (const name of names(1, 3)) bench.service.store(name);
    bench.start();
    await bench.run(1);
    const ends = bench.asked("receipt", "refuse").map((text) => text.split(" ").slice(3).join(" "));
    expect(ends.sort()).toEqual(["m1", "m2 host_refused", "m3"]);
  });

  test("R16", async () => {
    const few = await heldWithOpen(...names(1, 3));
    for (const name of names(1, 3)) few.answer(name, "not-now");
    await few.run(5.1);
    expect(few.hears()).toEqual(names(1, 3));
    const many = newBench();
    many.host = () => "open";
    for (const name of names(1, 20)) many.service.store(name);
    many.start();
    await many.run(1);
    expect(many.hears()).toEqual(["reviewer held", ...again(names(1, 16))]);
    many.answer("m3", "handled");
    expect(many.hears()).toEqual(again(["m17"]));
  });

  test("R17", async () => {
    const bench = await heldWithOpen(...names(1, 3));
    bench.answer("m2", "handled");
    bench.answer("m3", "not-now");
    await bench.run(5.1);
    expect(bench.hears()).toEqual(["m3"]);
    bench.answer("m1", "not-now");
    bench.answer("m3", "not-now");
    await bench.run(5.1);
    expect(bench.hears()).toEqual(["m1", "m3"]);
  });

  test("R18", async () => {
    const bench = newBench();
    bench.host = () => NEVER;
    bench.service.store("m1");
    bench.service.plan("refuse", { request: "lost" });
    const program = bench.start();
    await bench.run(1);
    program.crash();
    bench.start({ process: "process-2" });
    await bench.run(6 * MINUTE);
    expect(bench.service.refused).toEqual(["host_refused"]);
    expect(bench.asked("receipt")).toEqual([]);
  });

  test("R19", async () => {
    const bench = await heldWithOpen(...names(1, 16));
    bench.service.store("m17");
    await bench.run(1);
    bench.answer("m1", "handled");
    expect(bench.hears()).toEqual(["m17"]);
    for (const name of names(2, 17)) bench.answer(name, "not-now");
    await bench.run(5.1);
    expect(bench.hears()).toEqual(names(2, 17));
  });

  test("R19: both answers from inside the call that hands the host the 16th", async () => {
    for (const words of [
      ["handled", "not-now"],
      ["not-now", "handled"],
    ] as const) {
      const bench = await held();
      let given = 0;
      bench.host = () => {
        given += 1;
        if (given === 16)
          for (const [at, word] of words.entries()) bench.answer(`m${at + 1}`, word);
        return "open";
      };
      for (const name of names(1, 17)) bench.service.store(name);
      await bench.run(1);
      expect(bench.hears()).toEqual(names(1, 16));
      const putOff = words[0] === "not-now" ? "m1" : "m2";
      await bench.run(3);
      expect(bench.hears()).toEqual([]);
      for (const name of names(3, 16)) bench.answer(name, "not-now");
      await bench.run(5.1);
      expect(bench.hears()).toEqual([putOff, ...names(3, 17)]);
    }
  });

  test("R20", async () => {
    const bench = await heldWithOpen(...names(1, 3));
    bench.answer("m1", "handled");
    bench.answer("m2", "not-now");
    bench.answer("m3", "not-now");
    await bench.run(4.9);
    expect(bench.hears()).toEqual([]);
    await bench.run(0.2);
    expect(bench.hears()).toEqual(["m2", "m3"]);
  });
});

describe("a host that stands still", () => {
  test("H1", async () => {
    const bench = newBench();
    bench.host = (what) => (what === "m1" ? "open" : "handled");
    bench.start({ roles: [REVIEWER, TESTER] });
    await bench.run(1);
    for (const name of names(1, 20)) bench.service.store(name);
    bench.service.store("other", { role: "tester" });
    await bench.run(10 * MINUTE);
    expect(bench.said.filter((what) => !what.includes(" held")).sort()).toEqual(
      [...names(1, 20), "other"].sort()
    );
    expect(bench.logged).toHaveLength(1);
    expect(bench.logged[0]).toMatch(/^info: role reviewer of ACME .* waits for its host since/);
  });

  test("H2", async () => {
    for (const word of ["not-now", "throws"] as const) {
      const bench = await held();
      bench.host = () => word;
      bench.service.store("m1");
      await bench.run(HOUR);
      expect(bench.hears().length).toBeGreaterThan(700);
      bench.host = () => "handled";
      await bench.run(6);
      const lines = bench.logged.filter((line) => !line.startsWith("error: "));
      expect(bench.logged.length - lines.length).toBe(word === "throws" ? 1 : 0);
      expect(lines.map((line) => line.replace(/^.*\) (waits|moves).*$/, "$1"))).toEqual([
        "waits",
        "moves",
      ]);
      expect(bench.service.waiting()).toBe(0);
    }
  });
});

describe("gaps", () => {
  test("G1", async () => {
    const bench = newBench();
    bench.host = () => "open";
    const program = bench.start();
    await bench.run(1);
    for (const name of names(1, 16)) bench.service.store(name);
    await bench.run(1);
    bench.service.role("reviewer").gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", ...names(1, 16)]);
    bench.answer("m1", "handled");
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.answer("gap 100", "not-now");
    program.break();
    await bench.run(2);
    program.comeBack();
    await bench.run(6);
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.answer("gap 100", "handled");
    bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual([]);
  });

  test("G2", async () => {
    const bench = await held();
    bench.host = () => "open";
    const role = bench.service.role("reviewer");
    role.gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(1);
    bench.answer("gap 100", "not-now");
    role.gapAt = 200;
    bench.service.push("reviewer");
    await bench.run(6);
    expect(bench.hears().sort()).toEqual(["gap 100", "gap 100", "gap 200"]);
  });

  test("G3", async () => {
    const pushed = await held();
    pushed.service.role("reviewer").gapAt = 100;
    pushed.service.push("reviewer");
    await pushed.run(1);
    expect(pushed.hears()).toEqual(["gap 100"]);
    const cutOff = newBench();
    const program = cutOff.start();
    await cutOff.run(1);
    program.break();
    cutOff.service.role("reviewer").gapAt = 100;
    await cutOff.run(10 * MINUTE);
    cutOff.hears();
    program.comeBack();
    await cutOff.run(1);
    expect(cutOff.hears()).toContain("gap 100");
  });

  test("H2: the connection changes every 50 seconds", async () => {
    const bench = await held();
    bench.host = () => "not-now";
    bench.service.store("m1");
    for (let i = 0; i < 5; i += 1) {
      await bench.run(49);
      bench.program.break();
      await bench.run(1);
      bench.program.comeBack();
    }
    const lines = bench.logged.filter((line) => line.includes("its host"));
    expect(lines).toHaveLength(1);
  });

  test("G4", async () => {
    const bench = await held();
    bench.host = (what) =>
      what.startsWith("gap") ? { never: { kind: "host_refused" } } : "handled";
    const role = bench.service.role("reviewer");
    role.gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(10 * MINUTE);
    expect(bench.hears()).toEqual(Array.from({ length: 121 }, () => "gap 100"));
    expect(bench.logged).toEqual([
      expect.stringMatching(/^error: role reviewer of ACME .*to save a gap.*never/),
    ]);
    bench.record.clear();
    bench.host = () => "handled";
    await bench.run(20);
    expect(bench.hears()).toEqual(["gap 100", "m1"]);
    expect(bench.logged.slice(1)).toEqual([expect.stringContaining("moves again")]);
    bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual([]);
  });

  test("G4: a gap answered with never after a long wait has a line of its own", async () => {
    const bench = await held();
    bench.host = () => "open";
    bench.service.role("reviewer").gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(3 * MINUTE);
    expect(bench.logged).toEqual([expect.stringContaining("waits for its host")]);
    bench.answer("gap 100", { never: { kind: "host_refused" } });
    await bench.run(1);
    expect(bench.logged.slice(1)).toEqual([
      expect.stringMatching(/^error: .*to save a gap.*never/),
    ]);
  });
});

describe("receipts", () => {
  test("C1", async () => {
    const bench = await heldWithOpen("m1");
    bench.record.set("m1", "handled");
    bench.program.crash();
    expect(bench.asked("receipt")).toEqual([]);
    bench.start({ process: "process-2" });
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer pending", "reviewer held", ...again(["m1"])]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("C2", async () => {
    const bench = await held();
    const receipt = `receipt reviewer ${epochOf(bench)} m1`;
    bench.service.plan("receipt", { answer: "lost" });
    bench.service.store("m1");
    await bench.run(10 * MINUTE);
    expect(bench.asked("receipt")).toEqual([receipt, receipt]);
    expect(bench.hears()).toEqual(["m1"]);
  });

  test("C3", async () => {
    const bench = await held();
    bench.service.isSilentTo = (text) => text.endsWith(" m1");
    for (const name of names(1, 5)) bench.service.store(name);
    await bench.run(1);
    expect(bench.hears()).toEqual(names(1, 5));
    expect(bench.service.waiting()).toBe(1);
    await bench.run(10 * MINUTE);
    bench.service.isSilentTo = () => false;
    await bench.run(7 * MINUTE);
    expect(bench.service.waiting()).toBe(0);
    expect(bench.hears()).toEqual(["reviewer silent", "reviewer answers"]);
  });

  test("C4", async () => {
    const claimed = await heldWithOpen(...names(1, 3));
    claimed.service.loseLeases();
    for (const name of names(1, 3)) claimed.answer(name, "handled");
    await claimed.run(1);
    const epoch = epochOf(claimed);
    expect(claimed.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(claimed.asked("receipt").slice(3)).toEqual(
      names(1, 3).map((name) => `receipt reviewer ${epoch} ${name}`)
    );
    expect(claimed.asked("catchup")).toEqual([`catchup reviewer ${epoch} after 0`]);
    expect(claimed.hears()).toEqual([]);

    const taken = await heldWithOpen(...names(1, 3));
    taken.service.loseLeases();
    for (const name of names(1, 3)) taken.answer(name, "handled");
    await taken.run(0.015);
    const { epoch: others } = taken.service.give("reviewer", OTHER_SESSION);
    await taken.run(10 * MINUTE);
    expect(taken.hears()).toEqual([LOST + OTHER_SESSION]);
    taken.service.role("reviewer").holder = undefined;
    taken.program.mail.want(REVIEWER);
    taken.host = () => "handled";
    await taken.run(1);
    expect(epochOf(taken)).toBeGreaterThan(others);
    expect(taken.asked("receipt").slice(3)).toEqual(
      names(1, 3).map((name) => `receipt reviewer ${epochOf(taken)} ${name}`)
    );
    expect(taken.hears()).toEqual(["reviewer held", ...again(names(1, 3))]);
  });

  test("C5", async () => {
    const bench = await heldWithOpen("m1", "m2");
    bench.service.give("reviewer", OTHER_SESSION);
    bench.answer("m1", "handled");
    await bench.run(5);
    expect(bench.hears()).toEqual([LOST + OTHER_SESSION]);
    bench.forgetAsked().answer("m2", "handled");
    await bench.run(20 * MINUTE);
    expect(bench.asked("receipt", "refuse", "catchup", "claim", "release")).toEqual([]);
  });

  test("C6", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.give("reviewer", SESSION, "process-9");
    bench.answer("m1", "handled");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    expect(bench.asked("read")).toEqual(["read reviewer"]);
  });

  test("C7", async () => {
    const same = await heldWithOpen("m1", "m2");
    const before = epochOf(same);
    same.service.loseLeases();
    await same.run(100);
    expect(epochOf(same)).toBeGreaterThan(before);
    for (const name of names(3, 20)) same.service.store(name);
    await same.run(1);
    expect(same.hears()).toEqual(names(3, 16));
    same.answer("m2", "handled");
    await same.run(1);
    expect(same.asked("receipt")).toEqual([`receipt reviewer ${epochOf(same)} m2`]);
    expect(same.hears()).toEqual(["m17"]);
    same.forgetAsked().answer("m1", "not-now");
    for (const name of names(3, 17)) same.answer(name, "handled");
    await same.run(6);
    expect(same.asked("catchup")).toEqual([`catchup reviewer ${epochOf(same)} after 0`]);
    expect(same.hears()).toEqual([...again(["m1"]), ...names(18, 20)]);

    const other = await heldWithOpen("m1", "m2");
    other.service.give("reviewer", OTHER_SESSION);
    await other.run(100);
    other.service.role("reviewer").mail.shift();
    other.service.role("reviewer").holder = undefined;
    other.program.mail.want(REVIEWER);
    await other.run(1);
    expect(other.hears()).toEqual([LOST + OTHER_SESSION, "reviewer held"]);
    other.answer("m1", "not-now");
    other.answer("m2", "not-now");
    await other.run(6);
    expect(other.hears()).toEqual(again(["m2"]));
  });

  test("C8", async () => {
    const back = await held();
    back.service.plan("refuse", { answer: "lost" });
    back.service.store("broken", { body: "{" });
    await back.run(1);
    back.program.break();
    await back.run(1);
    back.program.comeBack();
    await back.run(MINUTE);
    expect(back.asked("refuse")).toHaveLength(2);
    expect([back.service.refused, back.hears()]).toEqual([["unreadable"], []]);

    const lost = await held();
    lost.service.plan("refuse", { request: "lost" });
    lost.service.store("broken", { body: "{" });
    await lost.run(1);
    lost.program.break();
    lost.service.give("reviewer", OTHER_SESSION);
    lost.program.comeBack();
    await lost.run(MINUTE);
    expect(lost.asked("refuse")).toHaveLength(2);
    lost.service.role("reviewer").holder = undefined;
    lost.forgetAsked().program.mail.want(REVIEWER);
    await lost.run(1);
    expect(lost.asked("refuse")).toEqual([`refuse reviewer ${epochOf(lost)} m1 unreadable`]);
    expect(lost.hears()).toEqual([LOST + OTHER_SESSION, "reviewer held"]);
  });

  test("C9", async () => {
    const taken = await heldWithOpen("m1", "m2");
    taken.service.give("reviewer", OTHER_SESSION);
    taken.service.push("reviewer");
    await taken.run(100);
    const denied = await heldWithOpen("m1", "m2");
    denied.program.signInAgain(rightsTo("OPS"));
    await denied.run(1);
    for (const [bench, word] of [
      [taken, LOST + OTHER_SESSION],
      [denied, "reviewer not-allowed"],
    ] as const) {
      expect([bench.hears(), bench.open.size]).toEqual([[word], 2]);
      bench.answer("m1", "not-now");
      bench.answer("m2", "not-now");
      await bench.run(10 * MINUTE);
      expect(bench.hears()).toEqual([]);
    }
  });

  test("C10", async () => {
    const bench = await heldWithOpen("m1", "m2");
    const other = bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(100);
    bench.answer("m1", "not-now");
    bench.answer("m2", "not-now");
    bench.service.role("reviewer").mail = [];
    other.released = true;
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    await bench.run(6);
    bench.service.store("m3");
    await bench.run(0.1);
    expect(bench.hears()).toEqual([LOST + OTHER_SESSION, "reviewer held", "m3"]);
  });
});

describe("claims", () => {
  test("K1", async () => {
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

  test("K2", async () => {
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

  test("K3", async () => {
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

  test("K4", async () => {
    for (const [isSeen, calls] of [
      [true, ["claim reviewer hard seen", "claim reviewer hard seen"]],
      [false, ["claim reviewer hard", "read reviewer"]],
    ] as const) {
      const bench = newBench();
      const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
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
      expect(bench.asked("claim")).toHaveLength(calls.length === 2 && isSeen ? 2 : 1);
      expect(bench.service.role("reviewer").holder).toBe(third);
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
      expect(bench.service.role("reviewer").holder?.session).toBe(SESSION);
    }
  });

  test("K5", async () => {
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
    bench.service.plan("claim", { request: { lateBy: 20_000 } });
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

  test("K6", async () => {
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

  test("K7", async () => {
    const bench = await held();
    const before = epochOf(bench);
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(1);
    expect(bench.service.role("reviewer").holder?.handedBack).toBe(true);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1);
    expect(epochOf(bench)).toBeGreaterThan(before);
    expect(bench.hears()).toEqual(["reviewer held", "m1"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("K8", async () => {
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

  test("K9", async () => {
    for (const stored of [["m1"], []]) {
      const bench = newBench();
      bench.host = () => "not-now";
      for (const name of stored) bench.service.store(name);
      bench.service.plan("claim", { request: { lateBy: 20_000 } });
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
      expect(bench.service.role("reviewer").holder?.session).toBe(OTHER_SESSION);
    }
    const again = newBench();
    again.service.plan("claim", { request: { lateBy: 20_000 } });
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
        late.service.plan("claim", { request: { lateBy: lateBy * 1_000 } });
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
    bench.service.plan("claim", { request: { lateBy: 10_000 } });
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
        const holder = bench.service.role("reviewer").holder;
        const isHandedBack = words.at(-1) === "hand_back";
        expect([after, words, holder?.released, holder?.handedBack]).toEqual([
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

  test("A1: a role that the rights refuse goes by release, also where the host hands it back after that", async () => {
    const bench = await held();
    bench.service.plan("release", { request: "lost" });
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(MINUTE);
    const epoch = String(epochOf(bench));
    const release = `release reviewer release ${epoch}`;
    expect(bench.asked("release")).toEqual([release, release]);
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
      await bench.run(HOUR);
      expect(isFree(bench)).toBe(true);
      expect(bench.asked("read").length).toBeLessThan(isUnavailable ? 4 : 3);
    }
  });

  test("K10", async () => {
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

  test("K11", async () => {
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
    expect(pending.service.role("reviewer").holder).toBe(process0);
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

  test("K12", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.plan("receipt", { request: { lateBy: 2_000 } });
    bench.answer("m1", "handled");
    void bench.program.mail.release(REVIEWER, "release");
    bench.service.loseLeases();
    await bench.run(20 * MINUTE);
    expect(bench.asked("receipt")).not.toEqual([]);
    expect(bench.asked("claim")).toEqual([]);
  });

  test("K13", async () => {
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

  test("K14", async () => {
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
    bench.service.plan("claim", { request: { lateBy: 2 * MINUTE * 1_000 } });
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

  test("K15", async () => {
    for (const [isSeen, answer, calls] of [
      [true, { lateBy: 8_000 }, ["hard", "hard"]],
      [false, { lateBy: 8_000 }, ["hard", "soft", "soft"]],
      [true, "lost", ["hard", "hard", "hard"]],
      [false, "lost", ["hard", "soft", "soft"]],
    ] as const) {
      const bench = await heldWithOpen("m1");
      const other = bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", { answer }, { answer });
      if (!isSeen) bench.service.plan("read", { answer: { lateBy: 4_000 } });
      bench.program.mail.take(REVIEWER, isSeen ? other.epoch : undefined);
      await bench.run(1);
      bench.answer("m1", "handled");
      await bench.run(20 * MINUTE);
      expect(bench.hears()).toEqual([`${LOST}nobody known`, "reviewer held"]);
      expect(bench.service.role("reviewer").holder?.session).toBe(SESSION);
      expect(bench.asked("release")).toEqual([]);
      const seen = isSeen ? ` seen ${other.epoch}` : "";
      expect(bench.asked("claim").slice(0, calls.length)).toEqual(
        calls.map((mode) => `claim reviewer ${mode}${mode === "hard" ? seen : ""}`)
      );
    }
    const late = await heldWithOpen("m1");
    late.service.give("reviewer", OTHER_SESSION);
    late.service.plan("claim", { answer: "lost" });
    late.service.plan("read", { answer: { lateBy: 4_000 } });
    late.program.mail.take(REVIEWER);
    await late.run(1);
    late.answer("m1", "handled");
    await late.run(20 * MINUTE);
    expect(late.hears()).toEqual([`${LOST}nobody known`, "reviewer held"]);
    expect(late.asked("claim")).toEqual(["claim reviewer hard", "claim reviewer soft"]);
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

  test("K16", async () => {
    for (const names of [true, false]) {
      const bench = newBench();
      const other = bench.service.give("reviewer", OTHER_SESSION);
      bench.service.plan("claim", { request: "lost" });
      bench.start({ roles: [] });
      await bench.run(1);
      bench.program.mail.take(REVIEWER, names ? other.epoch : undefined);
      await bench.run(1);
      void bench.program.mail.release(REVIEWER, "release");
      bench.program.mail.want(REVIEWER);
      await bench.run(2 * MINUTE);
      const [first, ...rest] = bench.asked("claim");
      expect(first).toContain(" hard");
      expect(rest).toEqual(["claim reviewer soft"]);
      expect(bench.service.role("reviewer").holder).toBe(other);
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
    expect(bench.service.role("reviewer").holder).toBe(other);
  });

  test("K17", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.plan("read", { answer: { lateBy: 4_000 } });
    bench.forgetAsked();
    while (bench.asked("read").length === 0) await bench.run(0.1);
    const other = bench.service.give("reviewer", OTHER_SESSION);
    bench.answer("m1", "handled");
    await bench.run(1);
    other.released = true;
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([expect.stringMatching(/^reviewer lost to /)]);
    expect(bench.asked("claim")).toEqual([]);
  });

  test("K19", async () => {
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

  test("K20", async () => {
    for (const isHeld of [true, false]) {
      const bench = newBench();
      if (isHeld) bench.service.give("reviewer", OTHER_SESSION);
      bench.start({ rights: rightsTo("OPS"), roles: [] });
      await bench.run(1);
      bench.program.mail.take(REVIEWER, bench.service.role("reviewer").holder?.epoch);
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

describe("rights", () => {
  const FEWER = rightsTo("OPS");
  const MORE = rightsTo("ACME", "OPS");
  const OTHERS = rightsTo("ACME", "QA");

  const lastRead = (bench: Bench, since: number) => (bench.askedAt("read").at(-1) ?? 0) - since;

  test("A1", async () => {
    const page = await heldWithOpen("m1");
    page.service.plan("receipt", { request: "lost" });
    page.answer("m1", "handled");
    const denied = encodeRoleCatchupAnswer({ result: "not_allowed" });
    page.service.plan("catchup", { answer: { raw: denied } });
    page.service.push("reviewer");
    const claim = newBench();
    claim.start({ rights: FEWER });
    const read = await held();
    const unseen = encodeRoleLeaseRead({ result: "not_allowed" });
    read.service.plan("read", { answer: { raw: unseen } });
    for (const bench of [page, claim, read]) {
      const start = bench.now;
      await bench.run(100);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
      expect(isFree(bench)).toBe(true);
      expect(bench.asked("receipt")).toHaveLength(bench === page ? 1 : 0);
      bench.forgetAsked();
      await bench.run(20 * MINUTE);
      expect(bench.asked("claim", "catchup", "receipt", "release")).toEqual([]);
      if (bench !== claim) continue;
      expect(lastRead(bench, start)).toBeGreaterThan(12 * MINUTE);
      expect(lastRead(bench, start)).toBeLessThan(14 * MINUTE);
    }
    const again = newBench();
    const program = again.start({ rights: FEWER });
    await again.run(MINUTE);
    again.forgetAsked();
    program.break();
    await again.run(1);
    program.comeBack();
    await again.run(20 * MINUTE);
    expect(again.asked("claim", "catchup")).toEqual([]);
  });

  test("A2", async () => {
    for (const [verb, during, after] of [
      ["claim", ["reviewer silent"], ["reviewer answers", "m2, maybe again"]],
      ["read", ["m2", "reviewer silent"], ["reviewer answers"]],
      ["catchup", ["reviewer silent"], ["reviewer answers", "m2"]],
      ["receipt", ["m2", "reviewer silent"], ["reviewer answers"]],
      [undefined, ["reviewer silent"], ["m2", "reviewer answers"]],
    ] as const) {
      const bench = await heldWithOpen("m1");
      bench.host = () => "handled";
      bench.service.instead = (asked) =>
        asked === verb || (verb === undefined && asked !== "heartbeat") ? UNAVAILABLE : undefined;
      if (verb === "claim") bench.service.loseLeases();
      bench.answer("m1", "handled");
      bench.service.store("m2");
      if (verb === "claim") await bench.run(100);
      await bench.run(3 * HOUR);
      expect(bench.hears()).toEqual([...during]);
      bench.service.instead = undefined;
      await bench.run(2 * MINUTE);
      expect(bench.hears()).toEqual([...after]);
      expect([isFree(bench), bench.service.waiting()]).toEqual([false, 0]);
    }
  });

  test("A3", async () => {
    const bench = await heldWithOpen(...names(1, 16));
    const epoch = epochOf(bench);
    for (const name of names(17, 19)) bench.service.store(name);
    bench.service.plan("receipt", { request: "lost" });
    await bench.run(1);
    bench.answer("m1", "handled");
    expect(bench.hears()).toEqual(["m17"]);
    await bench.run(1);
    bench.forgetAsked().program.signInAgain(MORE);
    bench.answer("m2", "handled");
    await bench.run(0.005);
    expect(bench.hears()).toEqual([]);
    await bench.run(1);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.asked("catchup")).toEqual([`catchup reviewer ${epoch} after 0`]);
    expect(bench.hears()).toEqual(["m18"]);
    for (const name of names(3, 18)) bench.answer(name, "handled");
    bench.answer("m19", "handled");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m19"]);
    expect([epochOf(bench), bench.service.waiting()]).toEqual([epoch, 0]);
  });

  test("A3: only the heartbeat uses the old connection while the sign-in for new rights waits", async () => {
    for (const isBroken of [false, true]) {
      const bench = newBench();
      const old = bench.hub.connect();
      let changed = () => {};
      const signedIn = (connection: SignedIn["connection"], rights: CanonicalScope): SignedIn => ({
        connection,
        rights,
        follow: (tell) => {
          changed = tell;
          return () => {};
        },
      });
      const next = Promise.withResolvers<SignedIn>();
      const signIns = [Promise.resolve(signedIn(old, rightsTo("ACME"))), next.promise];
      bench.start({
        signIn: () => signIns.shift() ?? Promise.reject(new Error("a third sign-in")),
      });
      await bench.run(1);
      bench.hears();
      changed();
      if (isBroken) {
        old.break();
        await bench.run(1);
        old.comeBack();
        await bench.run(1);
      }
      bench.forgetAsked().service.store("m1");
      bench.service.push("reviewer");
      await bench.run(100);
      expect(bench.asked("claim", "read", "catchup", "receipt")).toEqual([]);
      expect(bench.asked("heartbeat").length).toBeGreaterThan(0);
      expect(bench.hears()).toEqual([]);
      next.resolve(signedIn(bench.hub.connect(), MORE));
      await bench.run(1);
      expect(bench.hears()).toEqual(["m1"]);
    }
  });

  test("A4", async () => {
    const bench = await held();
    bench.program.signInAgain(MORE);
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1);
    expect([bench.hears(), bench.service.waiting()]).toEqual([["m1"], 0]);
    const made = headers();
    made.set(ROLE_AUTHORITY_HEADER, encodeRoleRequestAuthority({ scope: rightsTo("ACME") }));
    const context = tokenAnswerContextId(MORE, SESSION);
    bench.hub
      .connect()
      .publish(
        roleCallSubject("read", SESSION, context),
        '{"protocol":1,"role":"reviewer","project":"ACME"}',
        { headers: made, reply: `${roleServiceReplyPrefix("session", SESSION, context)}.1` }
      );
    await bench.run(1);
    expect(bench.service.faults.splice(0)).toEqual([
      "read states rights that are not those of its subject",
    ]);
  });

  test("A5", async () => {
    const bench = newBench();
    bench.start({ rights: "none", roles: [REVIEWER, TESTER] });
    await bench.run(20 * MINUTE);
    bench.program.mail.want(PLANNER);
    await bench.run(20 * MINUTE);
    expect([bench.asked(), bench.hears()]).toEqual([[], ["no-rights"]]);
  });

  test("A6", async () => {
    const bench = newBench();
    bench.service.plan("claim", { answer: { lateBy: 3_000 } }, { answer: { lateBy: 5_000 } });
    bench.start();
    await bench.run(0.1);
    bench.program.signInAgain(FEWER);
    await bench.run(0.1);
    bench.program.signInAgain(OTHERS);
    await bench.run(MINUTE);
    expect(bench.asked("claim")).toHaveLength(3);
    expect(bench.asked("release")).toEqual([]);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });

  test("A7", async () => {
    const bench = await held();
    bench.service.plan("claim", { request: { lateBy: 2_000 } });
    bench.program.signInAgain(MORE);
    await bench.run(1);
    bench.program.signInAgain(OTHERS);
    await bench.run(2);
    const stale = tokenAnswerContextId(MORE, SESSION);
    expect(bench.service.role("reviewer").holder?.context).toBe(stale);
    await bench.run(3 * MINUTE);
    bench.service.store("m1");
    await bench.run(2 * MINUTE);
    expect(bench.hears()).toEqual(["m1"]);

    for (const start of [1, 30, 60, 80]) {
      const later = await held();
      await later.run(start);
      later.service.plan("claim", { request: { lateBy: 10 * MINUTE * 1_000 } });
      later.program.signInAgain(MORE);
      await later.run(1);
      later.program.signInAgain(OTHERS);
      await later.run(10 * MINUTE);
      expect(later.service.role("reviewer").holder?.context).toBe(stale);
      await later.run(3 * MINUTE);
      later.service.store("m1");
      await later.run(2 * MINUTE);
      expect(later.hears()).toEqual(["m1"]);
    }

    const back = await held();
    void back.program.mail.release(REVIEWER, "hand_back");
    await back.run(1);
    back.forgetAsked().program.signInAgain(MORE);
    await back.run(20 * MINUTE);
    expect(back.asked("claim")).toEqual([]);
  });

  test("A8", async () => {
    const shrunk = newBench();
    shrunk.service.plan("claim", { answer: "lost" });
    shrunk.start();
    await shrunk.run(1);
    expect(isFree(shrunk)).toBe(false);
    shrunk.program.signInAgain(FEWER);
    await shrunk.run(5);
    expect(shrunk.asked("read")).toEqual(["read reviewer"]);
    expect(isFree(shrunk)).toBe(true);
    expect(shrunk.hears()).toEqual(["reviewer not-allowed"]);

    const changed = newBench();
    changed.service.plan("claim", { answer: "lost" }, { answer: { lateBy: 3_000 } });
    changed.start();
    await changed.run(1);
    changed.program.signInAgain(FEWER);
    await changed.run(1);
    changed.program.signInAgain(OTHERS);
    await changed.run(MINUTE);
    expect(changed.asked("release")).toEqual([]);
    expect(isFree(changed)).toBe(false);
    expect(changed.hears()).toEqual(["reviewer held"]);
  });

  test("A9", async () => {
    const bench = await held();
    bench.program.crash();
    bench.service.store("m1");
    const start = bench.now;
    bench.forgetAsked().start({ process: "process-2", rights: FEWER });
    await bench.run(20 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    expect(bench.asked("claim", "catchup")).toEqual(["claim reviewer soft"]);
    expect(lastRead(bench, start)).toBeGreaterThan(12 * MINUTE);
    expect(lastRead(bench, start)).toBeLessThan(14 * MINUTE);
  });

  test("A8: the claim of a role that was handed back arrives after the read under narrower rights", async () => {
    const bench = newBench();
    bench.service.plan("claim", { request: { lateBy: 3_000 } });
    bench.start();
    await bench.run(1);
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(1);
    bench.program.signInAgain(rightsTo("OPS"));
    await bench.run(2);
    expect(bench.asked("read", "release")).toEqual(["read reviewer"]);
    expect(isKept(bench)).toBe(true);
    await bench.run(2 * MINUTE);
    expect(isKept(bench)).toBe(false);
  });

  test("A10", async () => {
    const MORE = rightsTo("ACME", "OPS");
    for (const at of ["before the token is presented", "after it"]) {
      const bench = newBench();
      const broker = new StandInBroker(rightsTo("ACME"));
      const credential = broker.credential();
      const made: ReturnType<typeof bench.hub.connect>[] = [];
      const present = ({ authenticator }: ConnectionOptions) => {
        for (const each of [authenticator].flat()) each?.("nonce");
      };
      bench.start({
        signIn: brokerSignIn({
          credential: () => credential,
          servers: ["nats://127.0.0.1:4222"],
          connectionName: "a host",
          warn: () => {},
          clock: bench.clock,
          dial: async (options) => {
            if (at === "after it") present(options);
            if (made.length === 0) {
              broker.authority = MORE;
              await credential.renew();
            }
            if (at !== "after it") present(options);
            const connection = bench.hub.connect();
            made.push(connection);
            return connection;
          },
        }),
      });
      await bench.run(2 * MINUTE);
      expect(made.map((each) => each.isClosed())).toEqual(
        at === "after it" ? [true, false] : [false]
      );
      const under = new Set(bench.service.asked.map(({ context }) => context));
      expect([...under]).toEqual([tokenAnswerContextId(MORE, SESSION)]);
      expect(bench.hears()).toEqual(["reviewer held"]);
      void bench.program.mail.close();
      await bench.run(MINUTE);
    }
  });

  test("A11", async () => {
    const bench = newBench();
    let changed = () => {};
    const connection = bench.hub.connect();
    const signIns = [{ connection, rights: rightsTo("ACME") }];
    bench.start({
      signIn: async () => {
        const signedIn = signIns.shift();
        if (signedIn === undefined) return new Promise(() => {});
        return {
          ...signedIn,
          follow: (tell) => {
            changed = tell;
            return () => {};
          },
        };
      },
    });
    await bench.run(10);
    bench.hears();
    changed();
    await bench.run(MINUTE);
    connection.break();
    await bench.run(2);
    bench.forgetAsked();
    connection.comeBack();
    await bench.run(4 * MINUTE);
    const beats = [72, 90, 180, 270].map((at) => expect.closeTo(at, 1));
    expect(bench.askedAt("heartbeat")).toEqual(beats);
    expect(bench.service.isLive(SESSION, "process-1")).toBe(true);
    expect(bench.hears()).toEqual(["reviewer silent"]);
  });

  test("A12", async () => {
    for (const word of ["want", "take"] as const) {
      const bench = await held();
      void bench.program.mail.release(REVIEWER, "hand_back");
      await bench.run(1);
      bench.program.signInAgain(rightsTo("OPS"));
      bench.forgetAsked();
      bench.program.mail[word](REVIEWER);
      await bench.run(20);
      expect(bench.asked("claim", "read")).toEqual([
        `claim reviewer ${word === "want" ? "soft" : "hard"}`,
        "read reviewer",
      ]);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    }
  });
});

describe("the connection", () => {
  const isRoleCall = (text: string) => text !== "heartbeat" && text !== "end";
  const isHeartbeat = (text: string) => text === "heartbeat";

  test("P1", async () => {
    const bench = newBench();
    const second = { role: "reviewer", project: "OPS" };
    bench.start({ roles: [REVIEWER, second], rights: rightsTo("ACME", "OPS") });
    await bench.run(1);
    bench.forgetAsked().service.store("m1", { project: "OPS" });
    await bench.run(1);
    const epoch = bench.service.role("reviewer", "OPS").holder?.epoch;
    expect(bench.asked("catchup")).toEqual([`catchup reviewer ${epoch} after 0`]);
    expect(bench.hears()).toEqual(["reviewer held", "reviewer held", "m1"]);
  });

  test("P2", async () => {
    const bench = await held();
    bench.service.plan("catchup", { answer: { lateBy: 2_000 } });
    bench.service.push("reviewer");
    await bench.run(1);
    for (let push = 0; push < 10; push += 1) bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.asked("catchup")).toHaveLength(2);
  });

  test("P3", async () => {
    const bench = await heldWithOpen("m1", "m2");
    const epoch = epochOf(bench);
    bench.service.isSilentTo = isRoleCall;
    bench.answer("m1", "handled");
    bench.answer("m2", "handled");
    bench.service.push("reviewer");
    bench.program.mail.want(TESTER);
    await bench.run(MINUTE);
    bench.program.break();
    await bench.run(1);
    bench.forgetAsked().program.comeBack();
    await bench.run(4);
    const receipts = ["m1", "m2"].map((name) => `receipt reviewer ${epoch} ${name}`);
    expect(bench.asked("claim", "catchup", "receipt").sort()).toEqual([
      `catchup reviewer ${epoch} after 0`,
      "claim reviewer soft",
      "claim tester soft",
      ...receipts,
    ]);
  });

  test("P4", async () => {
    const bench = await held();
    bench.service.plan("catchup", { answer: { raw: UNAVAILABLE } });
    bench.service.push("reviewer");
    await bench.run(10);
    bench.forgetAsked().program.break();
    await bench.run(1);
    bench.program.comeBack();
    await bench.run(48);
    expect(bench.asked("catchup")).toEqual([]);
    await bench.run(2);
    expect(bench.asked("catchup")).toHaveLength(1);
  });

  test("P5", async () => {
    for (const [random, expected] of [
      [0, [5, 10, 20, 40, 80, 160, 300, 300, 300, 300]],
      [1, [6.25, 12.5, 25, 50, 100, 200, 375, 375, 375]],
    ] as const) {
      const bench = newBench();
      bench.random = random;
      bench.service.isSilentTo = isRoleCall;
      bench.start();
      await bench.run(HOUR / 2);
      expect(waits(bench.askedAt("claim"))).toEqual([...expected]);
      expect(bench.logged.map((line) => line.split(" ")[0])).toEqual(["error:"]);
      expect(bench.hears()).toEqual(["reviewer silent"]);
      bench.service.isSilentTo = () => false;
      await bench.run(10 * MINUTE);
      expect(bench.hears()).toEqual(["reviewer held", "reviewer answers"]);
      bench.service.plan("catchup", { request: "lost" });
      bench.forgetAsked().service.push("reviewer");
      await bench.run(MINUTE);
      expect(waits(bench.askedAt("catchup"))).toEqual([5 + random * 1.25]);
    }
    for (const verb of ["catchup", "receipt"]) {
      const one = await heldWithOpen("m1");
      one.service.isSilentTo = (text) => text.startsWith(verb);
      one.answer("m1", "handled");
      one.service.push("reviewer");
      const from = new Date(one.clock.now()).toISOString().slice(0, 19);
      await one.run(119);
      expect([one.hears(), one.logged]).toEqual([[], []]);
      await one.run(HOUR / 2);
      expect(one.hears()).toEqual(["reviewer silent"]);
      expect(one.logged).toEqual([
        expect.stringMatching(new RegExp(`^error: .*an answer.*since ${from}`)),
      ]);
      one.service.isSilentTo = () => false;
      await one.run(7 * MINUTE);
      expect([one.hears(), one.service.waiting()]).toEqual([["reviewer answers"], 0]);
    }
    for (const changes of [false, true]) {
      const named = await held();
      const raw = encodeRoleCatchupAnswer({ result: "unavailable", retry_after_ms: 600_000 });
      named.service.plan("catchup", { answer: { raw } });
      named.service.store("m1");
      await named.run(10);
      if (changes) named.program.signInAgain(rightsTo("ACME", "OPS"));
      await named.run(109);
      expect([named.hears(), named.logged]).toEqual([[], []]);
      await named.run(8 * MINUTE);
      expect(named.hears()).toEqual(["reviewer silent"]);
      expect(named.logged).toEqual([expect.stringMatching(/^warn: .*a pause that the service/)]);
      await named.run(2 * MINUTE);
      expect(named.hears()).toEqual(["reviewer answers", "m1"]);
    }
    const late = newBench();
    late.service.plan("claim", { answer: { lateBy: 3_000 } });
    late.start();
    await late.run(3.1);
    expect(late.hears()).toEqual(["reviewer held"]);
    await late.run(MINUTE);
    expect(late.asked("claim")).toHaveLength(1);
  });

  test("P5: no page comes, while each claim is answered and the connection breaks each minute", async () => {
    const bench = await held();
    bench.service.isSilentTo = (text) => text.startsWith("catchup");
    bench.service.store("m1");
    const toldAt: number[] = [];
    const from = bench.now;
    for (let i = 0; i < 20; i += 1) {
      await bench.run(MINUTE);
      bench.program.break();
      await bench.run(0.1);
      bench.program.comeBack();
      if (bench.hears().includes("reviewer silent")) toldAt.push(bench.now - from);
    }
    expect(toldAt).toHaveLength(1);
    expect(toldAt[0]).toBeLessThan(4 * MINUTE);
    expect(bench.logged.filter((line) => line.startsWith("error: "))).toHaveLength(1);
  });

  test("P6", async () => {
    const bench = newBench();
    bench.host = (what) => (Number(what.slice(1)) <= 44 ? "handled" : "open");
    for (const name of names(1, 100)) bench.service.store(name);
    bench.start();
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", ...again(names(1, 60))]);
    bench.program.break();
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(1);
    for (const name of names(45, 50)) bench.answer(name, "handled");
    bench.program.comeBack();
    await bench.run(1);
    expect(bench.hears()).toEqual([LOST + OTHER_SESSION]);
    for (const name of names(51, 60)) bench.answer(name, "handled");
    await bench.run(10 * MINUTE);
    expect(bench.hears()).toEqual([]);
  });

  test("P7", async () => {
    const bench = newBench();
    bench.service.isSilentTo = isHeartbeat;
    bench.start();
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m1"]);
    await bench.run(10 * MINUTE);
    expect(bench.service.waiting()).toBe(0);
  });

  test("P8", async () => {
    const bench = await held();
    bench.service.isSilentTo = isHeartbeat;
    await bench.run(HOUR / 2);
    bench.program.mail.want(TESTER);
    bench.service.store("m1");
    await bench.run(1);
    expect(bench.hears()).toEqual(["presence-silent", "tester held", "m1"]);
    await bench.run(HOUR / 2);
    expect(bench.hears()).toEqual([]);
    expect(bench.asked("release")).toEqual([]);
    expect(bench.service.waiting()).toBe(0);
    expect(Math.max(...waits(bench.askedAt("heartbeat")).slice(1))).toBeLessThanOrEqual(30);
  });

  const cuts: Readonly<Record<string, (bench: Bench) => Promise<void>>> = {
    "comes back": async (bench) => {
      bench.program.break();
      await bench.run(0.5);
      bench.program.comeBack();
    },
    "closes for good": async (bench) => {
      bench.program.loseConnection();
      await bench.run(0.5);
    },
  };

  test.each(Object.entries(cuts))(
    "P8: no heartbeat is answered, and a connection that %s breaks each minute",
    async (_name, cut) => {
      const bench = await held();
      bench.service.isSilentTo = isHeartbeat;
      const from = bench.now;
      const told: string[] = [];
      let silentAt = Number.POSITIVE_INFINITY;
      for (let minute = 0; minute < 20; minute += 1) {
        await bench.run(MINUTE);
        await cut(bench);
        const heard = bench.hears();
        if (heard.includes("presence-silent")) silentAt = bench.now - from;
        told.push(...heard);
      }
      expect(told).toEqual(["presence-silent"]);
      expect(silentAt).toBeLessThan(4 * MINUTE);
      expect(isKept(bench)).toBe(true);
    }
  );

  test.each(Object.entries(cuts))(
    "P8: the heartbeats are answered again on the connection after one that %s",
    async (_name, cut) => {
      const bench = await held();
      bench.service.isSilentTo = isHeartbeat;
      await bench.run(4 * MINUTE);
      expect(bench.hears()).toEqual(["presence-silent"]);
      bench.service.isSilentTo = () => false;
      await cut(bench);
      await bench.run(2 * MINUTE);
      expect(bench.hears()).toEqual(["presence-answers"]);
    }
  );

  test("P9", async () => {
    const bench = newBench();
    bench.service.plan("heartbeat", { answer: { refusal: { code: "bad_request" } } });
    bench.start();
    await bench.run(100);
    expect(bench.askedAt("heartbeat")).toEqual([0, 90].map((at) => expect.closeTo(at, 1)));
    expect(bench.hears().sort()).toEqual(["presence-refused", "reviewer held"]);
    expect(isFree(bench)).toBe(false);
  });

  test("P10", async () => {
    const bench = await held();
    bench.service.plan("catchup", { answer: { raw: UNAVAILABLE } });
    bench.service.push("reviewer");
    await bench.run(10);
    bench.forgetAsked().program.signInAgain(rightsTo("ACME", "OPS"));
    await bench.run(1);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    await bench.run(48);
    expect(bench.asked("catchup")).toEqual([]);
    await bench.run(2);
    expect(bench.asked("catchup")).toHaveLength(1);
  });

  test("P11", async () => {
    for (const verb of ["heartbeat", "claim", "read", "catchup", "receipt", "release"] as const) {
      const bench = newBench();
      bench.service.plan(verb, { request: "lost" });
      bench.start();
      bench.service.store("m1");
      await bench.run(100);
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(10);
      const [first = 0, second = 0] = bench.askedAt(verb);
      expect(second - first).toBeGreaterThanOrEqual(verb === "heartbeat" ? 1 : 5);
      expect(second - first).toBeLessThanOrEqual(6.25);
      expect(bench.hears()).toEqual(["reviewer held", ...again(["m1"])]);
      expect([bench.logged, bench.service.waiting(), isFree(bench)]).toEqual([[], 0, true]);
    }
  });

  test("P12", async () => {
    const bench = newBench();
    bench.service.pageSize = 2;
    for (const name of ["h1", "h2"]) bench.service.store(name, { about: "OPS" });
    bench.host = () => "open";
    bench.start();
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1);
    bench.program.break();
    bench.service.store("m2");
    await bench.run(1);
    bench.program.comeBack();
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m1", "m2"]);
    bench.answer("m1", "not-now");
    bench.answer("m2", "not-now");
    await bench.run(10);
    expect(bench.hears()).toEqual(["m1", "m2"]);
  });
  test("P13", async () => {
    const late = newBench();
    late.random = 0.999;
    late.service.heartbeatsWait = 1_000;
    for (let n = 0; n < 100; n += 1) late.service.plan("heartbeat", { answer: { lateBy: 29_000 } });
    late.start();
    await late.run(10 * MINUTE);
    expect(Math.max(...waits(late.askedAt("heartbeat")))).toBeLessThanOrEqual(40);

    const named = newBench();
    named.service.heartbeatsWait = MINUTE * 1_000;
    named.start();
    await named.run(1);
    named.service.heartbeatsWait = undefined;
    await named.run(MINUTE);
    const [pause = 0] = waits(named.askedAt("heartbeat"));
    expect(pause).toBeGreaterThanOrEqual(30);
    expect(pause).toBeLessThanOrEqual(40);
  });

  test("P14", async () => {
    for (const isRefused of [true, false]) {
      const bench = newBench();
      const draw = randomFrom(14);
      const dials: number[] = [];
      const signIn = brokerSignIn({
        credential: new StandInBroker(rightsTo("ACME") as TokenAnswer).credential,
        servers: ["nats://127.0.0.1:4222"],
        connectionName: "a host",
        warn: () => {},
        clock: bench.clock,
        dial: () => {
          dials.push(bench.now);
          if (bench.now >= 10 * MINUTE) return Promise.resolve(bench.hub.connect());
          if (isRefused) return Promise.reject(new errors.ConnectionError("connection refused"));
          return new Promise(() => {});
        },
      });
      bench.start({
        signIn: async () => ({ ...(await signIn()), follow: () => () => {} }),
        random: draw,
        roles: [REVIEWER, TESTER],
      });
      await bench.run(119);
      expect(bench.hears()).toEqual([]);
      await bench.run(8 * MINUTE - 1);
      expect(bench.hears()).toEqual(["reviewer silent", "tester silent"]);
      expect(bench.logged.filter((line) => line.startsWith("error: "))).toEqual(
        ["reviewer", "tester"].map((role) => expect.stringContaining(`role ${role} of ACME waits`))
      );
      await bench.run(MINUTE + 2);
      expect(bench.hears().sort()).toEqual(
        ["reviewer", "tester"].flatMap((role) => [`${role} answers`, `${role} held`])
      );
      const longestDial = isRefused ? 0 : 10;
      const pauses = waits(dials).map((gap) => gap - longestDial);
      expect(Math.max(...pauses)).toBeLessThanOrEqual(30);
      const long = pauses.filter((pause) => pause > 10);
      expect(long.length).toBeGreaterThan(5);
      expect(new Set(long).size).toBe(long.length);
      const [connected = 0] = dials.slice(-1);
      const [firstBeat = Number.POSITIVE_INFINITY] = bench.askedAt("heartbeat");
      expect(firstBeat - connected).toBeLessThan(0.1);
    }
  });

  test("P14: a connection that stood and is lost", async () => {
    for (const has of ["nothing open", "a message open at the host", "a read under way"]) {
      const bench = await held();
      if (has === "a message open at the host") {
        bench.host = (what) => (what === "m0" ? "open" : "handled");
        bench.service.store("m0");
      }
      if (has === "a read under way") {
        bench.service.plan("catchup", { request: "lost" });
        bench.service.store("m0");
      }
      await bench.run(1);
      bench.hears();
      bench.program.break();
      await bench.run(119);
      expect([has, bench.hears()]).toEqual([has, []]);
      await bench.run(2);
      expect([has, bench.hears().sort()]).toEqual([has, ["presence-silent", "reviewer silent"]]);
      await bench.run(8 * MINUTE);
      expect([has, bench.hears()]).toEqual([has, []]);
      const errors = bench.logged.filter((line) => line.startsWith("error: "));
      expect([has, errors]).toEqual([has, [expect.stringContaining("role reviewer of ACME")]]);
      bench.service.plan("read", { request: "lost" });
      bench.program.comeBack();
      const words = () => bench.hears().filter((what) => !what.startsWith("m0"));
      await bench.run(4);
      expect([has, words()]).toEqual([has, ["presence-answers"]]);
      await bench.run(5);
      expect([has, words()]).toEqual([has, ["reviewer answers"]]);
    }
  });

  test("P14: the end of the rights starts the two minutes, wherever the heartbeat stands", async () => {
    for (const at of [1, 30, 89]) {
      const bench = newBench();
      let changed = () => {};
      const connection = bench.hub.connect();
      const signIns = [{ connection, rights: rightsTo("ACME") }];
      bench.start({
        signIn: async () => {
          const signedIn = signIns.shift();
          if (signedIn === undefined) return new Promise(() => {});
          return {
            ...signedIn,
            follow: (tell) => {
              changed = tell;
              return () => {};
            },
          };
        },
      });
      await bench.run(at);
      bench.hears();
      changed();
      await bench.run(119);
      expect([at, bench.hears()]).toEqual([at, []]);
      await bench.run(2);
      expect([at, bench.hears()]).toEqual([at, ["reviewer silent"]]);
    }
  });

  test("P14: no word comes for a role that the host has let go or lost, or may not have", async () => {
    const gone = await held();
    void gone.program.mail.release(REVIEWER, "release");
    await gone.run(1);
    const denied = await held();
    denied.program.signInAgain(rightsTo("OTHER"));
    await denied.run(1);
    const taken = await held();
    taken.service.give("reviewer", OTHER_SESSION);
    taken.service.store("m1");
    await taken.run(100);
    for (const bench of [gone, denied, taken]) {
      bench.hears();
      bench.program.break();
      await bench.run(5 * MINUTE);
      expect(bench.hears()).toEqual(["presence-silent"]);
    }
  });

  test("P14: a program that ends while its role is cut off says no more of it", async () => {
    const bench = await held();
    bench.program.break();
    await bench.run(3 * MINUTE);
    expect(bench.hears().sort()).toEqual(["presence-silent", "reviewer silent"]);
    void bench.program.mail.close();
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([]);
  });

  test("P14: a server that takes each connection and ends it", async () => {
    const bench = newBench();
    let last: ReturnType<typeof bench.hub.connect> | undefined;
    const dials: number[] = [];
    bench.start({
      signIn: async () => {
        dials.push(bench.now);
        const connection = bench.hub.connect();
        last = connection;
        if (bench.now < 10 * MINUTE) bench.clock.setTimer(5, () => void connection.close());
        return { connection, rights: rightsTo("ACME"), follow: () => () => {} };
      },
      random: randomFrom(14),
    });
    await bench.run(119);
    expect(bench.hears()).toEqual([]);
    await bench.run(8 * MINUTE);
    expect(bench.hears().sort()).toEqual(["presence-silent", "reviewer silent"]);
    expect(bench.logged.filter((line) => line.startsWith("error: "))).toHaveLength(1);
    await bench.run(MINUTE + 5);
    expect(bench.hears().sort()).toEqual(["presence-answers", "reviewer answers", "reviewer held"]);
    const pauses = waits(dials);
    expect(Math.min(...pauses)).toBeGreaterThan(0.4);
    expect(Math.max(...pauses)).toBeLessThanOrEqual(30.1);
    expect(pauses.filter((pause) => pause > 15).length).toBeGreaterThan(15);

    await bench.run(MINUTE);
    const endsAt = bench.now;
    void last?.close();
    await bench.run(1);
    expect(dials.at(-1)).toBeCloseTo(endsAt, 1);
  });

  test("P16", async () => {
    const bench = await held();
    bench.service.pageSize = 1;
    for (let n = 0; n < 100; n += 1) bench.service.store("hidden", { about: "OPS", push: false });
    bench.service.store("m1", { push: false });
    for (let n = 0; n < 300; n += 1) {
      bench.service.plan("catchup", { answer: { lateBy: 2_000 } });
    }
    bench.forgetAsked().service.push("reviewer");
    for (let minute = 0; minute < 3; minute += 1) {
      await bench.run(MINUTE);
      bench.service.push("reviewer");
    }
    expect(bench.hears()).toEqual([]);
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(["m1"]);
    await bench.run(10 * MINUTE);
    const reads = bench.asked("catchup").filter((text) => text.endsWith(" after 0"));
    expect(reads).toHaveLength(2);
  });

  test("P15", async () => {
    const PLACE = {
      socket: "default",
      server_pid: "1",
      session_name: "work",
      window_id: "@1",
      window_index: 0,
      window_name: "x".repeat(257),
      pane_id: "%1",
      pane_index: 0,
      zoomed: false,
    };
    const fits = [
      [{ title: "é".repeat(513) }, { title: "é".repeat(512) }, "title", 1_026],
      [{ title: `a${"😀".repeat(256)}` }, { title: `a${"😀".repeat(255)}` }, "title", 1_025],
      [{ title: "red\nroof" }, { title: "red roof" }, "title", 8],
      [{ title: "\u001b[31mred" }, { title: " [31mred" }, "title", 8],
      [{ title: "half \ud83d" }, { title: "half \ufffd" }, "title", 8],
      [{ tmux_place: PLACE }, {}, "tmux_place.window_name", 257],
    ] as const;
    for (const [given, sent, field, bytes] of fits) {
      const bench = await held();
      const before = bench.service.presences.at(-1);
      bench.presence = given;
      await bench.run(20 * MINUTE);
      expect(bench.service.presences.at(-1)).toEqual({ ...before, ...sent } as EnvoyPresence);
      expect(Math.max(...waits(bench.askedAt("heartbeat")))).toBeLessThanOrEqual(90);
      expect(bench.hears()).toEqual([]);
      expect(isFree(bench)).toBe(false);
      expect(bench.logged).toEqual([expect.stringContaining(`${field} (${bytes} bytes)`)]);
      expect(bench.logged.join()).not.toMatch(/red|half|é|😀|xx/);
    }
    const bench = await held();
    bench.presence = { dir: `/${"d".repeat(4_096)}` };
    bench.forgetAsked();
    await bench.run(100);
    expect(bench.hears()).toEqual(["presence-unfit dir"]);
    await bench.run(20 * MINUTE);
    expect(bench.hears()).toEqual(["presence-silent"]);
    expect(bench.asked("heartbeat")).toEqual([]);
    expect(bench.logged).toEqual([expect.stringContaining("dir (4097 bytes)")]);
    expect(bench.logged.join()).not.toContain("dddd");
    bench.presence = {};
    await bench.run(100);
    expect(bench.asked("heartbeat")).not.toEqual([]);
    expect(bench.hears()).toEqual(["presence-answers"]);
  });
});

describe("the end", () => {
  test("E1", async () => {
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
      expect(bench.askedAt("end").at(-1)).toBeCloseTo(from + lateBy / 1_000, 1);
      expect(bench.service.isLive(SESSION, "process-1")).toBe(false);
    }
  });

  test("E2", async () => {
    for (const answer of ["done", "superseded", "claim_again", "unavailable"]) {
      const bench = await held();
      if (answer === "superseded") bench.service.give("reviewer", OTHER_SESSION);
      if (answer === "claim_again") bench.service.loseLeases();
      if (answer === "unavailable") {
        bench.service.plan("release", { answer: { raw: UNAVAILABLE } });
      }
      void bench.program.mail.release(REVIEWER, "release");
      await bench.run(20 * MINUTE);
      const other = bench.service.role("reviewer").holder?.session === OTHER_SESSION;
      expect(isFree(bench) || other).toBe(true);
      expect(bench.asked("release")).toHaveLength(answer === "unavailable" ? 2 : 1);
      expect(bench.asked("claim", "catchup")).toEqual([]);
    }
  });

  test("E3", async () => {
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
          const mode = wish === "by force, blind" ? "hard" : "soft";
          expect(new Set(bench.asked("claim"))).toEqual(new Set([`claim reviewer ${mode}`]));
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
    expect(bench.service.role("reviewer").holder?.session).toBe(SESSION);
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
    expect(bench.hears()).toEqual(["reviewer held"]);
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

  test("E4", async () => {
    const bench = await held();
    bench.service.plan("end", { answer: { refusal: { code: "bad_request" } } });
    const start = bench.now;
    const closed = bench.program.mail.close();
    await bench.run(1);
    await closed;
    expect(bench.askedAt("end")).toEqual([expect.closeTo(start, 1)]);
    expect(bench.logged).toEqual([expect.stringMatching(/^warn: .*bad_request.*300 seconds$/)]);
    expect(bench.hub.connected).toBe(1);
  });
});
