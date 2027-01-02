import { expect, test } from "bun:test";
import {
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleLeaseRead,
} from "@legion/contracts/envoy-native";
import { MINUTE, OTHER_SESSION, REVIEWER } from "../../test/native/role-bench";
import {
  forced,
  free,
  HELD,
  held,
  heldWithOpen,
  idle,
  isKept,
  LOST,
  newBench,
  SOFT,
  THIRD_SESSION,
  takeOver,
  told,
} from "../../test/native/role-cases";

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

test("K22, 4: the host lets the role go with a message open and asks who holds it, and the look goes at once", async () => {
  const bench = await heldWithOpen("m1");
  void bench.program.mail.release(REVIEWER, "release");
  void bench.program.mail.holder(REVIEWER);
  await bench.run(0.1);
  expect(bench.asked("read", "release")).toEqual(["read reviewer"]);
  bench.answer("m1", "handled");
  await bench.run(1);
  expect(bench.asked("read", "receipt", "release").map((text) => text.split(" ")[0])).toEqual([
    "read",
    "receipt",
    "release",
  ]);
});

for (const isForced of [false, true]) {
  test(`K22, 5: the look after a superseded is told to wait a minute, and the host's claim ${isForced ? "by force waits for it" : "goes at once"}`, async () => {
    const bench = await held();
    bench.service.plan("read", {
      answer: { raw: encodeRoleLeaseRead({ result: "unavailable", retry_after_ms: 60_000 }) },
    });
    takeOver(bench);
    await bench.run(1);
    expect(bench.asked("read")).toEqual(["read reviewer"]);
    free(bench);
    bench.forgetAsked();
    if (isForced) bench.program.mail.take(REVIEWER);
    else bench.program.mail.want(REVIEWER);
    await bench.run(1);
    expect(bench.asked("claim")).toEqual(isForced ? [] : ["claim reviewer soft"]);
    await bench.run(MINUTE);
    const { epoch } = bench.service.role("reviewer");
    expect(bench.asked("claim")).toEqual([
      isForced ? `claim reviewer hard seen ${epoch - 1n}` : "claim reviewer soft",
    ]);
    expect(isKept(bench)).toBe(true);
    expect(bench.hears()).toContain("reviewer held");
  });
}

for (const names of ["host", "look"] as const) {
  test(`K25, first run: nobody can say whether the holder runs, and the claim by force goes at once with the epoch that the ${names} names`, async () => {
    const bench = await idle();
    const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
    bench.service.plan("read", told(120, epoch));
    const answer = names === "host" ? bench.program.mail.holder(REVIEWER) : undefined;
    if (answer === undefined) bench.program.mail.take(REVIEWER);
    await bench.run(1);
    if (answer !== undefined) {
      expect(await answer).toEqual({
        result: "unavailable",
        retry_after_ms: 120_000,
        holder_epoch: epoch,
      });
      bench.program.mail.take(REVIEWER, epoch);
      await bench.run(1);
    }
    expect(bench.asked("claim", "read").slice(0, 2)).toEqual(["read reviewer", forced(epoch)]);
    expect([bench.hears(), isKept(bench)]).toEqual([[HELD], true]);
  });
}

test("K25: the answer about a holder in doubt answers the host's question, and no second look goes for it", async () => {
  const bench = await idle();
  const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
  bench.service.plan("read", told(120, epoch));
  const answer = bench.program.mail.holder(REVIEWER);
  await bench.run(10 * MINUTE);
  expect(await answer).toMatchObject({ result: "unavailable", holder_epoch: epoch });
  expect(bench.asked("claim", "read")).toEqual(["read reviewer"]);
  expect(bench.hears()).toEqual([]);
});

test("K25, second run: another session takes the role before that claim arrives, and keeps it", async () => {
  const bench = await idle();
  const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
  bench.service.plan("read", told(120, epoch));
  const answer = bench.program.mail.holder(REVIEWER);
  await bench.run(1);
  expect(await answer).toMatchObject({ holder_epoch: epoch });
  bench.service.give("reviewer", THIRD_SESSION);
  bench.program.mail.take(REVIEWER, epoch);
  await bench.run(10 * MINUTE);
  expect(bench.asked("claim")).toEqual([forced(epoch)]);
  expect(bench.hears()).toEqual([`${LOST}${THIRD_SESSION}`]);
  expect(bench.service.role("reviewer").hold?.session).toBe(THIRD_SESSION);
});

