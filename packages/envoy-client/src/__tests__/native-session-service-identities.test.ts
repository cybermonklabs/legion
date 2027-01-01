import { expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  HOUR,
  openLost,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

const hex = /^[0-9a-f]{32}$/;

test("the heartbeat names the stored list by its write and a renewal keeps that name", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  expect(first.write).toMatch(hex);
  expect(await program.known()).toMatchObject({
    list_seq: first.list_seq,
    list_write: first.write,
  });
  const { log, records } = service.moment();
  const newer = (await program.stored({ start: false, base: first, add: [B] })).list;
  expect(newer.write).not.toBe(first.write);
  service.restore({ log, records });
  await program.list({ start: false, base: newer });
  service.growLog(newer.list_seq);
  await pass(60_000);
  const beat = await program.known();
  expect(beat.list_seq).toBe(first.list_seq);
  expect(beat.list_write).toBe(first.write);
});

test("another write at an equal base number changes the answer without applying the change", async () => {
  const { program } = bench();
  const first = await program.signIn();
  const answer = await program.list({
    start: false,
    base: { ...first, write: "f".repeat(32) },
    remove: [A],
  });
  expect(answer).toEqual(expect.objectContaining({ status: "changed", list: first }));
});

test("another write at the number in force is a loss, also once the log has let that number go by its age", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  await pass(6 * HOUR);
  await program.page();
  await pass(66 * HOUR);
  const answer = await program.list({ start: false, base: { ...first, write: "c".repeat(32) } });
  const [gap] = service.gaps(SESSION);
  expect(gap).toMatchObject({ kind: "lost", open_start: true });
  expect(answer).toEqual(expect.objectContaining({ status: "changed", list: first, gap }));
});

test("a retained lower base proves its loss by write even after newer lists were stored", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const second = (await program.stored({ start: false, base: first, add: [B] })).list;
  const answer = await program.list({ start: false, base: { ...first, write: "e".repeat(32) } });
  expect(answer).toEqual(expect.objectContaining({ status: "changed", list: second }));
  expect(service.gaps(SESSION)).toHaveLength(1);
});

test("gaps with equal descriptions keep distinct ids and receipts end only the named id", async () => {
  const { service, program } = bench();
  await program.signIn();
  const one = service.noteGap(SESSION);
  const two = service.noteGap(SESSION);
  expect(one.gap_id).toMatch(hex);
  expect(two.gap_id).toMatch(hex);
  expect(two.gap_id).not.toBe(one.gap_id);
  expect(two.since).toBe(one.since);
  await program.receipt({ gaps: [one] });
  expect((await program.page()).gaps).toEqual([two]);
});

test("a joined gap keeps the earliest time and an old receipt ends neither loss", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const old = service.noteGap(SESSION, { since: 1_799_999_990_000 });
  await program.list({ start: false, base: { ...first, write: "d".repeat(32) } });
  const [joined] = service.gaps(SESSION);
  expect(joined?.gap_id).not.toBe(old.gap_id);
  expect(joined?.since).toBeLessThanOrEqual(old.since);
  await program.receipt({ gaps: [old] });
  expect((await program.page()).gaps).toEqual([joined]);
});

test("a surviving lower base adds no gap and an unreadable one waits without changing the list", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const next = (await program.stored({ start: false, base: first, add: [B] })).list;
  expect(await program.list({ start: false, base: first })).toEqual(
    expect.objectContaining({ status: "changed", list: next })
  );
  expect(service.gaps(SESSION)).toEqual([]);
  service.settings.unreadableLog = [first.list_seq];
  expect(await program.list({ start: false, base: first })).toEqual({
    code: "unavailable",
    retry_after_ms: 1_000,
  });
  expect(service.list(SESSION)).toEqual(next);
});

test("a base at whose number the log has nothing waits ten minutes from the first empty look, and then it is lost", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  const { list } = await program.stored({ start: false, base: first, add: [B] });
  service.settings.holesInLog = [first.list_seq];
  expect(await program.list({ start: false, base: first })).toEqual(TRY_AGAIN);
  await pass(599_999);
  expect(await program.list({ start: false, base: first })).toEqual(TRY_AGAIN);
  expect(service.gaps(SESSION)).toEqual([]);
  await pass(1);
  expect(await program.list({ start: false, base: first })).toEqual(
    expect.objectContaining({ status: "changed", list, gap: openLost(600_000) })
  );
});

test("a look that finds the list ends the count of empty ones, and a look without an answer counts for nothing", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  const { list } = await program.stored({ start: false, base: first, add: [B] });
  const look = (settings: Partial<typeof service.settings>) => {
    Object.assign(service.settings, { holesInLog: [], unreadableLog: [], ...settings });
    return program.list({ start: false, base: first });
  };
  const holesInLog = [first.list_seq];
  expect(await look({ unreadableLog: holesInLog })).toEqual(TRY_AGAIN);
  await pass(600_000);
  expect(await look({ holesInLog })).toEqual(TRY_AGAIN);
  await pass(300_000);
  expect(await look({})).toEqual(expect.objectContaining({ status: "changed", list }));
  await pass(300_000);
  expect(await look({ holesInLog })).toEqual(TRY_AGAIN);
  await pass(300_000);
  expect(await look({ unreadableLog: holesInLog })).toEqual(TRY_AGAIN);
  expect(service.gaps(SESSION)).toEqual([]);
  await pass(300_000);
  expect(await look({ holesInLog })).toEqual(
    expect.objectContaining({ status: "changed", gap: openLost(1_800_000) })
  );
});

test("a pre-recovery base that the log kept counts before a whole-list recovery mark", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const kept = service.moment();
  service.restore({ log: kept.log, records: kept.records }, { log: "log-2", records: "records-2" });
  expect(await program.list({ start: false, base: first, add: [B] })).toMatchObject({
    status: "stored",
    list: { log_id: "log-2", topics: [A, B] },
  });
});

test("the previous log identity's recovery boundary proves a base without reading its entry", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  service.restore({ log: service.moment().log }, { log: "log-2" });
  service.settings.unreadableLog = [first.list_seq];
  expect(await program.list({ start: false, base: first, add: [B] })).toMatchObject({
    status: "stored",
    list: { log_id: "log-2", topics: [A, B] },
  });
});

test("a loss below the first retained log number cannot be proved", async () => {
  const { program, pass } = bench();
  const first = await program.signIn();
  await program.stored({ start: false, base: first, add: [B] });
  for (let hour = 0; hour < 73; hour += 1) {
    await pass(3_600_000);
    await program.beat();
  }
  expect(
    await program.list({ start: false, base: { ...first, write: "c".repeat(32) } })
  ).toMatchObject({
    status: "changed",
  });
  expect((await program.page()).gaps).toEqual([]);
});
