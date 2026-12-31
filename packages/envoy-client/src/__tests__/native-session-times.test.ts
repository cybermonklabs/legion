import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

const beats = (bench: Bench) =>
  bench.sent
    .filter(({ subject }) => subject.startsWith("envoy.catchup.v1.heartbeat."))
    .map(({ at }) => at);

test("both times of the status move on in an idle session, to the sending of the newest heartbeat", async () => {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(181_000);
  const quiet = beats(bench);
  expect(quiet.length).toBeGreaterThanOrEqual(2);
  const before = mail.status();
  expect(before.listConfirmedAt).toBe(quiet.at(-1));
  expect(before.nothingMissingAt.get(SESSION)).toBe(quiet.at(-1));
  bench.service.plan("heartbeat", { answer: { lateBy: 600 } });
  await bench.run(89_500);
  const late = beats(bench)[quiet.length];
  expect(mail.status().listConfirmedAt).toBe(quiet.at(-1));
  await bench.run(400);
  expect(mail.status().listConfirmedAt).toBe(late);
  expect(mail.status().nothingMissingAt.get(SESSION)).toBe(late);
  await mail.close(0);
});

test("a program that handled its last message a day ago has both times of its newest heartbeat", async () => {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(100);
  bench.store(1);
  await bench.run(24 * 60 * 60_000);
  expect(bench.seen).toEqual(["m1"]);
  const newest = beats(bench).at(-1);
  expect(bench.clock.now() - (newest ?? 0)).toBeLessThanOrEqual(115_000);
  expect(mail.status()).toMatchObject({
    listConfirmedAt: newest,
    nothingMissingAt: new Map([[SESSION, newest]]),
  });
  await mail.close(0);
});

test("a heartbeat whose answer names a gap confirms neither time", async () => {
  const bench = new Bench();
  bench.hold = "session";
  const mail = bench.session();
  await bench.run(91_000);
  const before = mail.status();
  expect(before.listConfirmedAt).toBe(beats(bench).at(-1));
  bench.service.noteGap(SESSION, { since: bench.clock.now() - 100 });
  await bench.run(180_000);
  expect(bench.seen).toEqual(["gap"]);
  expect(mail.status().listConfirmedAt).toBe(before.listConfirmedAt);
  expect(mail.status().nothingMissingAt).toEqual(before.nothingMissingAt);
  bench.answer("gap", "handled");
  await bench.run(180_000);
  expect(mail.status().listConfirmedAt).toBe(beats(bench).at(-1));
  await mail.close(0);
});
