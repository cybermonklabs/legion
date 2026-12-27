import { expect, test } from "bun:test";
import type { MarkerRecord, ReadCut, Sources } from "../sources/types";
import { openModel } from "./index";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;
const mark = (id: string, at: number, label = id): MarkerRecord => ({
  issueKey: "DEMO-1",
  id,
  at,
  kind: "comment.created",
  label,
  href: null,
});

// A refresh after a full one reads the Dispatch marks of the events written since the previous
// observation (with each such event's whole history in the window), and keeps the other Dispatch
// marks of the window. Marks of other kinds are read whole each refresh.
test("a refresh after a full one keeps the Dispatch marks it did not read again", async () => {
  const model = openModel(":memory:");
  const cuts: ReadCut[] = [];
  const data: Sources = {
    async *issues() {},
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers(cut) {
      cuts.push(cut);
      if (cut.previousTo === undefined) {
        yield mark("dispatch-1", 30, "before");
        yield mark("dispatch-2", 10);
        yield mark("dispatch-4", 50);
        yield mark("pull-a", 40);
      } else {
        yield mark("dispatch-1", 30, "rewritten");
        yield mark("dispatch-3", 110);
        yield mark("pull-b", 60);
      }
    },
    async *changedSessions() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  try {
    await model.refresh(data, first, signal());
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous, previousTo }) => [previous, previousTo])).toEqual([
      [null, undefined],
      [first.observedAt, first.to],
    ]);
    expect(model.db.query("SELECT id, at, label FROM markers ORDER BY id").all()).toEqual([
      { id: "dispatch-1", at: 30, label: "rewritten" },
      { id: "dispatch-3", at: 110, label: "dispatch-3" },
      { id: "dispatch-4", at: 50, label: "dispatch-4" },
      { id: "pull-b", at: 60, label: "pull-b" },
    ]);
  } finally {
    model.close();
  }
});
