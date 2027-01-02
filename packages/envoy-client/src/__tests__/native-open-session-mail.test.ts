import { expect, test } from "bun:test";
import { REVIEWER, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { openSessionMail } from "../native/mail-open";

test("one call opens a session's mail and its roles: messages, a gap, a lost copy and the status", async () => {
  const bench = new Bench();
  const mail = bench.session();
  mail.want(REVIEWER);
  await bench.run(100);
  await mail.ready;
  bench.store(1);
  bench.roles.store("for the role");
  await bench.run(100);
  expect([...bench.seen].sort()).toEqual(["for the role", "m1"]);
  bench.service.noteGap(SESSION, { since: bench.clock.now() - 100 });
  await bench.run(90_000);
  expect(bench.seen.at(-1)).toBe("gap");
  expect(mail.status()).toMatchObject({ number: { seq: 1n }, handledAbove: 0 });
  const holder = mail.holder(REVIEWER);
  await bench.run(100);
  expect(await holder).toMatchObject({ holder: { session: SESSION } });
  const topic = "notifications.dispatch.ACME-2.>";
  mail.change([{ id: "x", topic, kind: "follow" }]);
  await bench.run(100);
  expect(bench.news.at(-1)).toMatchObject({ answered: ["x"], list: { topics: [topic] } });
  expect(bench.service.list(SESSION)?.topics).toEqual([topic]);
  const closed = mail.close(5_000);
  await bench.run(5_000);
  await closed;
  expect(bench.service.list(SESSION)?.topics).toEqual([topic]);
  expect(bench.hub.connected).toBe(1);
});

for (const verb of ["close", "end"] as const)
  test(`a host that waits for the first list goes on where the session's ${verb} comes before it`, async () => {
    const bench = new Bench();
    bench.service.plan("list", { answer: "lost" });
    const mail = bench.session();
    let isReady = false;
    void mail.ready.then(() => {
      isReady = true;
    });
    await bench.run(100);
    expect(isReady).toBe(false);
    const over = mail[verb](1_000);
    await bench.run(1_000);
    await over;
    await bench.run(0);
    expect(isReady).toBe(true);
  });

test("an id that no native session can have is refused before anything is opened", () => {
  const bench = new Bench();
  for (const session of ["", "has.a.dot", "has space", "*"])
    expect(() => openSessionMail({ ...bench.opening(), session })).toThrow(
      "no native session can have the id"
    );
  expect(bench.hub.dials).toBe(1);
});
