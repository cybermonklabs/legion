import { describe, expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  HOUR,
  noList,
  openLost,
  Program,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

/** @internal A session whose mailboxes were lost `losses` times, each loss told in a gap of its own mailbox. */
async function afterLosses(losses: number, before = 0) {
  const all = bench();
  await all.program.signIn();
  for (let noted = 0; noted < before; noted += 1) all.service.noteGap(SESSION);
  const { mailboxes } = all.service.moment();
  const lose = (number: number) =>
    all.service.restore({ mailboxes }, { mailboxes: `mailbox-${number}` });
  for (let number = 2; number < losses + 2; number += 1) {
    lose(number);
    expect(await all.program.known()).toMatchObject({ gaps: true });
  }
  expect(all.service.gaps(SESSION)).toHaveLength(32);
  return { ...all, lose, full: all.service.gaps(SESSION) };
}

describe("a record that holds 32 gaps", () => {
  test("takes no 33rd that can join no other: the calls that need it wait, and nothing is written", async () => {
    const { service, program, lose, full } = await afterLosses(32);
    expect(new Set(full.map(({ mailbox_id }) => mailbox_id)).size).toBe(32);
    lose(34);
    expect(await program.beat()).toMatchObject({
      presence: "stands",
      mail: { state: "unknown", retry_after_ms: 1_000, gaps_full: true },
    });
    expect(await program.list()).toEqual({ ...TRY_AGAIN, gaps_full: true });
    expect(await program.page()).toEqual(
      expect.objectContaining({
        gaps_full: true,
        gaps: full,
        copies: [],
        through: new Map(),
        retry_after_ms: 5_000,
      })
    );
    expect(service.gaps(SESSION)).toEqual(full);
  });

  test("has room again once a receipt ends one, and that receipt notes the new loss", async () => {
    const { service, program, lose, full } = await afterLosses(32);
    lose(34);
    const [first, ...rest] = full;
    if (first === undefined) throw new Error("no gap to end");
    expect(await program.receipt({ mailbox_id: "mailbox-33", gaps: [first] })).toEqual({
      code: "other_mailbox",
      mailbox_id: "mailbox-34",
    });
    expect(service.gaps(SESSION)).toEqual(full);
    await program.receipt({ mailbox_id: "mailbox-34", gaps: [first] });
    const gaps = service.gaps(SESSION);
    expect(gaps.slice(0, -1)).toEqual(rest);
    expect(gaps.at(-1)).toMatchObject({ mailbox_id: "mailbox-34" });
    expect(await program.known()).toMatchObject({ mailbox_id: "mailbox-34", gaps: true });
  });

  test("joins a further loss of a mailbox that has one already", async () => {
    const { service, program, store, full } = await afterLosses(32);
    store(1);
    service.loseCopy(SESSION, 1n);
    await program.known();
    const gaps = service.gaps(SESSION);
    expect(gaps.slice(0, -1)).toEqual(full.slice(0, -1));
    expect(gaps.at(-1)).toMatchObject({ mailbox_id: "mailbox-33", last_lost: 1n });
  });

  test("joins two of an older mailbox where the new one has none", async () => {
    const { service, program, lose, full } = await afterLosses(30, 2);
    lose(34);
    await program.known();
    const gaps = service.gaps(SESSION);
    expect(gaps.filter(({ mailbox_id }) => mailbox_id === "mailbox-1")).toHaveLength(1);
    expect(gaps.filter(({ mailbox_id }) => mailbox_id === "mailbox-34")).toHaveLength(1);
    expect(gaps).toHaveLength(full.length);
  });

  test("lets a start whose number is far too high wait, since it has to note a loss", async () => {
    const { service, program } = bench();
    await program.signIn();
    for (let noted = 0; noted < 32; noted += 1) service.noteGap(SESSION, { kind: "went_back" });
    const base = { log_id: "log-1", list_seq: 1_000_002n, write: "f".repeat(32) };
    expect(await program.list({ base })).toEqual({ ...TRY_AGAIN, gaps_full: true });
    expect(service.gaps(SESSION).every(({ kind }) => kind === "went_back")).toBe(true);
  });
});

test("a copy that a receipt confirms as handled is no loss, though it is gone by then", async () => {
  const { service, program, store } = bench();
  await program.signIn();
  store(1);
  const { through } = await program.page();
  service.loseCopy(SESSION, 1n);
  expect(await program.receipt({ place: through.get(SESSION) })).toMatchObject({ seq: 1n });
  expect(service.gaps(SESSION)).toEqual([]);
  expect(await program.known()).toMatchObject({ gaps: false });
});

test("a loss that a receipt finds takes no name of a gap that the receipt ends", async () => {
  const { service, program, store } = bench();
  await program.signIn();
  store(1);
  service.loseCopy(SESSION, 1n);
  const { gaps } = await program.page();
  expect(gaps).toEqual([openLost(0, 1)]);
  service.findCopy(SESSION, 1n);
  await program.page();
  service.loseCopy(SESSION, 1n);
  await program.receipt({ gaps });
  const [again, ...others] = service.gaps(SESSION);
  expect(others).toEqual([]);
  expect(again).toMatchObject({ last_lost: 1n });
  expect(again?.gap_id).not.toBe(gaps[0]?.gap_id);
});

test("a lost list that joins an open gap takes no name of one that the same receipt ends", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const { log, records } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.holdFanout(true);
  const [ended, open] = [-1, 10].map((ms) =>
    service.noteGap(SESSION, { since: 1_800_000_000_000 + ms - 72 * HOUR, open_start: true })
  );
  if (ended === undefined || open === undefined) throw new Error("no gaps");
  const { sessions } = service.moment().records;
  service.restore({ log, records: { ...records, sessions } });
  await program.receipt({ gaps: [ended] });
  const gaps = service.gaps(SESSION);
  expect(gaps).toEqual([openLost(0)]);
  expect(gaps[0]?.gap_id).not.toBe(ended.gap_id);
  expect(gaps[0]?.gap_id).not.toBe(open.gap_id);
  await program.receipt({ gaps: [ended] });
  expect(service.gaps(SESSION)).toEqual(gaps);
});

