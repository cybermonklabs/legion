import { expect, test } from "bun:test";
import {
  asks,
  EMPTY_HOST,
  type Host,
  saves,
  wholeList,
} from "../../test/native/session-judge/host";
import { newsFaults } from "../../test/native/session-judge/news";
import type { SessionNews } from "../../test/native/session-judge/types";

const at = { logId: "log-1", listSeq: 1n };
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

test("the whole list marks a topic that was followed, and a waiting change hands on what it has", () => {
  const first = wholeList(saved);
  expect(first.words).toEqual([{ id: "c1", topic: "T", kind: "follow", wasFollowed: true }]);
  expect(wholeList(first.host).words).toEqual([
    { id: "c2", topic: "T", kind: "follow", wasFollowed: true },
  ]);
  const unmarked: Host = {
    ...saved,
    words: 1,
    changes: [{ id: "c1", topic: "T", kind: "follow" }],
  };
  expect(wholeList(unmarked).words).toEqual([{ id: "c2", topic: "T", kind: "follow" }]);
  const ended: Host = { ...saved, words: 1, changes: [{ id: "c1", topic: "T", kind: "unfollow" }] };
  expect(wholeList(ended).words).toEqual([{ id: "c2", topic: "T", kind: "follow" }]);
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
  const twice = wholeList(wholeList(saved).host).host;
  const other: Host = {
    ...twice,
    changes: [...twice.changes, { id: "c9", topic: "U", kind: "follow", wasFollowed: true }],
  };
  expect(saves(other, takenOn).changes).toEqual([
    { id: "c2", topic: "T", kind: "follow" },
    { id: "c1", topic: "T", kind: "follow" },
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
  const news = { ...adopted, list: { ...adopted.list!, topics: ["U"] } };
  expect([...saves(host, news).wish].sort()).toEqual(["T", "U"]);
});

test("a whole-list callback supplies pending topics without creating the loss mark", () => {
  expect(wholeList(saved).host.isAsked).toBe(false);
  expect(wholeList({ ...saved, isAsked: true }).host.isAsked).toBe(true);
});
