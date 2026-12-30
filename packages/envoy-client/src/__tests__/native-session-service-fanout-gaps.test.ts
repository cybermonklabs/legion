import { expect, test } from "bun:test";
import { A, B, bench, C, HOUR, SESSION, START } from "../../test/native/session-mail/bench";
import type { Moment } from "../../test/native/session-mail/types";

for (const reason of ["row_lost", "a_new_reason", "subagent_mail_before_list"]) {
  test(`a fan-out gap with reason ${reason} preserves its time and uncertainty`, async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    await pass(5_000);
    service.storeGap(SESSION, { reason });
    const [gap] = (await program.page()).gaps;
    expect(gap).toMatchObject({ since: START + 5_000 });
    expect(gap?.open_start).toBe(reason === "subagent_mail_before_list" ? undefined : true);
  });
}

test("a new fan-out bucket has one service gap and no fan-out gap", async () => {
  const { service, program, store, pass } = bench();
  const base = await program.signIn();
  const first = service.moment();
  await program.stored({ start: false, base, add: [B] });
  await pass(1_000);
  service.restore({ fanout: first.fanout }, { fanout: "fanout-2" });
  expect((await program.known()).gaps).toBe(true);
  store(1);
  const { gaps, copies } = await program.page();
  expect(gaps).toHaveLength(1);
  expect(gaps[0]).toMatchObject({ since: START + 1_000 - 72 * HOUR, open_start: true });
  expect(copies).toHaveLength(1);
  expect(
    service
      .moment()
      .mailboxes.entries.get(SESSION)
      ?.map(({ type }) => type)
  ).toEqual(["copy"]);
});

test("a new bucket cannot reuse a saved row whose list the log has lost", async () => {
  const { service, program, store } = bench();
  const empty = service.moment();
  await program.signIn();
  const listed = service.moment();
  service.restore(
    { log: empty.log, records: empty.records, fanout: empty.fanout },
    { records: "records-2" }
  );
  service.restore(
    { records: listed.records, mailboxes: listed.mailboxes, fanout: listed.fanout },
    { records: "records-3", mailboxes: "mailbox-2", fanout: "fanout-2" }
  );
  expect(await program.mail()).toEqual({ code: "unavailable", retry_after_ms: 1_000 });
  expect(store(1)).toBeUndefined();
  expect(store(2)).toBeUndefined();
});

for (const began of [
  undefined,
  { log_id: "other-log", log_seq: 999n },
  { log_id: "log-1", log_seq: 1n },
  { log_id: "log-1", log_seq: 2n },
]) {
  const lost = began === undefined || began.log_id !== "log-1" || began.log_seq <= 1n;
  test(`a missing row ${lost ? "has" : "has no"} loss when its preceding entry ${began === undefined ? "has no bucket start" : `meets ${began.log_id}/${began.log_seq}`}`, async () => {
    const { service, program, store } = bench();
    const base = await program.signIn([A]);
    const moment = service.moment();
    service.restore({ fanout: { ...moment.fanout, began, rows: new Map() } });
    const next = await program.stored({ start: false, base, add: [B] });
    store(1);
    const page = await program.page();
    expect(page.gaps).toHaveLength(lost ? 1 : 0);
    expect(page.copies).toMatchObject([{ list_seq: next.list.list_seq }]);
    expect(service.moment().fanout.began).toEqual(began);
  });
}

const written = ({ mailboxes }: Moment) =>
  (mailboxes.entries.get(SESSION) ?? []).map((entry) =>
    entry.type === "gap" ? entry.reason : entry.type
  );

test("a new identity of the records tells the loss of the list that fan-out had read, and later losses are fan-out's again", async () => {
  const { service, program, store } = bench();
  const first = await program.signIn();
  const { log, records } = service.moment();
  await program.stored({ start: false, base: first, add: [B] });
  service.restore({ log, records }, { records: "records-2" });
  service.growLog(2n);
  const base = (await program.stored({ start: false, base: first, add: [C] })).list;
  store(1);
  expect(written(service.moment())).toEqual(["copy"]);
  const back = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log: back.log, records: back.records });
  service.growLog(5n);
  await program.stored({ start: false, base, remove: [C] });
  store(2);
  expect(written(service.moment())).toEqual(["copy", "list_lost", "copy"]);
});

test("a list that both stores lost while it was young stays a lost one for fan-out, however late the next one comes", async () => {
  const { service, program, store, pass } = bench();
  const { log, records } = service.moment();
  await program.signIn();
  await pass(10 * HOUR);
  service.restore({ log, records });
  service.growLog(1n);
  await pass(65 * HOUR);
  await program.list();
  await program.stored({ whole: true, add: [A] });
  store(1);
  expect(written(service.moment())).toEqual(["list_lost", "copy"]);
});

test.each([
  { ms: 71 * HOUR, wants: ["copy"] },
  { ms: 71 * HOUR - 1, wants: ["list_lost", "copy"] },
])(
  "a list that the next one followed after $ms ms has ended by its age or was lost",
  async ({ ms, wants }) => {
    const { service, program, store, pass } = bench();
    const { log, records } = service.moment();
    await program.signIn();
    service.restore({ log, records });
    service.growLog(1n);
    service.holdFanout(true);
    await pass(ms);
    await program.list();
    await program.stored({ whole: true, add: [A] });
    await pass(72 * HOUR - ms);
    service.holdFanout(false);
    store(1);
    expect(written(service.moment())).toEqual([...wants]);
  }
);

/** @internal Fan-out has a new bucket without a row for the session, since the log lacked its list then. */
async function withoutRow(mails: number) {
  const all = bench();
  const { log } = all.service.moment();
  await all.program.signIn();
  for (let n = 1; n <= mails; n += 1) all.store(n);
  all.service.restore({ log, fanout: all.service.moment().fanout }, { fanout: "fanout-2" });
  return { ...all, log };
}

for (const mails of [0, 1])
  test(`a list that goes back into a log of a new identity finds its row lost ${mails === 0 ? "though the mailbox is empty" : "beside a copy"}`, async () => {
    const { service, program, pass, log } = await withoutRow(mails);
    service.restore({ log }, { log: "log-2" });
    await pass(1_000);
    expect(await program.known()).toMatchObject({ list_read: true });
    const entries = service.moment().mailboxes.entries.get(SESSION) ?? [];
    expect(entries.slice(mails)).toMatchObject([
      { reason: "row_lost", since: START + 1_000 - 72 * HOUR },
    ]);
  });

test("a list that goes back under the bucket's own log finds no row there before", async () => {
  const { service, program } = await withoutRow(1);
  service.growLog(2n);
  expect(await program.known()).toMatchObject({ list_read: true });
  expect(written(service.moment())).toEqual(["copy"]);
});

test("a new session has lost no row in a log of a new identity", async () => {
  const { service, program, store } = bench();
  const { log, fanout } = service.moment();
  service.restore({ log, fanout }, { fanout: "fanout-2" });
  service.restore({ log }, { log: "log-2" });
  await program.signIn();
  store(1);
  expect(written(service.moment())).toEqual(["copy"]);
});
