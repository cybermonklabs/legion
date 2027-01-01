import { describe, expect, test } from "bun:test";
import { encodeRoleCatchupAnswer } from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { MINUTE, names, REVIEWER, SESSION, TESTER } from "../../test/native/role-bench";
import { again, held, heldWithOpen, newBench } from "../../test/native/role-cases";

describe("reading", () => {
  test("R1: all 250 waiting messages reach the host in stored order", async () => {
    const bench = newBench();
    for (const name of names(1, 250)) bench.service.store(name);
    bench.start();
    await bench.run(5);
    expect(bench.hears()).toEqual(["reviewer held", ...again(names(1, 250))]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("R2: a later push finds a message whose push was lost", async () => {
    const bench = await held("m1");
    bench.service.store("m2", { push: false });
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual([]);
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m2"]);
    expect(bench.asked("catchup").at(-1)).toEndWith(" after 0");
  });

  test("R3: an empty page that says more is followed by its next page", async () => {
    const bench = newBench();
    bench.service.pageSize = 2;
    for (const name of ["h1", "h2"]) bench.service.store(name, { about: "OPS" });
    bench.service.store("m3");
    bench.start();
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m3, maybe again"]);
    expect(bench.asked("catchup").map((text) => text.split(" after ")[1])).toEqual(["0", "2"]);
  });

  test("R5: a reread repeats neither an open copy nor one whose receipt waits", async () => {
    const bench = await heldWithOpen("m1", "m2");
    bench.service.plan("receipt", { answer: "lost" });
    bench.service.store("m3");
    await bench.run(1);
    bench.answer("m2", "handled");
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["m3"]);
  });

  test("R6: handled before still sends a receipt and advances the mailbox", async () => {
    const bench = newBench();
    bench.record.set("m1", "handled");
    for (const name of names(1, 2)) bench.service.store(name);
    bench.start();
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", ...again(names(1, 2))]);
    expect(bench.service.waiting()).toBe(0);
    expect(bench.asked("receipt")).toHaveLength(2);
  });

  test("R7: copies from before the claim carry a possible repeat mark", async () => {
    const bench = newBench();
    bench.service.store("m1");
    await bench.run(1);
    bench.start();
    await bench.run(1);
    bench.service.store("m2");
    await bench.run(1);
    expect(bench.hears()).toEqual(["reviewer held", "m1, maybe again", "m2"]);
  });

  test("R8: the same gap is told once and a newer gap is told again", async () => {
    const bench = await held();
    for (const at of [100, 100, 200]) {
      bench.service.role("reviewer").gapAt = at;
      bench.service.push("reviewer");
      await bench.run(1);
    }
    expect(bench.hears()).toEqual(["gap 100", "gap 200"]);
  });

  test("R9: a newer format stays unread and is told once across rereads", async () => {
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

  test("R10: each unreadable message is given once without its content, and refused after the host's word", async () => {
    const bench = await held();
    bench.host = (what) => (what === "unreadable 1" ? "open" : "handled");
    bench.service.plan("refuse", { request: "lost" }, { request: "lost" });
    for (const name of ["secret first", "secret second"])
      bench.service.store(name, { body: `{${name}` });
    bench.service.store("m3");
    await bench.run(1);
    bench.service.push("reviewer");
    await bench.run(1);
    expect(bench.hears()).toEqual(["unreadable 1", "unreadable 2", "m3"]);
    expect(bench.given.slice(0, 2)).toEqual(
      [1, 2].map((id) => ({
        role: REVIEWER,
        kind: "unreadable",
        copy: id.toString(16).padStart(64, "0"),
        answer: expect.any(Function),
      }))
    );
    expect(bench.asked("refuse")).toHaveLength(1);
    bench.answer("unreadable 1", "handled");
    await bench.run(12);
    expect(bench.service.reasons).toEqual([{ kind: "unreadable" }, { kind: "unreadable" }]);
    expect(bench.service.waiting()).toBe(0);
    expect(bench.hears()).toEqual([]);
  });

  test("R10: an unreadable message that the host puts off comes again after 5 seconds, and is not refused before its word", async () => {
    const bench = await held();
    bench.host = () => "not-now";
    bench.service.store("broken", { body: "{" });
    await bench.run(4.9);
    expect(bench.hears()).toEqual(["unreadable 1"]);
    await bench.run(0.2);
    expect(bench.hears()).toEqual(["unreadable 1"]);
    expect(bench.asked("refuse")).toEqual([]);
    bench.host = () => "handled";
    await bench.run(5);
    expect(bench.hears()).toEqual(["unreadable 1"]);
    expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
  });

  test("R10: a host that fails at an unreadable message gets it again after 5 seconds", async () => {
    const bench = await held();
    bench.host = () => "throws";
    bench.service.store("broken", { body: "{" });
    await bench.run(1);
    bench.host = () => "handled";
    expect(bench.asked("refuse")).toEqual([]);
    await bench.run(5);
    expect(bench.hears()).toEqual(["unreadable 1", "unreadable 1"]);
    expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
  });

  for (const isSaved of [false, true]) {
    test(`R10: the program ends ${isSaved ? "after the host has saved its word on an unreadable message and before the refusal is served" : "before the host has saved its word on an unreadable message"}, and it comes again at the next start`, async () => {
      const bench = await held();
      bench.host = () => (isSaved ? "handled" : "open");
      bench.service.plan("refuse", { request: "lost" });
      bench.service.store("broken", { body: "{" });
      await bench.run(1);
      expect(bench.hears()).toEqual(["unreadable 1"]);
      expect(bench.asked("refuse")).toHaveLength(isSaved ? 1 : 0);
      bench.program.crash();
      expect(bench.record.get("unreadable 1")).toBe(isSaved ? "handled" : undefined);
      bench.host = () => "handled";
      bench.start({ process: "process-2" });
      await bench.run(6 * MINUTE);
      expect(bench.hears()).toEqual(["reviewer pending", "reviewer held", "unreadable 1"]);
      expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
      expect(bench.service.waiting()).toBe(0);
    });
  }

  test("R11: agent input is refused by origin while Dispatch role mail reaches the host", async () => {
    const bench = await held();
    bench.service.store("an instruction", {
      origin: `notifications.legion.acme.input.v1.${SESSION}.instruction`,
    });
    bench.service.store("from Dispatch", { body: envelopeText("from Dispatch", "dispatch") });
    await bench.run(1);
    expect(bench.hears()).toEqual(["from Dispatch"]);
    expect(bench.service.reasons).toEqual([{ kind: "agent_input_refused", case: "role_mailbox" }]);
  });

  test("R12: put off copies block later mail of their role but no other role", async () => {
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

  test("R13: an hour of not now retains only one page then drains all 1000 copies", async () => {
    const bench = newBench();
    for (const name of names(1, 1_000)) bench.service.store(name);
    bench.host = () => "not-now";
    bench.start();
    await bench.run(60 * MINUTE);
    expect(bench.asked("catchup")).toHaveLength(1);
    bench.hears();
    bench.host = () => "handled";
    await bench.run(MINUTE);
    expect(bench.hears()).toEqual(again(names(1, 1_000)));
    expect(bench.service.waiting()).toBe(0);
  });

  test("R13, second run: the call for the last copy of a page fails, and the next page is read only once that copy has been given", async () => {
    const bench = await held();
    bench.service.pageSize = 3;
    bench.host = (what) => (what === "m3" ? "throws" : "handled");
    for (const name of names(1, 7)) bench.service.store(name, { push: false });
    bench.service.push("reviewer");
    await bench.run(4);
    expect(bench.hears()).toEqual(names(1, 3));
    expect(bench.asked("catchup")).toHaveLength(1);
    bench.host = () => "handled";
    await bench.run(10);
    expect(bench.hears()).toEqual(names(3, 7));
    expect(bench.service.waiting()).toBe(0);
  });

  test("R14: a push during an unanswered read starts one more read", async () => {
    const bench = await held();
    bench.service.plan("catchup", { answer: { lateBy: 2_000 } });
    bench.service.push("reviewer");
    await bench.run(1);
    bench.service.store("m1");
    await bench.run(1.5);
    expect(bench.hears()).toEqual(["m1"]);
    expect(bench.asked("catchup")).toHaveLength(2);
  });

  test("R15: never refuses only that copy and confirms both neighbours", async () => {
    const bench = newBench();
    bench.host = (what) => (what === "m2" ? "never" : "handled");
    for (const name of names(1, 3)) bench.service.store(name);
    bench.start();
    await bench.run(1);
    expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
    expect(bench.asked("receipt").map((text) => text.split(" ").at(-1))).toEqual(["m1", "m3"]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("R15: a host instruction refusal carries its case and no host text", async () => {
    const bench = await held();
    bench.host = () => ({ never: "other_session" });
    bench.service.store("instruction");
    await bench.run(1);
    expect(bench.service.reasons).toEqual([{ kind: "agent_input_refused", case: "other_session" }]);
    expect(bench.asked("receipt")).toEqual([]);
  });

  test("R16: a busy host gets a burst in order and never more than 16 open calls", async () => {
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
    expect(many.open.size).toBe(16);
  });

  test("R17: retrying a later copy does not wait for an earlier open call", async () => {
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

  test("R18: a refusal recorded before a crash is refused again after restart", async () => {
    const bench = newBench();
    bench.host = () => "never";
    bench.service.store("m1");
    bench.service.plan("refuse", { request: "lost" });
    bench.start();
    await bench.run(1);
    bench.program.crash();
    bench.start({ process: "process-2" });
    await bench.run(6 * MINUTE);
    expect(bench.service.refused).toEqual(["host_refused"]);
    expect(bench.asked("receipt")).toEqual([]);
  });
});

describe("delivery capabilities", () => {
  for (const [name, payload] of [
    ["unsupported", '{"delivery":{"mode":"steer"}}'],
    ["unreadable", '{"delivery":{"mode":7}}'],
    ["unknown", '{"delivery":{"mode":"later"}}'],
  ]) {
    test(`rule 3: a ${name} mode is refused without giving it to the host`, async () => {
      const bench = await held();
      bench.capabilities = ["aside"];
      bench.service.store("refused", {
        body: JSON.stringify({ ...JSON.parse(envelopeText("refused")), payload }),
      });
      bench.service.store("next");
      await bench.run(1);
      expect(bench.hears()).toEqual(["next"]);
      expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
      expect(bench.service.waiting()).toBe(0);
    });
  }

  test("rule 3: capabilities are read from the last presence for each new copy", async () => {
    const bench = await held();
    const store = (name: string) =>
      bench.service.store(name, {
        body: JSON.stringify({
          ...JSON.parse(envelopeText(name)),
          payload: '{"delivery":{"mode":"aside"}}',
        }),
      });
    bench.capabilities = ["aside"];
    store("accepted");
    await bench.run(1);
    expect(bench.hears()).toEqual(["accepted"]);
    bench.capabilities = [];
    store("refused");
    bench.service.store("plain");
    await bench.run(1);
    expect(bench.hears()).toEqual(["plain"]);
    expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
  });

  const bodyWith = (name: string, payload: string) =>
    JSON.stringify({ ...JSON.parse(envelopeText(name)), payload });
  const asking = (name: string) => ({ body: bodyWith(name, '{"delivery":{"mode":"aside"}}') });

  test("rule 3: a put off copy that is refused after a reconnect frees the copy behind it", async () => {
    const bench = await held();
    bench.capabilities = ["aside"];
    bench.host = (name) => (name === "A" ? "not-now" : "handled");
    bench.service.store("A", asking("A"));
    await bench.run(1);
    expect(bench.hears()).toEqual(["A"]);
    bench.program.break();
    bench.capabilities = [];
    bench.service.store("B");
    await bench.run(1);
    bench.program.comeBack();
    await bench.run(10);
    expect(bench.hears()).toEqual(["B"]);
    expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
    expect(bench.service.waiting()).toBe(0);
  });

  test("R21: a mode that the host does not take, one that cannot be read and none, each before an ordinary message", async () => {
    const bench = await held();
    bench.service.store("A", { body: bodyWith("A", '{"delivery":{"mode":"steer"}}') });
    bench.service.store("B");
    bench.service.store("C", { body: bodyWith("C", '{"delivery":{"mode":7}}') });
    bench.service.store("D");
    bench.service.store("E", { body: bodyWith("E", "{}") });
    bench.service.store("F");
    await bench.run(1);
    expect(bench.hears()).toEqual(["B", "D", "E", "F"]);
    expect(bench.service.reasons).toEqual([{ kind: "host_refused" }, { kind: "host_refused" }]);
    expect(bench.service.waiting()).toBe(0);
  });

  for (const isKnown of [true, false]) {
    test(`R21, 3: a repeat with a mode that the host takes no more, ${isKnown ? "and that its record has" : "and that no record has"}, goes to the host`, async () => {
      const bench = await held();
      bench.capabilities = ["steer"];
      bench.host = () => (isKnown ? "handled" : "open");
      bench.service.plan("receipt", { request: "lost" });
      bench.service.store("A", { body: bodyWith("A", '{"delivery":{"mode":"steer"}}') });
      await bench.run(1);
      expect(bench.hears()).toEqual(["A"]);
      bench.program.crash();
      bench.capabilities = [];
      bench.host = () => "never";
      bench.start({ process: "process-2" });
      await bench.run(6 * MINUTE);
      expect(bench.hears()).toEqual(["reviewer pending", "reviewer held", "A, maybe again"]);
      expect(bench.service.reasons).toEqual(isKnown ? [] : [{ kind: "host_refused" }]);
      expect(bench.asked("receipt")).toHaveLength(isKnown ? 2 : 0);
      expect(bench.service.waiting()).toBe(0);
    });
  }

  for (const waits of ["queued behind 16 open calls", "put off"] as const) {
    test(`rule 3: a copy that is ${waits} is checked against the capabilities when it is given`, async () => {
      const bench = await held();
      const isQueued = waits !== "put off";
      bench.capabilities = ["aside"];
      bench.host = () => (isQueued ? "open" : "not-now");
      if (isQueued) for (const name of names(1, 16)) bench.service.store(name);
      bench.service.store("A", asking("A"));
      bench.service.store("B");
      await bench.run(1);
      expect(bench.hears()).toEqual(isQueued ? names(1, 16) : ["A"]);
      bench.capabilities = [];
      bench.host = () => "handled";
      if (isQueued) bench.answer("m1", "handled");
      await bench.run(6);
      expect(bench.hears()).toEqual(["B"]);
      expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
      expect(bench.asked("refuse")).toHaveLength(1);
    });
  }

  test("R9: one newer copy under two sequences of a page is told once", async () => {
    const bench = await held();
    bench.service.store("later", { body: '{"format":2}' });
    const stored = bench.service.role("reviewer").mail[0];
    if (stored === undefined) throw new Error("the newer copy was not stored");
    const copies = [1n, 2n].map((seq) => ({ ...stored.copy, seq }));
    const page = { result: "page", next: 2n, more: false, gap_at: null, copies } as const;
    bench.service.plan("catchup", { answer: { raw: encodeRoleCatchupAnswer(page) } });
    await bench.run(10);
    expect(bench.hears()).toEqual(["reviewer newer 2"]);
    expect(bench.service.reasons).toEqual([]);
  });

  test("R10: one unreadable copy under two sequences of a page is given once", async () => {
    const bench = await held();
    bench.service.store("broken", { body: "{" });
    const stored = bench.service.role("reviewer").mail[0];
    if (stored === undefined) throw new Error("the unreadable copy was not stored");
    const copies = [1n, 2n].map((seq) => ({ ...stored.copy, seq }));
    const raw = encodeRoleCatchupAnswer({
      result: "page",
      next: 2n,
      more: false,
      gap_at: null,
      copies,
    });
    bench.service.plan("catchup", { answer: { raw } });
    await bench.run(10);
    expect(bench.hears()).toEqual(["unreadable 1"]);
    expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
    expect(bench.service.waiting()).toBe(0);
  });
});
