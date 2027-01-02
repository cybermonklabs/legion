import { describe, expect, test } from "bun:test";
import {
  encodeRoleCatchupAnswer,
  encodeRoleLeaseRead,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import {
  type Bench,
  MINUTE,
  PLANNER,
  REVIEWER,
  rightsTo,
  SESSION,
  TESTER,
} from "../../test/native/role-bench";
import {
  epochOf,
  held,
  heldWithOpen,
  isFree,
  isKept,
  newBench,
  runTo,
  waits,
} from "../../test/native/role-cases";

const HOUR = 60 * MINUTE;
const UNAVAILABLE = '{"protocol":1,"result":"unavailable","retry_after_ms":60000}';

describe("rights", () => {
  const FEWER = rightsTo("OPS");
  const MORE = rightsTo("ACME", "OPS");
  const OTHERS = rightsTo("ACME", "QA");
  const lastRead = (bench: Bench, since: number) => (bench.askedAt("read").at(-1) ?? 0) - since;

  for (const word of ["handled", "never"] as const) {
    test(`A3: ${word} under narrower project rights leaves the hidden copy stored`, async () => {
      const bench = newBench();
      bench.host = () => "open";
      bench.service.store("hidden after the change", { about: "OPS" });
      bench.start({ rights: MORE });
      await bench.run(1);
      expect(bench.hears()).toEqual(["reviewer held", "hidden after the change, maybe again"]);
      bench.program.signInAgain(rightsTo("ACME"));
      await bench.run(1);
      bench.answer("hidden after the change", word);
      bench.host = () => "handled";
      bench.service.store("visible");
      await bench.run(1);
      expect(bench.hears()).toEqual(["visible"]);
      expect(bench.service.waiting()).toBe(1);
      expect(bench.service.reasons).toEqual([]);
      expect(bench.service.role("reviewer").mail[0]?.about).toBe("OPS");
    });
  }

  for (const word of ["handled", "never"] as const) {
    test(`A3: ${word} once the role's own project is hidden leaves the copy stored`, async () => {
      const bench = newBench();
      bench.host = () => "open";
      bench.service.store("about OPS", { about: "OPS" });
      bench.start({ rights: MORE });
      await bench.run(1);
      bench.program.signInAgain(rightsTo("OPS"));
      bench.answer("about OPS", word);
      await bench.run(1);
      expect(bench.asked("receipt", "refuse")).toHaveLength(1);
      expect([bench.service.waiting(), bench.service.reasons]).toEqual([1, []]);
    });
  }

  test("A1: not allowed ends a hold without first waiting for receipts", async () => {
    const page = await heldWithOpen("m1");
    page.service.plan("receipt", { request: "lost" });
    page.answer("m1", "handled");
    page.service.plan("catchup", {
      answer: { raw: encodeRoleCatchupAnswer({ result: "not_allowed" }) },
    });
    page.service.push("reviewer");
    const claim = newBench();
    claim.start({ rights: FEWER });
    const read = await held();
    read.service.plan("read", { answer: { raw: encodeRoleLeaseRead({ result: "not_allowed" }) } });
    for (const bench of [page, claim, read]) {
      const start = bench.now;
      await bench.run(100);
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
      expect(isFree(bench)).toBe(true);
      expect(bench.asked("receipt")).toHaveLength(bench === page ? 1 : 0);
      bench.forgetAsked();
      await bench.run(15 * MINUTE);
      const last = lastRead(bench, start);
      await bench.run(5 * MINUTE);
      expect(bench.asked("claim", "catchup", "receipt", "release")).toEqual([]);
      if (bench !== claim) continue;
      expect(last).toBeGreaterThan(12 * MINUTE);
      expect(last).toBeLessThan(14 * MINUTE);
      expect(lastRead(bench, start) - last).toBeGreaterThanOrEqual(5 * MINUTE);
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

  test("A2: three hours of unavailable lose no role and tell silence once", async () => {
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

  test("A2, 2: each claim is answered held and each page claim_again for ten minutes, and the line names a page", async () => {
    const bench = newBench();
    let isPage = false;
    bench.service.instead = (verb) =>
      verb === "catchup" && !isPage
        ? encodeRoleCatchupAnswer({ result: "claim_again" })
        : undefined;
    bench.start();
    await bench.run(MINUTE);
    bench.service.store("m1", { push: false });
    await bench.run(9 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer held", "reviewer silent"]);
    const line = `role reviewer of ACME( \\(epoch \\d+\\))?`;
    const waited = "a page of its mail since \\S+";
    expect(bench.logged).toEqual([
      expect.stringMatching(new RegExp(`^warn: ${line} waits for ${waited}$`)),
    ]);
    isPage = true;
    await bench.run(2 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer answers", "m1, maybe again"]);
    expect(bench.logged.slice(1)).toEqual([
      expect.stringMatching(new RegExp(`^info: ${line} moves again. It waited for ${waited}$`)),
    ]);
  });

  test("A3: new rights reread buffered mail and keep open calls and receipts", async () => {
    const bench = await heldWithOpen(...Array.from({ length: 16 }, (_, i) => `m${i + 1}`));
    const epoch = epochOf(bench);
    for (const name of ["m17", "m18", "m19"]) bench.service.store(name);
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
    for (let i = 3; i <= 18; i += 1) bench.answer(`m${i}`, "handled");
    bench.answer("m19", "handled");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m19"]);
    expect([epochOf(bench), bench.service.waiting()]).toEqual([epoch, 0]);
  });

  test("A5: a session without a rights object sends no role call", async () => {
    const bench = newBench();
    bench.start({ rights: "none", roles: [REVIEWER, TESTER] });
    await bench.run(20 * MINUTE);
    bench.program.mail.want(PLANNER);
    await bench.run(20 * MINUTE);
    expect([bench.asked(), bench.hears()]).toEqual([[], ["no-rights"]]);
  });

  test("A6: not allowed for replaced rights changes nothing", async () => {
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

  test("A7: heartbeats repair the destination of reversed rights claims for twelve minutes", async () => {
    const bench = await held();
    bench.service.plan("claim", { request: { lateBy: 2_000 } });
    bench.program.signInAgain(MORE);
    await bench.run(1);
    bench.program.signInAgain(OTHERS);
    await bench.run(2);
    const stale = tokenAnswerContextId(MORE, SESSION);
    expect(bench.service.role("reviewer").context).toBe(stale);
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
      expect(later.service.role("reviewer").context).toBe(stale);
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

  test("A8: a claim won without an answer is released only under present narrower rights", async () => {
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

  test("A9: narrower rights after a crash do not make the old process pending", async () => {
    const bench = await held();
    bench.program.crash();
    bench.service.store("m1");
    const start = bench.now;
    bench.forgetAsked().start({ process: "process-2", rights: FEWER });
    await bench.run(15 * MINUTE);
    const last = lastRead(bench, start);
    await bench.run(5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    expect(bench.asked("claim", "catchup")).toEqual(["claim reviewer soft"]);
    expect(last).toBeGreaterThan(12 * MINUTE);
    expect(last).toBeLessThan(14 * MINUTE);
    expect(lastRead(bench, start) - last).toBeGreaterThanOrEqual(5 * MINUTE);
  });

  test("rule 11: the rights change to others that do not reach the role, a look names an earlier process, and nothing is pending", async () => {
    const bench = await held();
    bench.program.signInAgain(FEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    bench.service.give("reviewer", SESSION, "process-0");
    bench.service.plan("claim", {
      answer: { raw: '{"protocol":1,"result":"unavailable","retry_after_ms":120000}' },
    });
    bench.program.signInAgain(rightsTo("OPS", "QA"));
    await runTo(bench, 100);
    expect(bench.asked("read").length).toBeGreaterThan(0);
    expect(bench.hears()).toEqual([]);
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer silent", "reviewer not-allowed", "reviewer answers"]);
  });

  test("rule 11: a look that names this session's own handed-back lease proves no rights, and an earlier process that has the role after it is not pending", async () => {
    const bench = await held();
    void bench.program.mail.release(REVIEWER, "hand_back");
    await bench.run(1);
    bench.program.signInAgain(FEWER);
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    bench.service.plan("claim", {
      answer: { raw: '{"protocol":1,"result":"unavailable","retry_after_ms":240000}' },
    });
    bench.program.signInAgain(rightsTo("OPS", "QA"));
    bench.forgetAsked();
    await runTo(bench, 95);
    expect(bench.asked("read").length).toBeGreaterThan(0);
    bench.service.give("reviewer", SESSION, "process-0");
    await runTo(bench, 190);
    expect(bench.asked("read").length).toBeGreaterThan(1);
    expect(bench.hears()).toEqual(["reviewer silent"]);
    await runTo(bench, 5 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer not-allowed", "reviewer answers"]);
  });

  test("rule 11: the rights are back, and an earlier process is pending once a claim has said so", async () => {
    const bench = await held();
    bench.program.signInAgain(FEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    bench.service.give("reviewer", SESSION, "process-0");
    bench.service.plan("claim", {
      answer: { raw: '{"protocol":1,"result":"unavailable","retry_after_ms":60000}' },
    });
    bench.program.signInAgain(MORE);
    await runTo(bench, 50);
    expect(bench.hears()).toEqual([]);
    await runTo(bench, 80);
    expect(bench.hears()).toEqual(["reviewer pending"]);
    expect(waits(bench.askedAt("claim").slice(-3)).map(Math.round)).toEqual([5, 10]);
  });

  test("A8: a hand-backed claim that arrives after the narrow read is found later", async () => {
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

  test("A7: an outage through the twelve-minute boundary cannot hide an old rights claim", async () => {
    const bench = await held();
    bench.service.plan("claim", { request: { lateBy: 600_000 } });
    bench.program.signInAgain(MORE);
    await bench.run(1);
    bench.program.signInAgain(OTHERS);
    await bench.run(580);
    bench.program.break();
    await bench.run(160);
    bench.service.store("m1");
    bench.program.comeBack();
    await bench.run(2 * MINUTE);
    expect(bench.hears().filter((word) => word.startsWith("m1"))).toEqual(["m1"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("A12: a denied wish on our handed-back lease neither spins nor becomes pending", async () => {
    for (const word of ["want", "take"] as const) {
      const bench = await held();
      const epoch = epochOf(bench);
      void bench.program.mail.release(REVIEWER, "hand_back");
      await bench.run(1);
      bench.program.signInAgain(rightsTo("OPS"));
      bench.forgetAsked();
      bench.program.mail[word](REVIEWER);
      await bench.run(20);
      expect(bench.asked("claim", "read")).toEqual(
        word === "want"
          ? ["claim reviewer soft", "read reviewer"]
          : ["read reviewer", `claim reviewer hard seen ${epoch}`, "read reviewer"]
      );
      expect(bench.hears()).toEqual(["reviewer not-allowed"]);
    }
  });
});
