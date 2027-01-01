import { expect, test } from "bun:test";
import {
  asks,
  EMPTY_HOST,
  forgetsList,
  type Host,
  saves,
  wholeList,
} from "../../test/native/session-judge/host";
import { newsFaults } from "../../test/native/session-judge/news";
import type { SessionNews } from "../../test/native/session-judge/types";

const at = { logId: "log-1", listSeq: 1n, write: "write-1" };
const adopted: SessionNews = {
  answered: [],
  refused: [],
  takenOff: [],
  takenOn: [],
  list: { topics: ["T"], leavesOut: [], at },
};
const takenOn: SessionNews = {
  answered: [],
  refused: [],
  takenOff: [],
  takenOn: [{ topic: "T", reason: "changed_elsewhere" }],
};
const UNPROVEN = "follows: a topic is taken on without a saved list or a marked waiting follow";
const saved: Host = { ...EMPTY_HOST, topics: ["T"], wish: new Set(["T"]), at };

test("a host without a saved list takes the service's list in and hears no difference", () => {
  expect(newsFaults(EMPTY_HOST, adopted, saves(EMPTY_HOST, adopted))).toEqual([]);
  const invented = { ...adopted, takenOn: takenOn.takenOn };
  expect(newsFaults(EMPTY_HOST, invented, saves(EMPTY_HOST, invented))).toContain(UNPROVEN);
});

test("without a saved list only a marked waiting follow proves that a topic comes back", () => {
  const unmarked: Host = { ...EMPTY_HOST, changes: [{ id: "c1", topic: "T", kind: "follow" }] };
  expect(newsFaults(unmarked, takenOn, saves(unmarked, takenOn))).toContain(UNPROVEN);
  const marked: Host = {
    ...EMPTY_HOST,
    changes: [{ id: "c1", topic: "T", kind: "follow", wasFollowed: true }],
  };
  expect(newsFaults(marked, takenOn, saves(marked, takenOn))).toEqual([]);
});

test("the whole list marks a topic that was followed, and gives a waiting follow as it stands", () => {
  const first = wholeList(saved);
  expect(first.words).toEqual([{ id: "c1", topic: "T", kind: "follow", wasFollowed: true }]);
  expect(wholeList(first.host)).toEqual({ host: first.host, words: first.words });
  const unmarked: Host = {
    ...saved,
    words: 1,
    changes: [{ id: "c1", topic: "T", kind: "follow" }],
  };
  expect(wholeList(unmarked).words).toEqual([{ id: "c1", topic: "T", kind: "follow" }]);
  const ended: Host = { ...saved, words: 1, changes: [{ id: "c1", topic: "T", kind: "unfollow" }] };
  expect(wholeList(ended).words).toEqual([]);
});

test("the save of a removal ends each marked follow, and a new follow and an end stay", () => {
  const off = {
    ...takenOn,
    list: undefined,
    takenOn: [],
    takenOff: [{ topic: "T", reason: "gone" }],
  };
  const marked = asks(saved, "T", "follow");
  expect(marked.change.wasFollowed).toBe(true);
  const after = saves(marked.host, off);
  expect([after.changes, after.topics, [...after.wish], after.at]).toEqual([[], [], [], at]);
  const ended = asks(saved, "T").host;
  expect(saves(ended, off).changes).toEqual(ended.changes);
  const anew = asks(ended, "T").host;
  expect(saves(anew, off).changes).toEqual(anew.changes);
  expect([...saves(anew, off).wish]).toEqual(["T"]);
});

test("the save that says that the follows are gone empties the list and keeps its number", () => {
  const gone: SessionNews = { ...takenOn, list: undefined, takenOn: [], followsGone: true };
  const host = asks(forgetsList(saved), "U").host;
  const after = saves(host, gone);
  expect([after.topics, after.at, [...after.wish]]).toEqual([[], at, ["U"]]);
  expect(after.changes).toEqual(host.changes);
  expect(saves(EMPTY_HOST, gone).at).toBeUndefined();
});

test("a follow of the agent has the mark only for a topic of the saved list with nothing waiting", () => {
  expect(asks({ ...saved, wish: new Set() }, "T").change).toEqual({
    id: "c1",
    topic: "T",
    kind: "follow",
    wasFollowed: true,
  });
  expect(asks(EMPTY_HOST, "T").change).toEqual({ id: "c1", topic: "T", kind: "follow" });
  const ended = asks(saved, "T");
  expect(ended.change).toEqual({ id: "c1", topic: "T", kind: "unfollow" });
  expect(asks(ended.host, "T").change).toEqual({ id: "c2", topic: "T", kind: "follow" });
});

test("the save that tells a topic as taken on takes the mark off every waiting follow of it", () => {
  const twice = asks(asks(saved, "T", "follow").host, "T", "follow").host;
  const other: Host = {
    ...twice,
    changes: [...twice.changes, { id: "c9", topic: "U", kind: "follow", wasFollowed: true }],
  };
  expect(saves(other, takenOn).changes).toEqual([
    { id: "c1", topic: "T", kind: "follow" },
    { id: "c2", topic: "T", kind: "follow" },
    { id: "c9", topic: "U", kind: "follow", wasFollowed: true },
  ]);
  const failed = { ...takenOn, takenOn: [] };
  expect(saves(other, failed).changes).toEqual(other.changes);
});

test("adopting the first observed list keeps its topics beside pending host wishes", () => {
  const host: Host = {
    ...EMPTY_HOST,
    wish: new Set(["T"]),
    changes: [{ id: "t", topic: "T", kind: "follow" }],
  };
  if (adopted.list === undefined) throw new Error("the news has no list");
  const news = { ...adopted, list: { ...adopted.list, topics: ["U"] } };
  expect([...saves(host, news).wish].sort()).toEqual(["T", "U"]);
});

test("a whole-list callback supplies pending topics without creating the loss mark", () => {
  expect(wholeList(saved).host.isAsked).toBe(false);
  expect(wholeList({ ...saved, isAsked: true }).host.isAsked).toBe(true);
});
