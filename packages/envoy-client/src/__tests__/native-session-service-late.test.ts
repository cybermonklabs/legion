import { expect, test } from "bun:test";
import { B, bench, C, digest, HOUR, SESSION } from "../../test/native/session-mail/bench";

const seqs = (copies: readonly { readonly log_seq: bigint }[]) =>
  copies.map(({ log_seq }) => log_seq);

test("a message from before the session's list gets no copy, also after a second restore of the log", async () => {
  const { service, program, store } = bench();
  store(1);
  service.growLog(2n);
  await program.signIn();
  const { log: early } = service.moment();
  service.growLog(4n);
  const { log: late } = service.moment();
  service.holdFanout(true);
  service.restore({ log: late }, { log: "log-2" });
  service.restore({ log: early }, { log: "log-2" });
  store(2);
  service.holdFanout(false);
  expect(seqs((await program.page()).copies)).toEqual([4n]);
});

test("a log that comes back twice while fan-out stands still loses no message of the time between", async () => {
  const { service, program, store } = bench();
  await program.signIn();
  const { log } = service.moment();
  for (const n of [1, 2, 3]) store(n);
  service.holdFanout(true);
  service.restore({ log }, { log: "log-2" });
  for (const n of [4, 5]) store(n);
  service.growLog(5n);
  service.restore({ log: service.moment().log }, { log: "log-3" });
  service.holdFanout(false);
  const { copies } = await program.page();
  expect(copies.map(({ log_id, log_seq }) => [log_id, log_seq])).toEqual([
    ["log-1", 2n],
    ["log-1", 3n],
    ["log-1", 4n],
    ["log-3", 2n],
    ["log-3", 3n],
  ]);
});

test("a message is copied by the list before it, however late fan-out reads it", async () => {
  const { service, program, store, pass } = bench();
  const base = await program.signIn();
  await pass(66 * HOUR);
  service.holdFanout(true);
  store(1);
  await program.stored({ start: false, base, add: [C] });
  store(2);
  await pass(6 * HOUR);
  service.holdFanout(false);
  const { copies } = await program.page();
  expect(copies.map(({ list_seq }) => list_seq)).toEqual([1n, 3n]);
});

test("a list that was lost while fan-out stood still is told, however late it reads", async () => {
  const { service, program, store, pass } = bench();
  const base = await program.signIn();
  const { log, records } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log, records });
  service.growLog(2n);
  service.holdFanout(true);
  await pass(66 * HOUR);
  await program.stored({ start: false, base, add: [C] });
  store(1);
  await pass(6 * HOUR);
  service.holdFanout(false);
  const types = service
    .moment()
    .mailboxes.entries.get(SESSION)
    ?.map(({ type }) => type);
  expect(types).toEqual(["gap", "copy"]);
});

test("a log that comes back with an older time of the list takes no life from fan-out's row", async () => {
  const { service, program, store, pass } = bench();
  await program.signIn();
  const { log } = service.moment();
  for (const hours of [6, 66]) {
    await pass(hours * HOUR);
    await program.known();
  }
  service.restore({ log });
  store(1);
  expect((await program.page()).copies).toHaveLength(1);
});

for (const topics of [[], [B]])
  for (const returns of [1, 2])
    test(`a log of a new identity with an older time of the list takes no life from fan-out's row, ${topics.length === 0 ? "where that is its only list" : "also where an older list stands before it"}${returns === 2 ? ", nor where the log came back empty first" : ""}`, async () => {
      const { service, program, store, pass } = bench();
      const { log: empty } = service.moment();
      const base = await program.signIn();
      for (const topic of topics) await program.stored({ start: false, base, add: [topic] });
      const { log } = service.moment();
      for (const hours of [6, 66]) {
        await pass(hours * HOUR);
        await program.known();
      }
      if (returns === 2) service.restore({ log: empty }, { log: "log-2" });
      service.restore({ log }, { log: "log-2" });
      store(1);
      expect((await program.page()).copies).toHaveLength(1);
    });

test("a list that a log of a new identity brings back takes no time from the later one that fan-out had read", async () => {
  const { service, program, store, pass } = bench();
  const base = await program.signIn();
  const { log } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  for (const hours of [6, 66]) {
    await pass(hours * HOUR);
    await program.known();
  }
  service.restore({ log }, { log: "log-2" });
  expect(store(1)).toBeUndefined();
});

test("a list that ended by age copies no message that was stored after its end", async () => {
  const { service, program, store, pass } = bench();
  await program.signIn();
  service.holdFanout(true);
  await pass(72 * HOUR);
  store(1);
  service.holdFanout(false);
  expect(service.moment().mailboxes.entries.get(SESSION) ?? []).toEqual([]);
});

test("a list that goes back in under a newer number of the copy tells its loss once", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const first = service.moment();
  await program.stored({ start: false, base, add: [B] });
  await program.known();
  service.growLog(4n);
  const later = service.moment();
  service.restore({ log: first.log, fanout: first.fanout });
  service.growLog(2n);
  await program.known();
  service.restore({ records: later.records, fanout: later.fanout });
  await program.beat();
  const told = service.gaps(SESSION);
  expect(told).toHaveLength(1);
  for (let call = 0; call < 3; call += 1) {
    await program.beat();
    expect(service.gaps(SESSION)).toEqual(told);
  }
});

test("a list that waits for the log keeps the number above which it has to stand", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const first = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.growLog(7n);
  const later = service.moment();
  service.restore({ log: first.log, records: first.records, fanout: first.fanout });
  await program.stored({ start: false, base, add: [C] });
  const early = service.moment();
  service.restore({ fanout: later.fanout });
  expect((await program.beat()).mail).toMatchObject({ state: "unknown" });
  service.restore({ fanout: early.fanout, log: first.log });
  service.growLog(3n);
  expect((await program.beat()).mail).toMatchObject({ state: "unknown" });
  service.growLog(7n);
  expect(await program.known()).toMatchObject({ list_seq: 8n, list_read: true });
  expect(service.list(SESSION)?.topics).toHaveLength(2);
});

test("a log of a new identity is no reason to copy again what fan-out had read: the gap tells of lost copies", async () => {
  const { service, program, store } = bench();
  await program.signIn();
  const { mailboxes } = service.moment();
  store(1);
  const { log } = service.moment();
  service.restore({ log, mailboxes }, { log: "log-2", mailboxes: "mailbox-2" });
  store(2);
  const { copies, gaps } = await program.page();
  expect(copies.map(({ message_id }) => message_id)).toEqual([digest(2)]);
  expect(gaps).toHaveLength(1);
});
