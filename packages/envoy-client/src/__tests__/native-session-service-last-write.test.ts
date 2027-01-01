import { describe, expect, test } from "bun:test";
import { decodeSessionListAnswer } from "@legion/contracts/envoy-native";
import { A, B, bench, C, HOUR, Program, SESSION } from "../../test/native/session-mail/bench";

function pair() {
  const { clock, ...rest } = bench();
  return { ...rest, other: new Program(rest.service, clock, "program-2") };
}

const entry = (service: ReturnType<typeof bench>["service"]) =>
  service.moment().log.lists.get(SESSION);

describe("what `no_list` names in `last_write`", () => {
  test("null where the session has no entry, also once its list has ended by its age", async () => {
    const { program, pass } = bench();
    expect(await program.list()).toEqual({ status: "no_list", last_write: null });
    await program.signIn();
    await pass(72 * HOUR);
    expect(await program.list()).toEqual({ status: "no_list", last_write: null });
  });

  test("an own end has a name of its own", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    await program.end(first.list_id);
    const end = entry(service)?.list.write;
    expect(end).not.toBe(first.write);
    expect(await program.list()).toEqual({ status: "no_list", last_write: end ?? null });
  });

  test("a renewed list and one that went back into the log keep the name of the first writing", async () => {
    const { service, program, pass } = bench();
    const older = await program.signIn();
    const before = service.moment();
    const newer = (await program.stored({ base: older, add: [B] })).list;
    service.restore({ log: before.log, records: before.records }, { log: "log-2" });
    await pass(6 * HOUR);
    await program.known();
    expect(await program.list({ base: { ...newer, log_id: "log-2" } })).toEqual({
      status: "no_list",
      last_write: older.write,
    });
  });

  test("a list from an earlier stay is still the last entry", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    service.move(SESSION, 7n);
    expect(await program.list({ base: first })).toEqual({
      status: "no_list",
      last_write: first.write,
      came_by: 7n,
    });
  });
});

describe("a whole list goes in only on the `no_list` that it answers", () => {
  test("one that was held up undoes no end that came after it", async () => {
    const { service, program, other } = pair();
    await program.list();
    const late = program.listBody({ whole: true, add: [A] });
    await other.list();
    const { list } = await other.stored({ whole: true, add: [B] });
    await other.end(list.list_id);
    const end = entry(service)?.list.write;
    expect(decodeSessionListAnswer(await program.ask("list", late))).toMatchObject({
      result: { status: "no_list", last_write: end },
    });
    expect(entry(service)).toMatchObject({ ended: true, list: { write: end } });
    await program.list();
    expect((await program.stored({ whole: true, add: [A] })).list.topics).toEqual([A]);
  });

  test("one that another program's list has overtaken hears `changed`", async () => {
    const { program, other } = pair();
    await program.list();
    await other.list();
    const { list } = await other.stored({ whole: true, add: [B] });
    expect(await program.list({ whole: true, add: [A] })).toMatchObject({
      status: "changed",
      list,
    });
  });

  test("a renewal in between costs no second try", async () => {
    const { service, program, pass } = bench();
    const older = await program.signIn();
    const before = service.moment();
    const newer = (await program.stored({ base: older, add: [B] })).list;
    service.restore({ log: before.log, records: before.records });
    service.growLog(2n);
    expect(await program.list({ base: newer })).toMatchObject({ last_write: older.write });
    await pass(6 * HOUR);
    await program.known();
    expect(entry(service)?.log_seq).toBeGreaterThan(older.list_seq);
    expect((await program.stored({ whole: true, base: newer, add: [C] })).list.topics).toEqual([C]);
  });

  test("one from an earlier stay is not taken, also where no entry ever stood", async () => {
    const { service, program } = bench();
    service.move(SESSION, 7n);
    await program.list();
    const late = program.listBody({ whole: true, add: [A] });
    service.move(SESSION, 9n);
    expect(decodeSessionListAnswer(await program.ask("list", late))).toMatchObject({
      result: { status: "no_list", last_write: null, came_by: 9n },
    });
    expect(entry(service)).toBeUndefined();
    await program.list();
    expect((await program.stored({ whole: true, add: [A] })).list.came_by).toBe(9n);
  });

  test("one that is not taken notes no gap", async () => {
    const { service, program } = bench();
    await program.list();
    await program.list({ whole: true, last_write: "f".repeat(32), add: [A] });
    expect(service.gaps(SESSION)).toEqual([]);
    expect(entry(service)).toBeUndefined();
  });

  test.each(["last_write", "came_by"])("without %p it is a bad request", async (field) => {
    const { service, program } = bench();
    await program.list();
    const body = program.listBody({ whole: true, add: [A] }).replace(`"${field}":null,`, "");
    expect(body).not.toContain(field);
    expect(decodeSessionListAnswer(await program.ask("list", body))).toMatchObject({
      refusal: { code: "bad_request" },
    });
    expect(entry(service)).toBeUndefined();
  });
});
