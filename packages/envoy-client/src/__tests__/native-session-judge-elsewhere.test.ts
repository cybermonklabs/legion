import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/session-judge/context";
import { EMPTY_HOST, type Host, saves } from "../../test/native/session-judge/host";
import { newsFaults } from "../../test/native/session-judge/news";
import { hears, NO_REMOVALS, tells } from "../../test/native/session-judge/removals";
import type { SessionNews } from "../../test/native/session-judge/types";

const list = (listSeq: bigint, ...topics: readonly string[]) => ({
  topics,
  leavesOut: [],
  at: { logId: "log-1", listSeq, write: `write-${listSeq}` },
});
const news = (parts: Partial<SessionNews>): SessionNews => ({
  answered: [],
  refused: [],
  takenOff: [],
  takenOn: [],
  ...parts,
});
const saved: Host = { ...EMPTY_HOST, topics: ["T"], wish: new Set(["T"]), at: list(1n).at };

test("a topic that a list in between lacked is told as taken on, unless an own word explains it", () => {
  const wasOff = new Set(["T"]);
  const silent = news({ list: list(3n, "T") });
  const lost = "follows: a topic was off the list for a time, and the host does not hear of it";
  expect(newsFaults(saved, silent, saves(saved, silent), { wasOff })).toEqual([lost]);
  const told = news({
    list: list(3n, "T"),
    takenOn: [{ topic: "T", reason: "changed_elsewhere" }],
  });
  expect(newsFaults(saved, told, saves(saved, told), { wasOff })).toEqual([]);
  expect(newsFaults(saved, told, saves(saved, told))).toEqual([
    "follows: a topic is taken on that the saved list had already",
  ]);
  const own: Host = { ...saved, changes: [{ id: "c1", topic: "T", kind: "follow" }] };
  expect(newsFaults(own, silent, saves(own, silent), { wasOff })).toEqual([]);
});

const off = "follows: a topic is told as taken off, and the list or the host explains it";
const unheard = "follows: a topic leaves the list, and the host does not hear of it";
const elsewhere: SessionNews["takenOn"] = [{ topic: "T", reason: "changed_elsewhere" }];
const waiting = (kind: "follow" | "unfollow", host = saved): Host => ({
  ...host,
  changes: [...host.changes, { id: `c${host.changes.length + 1}`, topic: "T", kind }],
});

test("a topic that is gone is told also where a follow of it waits, and not where an end does", () => {
  const silent = news({ list: list(2n) });
  const told = news({ list: list(2n), takenOff: elsewhere });
  const follows = waiting("follow");
  expect(newsFaults(follows, silent, saves(follows, silent))).toEqual([unheard]);
  expect(newsFaults(follows, told, saves(follows, told))).toEqual([]);
  const ends = waiting("unfollow");
  expect(newsFaults(ends, silent, saves(ends, silent))).toEqual([]);
  expect(newsFaults(ends, told, saves(ends, told))).toEqual([off]);
  const tried = waiting("follow", ends);
  expect(newsFaults(tried, silent, saves(tried, silent))).toEqual([]);
});

test("a topic that the host was told is on again, and that only a list in between had, is told as gone", () => {
  const without: Host = { ...waiting("follow"), topics: [] };
  const silent = news({ list: list(2n) });
  const told = news({ list: list(2n), takenOff: elsewhere });
  const wasOn = new Set(["T"]);
  expect(newsFaults(without, silent, saves(without, silent), { wasOn })).toEqual([unheard]);
  expect(newsFaults(without, told, saves(without, told), { wasOn })).toEqual([]);
  expect(newsFaults(without, silent, saves(without, silent))).toEqual([]);
  expect(newsFaults(without, told, saves(without, told))).toEqual([
    "follows: a topic is taken off that the saved list did not have",
  ]);
});

test("a topic that the answer puts off until later is not told as gone", () => {
  const later = ["T"];
  const silent = news({ list: list(2n) });
  expect(newsFaults(saved, silent, saves(saved, silent), { later })).toEqual([]);
  const told = news({ list: list(2n), takenOff: elsewhere });
  expect(newsFaults(saved, told, saves(saved, told), { later })).toEqual([off]);
});

test("a topic that comes is told unless a follow of it waits, and an end of it explains nothing", () => {
  const none: Host = { ...saved, topics: [], wish: new Set() };
  const silent = news({ list: list(2n, "T") });
  const told = news({ list: list(2n, "T"), takenOn: elsewhere });
  const follows = waiting("follow", none);
  expect(newsFaults(follows, silent, saves(follows, silent))).toEqual([]);
  expect(newsFaults(follows, told, saves(follows, told))).toEqual([
    "follows: a topic is told as taken on, and the host explains it",
  ]);
  const ends = waiting("unfollow", none);
  expect(newsFaults(ends, silent, saves(ends, silent))).toEqual([
    "follows: a topic comes into the list, and the host does not hear of it",
  ]);
  expect(newsFaults(ends, told, saves(ends, told))).toEqual([]);
});

