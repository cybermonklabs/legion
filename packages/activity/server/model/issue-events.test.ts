import { expect, test } from "bun:test";
import type { IssueRecord, ReadCut, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;
// An event's place in the store's order of an issue's events, as text that sorts in that order.
const at = (issuedAt: number, eventId: number) =>
  `${String(issuedAt).padStart(15, "0")}${String(eventId).padStart(20, "0")}${String(issuedAt).padStart(15, "0")}`;

function sources(read: (cut: ReadCut) => IssueRecord[]): Sources & { cuts: ReadCut[] } {
  const cuts: ReadCut[] = [];
  return {
    cuts,
    async *issues(cut) {
      cuts.push(cut);
      yield* read(cut);
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async *changedSessions() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}
const issues = (model: Model) => ({
  issues: model.db.query("SELECT * FROM issues ORDER BY issue_key").all(),
  ancestors: model.db.query("SELECT * FROM issue_ancestors ORDER BY issue_key, ancestor").all(),
  note: model.db.query("SELECT detail FROM coverage WHERE source = 'issue snapshots'").get(),
});

// The first refresh reads every issue's events. The next reads only the issues with events the
// store wrote since, and keeps every other issue as it was; for a re-read issue, the newer of its
// kept and new answers stands, for its project and for its snapshot apart.
const full: IssueRecord[] = [
  {
    key: "DEMO-1",
    project: "DEMO",
    title: "Kept title",
    status: "todo",
    ancestors: ["DEMO-9"],
    order: { newest: at(50, 5), snapshot: at(40, 4) },
  },
  {
    key: "DEMO-2",
    project: "DEMO",
    title: "Unchanged",
    status: "done",
    ancestors: [],
    order: { newest: at(30, 3), snapshot: at(30, 3) },
  },
  {
    key: "DEMO-3",
    project: "DEMO",
    title: null,
    status: null,
    ancestors: null,
    order: { newest: at(20, 2), snapshot: null },
  },
];
const changed: IssueRecord[] = [
  // A newer event moves the project; its snapshot is older than the kept one, so the title stays.
  {
    key: "DEMO-1",
    project: "MOVED",
    title: "Older snapshot",
    status: "done",
    ancestors: [],
    order: { newest: at(110, 11), snapshot: at(35, 12) },
  },
  // An older event of an issue whose snapshot is new: the project stays, the snapshot moves.
  {
    key: "DEMO-3",
    project: "OTHER",
    title: "First snapshot",
    status: "todo",
    ancestors: ["DEMO-1"],
    order: { newest: at(10, 13), snapshot: at(10, 13) },
  },
  {
    key: "DEMO-4",
    project: "DEMO",
    title: null,
    status: null,
    ancestors: null,
    order: { newest: at(115, 14), snapshot: null },
  },
];

test("a refresh after a full one reads only the changed issues and keeps the newer answer of each", async () => {
  const model = openModel(":memory:");
  const input = sources((cut) => (cut.previous === null ? full : changed));
  try {
    await model.refresh(input, first, signal());
    await model.refresh(input, second, signal());
    expect(input.cuts.map(({ previous, previousTo }) => [previous, previousTo])).toEqual([
      [null, undefined],
      [first.observedAt, first.to],
    ]);
    expect(issues(model)).toEqual({
      issues: [
        { issue_key: "DEMO-1", project: "MOVED", title: "Kept title", status: "todo" },
        { issue_key: "DEMO-2", project: "DEMO", title: "Unchanged", status: "done" },
        { issue_key: "DEMO-3", project: "DEMO", title: "First snapshot", status: "todo" },
        { issue_key: "DEMO-4", project: "DEMO", title: null, status: null },
      ],
      ancestors: [
        { ancestor: "DEMO-9", issue_key: "DEMO-1" },
        { ancestor: "DEMO-1", issue_key: "DEMO-3" },
      ],
      note: {
        detail:
          "1 issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.",
      },
    });
  } finally {
    model.close();
  }
});

test("a refresh after a generation whose writer kept no issue orders reads every issue", async () => {
  const model = openModel(":memory:");
  const input = sources(() => full);
  try {
    await model.refresh(input, first, signal());
    // A writer from before the orders publishes without them.
    model.db.run("UPDATE generation SET issue_events_generation_id = NULL");
    await model.refresh(input, second, signal());
    expect(input.cuts.map(({ previous }) => previous)).toEqual([null, null]);
  } finally {
    model.close();
  }
});
