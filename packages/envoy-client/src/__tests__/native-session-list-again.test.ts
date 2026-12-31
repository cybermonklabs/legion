import { expect, test } from "bun:test";
import { hexId } from "../../test/native/hex-id";
import {
  ack,
  beat,
  copy,
  gap,
  known,
  list,
  page,
  type Rig,
  reconnect,
  STORED,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { status } from "../native/session";

const DAY = 86_400_000;
const NO_LIST = { status: "no_list", last_write: hexId("the last write") };
const OTHER = hexId("another list");
const FOLLOW = { id: "u", topic: "U", kind: "follow" } as const;
const lost = gap();
const slept = { ...lost, followsSlept: true as const };

const listOf = (
  list_seq: bigint,
  topics: readonly string[] = ["T"],
  { log_id = "l1", write = list.write } = {}
) => ({ ...list, log_id, list_seq, topics, write });
const stored = (one: ReturnType<typeof listOf>, rest: object = {}) => ({
  ...STORED,
  list: one,
  ...rest,
});
const changed = (one: ReturnType<typeof listOf>, rest: object = {}) => ({
  status: "changed",
  context_id: "c",
  list: one,
  ...rest,
});
const base = { log_id: "l1", list_seq: 10n, write: list.write };

const remembering = (changes: readonly (typeof FOLLOW)[] = []): SessionRecord =>
  new SessionRecord({
    changes,
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] },
  });

/** The host's list was gone, and its whole list is stored with the gap of that time. */
function recovered(host: SessionRecord, now = 0): Rig {
  const rig = host.start(now);
  host.saveAll(rig.answer("list", NO_LIST));
  return rig.answer("list", stored(listOf(11n), { gap: lost }));
}

const lists = (rig: Rig): number => rig.calls("list").length;
const wanted = (rig: Rig) => {
  const { request } = rig.last("list");
  if (request.verb !== "list" || "end" in request.request) throw new Error("no change of a list");
  const { request_id, presence, ...rest } = request.request as typeof request.request & {
    request_id?: string;
    presence?: unknown;
  };
  return rest;
};
const marks = ({ saved }: SessionRecord): number =>
  saved.filter(({ listWasAsked }) => listWasAsked).length;
const gapsGiven = (rig: Rig) => rig.given().filter(({ item }) => item.kind === "gap");

test("FO1.3: one sign-in on the new base follows a changed that carries a gap, and no whole list", () => {
  const host = remembering();
  const rig = host.start().answer("list", changed(listOf(12n), { gap: lost }));
  host.saveAll(rig);
  expect(lists(rig)).toBe(2);
  expect(wanted(rig)).toMatchObject({ start: true, whole: false, add: [] });
  expect(wanted(rig).base).toEqual({ ...base, list_seq: 12n });
  host.saveAll(rig.answer("list", stored(listOf(13n))));
  rig.advance(60_000);
  expect(lists(rig)).toBe(2);
  expect(marks(host)).toBe(0);
  expect(host.gaps).toEqual([lost]);
});

test("FO22.1: a break before the whole list is answered sends the same one again, and the waiting change goes alone after it", () => {
  const host = remembering([FOLLOW]);
  const rig = host.start();
  host.saveAll(rig.answer("list", NO_LIST));
  const whole = wanted(rig);
  expect(whole).toMatchObject({ start: true, whole: true, base, add: ["T"], remove: [] });
  expect(whole).toMatchObject({ last_write: NO_LIST.last_write });
  const before = lists(rig);
  reconnect(rig);
  expect(lists(rig)).toBe(before + 1);
  expect(wanted(rig)).toEqual(whole);
  expect(marks(host)).toBe(1);
  host.saveAll(rig.answer("list", stored(listOf(11n))));
  expect(wanted(rig)).toMatchObject({ start: false, whole: false, add: ["U"], remove: [] });
  host.saveAll(rig.answer("list", stored(listOf(12n, ["T", "U"]))));
  expect(host.options.changes).toEqual([]);
  expect(host.told()).toEqual({ on: [], off: [] });
});

test("FO26.19: neither time moves while the gap of an answer waits for its save, though another program has confirmed it", () => {
  const host = remembering();
  const rig = recovered(host);
  rig.event({ kind: "save-failed", id: rig.state.saving?.id ?? 0 }).run();
  ack(rig.answer("mail", page()));
  beat(rig, { ...known(), list_seq: 11n });
  expect(status(rig.state).listConfirmedAt).toBeUndefined();
  expect([...status(rig.state).nothingMissingAt]).toEqual([]);
  host.saveAll(rig.advance(5_000));
  ack(rig);
  beat(rig, { ...known(), list_seq: 11n });
  expect(status(rig.state).listConfirmedAt).toBe(5_000);
  expect([...status(rig.state).nothingMissingAt.values()]).toEqual([5_000]);
});

for (const [name, answer] of [
  ["stored", stored(listOf(11n), { gap: lost })],
  ["changed", changed(listOf(11n), { gap: lost })],
] as const)
  test(`FO31.5: the list that comes again after its save, now as ${name}, brings no second notice of its gap`, () => {
    const host = remembering();
    const rig = recovered(host);
    host.saveAll(rig);
    host.change(rig, [FOLLOW]);
    host.saveAll(rig.answer("list", answer));
    host.saveAll(rig.answer("mail", page([], 0n, { gaps: [lost] })));
    expect(host.gaps).toEqual([slept]);
    expect(gapsGiven(rig)).toEqual([]);
  });

test("GP8.4: a start on day ten needs no second look for a gap that was saved on day two", () => {
  const host = remembering();
  host.saveAll(recovered(host, 2 * DAY));
  const rig = host.start(10 * DAY);
  expect(wanted(rig)).toMatchObject({ start: true, whole: false, base: { list_seq: 11n } });
  host.saveAll(rig.answer("list", stored(listOf(12n))));
  host.saveAll(rig.answer("mail", page([copy(1)], 1n)).word("m1", "handled"));
  expect(host.gaps).toEqual([slept]);
  expect(gapsGiven(rig)).toEqual([]);
  expect(marks(host)).toBe(1);
  expect(host.saved.filter(({ listAskIsOver }) => listAskIsOver)).toEqual([]);
});

for (const isMoved of [true, false])
  test(`LO2.3: a running program whose log has another name signs in once more, and hears of no gap, its number and write kept: ${isMoved}`, () => {
    const host = remembering();
    const rig = host.start();
    host.saveAll(rig.answer("list", stored(listOf(10n))));
    ack(rig.answer("mail", page()));
    beat(rig, { ...known(), log_id: "l2", list_seq: 10n });
    expect(wanted(rig)).toMatchObject({ start: true, whole: false, base: null, add: [] });
    if (isMoved) {
      host.saveAll(rig.answer("list", changed(listOf(10n, ["T"], { log_id: "l2" }))));
      expect(host.options.savedList?.at).toEqual({
        logId: "l2",
        listSeq: 10n,
        write: list.write,
      });
      expect(wanted(rig).base).toEqual({ ...base, log_id: "l2" });
    }
    const last = listOf(11n, ["T"], { log_id: "l2", write: OTHER });
    host.saveAll(rig.answer("list", stored(last)));
    expect(host.options.savedList?.at).toEqual({ logId: "l2", listSeq: 11n, write: OTHER });
    const sent = lists(rig);
    beat(rig, { ...known(), log_id: "l2", list_seq: 11n, list_write: OTHER }).advance(60_000);
    expect(lists(rig)).toBe(sent);
    expect([host.gaps, host.told(), marks(host)]).toEqual([[], { on: [], off: [] }, 0]);
  });
