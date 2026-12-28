import { expect, test } from "bun:test";
import type { ReadCut, Sources } from "../sources/types";
import { openModel } from "./index";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const third = { from: 20, to: 140, observedAt: 400 };
const signal = () => new AbortController().signal;

// A link gets the word `claim` when a claim of its issue by its session falls in its span. The
// writer keeps the claims it read; a refresh after a full one reads only the claims written or
// issued since, so a claim the last refresh read still counts.
test("a claim an earlier refresh read, and one written since, both mark the links they fall in, also when a later refresh reads the link again", async () => {
  const model = openModel(":memory:");
  const cuts: ReadCut[] = [];
  let changed: string[] = [];
  const data: Sources = {
    async *issues() {},
    async *claims(cut) {
      cuts.push(cut);
      if (cut.previousTo === undefined) yield { issueKey: "DEMO-1", sessionId: "early", at: 50 };
      else if (cut.to === second.to) yield { issueKey: "DEMO-1", sessionId: "late", at: 30 };
    },
    async *memberships() {
      for (const [sessionId, endedAt] of [
        ["early", 90],
        ["late", 40],
        ["outside", 45],
      ] as const)
        yield {
          issueKey: "DEMO-1",
          host: "h",
          sessionId,
          title: null,
          role: null,
          startedAt: 10,
          endedAt,
          claimSpan: { from: 10, to: endedAt },
          evidence: ["title"],
        };
    },
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async *changedSessions() {
      for (const sessionId of changed) yield { host: "h", sessionId };
    },
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  const evidence = () =>
    model.db.query("SELECT session_id, evidence FROM memberships ORDER BY session_id").all();
  try {
    await model.refresh(data, first, signal());
    expect(evidence()).toEqual([
      { session_id: "early", evidence: '["title","claim"]' },
      { session_id: "late", evidence: '["title"]' },
      { session_id: "outside", evidence: '["title"]' },
    ]);
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous, previousTo }) => [previous, previousTo])).toEqual([
      [null, undefined],
      [first.observedAt, first.to],
    ]);
    expect(evidence()).toEqual([
      { session_id: "early", evidence: '["title","claim"]' },
      { session_id: "late", evidence: '["title","claim"]' },
      { session_id: "outside", evidence: '["title"]' },
    ]);
    changed = ["early"];
    await model.refresh(data, third, signal());
    expect(cuts.map(({ previous }) => previous)).toEqual([
      null,
      first.observedAt,
      second.observedAt,
    ]);
    expect(evidence()).toEqual([
      { session_id: "early", evidence: '["title","claim"]' },
      { session_id: "late", evidence: '["title","claim"]' },
      { session_id: "outside", evidence: '["title"]' },
    ]);
  } finally {
    model.close();
  }
});

test("a generation whose writer kept no claims makes the next refresh read every claim", async () => {
  const model = openModel(":memory:");
  const cuts: ReadCut[] = [];
  const data: Sources = {
    async *issues() {},
    // biome-ignore lint/correctness/useYield: the test reads the cuts the writer asks with, so the store answers no claim.
    async *claims(cut) {
      cuts.push(cut);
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
  try {
    await model.refresh(data, first, signal());
    // A writer from before the kept claims publishes without them.
    model.db.run("UPDATE generation SET issue_claims_generation_id = NULL");
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous }) => previous)).toEqual([null, null]);
  } finally {
    model.close();
  }
});