test("K25, third run: a soft claim waits three minutes, and a look that names only an epoch ends no wish", async () => {
  const bench = await idle();
  const { epoch } = bench.service.give("reviewer", OTHER_SESSION);
  bench.service.plan("claim", told(180));
  bench.service.plan("read", told(120, epoch));
  bench.program.mail.want(REVIEWER);
  await bench.run(1);
  void bench.program.mail.holder(REVIEWER);
  await bench.run(100);
  expect([bench.asked("claim"), bench.hears()]).toEqual([[SOFT], []]);
  free(bench);
  await bench.run(2 * MINUTE);
  expect(bench.asked("claim")).toEqual([SOFT, SOFT]);
  expect(bench.hears()).toEqual(["reviewer silent", HELD, "reviewer answers"]);
  expect(isKept(bench)).toBe(true);
});

test("K25, fourth run: the look for a claim by force is told to wait two minutes and gives no epoch, and no claim goes before a look has named the holder", async () => {
  const bench = await idle();
  const other = bench.service.give("reviewer", OTHER_SESSION);
  bench.service.plan("read", told(120));
  bench.program.mail.take(REVIEWER);
  await bench.run(119);
  expect([bench.asked("claim", "read"), bench.hears()]).toEqual([["read reviewer"], []]);
  await bench.run(MINUTE);
  expect(bench.hears()).toContain(`reviewer lost to ${OTHER_SESSION}`);
  bench.program.mail.take(REVIEWER, other.epoch);
  await bench.run(1);
  expect(bench.asked("claim")).toEqual([`claim reviewer hard seen ${other.epoch}`]);
  expect(isKept(bench)).toBe(true);
});

test("rule 5: a page is told to wait a minute just after its hold has ended, and the page of the next hold waits as long", async () => {
  const bench = await held();
  bench.service.plan("catchup", {
    answer: {
      raw: encodeRoleCatchupAnswer({ result: "unavailable", retry_after_ms: 60_000 }),
      lateBy: 2_000,
    },
  });
  bench.service.store("m1");
  await bench.run(0.5);
  expect(bench.asked("catchup")).toHaveLength(1);
  bench.service.give("reviewer", OTHER_SESSION);
  void bench.program.mail.holder(REVIEWER);
  await bench.run(0.5);
  expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
  await bench.run(2);
  const from = bench.now;
  free(bench);
  bench.forgetAsked().program.mail.want(REVIEWER);
  await bench.run(50);
  expect(bench.hears()).toEqual(["reviewer held"]);
  expect(bench.asked("catchup")).toEqual([]);
  await bench.run(11);
  expect((bench.askedAt("catchup")[0] ?? 0) - from).toBeGreaterThan(58);
  expect(bench.hears()).toEqual(["m1, maybe again"]);
});

test("R10: an unreadable copy comes again only after its hold was lost, and the host's record answers it", async () => {
  const bench = await held();
  bench.service.plan("refuse", { request: "lost" });
  bench.service.store("broken", { body: "{" });
  await bench.run(1);
  expect(bench.hears()).toEqual(["unreadable 1"]);
  bench.service.give("reviewer", OTHER_SESSION);
  await bench.run(2 * MINUTE);
  expect(bench.hears()).toEqual([`reviewer lost to ${OTHER_SESSION}`]);
  bench.service.role("reviewer").hold = undefined;
  bench.program.mail.want(REVIEWER);
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer held", "unreadable 1"]);
  expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
});

test("R10: an unreadable copy whose word is open when the connection breaks is refused after the word, and comes once", async () => {
  const bench = await heldWithOpen("m1");
  bench.service.store("broken", { body: "{" });
  await bench.run(1);
  bench.program.break();
  await bench.run(1);
  bench.program.comeBack();
  await bench.run(1);
  expect(bench.asked("refuse")).toEqual([]);
  bench.answer("unreadable 2", "handled");
  await bench.run(6);
  expect(bench.hears()).toEqual(["unreadable 2"]);
  expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
});

test("R10: an unreadable copy in a stale page after its refusal is answered from the host's record", async () => {
  const bench = await held();
  bench.service.store("broken", { body: "{" });
  const copy = bench.service.role("reviewer").mail[0]?.copy;
  if (copy === undefined) throw new Error("the broken copy was not stored");
  await bench.run(1);
  const page = {
    result: "page",
    next: copy.seq,
    more: false,
    gap_at: null,
    copies: [copy],
  } as const;
  bench.service.plan("catchup", { answer: { raw: encodeRoleCatchupAnswer(page) } });
  bench.service.push("reviewer");
  await bench.run(1);
  expect(bench.hears()).toEqual(["unreadable 1", "unreadable 1"]);
  expect(bench.asked("refuse")).toHaveLength(2);
  expect(bench.service.reasons).toEqual([{ kind: "unreadable" }]);
});
