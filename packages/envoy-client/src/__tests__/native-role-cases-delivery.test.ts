import { expect, test } from "bun:test";
import { encodeRoleCatchupAnswer } from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { Bench, REVIEWER } from "../../test/native/role-bench";

const asking = (name: string, mode: string) => ({
  body: JSON.stringify({
    ...JSON.parse(envelopeText(name)),
    payload: JSON.stringify({ delivery: { mode } }),
  }),
});

test("rule 3: a message put off, then refused after a break, holds up no later one", async () => {
  const bench = new Bench();
  bench.capabilities = ["aside"];
  bench.host = (name) => (name === "m1" ? "not-now" : "handled");
  bench.service.store("m1", asking("m1", "aside"));
  bench.start();
  await bench.run(1);
  expect(bench.hears()).toEqual(["reviewer held", "m1, maybe again"]);
  bench.program.break();
  bench.capabilities = [];
  bench.service.store("m2");
  await bench.run(1);
  bench.program.comeBack();
  await bench.run(10);
  expect(bench.hears()).toEqual(["m2"]);
  expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
  expect(bench.service.waiting()).toBe(0);
  bench.program.crash();
});

test("rule 3: the presence last written decides when a waiting message is given", async () => {
  const bench = new Bench();
  bench.capabilities = ["aside"];
  bench.host = () => "open";
  for (let i = 1; i <= 16; i += 1) bench.service.store(`m${i}`);
  bench.service.store("m17", asking("m17", "aside"));
  bench.service.store("m18");
  bench.start();
  await bench.run(1);
  expect(bench.hears()).toEqual([
    "reviewer held",
    ...Array.from({ length: 16 }, (_, index) => `m${index + 1}, maybe again`),
  ]);
  bench.capabilities = [];
  bench.answer("m1", "handled");
  await bench.run(1);
  expect(bench.hears()).toEqual(["m18, maybe again"]);
  expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
  bench.program.crash();
});

test("rule 3: a message put off is judged again before it comes again", async () => {
  const bench = new Bench();
  bench.capabilities = ["aside"];
  bench.host = () => "not-now";
  bench.service.store("m1", asking("m1", "aside"));
  bench.start();
  await bench.run(1);
  bench.hears();
  bench.capabilities = [];
  await bench.run(6);
  expect(bench.hears()).toEqual([]);
  expect(bench.service.reasons).toEqual([{ kind: "host_refused" }]);
  expect(bench.service.waiting()).toBe(0);
  bench.program.crash();
});

for (const [body, notice] of [
  ["{", { kind: "unreadable" }],
  ['{"format":2}', { kind: "newer", format: 2 }],
] as const) {
  test(`R9 and R10: one message at two places of a page is told once as ${notice.kind}`, async () => {
    const bench = new Bench();
    bench.start();
    await bench.run(1);
    bench.service.store("broken", { body });
    const [mail] = bench.service.role("reviewer").mail;
    if (mail === undefined) throw new Error("no message is stored");
    const copies = [1n, 2n].map((seq) => ({ ...mail.copy, seq }));
    const page = { result: "page", next: 2n, more: false, gap_at: null, copies } as const;
    bench.service.plan("catchup", { answer: { raw: encodeRoleCatchupAnswer(page) } });
    await bench.run(1);
    const told = bench.notices.filter(({ notice: { kind } }) => kind === notice.kind);
    expect(told).toHaveLength(1);
    expect(told[0]?.role).toEqual(REVIEWER);
    if (notice.kind === "unreadable")
      expect(told[0]?.notice).toEqual({ ...notice, copy: mail.copy.copy });
    else expect(told[0]?.notice).toMatchObject(notice);
    bench.program.crash();
  });
}
