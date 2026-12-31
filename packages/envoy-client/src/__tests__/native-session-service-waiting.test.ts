import { expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  C,
  HOUR,
  noList,
  openLost,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

/** @internal List 2 with ACME-3 has to wait until the log has reached 7, which fan-out had read of a branch that is lost. `standing` is
 * the moment before that, at which fan-out had read list 2. */
async function waitingForSeven() {
  const all = bench();
  const { service, program } = all;
  const base = await program.signIn();
  const { log, records, fanout } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.growLog(7n);
  const { fanout: later } = service.moment();
  service.restore({ log, records, fanout });
  const { list } = await program.stored({ start: false, base, add: [C] });
  const standing = service.moment();
  service.restore({ fanout: later });
  expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  return { ...all, list, standing };
}

test("a list that has to wait for the log waits also once it stands again, and then counts without another writing", async () => {
  const { service, program, list, standing } = await waitingForSeven();
  service.restore({ fanout: standing.fanout });
  for (let call = 0; call < 2; call += 1) {
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect(await program.list({ start: false, base: list, add: [B] })).toEqual(TRY_AGAIN);
    expect(await program.end(list.list_id)).toEqual(TRY_AGAIN);
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  }
  expect(service.moment().log.last).toBe(2n);
  service.growLog(7n);
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true });
  expect(service.moment().log.last).toBe(7n);
  expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  expect(await program.stored({ start: false, base: list, add: [B] })).toMatchObject({
    list: { list_seq: 8n, topics: [A, C, B] },
  });
});

test("records that come back from before a list had to wait hold nothing", async () => {
  const { service, program, list, standing } = await waitingForSeven();
  service.restore({ records: standing.records, fanout: standing.fanout });
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true, gaps: false });
  expect(await program.stored({ start: false, base: list, add: [B] })).toMatchObject({
    list: { list_seq: 3n },
  });
});

test("the number that a list had to wait for holds nothing in a log of a new identity", async () => {
  const { service, program, standing } = await waitingForSeven();
  service.restore({ log: standing.log }, { log: "log-2" });
  expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 2n, list_read: true });
  expect(service.list(SESSION)?.topics).toEqual([A, C]);
  expect(service.moment().log.last).toBe(2n);
});

test("a newer list that comes back with the log waits for the number of the older one, and is no loss", async () => {
  const { service, program } = bench();
  const { log: empty } = service.moment();
  const base = await program.signIn();
  const { records } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log: service.moment().log }, { log: "log-2" });
  const newer = service.moment();
  service.restore({ log: empty, records }, { log: "log-2" });
  service.growLog(5n);
  service.restore({ log: empty }, { log: "log-2" });
  expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  const gaps = service.gaps(SESSION);
  service.restore({ log: newer.log, fanout: newer.fanout }, { log: "log-2" });
  expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  expect(service.gaps(SESSION)).toEqual(gaps);
  expect(service.moment().log.last).toBe(2n);
  service.growLog(5n);
  expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 2n, list_read: true });
  expect(service.moment().log.last).toBe(5n);
});

test("a list that ends by its age while it waits is absent only once the log has reached its number", async () => {
  const { service, program, pass } = bench();
  const { log } = service.moment();
  await program.signIn();
  service.restore({ log }, { log: "log-2" });
  service.growLog(2n);
  service.restore({ log }, { log: "log-2" });
  await pass(6 * HOUR);
  expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  await pass(66 * HOUR);
  expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  expect(await program.mail()).toEqual(TRY_AGAIN);
  expect(await program.list()).toEqual(TRY_AGAIN);
  service.growLog(2n);
  expect(await program.known()).toMatchObject({ list_seq: null, list_read: false });
  expect(await program.list()).toEqual(noList(null));
});
