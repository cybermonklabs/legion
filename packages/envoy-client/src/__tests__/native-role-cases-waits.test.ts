import { expect, test } from "bun:test";
import { encodeRoleCatchupAnswer, encodeRoleClaimAnswer } from "@legion/contracts/envoy-native";
import { MINUTE, OTHER_SESSION, REVIEWER } from "../../test/native/role-bench";
import { held, heldWithOpen, isKept, newBench } from "../../test/native/role-cases";

for (const asks of ["heartbeat", "host"] as const) {
  test(`K22: the ${asks} reads a lease beside a thirty-minute claim pause`, async () => {
    const bench = newBench();
    bench.service.plan("claim", { answer: "lost" });
    bench.start();
    await bench.run(1);
    bench.service.plan("claim", {
      answer: { raw: encodeRoleClaimAnswer({ result: "unavailable", retry_after_ms: 1_800_000 }) },
    });
    await bench.run(5);
    bench.service.store("m1");
    if (asks === "host") void bench.program.mail.holder(REVIEWER);
    await bench.run(100);
    expect(bench.hears()).toEqual(["reviewer held", "m1"]);
    expect(bench.asked("read").length).toBeGreaterThan(0);
    expect(isKept(bench)).toBe(true);
    expect(bench.service.waiting()).toBe(0);
  });
}

for (const when of ["open", "waiting"] as const) {
  test(`K22: a new wish does not wait behind a ${when} look`, async () => {
    const bench = await held();
    void bench.program.mail.release(REVIEWER, "release");
    await bench.run(1);
    bench.service.plan("read", { request: "lost" }, { request: "lost" });
    bench.forgetAsked();
    void bench.program.mail.holder(REVIEWER);
    await bench.run(when === "open" ? 1 : 11);
    const from = bench.now;
    bench.forgetAsked().program.mail.want(REVIEWER);
    await bench.run(6);
    const at = bench.askedAt("claim")[0];
    expect(at).toBeDefined();
    expect((at ?? Infinity) - from).toBeLessThanOrEqual(5.02);
    expect(bench.hears()).toEqual(["reviewer held"]);
  });
}

test("R10: an unreadable copy is told again only after its hold was lost", async () => {
  const bench = await heldWithOpen("m1");
  bench.service.plan("refuse", { request: "lost" });
  bench.service.store("broken", { body: "{" });
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer unreadable"]);
  bench.service.give("reviewer", OTHER_SESSION);
  await bench.run(2 * MINUTE);
  expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
  bench.service.role("reviewer").hold = undefined;
  bench.program.mail.want(REVIEWER);
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer held", "reviewer unreadable"]);
});

test("R10: a stale page after a completed refusal does not repeat the unreadable notice", async () => {
  const bench = await held();
  bench.service.store("broken", { body: "{" });
  const copy = bench.service.role("reviewer").mail[0]?.copy;
  expect(copy).toBeDefined();
  if (copy === undefined) throw new Error("the broken copy was not stored");
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer unreadable"]);
  bench.service.plan("catchup", {
    answer: {
      raw: encodeRoleCatchupAnswer({
        result: "page",
        next: copy.seq,
        more: false,
        gap_at: null,
        copies: [copy],
      }),
    },
  });
  bench.service.push("reviewer");
  await bench.run(1);
  expect(bench.hears()).toEqual([]);
  expect(bench.asked("refuse")).toHaveLength(2);
});
