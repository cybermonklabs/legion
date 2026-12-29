import { expect, test } from "bun:test";
import { B, bench, SESSION, START } from "../../test/native/session-mail/bench";

test("a lost equal base brings its current recorded gap in changed", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const lost = { ...first, write: "f".repeat(32) };
  const answer = await program.list({ start: false, base: lost });
  expect(answer).toMatchObject({
    status: "changed",
    gap: { gap_id: expect.stringMatching(/^[a-f0-9]{32}$/), open_start: true },
  });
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
  expect(await program.page()).toMatchObject({
    gaps_full: true,
    gaps: full,
    through: new Map(),
    copies: [],
    given_again: [],
    more: false,
    retry_after_ms: 1_000,
  });
  await program.receipt({ gaps: full });
  expect(service.gaps(SESSION)).toHaveLength(1);
  expect((await program.page()).gaps_full).toBeUndefined();
});

test("a full record returns its gap-only page even without a list", async () => {
  const { service, program } = bench();
  for (let n = 0; n < 32; n += 1) service.noteGap(SESSION, { kind: "went_back" });
  expect(await program.page()).toMatchObject({
    gaps_full: true,
    gaps: service.gaps(SESSION),
    copies: [],
    through: new Map(),
  });
});
