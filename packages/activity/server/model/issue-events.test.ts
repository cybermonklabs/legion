import { expect, test } from "bun:test";
import type { IssueRecord, ReadCut, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;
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
  {
    key: "DEMO-1",
    project: "MOVED",
    title: "Older snapshot",
    status: "done",
    ancestors: [],
    order: { newest: at(110, 11), snapshot: at(35, 12) },
  },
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
      // DEMO-3's parent is DEMO-1, whose kept snapshot names DEMO-9 as its parent, so DEMO-3 is
      // under DEMO-9 too, although its own snapshot names DEMO-1 alone.
      ancestors: [
        { ancestor: "DEMO-9", issue_key: "DEMO-1" },
        { ancestor: "DEMO-1", issue_key: "DEMO-3" },
        { ancestor: "DEMO-9", issue_key: "DEMO-3" },
      ],
      note: {
        detail:
          "1 issue in the read model has no retained snapshot. Its title, state, and ancestors are unknown.",
      },
    });
  } finally {
    model.close();
  }
});

test("the read model proves its issue snapshots only when it holds the snapshot of every issue", async () => {
  const model = openModel(":memory:");
  const receipt = () =>
    model.db
      .query("SELECT state, through, detail, complete_through FROM coverage WHERE source = ?")
      .all("issue snapshots");
  try {
    // Every issue has a snapshot, and with it its ancestors: a complete receipt through the cut.
    await model.refresh(
      sources(() => full.filter(({ key }) => key !== "DEMO-3")),
      first,
      signal()
    );
    expect(receipt()).toEqual([
      { state: "complete", through: first.to, detail: null, complete_through: first.to },
    ]);
    // One issue has no snapshot, so its link to any tree is unknown: a partial receipt and no
    // complete one.
    await model.refresh(
      sources(() => full),
      second,
      signal()
    );
    expect(receipt()).toEqual([
      {
        state: "partial",
        through: null,
        detail:
          "1 issue in the read model has no retained snapshot. Its title, state, and ancestors are unknown.",
        complete_through: null,
      },
    ]);
  } finally {
    model.close();
  }
});

test("a refresh after a generation whose writer kept no issue orders reads every issue", async () => {
  const model = openModel(":memory:");
  const input = sources(() => full);
  try {
    await model.refresh(input, first, signal());
    model.db.run("UPDATE generation SET issue_events_generation_id = NULL");
    await model.refresh(input, second, signal());
    expect(input.cuts.map(({ previous }) => previous)).toEqual([null, null]);
  } finally {
    model.close();
  }
});