test.each([
  [
    "whose gap cannot be noted",
    {
      start: false,
      base: { log_id: "log-1", list_seq: 1n, write: "1".padStart(32, "0") },
      add: [B],
    },
  ],
  [
    "whose start is far too high",
    { base: { log_id: "log-1", list_seq: 2_000_000n, write: "f".repeat(32) } },
  ],
] as const)(
  "a list %s stores nothing, the time of the last writing and its presence included",
  async (_name, change) => {
    const { service, program, pass } = bench();
    service.topic(B, { later: 30_000 });
    await program.list();
    await program.stored({ whole: true, add: [A, B] });
    await program.receipt({ gaps: service.gaps(SESSION) });
    await pass(30_000);
    service.topic(B);
    service.settings.canNoteGaps = false;
    const before = [service.moment(), service.presences(SESSION)];
    expect(await program.list(change)).toEqual(TRY_AGAIN);
    expect([service.moment(), service.presences(SESSION)]).toEqual(before);
    service.settings.canNoteGaps = true;
    await pass(72 * HOUR - 20_000);
    expect(await program.known()).toMatchObject({ list_seq: null, gaps: true });
  }
);

test("a first list whose gap cannot be noted leaves no record of the session", async () => {
  const { service, program } = bench();
  service.settings.canNoteGaps = false;
  const before = service.moment();
  expect(await program.list({ whole: true, add: [A] })).toEqual(TRY_AGAIN);
  expect(service.moment()).toEqual(before);
});

test("a start that stores no list leaves no presence, and needs none that can be written", async () => {
  const { service, clock, program } = bench();
  service.settings.canWritePresence = false;
  expect(await program.list()).toEqual(noList(null));
  expect(await program.list({ whole: true, add: [A] })).toEqual(TRY_AGAIN);
  expect([service.presences(SESSION), service.gaps(SESSION)]).toEqual([{}, []]);
  service.settings.canWritePresence = true;
  const { list } = await program.stored({ whole: true, add: [A] });
  const other = new Program(service, clock, "program-2");
  expect(await other.list()).toEqual(expect.objectContaining({ status: "changed", list }));
  expect(Object.keys(service.presences(SESSION))).toEqual(["program-1"]);
});

test("a start leaves its presence once its list is stored, and a change that the short log refuses renews nothing", async () => {
  const { service, program, clock, pass } = bench();
  const base = await program.signIn();
  expect(service.presences(SESSION)).toMatchObject({ "program-1": { at: clock.now() } });
  const { log } = service.moment();
  service.growLog(5n);
  service.restore({ log });
  await pass(HOUR);
  const before = [service.moment(), service.presences(SESSION)];
  expect(await program.list({ base, add: [B] })).toEqual(TRY_AGAIN);
  expect([service.moment(), service.presences(SESSION)]).toEqual(before);
});
