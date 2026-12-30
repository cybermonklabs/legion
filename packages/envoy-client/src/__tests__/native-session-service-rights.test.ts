import { describe, expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  listAt,
  openLost,
  Program,
  rightsTo,
  SESSION,
} from "../../test/native/session-mail/bench";

const lacksOther = { projects: ["OTHER"], others: false };

function two() {
  const all = bench();
  return {
    ...all,
    wide: new Program(all.service, all.clock, "wide", rightsTo("ACME", "OTHER")),
    narrow: new Program(all.service, all.clock, "narrow"),
  };
}

async function cameBack() {
  const all = two();
  const first = await all.wide.signIn([A, B]);
  const { list: without } = await all.narrow.stored({ base: first });
  const { list } = await all.wide.stored({ base: without });
  return { ...all, first, without, list };
}

describe("came_by", () => {
  test("each list and `no_list` name the move by which the stay began, whoever writes the list", async () => {
    const { service, program } = bench();
    service.move(SESSION, 7n);
    expect(await program.list()).toEqual({ status: "no_list", came_by: 7n });
    const { log } = service.moment();
    const { list: base } = await program.stored({ whole: true, add: [A, B] });
    expect(base.came_by).toBe(7n);
    service.topic(A, { refused: "no_right" });
    await program.known();
    service.restore({ log }, { log: "log-2" });
    await program.known();
    const changed = await program.list({ base });
    expect(changed).toMatchObject({ status: "changed", list: { topics: [B], came_by: 7n } });
    await program.end(service.list(SESSION)?.list_id ?? "");
    expect(await program.list()).toEqual({ status: "no_list", came_by: 7n });
  });

  test("a list from before the newest move counts for nothing, and its number is no loss", async () => {
    const { service, clock, program, store } = bench();
    const base = await program.signIn();
    service.move(SESSION, 7n);
    expect(await program.known()).toMatchObject({ list_seq: null, list_write: null });
    expect(await program.mail()).toEqual({ code: "no_list" });
    expect(store(1)).toBeUndefined();
    const wide = new Program(service, clock, "wide", rightsTo("ACME", "OTHER"));
    expect(await wide.list({ base })).toEqual({ status: "no_list", came_by: 7n });
    expect(service.gaps(SESSION)).toEqual([]);
    const { list } = await wide.stored({ whole: true, base, add: [B] });
    expect(list).toMatchObject({ list_seq: 3n, topics: [B], came_by: 7n });
    expect(await wide.list()).not.toHaveProperty("lacks");
    expect(await program.list({ base: listAt(1, 0) })).toMatchObject({ gap: openLost(0) });
  });
});

describe("lacks", () => {
  test("`changed` and `no_list` name the caller's projects that the list lacks, and nobody else's", async () => {
    const { program, wide } = two();
    const { list_id } = await program.signIn();
    expect(await wide.list()).toMatchObject({ status: "changed", lacks: lacksOther });
    expect(await program.list()).not.toHaveProperty("lacks");
    await program.end(list_id);
    expect(await wide.list()).toEqual({ status: "no_list", lacks: lacksOther });
    expect(await program.list()).toEqual({ status: "no_list" });
  });

  test("a project that a list in between lacked is told to a base below that list and to none", async () => {
    const { wide, narrow, first, without } = await cameBack();
    expect(await wide.list({ base: first })).toMatchObject({ lacks: lacksOther });
    expect(await wide.list()).toMatchObject({ lacks: lacksOther });
    expect(await wide.list({ base: without })).not.toHaveProperty("lacks");
    expect(await narrow.list({ base: first })).not.toHaveProperty("lacks");
  });

  test("it outlives a further sign-in, a list that the service writes and an own end", async () => {
    const { service, wide, first, without, list } = await cameBack();
    const { list: again } = await wide.stored({ base: list });
    expect(await wide.list({ base: first })).toMatchObject({ lacks: lacksOther });
    expect(await wide.list({ base: without })).not.toHaveProperty("lacks");
    service.topic(A, { refused: "no_right" });
    expect(await wide.known()).toMatchObject({ list_seq: 5n });
    expect(await wide.list({ base: first })).toMatchObject({ lacks: lacksOther });
    await wide.end(again.list_id);
    expect(await wide.list({ base: first })).toEqual({ status: "no_list", lacks: lacksOther });
  });

  test("the loss of another project moves the number up to which all names are told", async () => {
    const { service, clock } = bench();
    const under = (...projects: string[]) =>
      new Program(service, clock, projects.join(), rightsTo(...projects));
    const all = under("ONE", "TWO");
    const { list: without } = await under("TWO").stored({ base: await all.signIn() });
    const { list } = await all.stored({ base: without });
    const { list: second } = await under("ONE").stored({ base: list });
    await all.stored({ base: second });
    const lacks = { projects: ["ONE", "TWO"], others: false };
    expect(await all.list({ base: list })).toMatchObject({ lacks });
    expect(await all.list({ base: second })).not.toHaveProperty("lacks");
  });

  test("a project that the rights lack again leaves the stored names", async () => {
    const { service, narrow, list } = await cameBack();
    const stored = () => service.moment().records.lists.get(SESSION)?.came_back;
    expect(stored()).toEqual({ after: 2n, ...lacksOther });
    await narrow.stored({ base: list });
    expect(stored()).toBeUndefined();
  });

  test("under another identity of the log only a base that counts as none hears of it", async () => {
    const { service, wide, first } = await cameBack();
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect(await wide.list()).toMatchObject({ status: "changed", lacks: lacksOther });
    expect(await wide.list({ base: first })).not.toHaveProperty("lacks");
  });

  test("a right that names no project counts as `others`, which stays once it came back", async () => {
    const { service, clock, narrow } = two();
    const full = new Program(service, clock, "full", { ...rightsTo(), scope: "all" });
    const lacks = { projects: [], others: true };
    const first = await full.signIn();
    const { list: without } = await narrow.stored({ base: first });
    expect(await full.list()).toMatchObject({ lacks });
    const { list } = await full.stored({ base: without });
    expect(await full.list({ base: first })).toMatchObject({ lacks });
    expect(await full.list({ base: without })).not.toHaveProperty("lacks");
    await narrow.stored({ base: list });
    expect(await narrow.list({ base: first })).toMatchObject({ lacks });
  });

  test("the stored names end at sixteen, and more are `others`", async () => {
    const { service, clock, program } = bench();
    const base = await program.signIn();
    const names = Array.from({ length: 17 }, (_, n) => `P${String.fromCharCode(65 + n)}`);
    const sixteen = new Program(service, clock, "16", rightsTo("ACME", ...names.slice(1)));
    const { list } = await sixteen.stored({ base });
    const lacks = { projects: names.slice(1), others: false };
    expect(await sixteen.list()).toMatchObject({ lacks });
    const more = new Program(service, clock, "17", rightsTo("ACME", ...names));
    await more.stored({ base: list });
    expect(await more.list()).toMatchObject({ lacks: { ...lacks, others: true } });
  });
});
