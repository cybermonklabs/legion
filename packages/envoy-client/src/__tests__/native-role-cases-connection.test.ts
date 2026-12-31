import { describe, expect, test } from "bun:test";
import { encodeRoleCatchupAnswer } from "@legion/contracts/envoy-native";
import {
  type Bench,
  MINUTE,
  names,
  OTHER_SESSION,
  REVIEWER,
  rightsTo,
  TESTER,
} from "../../test/native/role-bench";
import {
  again,
  epochOf,
  held,
  heldWithOpen,
  isFree,
  isKept,
  newBench,
  waits,
} from "../../test/native/role-cases";

const HOUR = 60 * MINUTE;
const LOST = "reviewer lost to ";
const UNAVAILABLE = '{"protocol":1,"result":"unavailable","retry_after_ms":60000}';
describe("the connection", () => {
  const isRoleCall = (text: string) => text !== "heartbeat" && text !== "end";
  const isHeartbeat = (text: string) => text === "heartbeat";

  test("P3: a new connection repeats each unanswered call once from the mail's start", async () => {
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

  test("P5: unanswered calls back off and report their own silence across other progress", async () => {
    for (const [random, expected] of [
      [0, [5, 10, 20]],
      [1, [6.25, 12.5, 25]],
    ] as const) {
      const bench = newBench();
      bench.random = random;
      bench.service.isSilentTo = isRoleCall;
      bench.start();
      await bench.run(HOUR / 2);
      const claims = waits(bench.askedAt("claim"));
      expect(claims.slice(0, 3)).toEqual([...expected]);
      expect(Math.min(...claims.slice(3))).toBeGreaterThanOrEqual(24);
      expect(Math.max(...claims.slice(3))).toBeLessThanOrEqual(35);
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
    for (const [verb, missing] of [
      ["catchup", "a page of its mail"],
      ["receipt", "an answer of the service"],
    ] as const) {
      const one = await heldWithOpen("m1");
      one.service.isSilentTo = (text) => text.startsWith(verb);
      one.answer("m1", "handled");
      one.service.push("reviewer");
      const from = new Date(one.clock.now()).toISOString().slice(0, 19);
      await one.run(119);
      expect([one.hears(), one.logged]).toEqual([[], []]);
      await one.run(3);
      expect(one.hears()).toEqual(["reviewer silent"]);
      await one.run(HOUR / 2);
      expect(one.hears()).toEqual([]);
      expect(one.logged).toEqual([
        expect.stringMatching(new RegExp(`^error: .*waits for ${missing} since ${from}`)),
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
      await named.run(3);
      expect(named.hears()).toEqual(["reviewer silent"]);
      await named.run(7 * MINUTE);
      expect(named.hears()).toEqual([]);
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
    expect(toldAt[0]).toBeLessThan(122);
    expect(bench.logged.filter((line) => line.startsWith("error: "))).toHaveLength(1);
  });

  test("P6: another holder after reconnect gets the rest of the old page", async () => {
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

  test("P7: a missing heartbeat answer holds up no role mail", async () => {
    const bench = newBench();
    for (let n = 0; n < 100; n += 1) bench.service.plan("heartbeat", { answer: "lost" });
    bench.start();
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m1"]);
    await bench.run(10 * MINUTE);
    expect(bench.service.waiting()).toBe(0);
  });

  test("P8: an hour without heartbeat answers keeps claims reads and receipts working", async () => {
    const bench = await held();
    bench.service.isSilentTo = isHeartbeat;
    await bench.run(HOUR / 2);
    bench.program.mail.want(TESTER);
    bench.service.store("m1");
    await bench.run(1);
    expect(bench.hears()).toEqual(["presence-silent", "tester held"]);
    await bench.run(90);
    expect(bench.hears()).toEqual(["m1"]);
    await bench.run(HOUR / 2);
    expect(bench.hears()).toEqual([]);
    expect(bench.asked("release")).toEqual([]);
    expect(bench.service.waiting()).toBe(0);
    expect(Math.max(...waits(bench.askedAt("heartbeat")).slice(1))).toBeLessThanOrEqual(30);
  });

  test("P8: no heartbeat reaches the service, it pushes no more after five minutes, and each message of both roles comes within 90 seconds", async () => {
    const bench = await held();
    bench.program.mail.want(TESTER);
    await bench.run(1);
    bench.service.isSilentTo = isHeartbeat;
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual(["tester held", "presence-silent"]);
    bench.forgetAsked();
    for (let n = 1; n <= 30; n += 1) {
      await bench.run((n * 37) % 90);
      bench.service.store(`m${n}`, { role: n % 2 === 0 ? "reviewer" : "tester" });
      await bench.run(90.1);
      expect(bench.hears()).toEqual([`m${n}`]);
    }
    expect(new Set(waits(bench.askedAt("catchup")))).toEqual(new Set([0, 90]));
    bench.service.isSilentTo = () => false;
    await bench.run(40);
    expect(bench.hears()).toEqual(["presence-answers"]);
    bench.forgetAsked();
    await bench.run(20 * MINUTE);
    expect(bench.asked("catchup")).toEqual([]);
    bench.service.store("m31");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m31"]);
  });

  test("P8: no heartbeat is answered, a read of the mail is told to wait 200 seconds, and the next one goes after them", async () => {
    const bench = await held();
    bench.service.isSilentTo = isHeartbeat;
    await bench.run(6 * MINUTE);
    bench.forgetAsked();
    const raw = '{"protocol":1,"result":"unavailable","retry_after_ms":200000}';
    bench.service.plan("catchup", { answer: { raw } });
    await bench.run(6 * MINUTE);
    const [first = 0, second = 0] = bench.askedAt("catchup");
    expect(second - first).toBeGreaterThanOrEqual(200);
    expect(second - first).toBeLessThan(260);
  });

  for (const [run, how, word, answer] of [
    [
      "5",
      "refused with bad_request",
      "presence-refused",
      '{"result":"refused","code":"bad_request"}',
    ],
    [
      "4",
      "refused with not_allowed",
      "presence-refused",
      '{"result":"refused","code":"not_allowed"}',
    ],
    [
      "",
      "unsent, as the presence does not fit",
      "presence-unfit",
      '{"result":"unfit","field":"title"}',
    ],
  ] as const) {
    test(`P8${run && `, ${run}`}: each heartbeat is ${how}, and each message comes within 90 seconds until one stands`, async () => {
      const bench = newBench();
      bench.service.instead = (verb) => (verb === "heartbeat" ? answer : undefined);
      bench.start();
      await bench.run(6 * MINUTE);
      expect(bench.hears().sort()).toEqual([word, "reviewer held"]);
      bench.forgetAsked();
      for (let n = 1; n <= 10; n += 1) {
        await bench.run((n * 37) % 90);
        bench.service.store(`m${n}`);
        await bench.run(90.1);
        expect(bench.hears()).toEqual([`m${n}`]);
      }
      expect(new Set(waits(bench.askedAt("catchup")))).toEqual(new Set([90]));
      bench.service.instead = undefined;
      await bench.run(90);
      bench.forgetAsked();
      await bench.run(20 * MINUTE);
      expect(bench.asked("catchup")).toEqual([]);
      bench.service.store("m11");
      await bench.run(1);
      expect(bench.hears()).toEqual(["m11"]);
    });
  }

  const cuts: Readonly<Record<string, (bench: Bench) => Promise<void>>> = {
    "comes back": async (bench) => {
      bench.program.break();
      await bench.run(0.5);
      bench.program.comeBack();
    },
  };

  test.each(Object.entries(cuts))(
    "P8: no heartbeat is answered, and a connection that %s breaks each minute",
    async (_name, cut) => {
      const bench = await held();
      bench.service.isSilentTo = isHeartbeat;
      const told: string[] = [];
      let silentAt = Number.POSITIVE_INFINITY;
      for (let second = 1; second <= 20 * MINUTE; second += 1) {
        await bench.run(1);
        const heard = bench.hears();
        if (heard.includes("presence-silent")) silentAt = bench.now;
        told.push(...heard);
        if (second % MINUTE === 0) await cut(bench);
      }
      expect(told).toEqual(["presence-silent"]);
      const [unanswered = 0] = bench.askedAt("heartbeat");
      expect(silentAt - unanswered).toBeLessThan(122);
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

  const REFUSED = { answer: { refusal: { code: "bad_request" } } } as const;
  for (const [how, next] of [
    ["is refused too", [{ request: { lateBy: 700 }, ...REFUSED }]],
    ["and each one after it is lost", Array(20).fill({ request: "lost" })],
  ] as const) {
    test(`P9: a heartbeat that stands is answered after the next one was refused, the regular one ${how}, and the refusal counts`, async () => {
      const bench = newBench();
      const late = { answer: { lateBy: 4_500 } };
      bench.service.plan("heartbeat", {}, late, REFUSED, ...next);
      bench.start();
      await bench.run(85);
      bench.program.break();
      await bench.run(1);
      bench.program.comeBack();
      await bench.run(91.5);
      expect(bench.askedAt("heartbeat").slice(1, 4).map(Math.round)).toEqual([86, 87, 90]);
      expect(bench.hears().filter((word) => word.startsWith("presence"))).toEqual(["presence-refused"]);
      expect(bench.askedAt("catchup").slice(-2).map(Math.round)).toEqual([87, 177]);
    });
  }

  test("P9: a refused heartbeat is told once and the next regular one still goes", async () => {
    const bench = newBench();
    bench.service.plan("heartbeat", REFUSED);
    bench.start();
    await bench.run(100);
    expect(bench.askedAt("heartbeat")).toEqual([0, 90].map((at) => expect.closeTo(at, 1)));
    expect(bench.hears().sort()).toEqual(["presence-refused", "reviewer held"]);
    expect(isFree(bench)).toBe(false);
  });

  test("P10: new rights claim at once without shortening the read's named pause", async () => {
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

  test("P11: one lost request repeats without an error a loss or duplicate delivery", async () => {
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

  test("P12: put off copies after reconnect return by a multi-page read in order", async () => {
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
  test("P13: late unavailable answers and long waits never separate heartbeats by forty seconds", async () => {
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
      bench.service.plan("claim", { request: "lost" });
      bench.service.plan("catchup", { request: "lost" });
      bench.program.comeBack();
      const words = () => bench.hears().filter((what) => !what.startsWith("m0"));
      await bench.run(4);
      const alreadyAnswered = has !== "a read under way";
      expect([has, words().sort()]).toEqual([
        has,
        alreadyAnswered ? ["presence-answers", "reviewer answers"] : ["presence-answers"],
      ]);
      await bench.run(5);
      expect([has, words()]).toEqual([has, alreadyAnswered ? [] : ["reviewer answers"]]);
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

  test("P16: pushes never restart the hundred slow empty pages ahead of a message", async () => {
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
});
