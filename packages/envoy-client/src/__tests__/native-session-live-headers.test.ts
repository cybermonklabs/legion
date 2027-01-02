import { expect, test } from "bun:test";
import {
  decodeSessionMailRequest,
  sessionLiveSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { headers } from "@nats-io/nats-core";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

const reads = (bench: Bench, from: number) =>
  bench
    .calls("mail")
    .slice(from)
    .map(({ request }) => decodeSessionMailRequest(request.body));

test("LV10: the number before a copy is the mailbox's own, and the last sequence of NATS counts for nothing", async () => {
  const bench = new Bench();
  bench.start();
  await bench.run(100);
  bench.store(1);
  await bench.run(100);
  bench.rights(["ACME", "OPS"]);
  await bench.run(100);
  const before = bench.calls("mail").length;
  bench.planLive("lost", { headers: { "Nats-Last-Sequence": "0" } });
  bench.store(2);
  bench.store(3);
  await bench.run(100);
  expect(bench.seen).toEqual(["m1", "m2", "m3"]);
  expect(reads(bench, before)).toMatchObject([{ after: new Map([[SESSION, 1n]]), reach: 3n }]);
  expect(bench.service.place(SESSION).seq).toBe(3n);
  bench.mail.crash();
});

test("LV14: a push for a role and a word without headers move nothing of the session's own mail", async () => {
  const bench = new Bench();
  bench.start(true);
  await bench.run(100);
  const before = bench.calls("mail").length;
  bench.roles.store("role-1");
  await bench.run(100);
  const subject = sessionLiveSubject(SESSION, tokenAnswerContextId(rightsTo("ACME"), SESSION));
  bench.server.publish(subject, "no copy");
  const ofStream = headers();
  ofStream.set("Nats-Stream", "ENVOY_MAILBOXES");
  bench.server.publish(subject, "no copy", { headers: ofStream });
  await bench.run(100);
  bench.store(1);
  await bench.run(100);
  expect(bench.seen).toEqual(["role-1", "m1"]);
  expect(bench.mail.status().dropped).toBe(1);
  expect(reads(bench, before)).toEqual([]);
  expect(bench.calls("refuse")).toEqual([]);
  bench.mail.crash();
});

for (const [header, value] of [
  ["Envoy-Mailbox-Before", null],
  ["Envoy-List-Seq", "no number"],
  ["Envoy-Message-Id", null],
] as const) {
  test(`LV14: a copy whose ${header} is ${value ?? "missing"} is read once by its number, and refused by nobody`, async () => {
    const bench = new Bench();
    bench.start();
    await bench.run(100);
    bench.store(1);
    await bench.run(100);
    const before = bench.calls("mail").length;
    bench.planLive({ headers: { [header]: value } });
    bench.store(2);
    await bench.run(100);
    expect(reads(bench, before)).toMatchObject([{ after: new Map([[SESSION, 1n]]), reach: 2n }]);
    expect(bench.seen).toEqual(["m1", "m2"]);
    expect(bench.calls("refuse")).toEqual([]);
    expect(bench.mail.status().dropped).toBe(1);
    bench.mail.crash();
  });
}
