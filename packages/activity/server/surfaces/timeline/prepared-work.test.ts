import { expect, test } from "bun:test";
import { selectionFrom } from "../../../shared/contract";
import { openModel } from "../../model";
import { readWork } from "../../model/work-sums";
import { withSelection } from "../../selection";
import type { Sources } from "../../sources/types";
import { preparedWork } from "./prepared-work";
import { TimelineRead } from "./read";
import { migrations, refresh } from "./storage";

const hour = 3_600_000;
const to = 9 * 24 * hour + 123_457;
const span = { from: to - 192 * hour, to, observedAt: to };
const sessions = [
  ["alpha", "long", "DEMO-1", to - 200 * hour, to - 3 * hour, "model"],
  ["alpha", "edge", "DEMO-1", to - 24 * hour - 17, to - 23 * hour + 5, "tool"],
  ["beta", "shared", "DEMO-2", to - 30 * hour + 11, to - 2 * 60_000, "stalled"],
  ["beta", "other", "OTHER-1", to - 100 * hour, to - 99 * hour, "model"],
] as const;

const sources: Sources = {
  async *issues() {
    for (const key of ["DEMO-1", "DEMO-2", "OTHER-1"])
      yield { key, project: key.split("-")[0] as string, title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const [host, sessionId, issueKey] of sessions) {
      const row = {
        host,
        sessionId,
        title: null,
        role: null,
        endedAt: null,
        evidence: ["title" as const],
      };
      yield { ...row, issueKey, startedAt: span.from };
      // One session links to two issues; scope totals must count it once.
      if (sessionId === "shared") yield { ...row, issueKey: "DEMO-1", startedAt: span.from };
    }
  },
  async *activity() {
    for (const [host, sessionId, , from] of sessions)
      yield { host, sessionId, at: Math.max(from, span.from), count: 1 };
  },
  async *intervals() {
    for (const [host, sessionId, , from, end, state] of sessions)
      yield {
        host,
        sessionId,
        classified: { from, to: end },
        intervals: [{ from, to: end, state, classifier: "c1", revision: "1" }],
      };
  },
  async *intervalRevisions() {
    for (const [host, sessionId] of sessions)
      yield { host, sessionId, revision: "1", certified: true };
  },
  async *markers() {},
  async coverage() {
    return ["alpha", "beta"].map((host) => ({
      source: "transcripts",
      host,
      through: to,
      state: "complete" as const,
      detail: null,
    }));
  },
  async transcript() {
    return [];
  },
};

test("prepared work equals the hour-sum read for each issue and scope at the published cut", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh());
    let compared = 0;
    for (const from of [to - 24 * hour, to - 168 * hour]) {
      const live = (population: string) =>
        readWork(model.db, `WITH RECURSIVE population AS (${population})`, { from, to });
      const issues = live(
        `SELECT issue_key AS rowKey, host, session_id FROM memberships
         WHERE started_at < $to AND (ended_at IS NULL OR ended_at > $from)`
      );
      expect(
        preparedWork(model.db, id, from, to, {
          target: "issue",
          keys: ["DEMO-1", "DEMO-2", "OTHER-1"],
        })
      ).toEqual(issues);
      for (const [key, filter] of [
        ["", "1"],
        ["DEMO", "i.project = 'DEMO'"],
      ] as const) {
        const scope = live(
          `SELECT '' AS rowKey, m.host, m.session_id FROM memberships m JOIN issues i USING (issue_key)
           WHERE ${filter} GROUP BY m.host, m.session_id`
        );
        expect(preparedWork(model.db, id, from, to, { target: "scope", key })).toEqual(scope);
        compared += scope.length;
      }
      compared += issues.length;
    }
    expect(compared).toBeGreaterThan(20);
    expect(
      preparedWork(model.db, id, to - 12 * hour, to, { target: "scope", key: "" })
    ).toBeUndefined();
    expect(
      preparedWork(model.db, "older", to - 24 * hour, to, { target: "scope", key: "" })
    ).toBeUndefined();
  } finally {
    model.close();
  }
});

test("Timeline totals and issue rows read prepared work for the rolling windows", async () => {
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh());
    const read = (search: string) =>
      withSelection(model, selectionFrom(new URLSearchParams(search)), (snapshot) => {
        const timeline = new TimelineRead(model, snapshot);
        return {
          totals: timeline.totals(false).totals,
          issues: timeline.issueMeasures(["DEMO-1"]),
        };
      });
    const prepared = read("project=DEMO&hours=168");
    model.db.run("DELETE FROM timeline_work_windows");
    const live = read("project=DEMO&hours=168");
    expect(prepared).toEqual(live);
    // A changed prepared row must reach the response, or the read never used it.
    await model.refresh(sources, span, new AbortController().signal, refresh());
    model.db.run(
      "UPDATE timeline_prepared_work SET ms = ms + 1000 WHERE target = 'scope' AND row_key = 'DEMO'"
    );
    expect(read("project=DEMO&hours=168").totals).not.toEqual(live.totals);
  } finally {
    model.close();
  }
});
