import { expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  HOUR,
  Program,
  rightsTo,
  SESSION,
} from "../../test/native/session-mail/bench";

function programs() {
  const all = bench();
  return { ...all, wide: new Program(all.service, all.clock, "wide", rightsTo("ACME", "OTHER")) };
}

async function returned() {
  const all = programs();
  const first = await all.wide.signIn();
  const without = (await all.program.stored({ base: first })).list;
  const back = (await all.wide.stored({ base: without })).list;
  return { ...all, first, without, back };
}

const lacks = { projects: ["OTHER"], others: false };

test("changed and no_list name only missing rights the caller has", async () => {
  const { program, wide } = programs();
  const first = await program.signIn();
  expect(await wide.list()).toMatchObject({ status: "changed", lacks });
  expect(await program.list()).not.toHaveProperty("lacks");
  await program.end(first.list_id);
  expect(await wide.list()).toEqual({ status: "no_list", lacks });
  expect(await program.list()).toEqual({ status: "no_list" });
});

test("returned rights name an intervening loss only below its last list", async () => {
  const { program, wide, first, without } = await returned();
  expect(await wide.list({ base: first })).toMatchObject({ lacks });
  expect(await wide.list()).toMatchObject({ lacks });
  expect(await wide.list({ base: without })).not.toHaveProperty("lacks");
  expect(await program.list({ base: first })).not.toHaveProperty("lacks");
});

test("returned rights survive later starts, renewals, service changes and an own end", async () => {
  const { service, wide, first, back, pass } = await returned();
  const later = (await wide.stored({ base: back })).list;
  await pass(6 * HOUR);
  await wide.known();
  service.topic(A, { refused: "no_right" });
  await wide.known();
  expect(await wide.list({ base: first })).toMatchObject({ lacks });
  await wide.end(later.list_id);
  expect(await wide.list({ base: first })).toEqual({ status: "no_list", lacks });
});

test("another return moves the boundary for all returned projects", async () => {
  const { service, clock } = bench();
  const all = new Program(service, clock, "all", rightsTo("ONE", "TWO"));
  const one = new Program(service, clock, "one", rightsTo("ONE"));
  const two = new Program(service, clock, "two", rightsTo("TWO"));
  const first = await all.signIn();
  const withoutOne = (await two.stored({ base: first })).list;
  const back = (await all.stored({ base: withoutOne })).list;
  const withoutTwo = (await one.stored({ base: back })).list;
  await all.stored({ base: withoutTwo });
  expect(await all.list({ base: back })).toMatchObject({
    lacks: { projects: ["ONE", "TWO"], others: false },
  });
  expect(await all.list({ base: withoutTwo })).not.toHaveProperty("lacks");
});

test("rights lost again stop naming an earlier return", async () => {
  const { program, wide, first, back } = await returned();
  const narrow = (await program.stored({ base: back })).list;
  const again = (await wide.stored({ base: narrow })).list;
  expect(await wide.list({ base: narrow })).not.toHaveProperty("lacks");
  expect(await wide.list({ base: first })).toMatchObject({ lacks });
  expect(again.topics).toEqual([A]);
});

test("a new log identity resets the returned-right boundary", async () => {
  const { service, wide, first } = await returned();
  service.restore({ log: service.moment().log }, { log: "log-2" });
  expect(await wide.list()).toMatchObject({ status: "changed", lacks });
  expect(await wide.list({ base: first })).not.toHaveProperty("lacks");
});

test("unnamed returned rights remain others even after they are lost again", async () => {
  const { service, clock, program } = bench();
  const full = new Program(service, clock, "full", { ...rightsTo(), scope: "all" });
  const first = await full.signIn();
  const narrow = (await program.stored({ base: first })).list;
  expect(await full.list()).toMatchObject({ lacks: { projects: [], others: true } });
  const back = (await full.stored({ base: narrow })).list;
  expect(await full.list({ base: first })).toMatchObject({ lacks: { projects: [], others: true } });
  expect(await full.list({ base: narrow })).not.toHaveProperty("lacks");
  await program.stored({ base: back });
  expect(await program.list({ base: first })).toMatchObject({
    lacks: { projects: [], others: true },
  });
});

test("sixteen returned projects fit and additional ones are others", async () => {
  const { service, clock, program } = bench();
  const first = await program.signIn();
  const names = Array.from({ length: 17 }, (_, n) => `P${String.fromCharCode(65 + n)}`);
  const sixteen = new Program(service, clock, "sixteen", rightsTo("ACME", ...names.slice(1)));
  const next = (await sixteen.stored({ base: first })).list;
  expect(await sixteen.list()).toMatchObject({
    lacks: { projects: names.slice(1), others: false },
  });
  const more = new Program(service, clock, "more", rightsTo("ACME", ...names));
  await more.stored({ base: next });
  expect(await more.list()).toMatchObject({ lacks: { projects: names.slice(1), others: true } });
});

test("a session that never moved has no stay marker", async () => {
  const { program } = bench();
  expect(await program.list()).not.toHaveProperty("came_by");
  expect(await program.signIn()).not.toHaveProperty("came_by");
});

test("a moved stay is named in no_list and every later list", async () => {
  const { service, program, pass } = bench();
  service.move(SESSION, 7n);
  expect(await program.list()).toEqual({ status: "no_list", came_by: 7n });
  const first = (await program.stored({ whole: true, add: [A, B] })).list;
  expect(first.came_by).toBe(7n);
  await pass(6 * HOUR);
  await program.known();
  service.topic(A, { refused: "no_right" });
  await program.known();
  service.restore({ log: service.moment().log }, { log: "log-2" });
  await program.known();
  expect(await program.list({ base: first })).toMatchObject({ list: { came_by: 7n, topics: [B] } });
  await program.end(first.list_id);
  expect(await program.list()).toEqual({ status: "no_list", came_by: 7n });
});

test("a list from an earlier stay is not the list of the new one", async () => {
  const { service, program, store } = bench();
  const first = await program.signIn();
  service.move(SESSION, 7n);
  expect(await program.known()).toMatchObject({ list_seq: null, list_write: null });
  expect(await program.mail()).toEqual({ code: "no_list" });
  expect(store(1)).toBeUndefined();
  expect(await program.list({ base: first })).toEqual({ status: "no_list", came_by: 7n });
  expect(service.gaps(SESSION)).toEqual([]);
  expect((await program.stored({ whole: true, base: first, add: [B] })).list).toMatchObject({
    came_by: 7n,
    topics: [B],
  });
});
