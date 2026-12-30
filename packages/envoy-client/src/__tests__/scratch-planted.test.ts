import { expect, test } from "bun:test";
import { BEAT, CALL, type Event, SAVE } from "../../test/planted/list-order-events";
import { playOrder, searchLists } from "../../test/planted/list-order-search";

const REMOVED: readonly Event[] = ["the service takes t off", ...BEAT];
const BACK: Event = "t is open again, and another program follows it";
const MARK_ENDS: readonly Event[] = [
  "the program starts with the mark of an open recovery",
  ...CALL,
  ...SAVE,
  "a page is past the gaps",
  "the log comes back under another name",
  "a live copy names another log",
  "the list is asked",
  "the list is judged",
  "the save goes out",
];
const LOST: readonly Event[] = [
  "the list is lost",
  "the program starts again without its saved list",
];
const NOT_KNOWN: readonly Event[] = [...CALL, ...SAVE, "the host does not know its list"];

test.each([
  { seed: 61, count: 20, steps: 40 },
  { seed: 149, count: 20, steps: 40 },
  { seed: 10_000, count: 12, steps: 80 },
  { seed: 20_000, count: 4, steps: 160 },
])(
  "rules 6, 7, 9, 10 and 13: no debt of the list is lost or invented in $count orders of $steps events",
  (run) => {
    expect([...searchLists(run)]).toEqual([]);
  }
);

test.each<{ readonly name: string; readonly order: readonly Event[] }>([
  {
    name: "a program that stops after the notice, and a topic that is back",
    order: [...REMOVED, ...SAVE, BACK, "the program starts again"],
  },
  {
    name: "a heartbeat from before the save of the notice",
    order: [
      ...REMOVED,
      BACK,
      "the save goes out",
      "a heartbeat goes out",
      "the save succeeds",
      "the service takes t off",
      "the heartbeat is answered",
    ],
  },
  {
    name: "a new follow in a whole list that is stored under another log",
    order: [
      "the list is asked",
      "the list is judged",
      "both stores come back under another name",
      "the program starts again without its saved list",
      ...CALL,
      "the save goes out",
      "the host ends t",
      "the service takes t off",
      "the save succeeds",
      ...BEAT,
      "the host follows t",
      "the host gives its whole list",
      BACK,
      "the list is asked",
      "both stores come back under another name",
      "the list is judged",
      "both stores come back under another name",
    ],
  },
  {
    name: "a refusal while the notice of the removal waits",
    order: [
      ...LOST,
      ...CALL,
      "another program follows t",
      "the host follows t",
      ...REMOVED,
      "the list is lost",
    ],
  },
  {
    name: "the same refusal for a whole list and for a follow",
    order: ["the service takes t off", "the list is lost", "the host follows t"],
  },
  {
    name: "a stop after the host has said that its follows are gone",
    order: [
      "both stores come back under another name",
      ...BEAT,
      ...NOT_KNOWN,
      ...SAVE,
      "the program starts again",
    ],
  },
  {
    name: "a topic that is back after the host has said that its follows are gone",
    order: [...LOST, ...NOT_KNOWN, "another program follows t"],
  },
  {
    name: "a second removal after a whole list whose follow was refused",
    order: [
      ...LOST,
      ...CALL,
      ...SAVE,
      "the host gives its whole list",
      "another program follows t",
      "the service takes t off",
      "a heartbeat goes out",
      "the list is lost",
      "the heartbeat is answered",
      "the list is asked",
      "the list is judged",
      BACK,
      "the service takes t off",
    ],
  },
  {
    name: "another program's follow after a whole list whose follow was refused",
    order: [
      ...LOST,
      ...CALL,
      ...SAVE,
      "another program follows t",
      ...REMOVED,
      "the host ends u",
      "the host gives its whole list",
      "both stores come back under another name",
      "the list is asked",
      "the list is judged",
      BACK,
    ],
  },
  {
    name: "a follow that ends with the notice while its topic has to wait",
    order: [
      "t cannot be judged",
      "the list is lost",
      "the list is asked",
      "the newest try is judged",
      "the list is answered",
      ...SAVE,
      "another program follows t",
      "the service takes t off",
      "the list is asked",
      "the newest try is judged",
      BACK,
      "the list is answered",
      ...CALL,
      "the list is lost",
      ...CALL,
      "the host follows t",
      "the list is asked",
      "the newest try is judged",
    ],
  },
  {
    name: "a second number in a heartbeat while the list for the first is out",
    order: [
      ...CALL,
      "the log goes far back",
      ...BEAT,
      "another program follows u",
      "the list is asked",
      ...BEAT,
      "another program follows t",
      "the service takes t off",
      "the list is judged",
      "the list is answered",
      ...BEAT,
    ],
  },
  {
    name: "a number in a heartbeat after a changed of another log",
    order: [
      "another program signs in",
      "the list is asked",
      ...BEAT,
      "the log comes back under another name",
      "the list is judged",
      "the list is answered",
      "the list is asked",
      "the list is judged",
      "another program signs in",
      ...BEAT,
      "the list is answered",
    ],
  },
  {
    name: "a number in a heartbeat after a changed that does not reach the one before",
    order: [
      "another program ends t",
      "the list is asked",
      "the list is judged",
      "another program follows u",
      ...BEAT,
      "the list is answered",
      "the log goes back by one list",
      "the list is asked",
      "the list is judged",
      "another program follows u",
      ...BEAT,
      "the list is answered",
    ],
  },
  {
    name: "the answer to a follow whose place a sign-in has taken",
    order: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the records of the session are restored",
      ...BEAT,
      "the list is asked once more",
      "the list is answered",
    ],
  },
  {
    name: "the answer to a sign-in that a second heartbeat wants again",
    order: [
      ...CALL,
      "the records of the session are restored",
      ...BEAT,
      "the list is asked",
      ...BEAT,
      "the list is judged",
      "the list is answered",
    ],
  },
  { name: "the end of the mark is saved while a list waits", order: MARK_ENDS },
  {
    name: "the end of the mark is not saved while a list waits",
    order: [...MARK_ENDS, "the list is answered", "the save fails"],
  },
])("rules 7, 9 and 10: $name", ({ order }) => {
  expect(playOrder(order)).toEqual({ order, faults: [] });
});

test("an answer before its request does not happen, and the order goes on without it", () => {
  expect(playOrder(["the list is answered", "the list is asked"])).toEqual({
    order: ["the list is asked"],
    faults: [],
  });
});
