import { expect, test } from "bun:test";
import { decodeSessionReceiptRequest } from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { sessionNo } from "../../test/native/session-mail/words";
import type { RoleGiven, SessionGiven } from "../native/host";
import { openSessionMail } from "../native/mail-open";

test("six messages that an operator gives again come once each beside a full row, also where a receipt is lost", async () => {
  const bench = new Bench();
  const opening = bench.opening();
  const { give } = opening.host;
  const again: string[] = [];
  const host = {
    ...opening.host,
    give: (item: RoleGiven | SessionGiven) => {
      if (item.kind === "message" && item.givenAgain)
        again.push(`${item.envelope.payload_summary} ${item.givenAt}`);
      return give(item);
    },
  };
  const mail = openSessionMail({ ...opening, host });
  await bench.run(100);
  for (let n = 1; n <= 6; n++) bench.store(n);
  await bench.run(1_000);
  expect(bench.service.place(SESSION).seq).toBe(6n);

  bench.hold = "session";
  for (let n = 7; n <= 22; n++) bench.store(n);
  await bench.run(1_000);
  expect(bench.open.size).toBe(16);
  const marked = bench.service.giveAgain(SESSION);
  const from = bench.clock.now();
  const confirmed = () =>
    bench
      .calls("receipt")
      .flatMap(({ request }) => decodeSessionReceiptRequest(request.body).given_again);
  await bench.run(130_000);
  expect(again).toEqual([]);

  for (const n of [7, 8, 9]) bench.answer(`m${n}`, "handled");
  await bench.run(1_000);
  expect(again).toHaveLength(3);
  bench.answer("m2", "not-now");
  await bench.run(1_000);
  expect(again).toHaveLength(4);
  const at = marked.status === "marked" ? marked.given_at : 0;
  const seq = (n: bigint) => ({ given_at: at, session: SESSION, seq: n });
  bench.service.plan("receipt", { request: "lost" }, { answer: "lost" });
  bench.answer("m1", "handled");
  await bench.run(10_000);
  expect(confirmed()).toEqual([seq(1n), seq(1n)]);
  bench.hold = undefined;
  for (const text of [...bench.open.keys()]) bench.answer(text, "handled");
  for (let n = 23; n <= 24; n++) bench.store(n);
  await bench.run(60_000);

  const putOffOnce = ["m1", "m2", "m2", "m3", "m4", "m5", "m6"];
  expect([...again].sort()).toEqual(putOffOnce.map((text) => `${text} ${at}`));
  expect(bench.seen.filter((text) => text === "m24")).toHaveLength(1);
  expect(bench.service.place(SESSION).seq).toBe(24n);
  expect(bench.service.snapshot().records.sessions.get(SESSION)?.given_again).toBeUndefined();
  expect(confirmed().at(-1)).toEqual(seq(6n));
  expect(bench.calls("mail").filter((call) => call.at > from).length).toBeLessThanOrEqual(6);
  expect(bench.calls("refuse")).toEqual([]);
  await mail.close(0);
});

test("what the session before was given again comes to the next one only where it has not handled it", async () => {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  for (let n = 1; n <= 3; n++) bench.store(n);
  await bench.run(1_000);
  bench.hold = "session";
  bench.service.giveAgain(SESSION);
  await bench.run(130_000);
  bench.seen.length = 0;
  const faults = Array.from({ length: 20 }, () => ({ request: "lost" }) as const);
  bench.service.plan("receipt", ...faults);
  bench.answer("m1", "handled");
  bench.answer("m3", "handled");
  await bench.run(100);
  const ending = before.end(5_000, "replaced");
  await bench.run(5_000);
  const { handled } = await ending;
  expect(handled).toHaveLength(2);

  bench.hold = undefined;
  const opening = bench.opening(sessionNo(1));
  const start = { ...opening.start, replaced: [{ session: SESSION }], handledBefore: handled };
  const after = openSessionMail({ ...opening, start });
  await bench.run(15 * 60_000);
  expect(bench.seen).toEqual(["m2"]);
  expect(bench.service.snapshot().records.sessions.get(SESSION)?.given_again).toBeUndefined();
  const last = after.end(5_000, "replaced");
  await bench.run(5_000);
  expect(await last).toEqual({ handled: [] });
});

test("what the host has handled stays known to the next session when the mailbox was restored before the end", async () => {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  for (const n of [1, 2]) bench.store(n);
  await bench.run(1_000);
  bench.hold = "session";
  bench.service.giveAgain(SESSION);
  await bench.run(130_000);
  expect([...bench.open.keys()]).toEqual(["m1", "m2"]);
  bench.answer("m2", "handled");
  await bench.run(10);
  const { mailboxes } = bench.service.snapshot();
  bench.service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 2n);
  bench.service.hold(1n, 1_000);
  await bench.run(130_000);
  bench.answer("m1", "not-now");
  const ending = before.end(5_000, "replaced");
  await bench.run(5_000);
  const { handled } = await ending;

  bench.hold = undefined;
  bench.service.hold(1n);
  bench.seen.length = 0;
  const opening = bench.opening(sessionNo(1));
  const start = { ...opening.start, replaced: [{ session: SESSION }], handledBefore: handled };
  const after = openSessionMail({ ...opening, start });
  await bench.run(130_000);
  expect(bench.seen).toEqual(["gap", "m1"]);
  await after.close(0);
});

test.each([
  { wakes: false, later: ["A1"] },
  { wakes: true, later: [] },
])(
  "a late page gives nothing again of a session that has its mailbox back (wakes: $wakes)",
  async ({ wakes, later }) => {
    const bench = new Bench();
    const replaced = sessionNo(1);
    const scope = rightsTo("ACME");
    bench.service.predecessor(replaced, "live", scope);
    bench.service.store(replaced, {
      id: "1".padStart(64, "0"),
      body: envelopeText("A1"),
      project: "ACME",
      origin_subject: `notifications.agent.ACME.${replaced}`,
    });
    bench.service.predecessor(replaced, "ended", scope);
    const opening = bench.opening();
    const start = { ...opening.start, replaced: [{ session: replaced }] };
    const mail = openSessionMail({ ...opening, start });
    await bench.run(1_000);
    expect(bench.seen).toEqual(["A1"]);
    bench.seen.length = 0;
    bench.hold = "session";
    bench.service.giveAgain(replaced);
    bench.store(10);
    await bench.run(100);
    const reads = bench.calls("mail").length;
    bench.service.plan("mail", { answer: { lateBy: 500 } });
    bench.planLive("lost");
    for (const n of [11, 12]) bench.store(n);
    await bench.run(100);
    if (wakes) bench.service.predecessor(replaced, "live", scope);
    bench.answer("m10", "handled");
    await bench.run(100);
    expect(bench.calls("mail")[reads]?.answers).toEqual([]);
    await bench.run(500);
    expect(bench.calls("mail")[reads]?.answers).toHaveLength(1);
    await mail.close(0);
    expect(bench.seen).toEqual(["m10", "m11", "m12", ...later]);
  }
);
