import { expect, test } from "bun:test";
import { type Event, playOrder, searchLists } from "../../test/native/list-order-search";

const CALL: readonly Event[] = ["the list is asked", "the list is judged", "the list is answered"];
const BEAT: readonly Event[] = ["a heartbeat goes out", "the heartbeat is answered"];
const SAVE: readonly Event[] = ["the save goes out", "the save succeeds"];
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
const NOT_KNOWN: readonly Event[] = [...CALL, ...SAVE, "the host does not know its list"];

test.each([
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
      "the list is lost",
      "the program starts again without its saved list",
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
    order: [
      "the list is lost",
      "the program starts again without its saved list",
      ...NOT_KNOWN,
      "another program follows t",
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
