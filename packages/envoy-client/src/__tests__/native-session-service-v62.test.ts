import { expect, test } from "bun:test";
import { B, bench, C, lost, openLost, SESSION, START } from "../../test/native/session-mail/bench";

test("a lost equal base brings its current recorded gap in changed", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const lost = { ...first, write: "f".repeat(32) };
  const answer = await program.list({ start: false, base: lost });
  expect(answer).toEqual(
    expect.objectContaining({
      status: "changed",
      gap: expect.objectContaining({
        gap_id: expect.stringMatching(/^[a-f0-9]{32}$/),
        open_start: true,
      }),
    })
  );
  if (!("gap" in answer) || answer.gap === undefined)
    throw new Error("changed omitted the lost-base gap");
  expect(service.gaps(SESSION)).toEqual([answer.gap]);
  const again = await program.list({ start: false, base: lost });
  expect(again).toHaveProperty("gap");
  if (!("gap" in again)) throw new Error("changed omitted a repeated lost-base gap");
  expect(again.gap?.gap_id).not.toBe(answer.gap.gap_id);
});

test("the list that ends whole_wanted reports what could be missed since its first gap", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  const older = service.moment();
  const lost = (await program.stored({ start: false, base: first, add: [B] })).list;
  service.restore({ log: older.log, records: older.records });
  expect(await program.list({ base: lost })).toMatchObject({ status: "no_list" });
  const before = service.gaps(SESSION)[0];
  await program.receipt({ gaps: service.gaps(SESSION) });
  service.growLog(lost.list_seq);
  await pass(5_000);
  const answer = await program.stored({ start: false, base: first, add: [B] });
  expect(answer.gap).toMatchObject({ since: START });
  expect(answer.gap?.open_start).toBeUndefined();
  expect(answer.gap?.gap_id).not.toBe(before?.gap_id);
  expect(answer.gap).toBeDefined();
});

test("a full record exposes its gaps while the next identity cannot be recorded", async () => {
  const { service, program } = bench();
  await program.signIn();
  for (let n = 0; n < 32; n += 1) service.noteGap(SESSION, { kind: "went_back" });
  const full = service.gaps(SESSION);
  service.restore({ records: service.moment().records }, { records: "records-2" });
  expect(await program.list()).toEqual({
    code: "unavailable",
    retry_after_ms: 1_000,
    gaps_full: true,
  });
  expect((await program.beat()).mail).toEqual({
    state: "unknown",
    retry_after_ms: 1_000,
    gaps_full: true,
  });
  expect(await program.page()).toEqual(
    expect.objectContaining({
      gaps_full: true,
      gaps: full,
      through: new Map(),
      copies: [],
      given_again: [],
      more: false,
      retry_after_ms: 1_000,
    })
  );
  await program.receipt({ gaps: full });
  expect(service.gaps(SESSION)).toHaveLength(1);
  expect((await program.page()).gaps_full).toBeUndefined();
});

test("a full record returns its gap-only page even without a list", async () => {
  const { service, program } = bench();
  for (let n = 0; n < 32; n += 1) service.noteGap(SESSION, { kind: "went_back" });
  expect(await program.page()).toEqual(
    expect.objectContaining({
      gaps_full: true,
      gaps: service.gaps(SESSION),
      copies: [],
      through: new Map(),
    })
  );
});

test("a base that a log of a new identity still holds is no loss while the records alone have the newer list", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const base = (await program.stored({ start: false, base: first, add: [B] })).list;
  const { log } = service.moment();
  const newest = (await program.stored({ start: false, base, add: [C] })).list;
  service.restore({ log }, { log: "log-2" });
  const answer = await program.list({ start: false, base });
  expect(answer).toMatchObject({ status: "changed", list: { write: newest.write } });
  expect(answer).not.toHaveProperty("gap");
  expect(service.gaps(SESSION)).toEqual([lost(0)]);
  expect(service.moment().records.sessions.get(SESSION)?.whole_wanted).toBeUndefined();
});

test("a base that names the list in force is no loss, though a log of a new identity lacks it", async () => {
  const { service, program } = bench();
  const { log: empty } = service.moment();
  const base = await program.signIn();
  service.restore({ log: empty });
  service.growLog(3n);
  service.restore({ log: service.moment().log }, { log: "log-2" });
  const answer = await program.list({ start: false, base });
  expect(answer).toMatchObject({ status: "changed", list: { write: base.write, list_seq: 4n } });
  expect(answer).not.toHaveProperty("gap");
  expect(service.gaps(SESSION)).toEqual([lost(0)]);
  expect(service.moment().records.sessions.get(SESSION)?.whole_wanted).toBeUndefined();
});

test("a base that the log still has is no loss beside a newer list whose number is of the former identity", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const { log, records } = service.moment();
  const newest = (await program.stored({ start: false, base: first, add: [B] })).list;
  const { records: later } = service.moment();
  service.restore({ log, records }, { log: "log-2" });
  const base = service.list(SESSION);
  if (base === undefined) throw new Error("no list");
  expect(base).toMatchObject({ log_id: "log-2", write: first.write });
  service.restore({ records: later });
  const answer = await program.list({ start: false, base });
  expect(answer).toMatchObject({ status: "changed", list: { write: newest.write } });
  expect(answer).not.toHaveProperty("gap");
  expect(service.gaps(SESSION)).toEqual([lost(0)]);
  expect(service.moment().records.sessions.get(SESSION)?.whole_wanted).toBeUndefined();
});

test("a base that counts under a new identity is lost where the log has something else at its number", async () => {
  const { service, program } = bench();
  const { log, records, fanout } = service.moment();
  const base = await program.signIn();
  service.restore({ log, records, fanout });
  service.growLog(1n);
  const other = await program.signIn();
  await program.receipt({ gaps: service.gaps(SESSION) });
  service.restore({ log: service.moment().log }, { log: "log-2" });
  expect(await program.list({ start: false, base })).toMatchObject({
    status: "changed",
    list: { write: other.write },
    gap: openLost(0),
  });
});

test("a base above the first number of a renewed list is lost in both stores, though the renewal stands higher", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  const { log, records } = service.moment();
  const { list: base } = await program.stored({ start: false, base: first, add: [B] });
  service.restore({ log, records });
  expect(await program.list({ start: false, base })).toEqual({ status: "no_list" });
  service.growLog(5n);
  await pass(60_000);
  expect(await program.known()).toMatchObject({ list_seq: first.list_seq });
  expect(service.moment().log.last).toBeGreaterThan(5n);
  const later = { ...first, list_seq: 4n, write: "f".repeat(32) };
  expect(await program.list({ start: false, base: later })).toEqual({ status: "no_list" });
  expect(service.moment().records.sessions.get(SESSION)?.whole_wanted).toMatchObject({ above: 4n });
});
