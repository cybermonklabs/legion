import { expect, test } from "bun:test";
import { A, B, bench, HOUR, SESSION, START } from "../../test/native/session-mail/bench";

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
