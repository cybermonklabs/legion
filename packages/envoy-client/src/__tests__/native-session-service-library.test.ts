import { expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import { LibraryProgram } from "../../test/native/session-library";
import {
  A,
  B,
  bench,
  C,
  HOUR,
  Program,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";

const follow = (topic: string) => ({ id: `follow ${topic}`, topic, kind: "follow" }) as const;
const savedOf = ({ log_id, list_seq, write, topics }: SessionList) => ({
  at: { logId: log_id, listSeq: list_seq, write },
  topics,
});
const statusOf = ({ answer }: ReturnType<LibraryProgram["lists"]>[number]) => {
  if ("refusal" in answer) return answer.refusal.code;
  return "status" in answer.result ? answer.result.status : undefined;
};
const baseOf = ({ log_id, list_seq, write }: SessionList) => ({ log_id, list_seq, write });

/** @internal For each gap that came with a list, whether the host tells beside it that its topics got no mail. */
const slept = ({ record }: LibraryProgram) =>
  record.gaps.map(({ followsSlept }) => followsSlept === true);

/** @internal A program has stored a list with A. The library starts as the next one, with that list on its host's disk. */
async function stored() {
  const { service, clock, program } = bench();
  const first = await program.signIn([A]);
  const starts = (saved: SessionList, changes: readonly ReturnType<typeof follow>[] = []) =>
    new LibraryProgram(new Program(service, clock, "program-2"), {
      changes,
      isNew: false,
      savedList: savedOf(saved),
    }).settles();
  return { service, program, first, starts };
}

/** @internal The list is lost, and its repair names B, which can wait. Then B comes in, or the list is lost once more, or both in one call. */
async function twice(waits: boolean, isLostAgain: boolean) {
  const { service, first, starts } = await stored();
  const library = await starts(first, [follow(B)]);
  const loses = async ({ log, records }: ReturnType<typeof service.moment>, through: bigint) => {
    service.restore({ log, records });
    service.growLog(through);
    await (await library.beats()).passes(5_000);
  };
  if (waits) service.topic(B, { later: 600_000 });
  const before = service.moment();
  library.record.change(library.rig, [follow(C)]);
  await library.settles();
  await loses(before, 100n);
  expect(library.record.gaps).toHaveLength(1);
  const repaired = service.moment();
  library.record.change(library.rig, [{ id: "end", topic: C, kind: "unfollow" }]);
  await library.settles();
  service.topic(B);
  if (isLostAgain) await loses(repaired, 200n);
  else await library.passes(800_000);
  expect(service.list(SESSION)?.topics).toEqual([A, B]);
  expect(service.gaps(SESSION)).toEqual([]);
  const ofPages = library.rig
    .given()
    .flatMap(({ item }) => (item.kind === "gap" ? [item.gap] : []));
  return [...library.record.gaps, ...ofPages].slice(1);
}

test("GP5.6: a call that finds two losses brings one gap from the earlier time, and one receipt ends it", async () => {
  const [ofTopic] = await twice(true, false);
  const [ofList] = await twice(false, true);
  const both = await twice(true, true);
  expect(ofTopic).toMatchObject({ kind: "lost", since: START });
  expect(ofList).toMatchObject({
    kind: "lost",
    since: START + 5_000 - 72 * HOUR,
    open_start: true,
  });
  expect(both.map(({ since, open_start }) => ({ since, open_start }))).toEqual([
    { since: START + 5_000 - 72 * HOUR, open_start: true },
  ]);
});

test("LO14.7: a base that can't be read holds the start with its three values, and its loss is told once it can", async () => {
  const { service, program, first, starts } = await stored();
  const { list } = await program.stored({ start: false, base: first, add: [B] });
  const other = { ...first, write: "c".repeat(32) };
  service.settings.unreadableLog = [first.list_seq];
  const library = await (await starts(other, [follow(C)])).passes(20_000);
  const waiting = library.lists();
  expect(waiting.length).toBeGreaterThan(1);
  for (const call of waiting) {
    expect(statusOf(call)).toBe("unavailable");
    expect(call.request).toMatchObject({
      start: true,
      whole: false,
      base: baseOf(other),
    });
  }
  expect(library.record.saved).toEqual([]);
  expect(service.list(SESSION)).toEqual(list);
  expect(service.gaps(SESSION)).toEqual([]);
  service.settings.unreadableLog = [];
  await library.passes(60_000);
  expect(library.lists().slice(waiting.length).map(statusOf)).toEqual([
    "changed",
    "stored",
    "stored",
  ]);
  expect(library.record.gaps).toHaveLength(1);
  expect(service.list(SESSION)?.topics).toEqual([A, B, C]);
});

test("LO15.3: a base of the identity just before is proved, though after both restores every list is asked for", async () => {
  const { service, first, starts } = await stored();
  const { log, records } = service.moment();
  service.restore({ log, records }, { log: "log-2", records: "records-2" });
  service.settings.unreadableLog = [first.list_seq];
  const library = await starts(first, [follow(B)]);
  expect(library.lists().map(statusOf)).toEqual(["stored", "stored"]);
  expect(library.record.options.savedList).toMatchObject({
    at: { logId: "log-2" },
    topics: [A, B],
  });
  expect(library.record.saved.some(({ listWasAsked }) => listWasAsked)).toBe(false);
  expect(slept(library)).toEqual([false]);
});

test("LO15.4: a base of an older identity is proved by its write in the log, though every list is asked for", async () => {
  for (const isSame of [true, false]) {
    const { service, first, starts } = await stored();
    const { log, records } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    service.restore({ log: service.moment().log }, { log: "log-3" });
    const library = await starts(isSame ? first : { ...first, write: "c".repeat(32) }, [follow(B)]);
    expect(library.lists().map(statusOf)).toEqual(
      isSame ? ["stored", "stored"] : ["no_list", "stored", "stored"]
    );
    expect(library.record.saved.some(({ listWasAsked }) => listWasAsked)).toBe(!isSame);
    expect(slept(library)).toEqual([!isSame]);
    expect(service.list(SESSION)?.topics).toEqual([A, B]);
  }
});

test("LO15.8: a base below the log's first number proves no loss, and the host hears of none", async () => {
  for (const hours of [71, 73]) {
    const { service, program, first, starts } = await stored();
    const { list } = await program.stored({ start: false, base: first, add: [B] });
    for (let hour = 0; hour < hours; hour += 1) {
      await program.clock.runUntil(program.clock.now() + HOUR);
      await program.beat();
    }
    const library = await starts({ ...first, write: "c".repeat(32) });
    expect(library.lists().map(statusOf)[0]).toBe("changed");
    expect(library.record.options.savedList?.topics).toEqual(list.topics);
    expect(library.record.gaps).toHaveLength(hours < 72 ? 1 : 0);
    expect(service.gaps(SESSION)).toEqual([]);
  }
});
