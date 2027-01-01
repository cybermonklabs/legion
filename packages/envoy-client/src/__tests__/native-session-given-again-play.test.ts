import { expect, test } from "bun:test";
import { decodeSessionReceiptRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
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
  await after.close(0);
});
