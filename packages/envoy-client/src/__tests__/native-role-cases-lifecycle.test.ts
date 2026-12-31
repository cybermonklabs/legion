import { describe, expect, test } from "bun:test";
import { encodeRoleCatchupAnswer } from "@legion/contracts/envoy-native";
import {
  MINUTE,
  names,
  OTHER_SESSION,
  REVIEWER,
  rightsTo,
  TESTER,
} from "../../test/native/role-bench";
import { again, epochOf, held, heldWithOpen, newBench } from "../../test/native/role-cases";

const LOST = `reviewer lost to ${OTHER_SESSION}`;

describe("host and gaps", () => {
  test("H1: an open call logs once while other copies and another role go on", async () => {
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
    expect(bench.logged).toEqual([
      expect.stringMatching(/^info: role reviewer of ACME .* waits for its host since/),
    ]);
  });

  test("H2: failed calls for an hour log once and resume without loss", async () => {
    const bench = await held();
    bench.host = () => "throws";
    bench.service.store("m1");
    await bench.run(122);
    expect(bench.logged.at(-1)).toContain("waits for its host");
    await bench.run(60 * MINUTE);
    expect(bench.hears().length).toBeGreaterThan(700);
    bench.host = () => "handled";
    await bench.run(6);
    expect(bench.logged.filter((line) => line.startsWith("error: "))).toHaveLength(1);
    expect(
      bench.logged
        .filter((line) => !line.startsWith("error: "))
        .map((line) => line.replace(/^.*\) (waits|moves).*$/, "$1"))
    ).toEqual(["waits", "moves"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("G1: a gap waits for a free place and survives a lost connection", async () => {
    const bench = await heldWithOpen(...names(1, 16));
    bench.service.role("reviewer").gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual([]);
    bench.answer("m1", "handled");
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.answer("gap 100", "not-now");
    bench.program.break();
    await bench.run(2);
    bench.program.comeBack();
    await bench.run(6);
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.answer("gap 100", "handled");
    bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual([]);
  });

  test("G2: a newer gap is given while the older one is put off", async () => {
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
    expect(bench.hears()).toEqual(["gap 100", "gap 100", "gap 200"]);
  });

  test("G2: a newer gap waits behind an older one while the host has no free place", async () => {
    const bench = await heldWithOpen(...names(1, 16));
    for (const at of [100, 200]) {
      bench.service.role("reviewer").gapAt = at;
      bench.program.break();
      await bench.run(1);
      bench.program.comeBack();
      await bench.run(1);
      expect(bench.hears()).toEqual([]);
    }
    bench.answer("m1", "handled");
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.answer("gap 100", "handled");
    expect(bench.hears()).toEqual(["gap 200"]);
    bench.answer("gap 200", "handled");
  });

  for (const change of ["lost hold", "connection", "rights", "other holder"] as const) {
    test(`G2: both unsaved gaps stay owed in order after a ${change}`, async () => {
      const bench = await held();
      const role = bench.service.role("reviewer");
      bench.host = () => "not-now";
      role.gapAt = 100;
      bench.service.push("reviewer");
      await bench.run(1);
      expect(bench.hears()).toEqual(["gap 100"]);
      role.gapAt = 200;
      if (change === "lost hold") bench.service.loseLeases();
      if (change === "connection") bench.program.break();
      if (change === "rights") bench.program.signInAgain(rightsTo("ACME", "OPS"));
      if (change === "other holder") bench.service.give("reviewer", OTHER_SESSION);
      await bench.run(change === "connection" ? 1 : 100);
      if (change === "other holder") {
        bench.hears();
        await bench.run(10);
        expect(bench.hears()).toEqual([]);
        role.hold = undefined;
        bench.program.mail.want(REVIEWER);
      }
      if (change === "connection") bench.program.comeBack();
      bench.host = () => "handled";
      bench.hears();
      await bench.run(100);
      expect(bench.hears().filter((word) => word.startsWith("gap"))).toEqual([
        "gap 100",
        "gap 200",
      ]);
      bench.service.push("reviewer");
      await bench.run(10);
      expect(bench.hears()).toEqual([]);
    });
  }

  test("G2: a page that a new read overtakes still leaves its gap owed", async () => {
    const bench = await heldWithOpen("m1");
    const page = (next: bigint, more: boolean, gap_at: number | null) => ({
      answer: { raw: encodeRoleCatchupAnswer({ result: "page", next, more, gap_at, copies: [] }) },
    });
    bench.service.plan("catchup", page(1n, true, null), {
      request: { lateBy: 1_000 },
      ...page(2n, false, 100),
    });
    bench.program.loseConnection();
    await bench.run(0.5);
    bench.host = () => "handled";
    bench.answer("m1", "not-now");
    bench.service.role("reviewer").gapAt = 200;
    await bench.run(30);
    expect(bench.asked("catchup").map((text) => text.split(" ").at(-1))).toEqual(["0", "1", "0"]);
    expect(bench.hears()).toEqual(["m1", "gap 100", "gap 200"]);
  });

  test("G2: a gap that comes after a crash covers the one that the crash left unsaved", async () => {
    const bench = await held();
    const role = bench.service.role("reviewer");
    bench.host = () => "not-now";
    role.gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.program.crash();
    role.gapAt = 200;
    bench.start({ process: "process-2" });
    await bench.run(6 * MINUTE);
    expect(new Set(bench.hears())).toEqual(
      new Set(["reviewer pending", "reviewer held", "gap 200"])
    );
    bench.host = () => "handled";
    await bench.run(10);
    expect(bench.hears()).toEqual(["gap 200"]);
    bench.service.push("reviewer");
    await bench.run(10);
    expect(bench.hears()).toEqual([]);
  });

  test("G3: an empty page reports its gap after a push and a reconnect", async () => {
    const bench = await held();
    bench.service.role("reviewer").gapAt = 100;
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["gap 100"]);
    bench.program.break();
    bench.service.role("reviewer").gapAt = 200;
    await bench.run(10 * MINUTE);
    bench.hears();
    bench.program.comeBack();
    await bench.run(1);
    expect(bench.hears()).toContain("gap 200");
  });
});

describe("receipts", () => {
  test("C1: a record before a crash is confirmed after restart", async () => {
    const bench = await heldWithOpen("m1");
    bench.record.set("m1", "handled");
    bench.program.crash();
    expect(bench.asked("receipt")).toEqual([]);
    bench.start({ process: "process-2" });
    await bench.run(6 * MINUTE);
    expect(bench.hears()).toEqual(["reviewer pending", "reviewer held", ...again(["m1"])]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("C3: a first receipt unanswered for ten minutes holds up no later copy", async () => {
    const bench = await heldWithOpen("m1");
    bench.service.isSilentTo = (text) => text.startsWith("receipt") && text.endsWith(" m1");
    bench.answer("m1", "handled");
    bench.host = () => "handled";
    for (const name of names(2, 5)) bench.service.store(name);
    await bench.run(1);
    expect(bench.hears().filter((word) => word.startsWith("m"))).toEqual(names(2, 5));
    expect(bench.service.waiting()).toBe(1);
    expect(bench.asked("receipt").filter((text) => !text.endsWith(" m1"))).toHaveLength(4);
    const confirmed = bench.asked("receipt").filter((text) => !text.endsWith(" m1"));
    await bench.run(10 * MINUTE - 1);
    expect(bench.hears().filter((word) => word.startsWith("m"))).toEqual([]);
    expect(bench.service.waiting()).toBe(1);
    expect(bench.asked("receipt").filter((text) => !text.endsWith(" m1"))).toEqual(confirmed);
    bench.service.isSilentTo = () => false;
    await bench.run(MINUTE);
    const repeats = bench.asked("receipt").filter((text) => text.endsWith(" m1"));
    expect(bench.service.waiting()).toBe(0);
    expect(repeats.length).toBeGreaterThan(2);
  });

  test("C4: three claim again answers make one claim and renew all receipts", async () => {
    const bench = await heldWithOpen(...names(1, 3));
    bench.service.loseLeases();
    for (const name of names(1, 3)) bench.answer(name, "handled");
    await bench.run(1);
    expect(bench.asked("claim")).toEqual(["claim reviewer soft"]);
    expect(bench.asked("receipt").slice(3)).toEqual(
      names(1, 3).map((name) => `receipt reviewer ${epochOf(bench)} ${name}`)
    );
    expect(bench.asked("catchup")).toEqual([`catchup reviewer ${epochOf(bench)} after 0`]);
    expect(bench.hears()).toEqual([]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("C4: another holder ends the old debts and a later hold reads them anew", async () => {
    const bench = await heldWithOpen(...names(1, 3));
    bench.service.loseLeases();
    for (const name of names(1, 3)) bench.answer(name, "handled");
    await bench.run(0.015);
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(10 * MINUTE);
    expect(bench.hears()).toEqual([LOST]);
    bench.service.role("reviewer").hold = undefined;
    bench.program.mail.want(REVIEWER);
    bench.host = () => "handled";
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", ...again(names(1, 3))]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("C7: open calls survive a new epoch and keep their places among sixteen", async () => {
    const bench = await heldWithOpen("m1", "m2");
    const before = epochOf(bench);
    bench.service.loseLeases();
    await bench.run(100);
    expect(epochOf(bench)).toBeGreaterThan(before);
    for (const name of names(3, 20)) bench.service.store(name);
    await bench.run(1);
    expect(bench.hears()).toEqual(names(3, 16));
    bench.answer("m2", "handled");
    await bench.run(1);
    expect(bench.asked("receipt")).toEqual([`receipt reviewer ${epochOf(bench)} m2`]);
    expect(bench.hears()).toEqual(["m17"]);
    bench.forgetAsked().answer("m1", "not-now");
    for (const name of names(3, 17)) bench.answer(name, "handled");
    await bench.run(6);
    expect(bench.asked("catchup")).toEqual([`catchup reviewer ${epochOf(bench)} after 0`]);
    expect(bench.hears()).toEqual([...again(["m1"]), ...names(18, 20)]);
  });

  test("C7: a copy handled by another holder never returns from memory", async () => {
    const bench = await heldWithOpen("m1", "m2");
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(100);
    bench.service.role("reviewer").mail.shift();
    bench.service.role("reviewer").hold = undefined;
    bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.hears()).toEqual([LOST, "reviewer held"]);
    bench.answer("m1", "not-now");
    bench.answer("m2", "not-now");
    await bench.run(6);
    expect(bench.hears()).toEqual(again(["m2"]));
  });

  test("C8: an unanswered refusal repeats across reconnect and is counted once", async () => {
    const bench = await held();
    bench.service.plan("refuse", { answer: "lost" });
    bench.service.store("broken", { body: "{" });
    await bench.run(1);
    expect(bench.hears()).toEqual(["unreadable 1"]);
    bench.program.break();
    await bench.run(1);
    bench.program.comeBack();
    await bench.run(MINUTE);
    expect(bench.asked("refuse")).toHaveLength(2);
    expect([bench.service.refused, bench.hears()]).toEqual([["unreadable"], []]);
  });

  test("C8: another holder drops a refusal and a new hold refuses the copy anew", async () => {
    const bench = await held();
    bench.host = () => "never";
    bench.service.plan("refuse", { request: "lost" });
    bench.service.store("m1");
    await bench.run(1);
    bench.program.break();
    bench.service.give("reviewer", OTHER_SESSION);
    bench.program.comeBack();
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(["m1", LOST]);
    bench.service.role("reviewer").hold = undefined;
    bench.forgetAsked().program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.service.refused).toEqual(["host_refused"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("C9: a lost or denied role is told beside open calls and replays none", async () => {
    for (const reason of ["holder", "rights"]) {
      const bench = await heldWithOpen("m1", "m2");
      if (reason === "holder") bench.service.give("reviewer", OTHER_SESSION);
      else bench.program.signInAgain(rightsTo("OPS"));
      await bench.run(100);
      expect([bench.hears(), bench.open.size]).toEqual([
        [reason === "holder" ? LOST : "reviewer not-allowed"],
        2,
      ]);
      bench.answer("m1", "not-now");
      bench.answer("m2", "not-now");
      await bench.run(10 * MINUTE);
      expect(bench.hears()).toEqual([]);
    }
  });

  test("C10: loss release and a new wish do not block fresh mail", async () => {
    const bench = await heldWithOpen("m1", "m2");
    bench.service.give("reviewer", OTHER_SESSION);
    await bench.run(100);
    bench.answer("m1", "not-now");
    bench.answer("m2", "not-now");
    bench.service.role("reviewer").mail = [];
    bench.service.role("reviewer").hold = undefined;
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.program.mail.want(REVIEWER);
    await bench.run(6);
    bench.service.store("m3");
    await bench.run(0.1);
    expect(bench.hears()).toEqual([LOST, "reviewer held", "m3"]);
  });
});