test("a topic that the list lacks is told as taken on only where the library adds it back", () => {
  const follows = waiting("follow");
  const told = news({ list: list(2n), takenOn: elsewhere });
  expect(newsFaults(follows, told, saves(follows, told), { isAddBack: true })).toEqual([]);
  expect(newsFaults(follows, told, saves(follows, told), { isAddBack: false })).toEqual([
    "follows: a topic is told as taken on that the list lacks, and nothing adds it back",
  ]);
});

test("a session's own names are answered, and told neither as taken on nor as taken off", () => {
  const untold = "follows: the host hears that one of its own names is taken on or off";
  for (const topic of [
    `notifications.agent.${SESSION}`,
    `notifications.agent.subagent~${SESSION}~a`,
  ]) {
    const host: Host = { ...saved, changes: [{ id: "c1", topic, kind: "follow" }] };
    const answered = news({ answered: ["c1"], list: list(2n, "T") });
    expect(newsFaults(host, answered, saves(host, answered))).toEqual([]);
    const off = news({
      answered: ["c1"],
      list: list(2n, "T"),
      takenOff: [{ topic, reason: "changed_elsewhere" }],
    });
    expect(newsFaults(host, off, saves(host, off))).toContain(untold);
  }
});

test("a late list ends a removal only if it is newer than the newest list that named it", () => {
  const sent = { answers: 0, saves: 0, removals: 0, waits: 0 };
  const names = (list_seq: bigint) => ({
    takenOff: new Map([["not_allowed", ["T"]]]),
    at: { log_id: "log-1", list_seq, write: `write-${list_seq}` },
    sent,
  });
  const late = (list_seq: bigint, removals = 0, log_id = "log-1") => {
    const from = { log_id, list_seq, write: `write-${list_seq}` };
    return {
      takenOff: new Map(),
      at: from,
      sent: { ...sent, saves: 1, removals },
      list: {
        ...from,
        list_id: "list-1",
        topics: ["T"],
        leaves_out: [],
        taken_off: new Map(),
        left_out: 0n,
      },
    };
  };
  const twice = hears(hears(NO_REMOVALS, names(5n)), names(9n));
  expect([...twice.told.keys()]).toEqual(["T"]);
  expect(twice.due).toHaveLength(1);
  expect([...hears(twice, late(7n)).told.keys()]).toEqual(["T"]);
  expect([...hears(twice, late(10n)).told.keys()]).toEqual([]);
  for (const [seq, log] of [
    [7n, "log-1"],
    [1n, "log-2"],
  ] as const) {
    expect([...hears(twice, late(seq, 1, log)).told.keys()]).toEqual(["T"]);
    expect([...hears(twice, late(seq, 2, log)).told.keys()]).toEqual([]);
  }
  const open = hears(twice, { ...names(9n), open: new Set(["T"]) });
  expect([...hears(open, late(7n, 2)).told.keys()]).toEqual([]);
  const saved = tells(twice, { ...news({}), takenOff: [{ topic: "T", reason: "not_allowed" }] }, 1);
  expect([...hears(saved.removals, late(7n, 1)).told.keys()]).toEqual(["T"]);
  const { list: _list, ...beat } = late(7n, 1);
  expect([...hears(saved.removals, beat).told.keys()]).toEqual([]);
});

test("a removal is said once more after a stored of another list, and has to be once it is named again", () => {
  const sent = { answers: 0, saves: 1, removals: 0, waits: 0 };
  const at = (list_seq: bigint) => ({ log_id: "log-1", list_seq });
  const named = (list_seq: bigint) => ({
    takenOff: new Map([["not_allowed", ["T"]]]),
    at: at(list_seq),
    sent,
  });
  const told = { ...news({}), takenOff: [{ topic: "T", reason: "not_allowed" }] };
  const { removals } = tells(hears(NO_REMOVALS, named(9n)), told, 1);
  expect(removals.words.get("T")?.isOwed).toBe(true);
  const says = (list_seq: bigint) =>
    hears(removals, {
      takenOff: new Map(),
      at: at(list_seq),
      sent,
      list: {
        ...at(list_seq),
        write: "write",
        list_id: "list-1",
        topics: ["T"],
        leaves_out: [],
        taken_off: new Map(),
        left_out: 0n,
      },
      saved: ["T"],
    });
  expect(says(9n).words.has("T")).toBe(false);
  const left = says(7n);
  expect(left.words.get("T")?.isOwed).toBe(false);
  const standing = hears(removals, { ...named(9n), saved: ["T"] });
  expect(standing.words.get("T")?.isOwed).toBe(false);
  expect(hears(standing, named(9n)).words.get("T")?.isOwed).toBe(true);
});
