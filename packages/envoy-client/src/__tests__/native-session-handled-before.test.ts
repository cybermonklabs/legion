import { expect, test } from "bun:test";
import { decodeSessionReceiptRequest } from "@legion/contracts/envoy-native";
import { REVIEWER, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

const id = (n: number) => n.toString(16).padStart(64, "0");

async function stopped(): Promise<Bench> {
  const bench = new Bench();
  const first = bench.session();
  await bench.run(100);
  const closed = first.close(5_000);
  await bench.run(5_000);
  await closed;
  for (const n of [1, 2, 3]) bench.store(n);
  bench.saved = { isNew: false };
  bench.sent.length = 0;
  return bench;
}

const verbs = (bench: Bench) => [
  ...new Set(
    bench.sent.flatMap(({ subject }) =>
      subject.startsWith("envoy.catchup.v1.") ? [subject.split(".")[3]] : []
    )
  ),
];

test("the session starts while the ids still come, and only its first list waits for them", async () => {
  const bench = await stopped();
  const ids = Promise.withResolvers<readonly string[]>();
  bench.saved = { isNew: false, handledBefore: ids.promise };
  const mail = bench.session();
  mail.want(REVIEWER);
  await bench.run(1_000);
  expect(verbs(bench)).toEqual(["heartbeat"]);
  expect(bench.roles.asked.map(({ verb }) => verb)).toContain("claim");
  expect(bench.seen).toEqual([]);
  ids.resolve([id(2)]);
  await bench.run(1_000);
  expect(bench.seen).toEqual(["m1", "m3"]);
  expect(bench.service.place(SESSION).seq).toBe(3n);
  await mail.close(0);
});

test("a receipt never names an id that only an earlier session has handled", async () => {
  const bench = await stopped();
  bench.saved = { isNew: false, handledBefore: [id(3)] };
  const mail = bench.session();
  await bench.run(1_000);
  expect(bench.seen).toEqual(["m1", "m2"]);
  const named = bench
    .calls("receipt")
    .flatMap(({ request }) => decodeSessionReceiptRequest(request.body).handled?.message_id ?? []);
  expect(new Set(named)).toEqual(new Set([id(1), id(2)]));
  await mail.close(0);
});

test("where the ids fail to come the list goes without them, and nothing is left unhandled", async () => {
  const bench = await stopped();
  bench.saved = { isNew: false, handledBefore: Promise.reject(new Error("the old end failed")) };
  const mail = bench.session();
  await bench.run(1_000);
  expect(bench.seen).toEqual(["m1", "m2", "m3"]);
  expect(bench.logs).toEqual(["session mail: handledBefore failed: Error (message withheld)"]);
  await mail.close(0);
});

test("ids that fail with an error of no text do not hold the first list back", async () => {
  const bench = await stopped();
  bench.saved = { isNew: false, handledBefore: Promise.reject(Object.create(null)) };
  const mail = bench.session();
  await bench.run(1_000);
  expect(bench.seen).toEqual(["m1", "m2", "m3"]);
  await mail.close(0);
});

test("the end passes on the ids that no answered receipt covers, also those of the session before", async () => {
  const bench = await stopped();
  const gone = id(900);
  bench.saved = { isNew: false, handledBefore: [id(1), id(3), gone] };
  bench.hold = "session";
  const mail = bench.session();
  await bench.run(1_000);
  expect(bench.service.place(SESSION).seq).toBe(1n);
  const ended = mail.end(5_000);
  await bench.run(5_000);
  expect(await ended).toEqual({ handled: [id(3), gone] });
});

test("ids that never come are mail that stands still after two minutes", async () => {
  const bench = await stopped();
  bench.saved = { isNew: false, handledBefore: new Promise(() => {}) };
  const mail = bench.session();
  await bench.run(119_000);
  expect(bench.notices).toEqual([]);
  await bench.run(2_000);
  expect(bench.notices.map(({ kind }) => kind)).toEqual(["mail-silent"]);
  await mail.close(0);
});
