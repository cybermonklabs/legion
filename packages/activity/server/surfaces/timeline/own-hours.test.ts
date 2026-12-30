import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import { rolesSchema, timelineSchema, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { migrate, openModel } from "../../model";
import type { Evidence, Sources } from "../../sources/types";
import { migrations, refresh, routes } from "./index";

const hour = 3_600_000;
const minute = 60_000;
const day = 24 * hour;
const start = Date.UTC(2026, 0, 1);
const lastDay = start + 7 * day;
const end = lastDay + day;
const cut = { from: start, to: end, observedAt: end };
const issues = ["DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5"];
const claimPeriods = [
  { from: start + 4 * day + 2 * hour + 15 * minute, to: start + 4 * day + 2 * hour + 25 * minute },
  { from: lastDay + 45 * minute + 11, to: lastDay + 75 * minute + 21 },
];

type Link = { issue: string; evidence: Evidence[]; claimPeriods?: typeof claimPeriods };
type Session = { host: string; id: string; state?: string; links: Link[] };
const sessions: Session[] = [
  {
    host: "one",
    id: "own",
    links: [
      { issue: "DEMO-1", evidence: ["title"] },
      { issue: "DEMO-2", evidence: ["claim"], claimPeriods: claimPeriods.slice(0, 1) },
    ],
  },
  { host: "one", id: "child", links: [{ issue: "DEMO-1", evidence: ["folder", "parent"] }] },
  {
    host: "one",
    id: "shared",
    links: [
      { issue: "DEMO-1", evidence: ["title"] },
      { issue: "DEMO-2", evidence: ["parent"] },
    ],
  },
  { host: "one", id: "folder", links: [{ issue: "DEMO-2", evidence: ["folder"] }] },
  {
    host: "one",
    id: "timed-claim",
    links: [{ issue: "DEMO-3", evidence: ["claim"], claimPeriods }],
  },
  { host: "one", id: "claimed-child", links: [{ issue: "DEMO-4", evidence: ["claim", "parent"] }] },
  { host: "two", id: "shared", links: [{ issue: "DEMO-5", evidence: ["parent"] }] },
  { host: "one", id: "parked", state: "parked", links: [{ issue: "DEMO-1", evidence: ["title"] }] },
];

function fixture(): Sources {
  return {
    async *issues() {
      for (const key of issues)
        yield {
          key,
          project: "DEMO",
          title: null,
          status: null,
          ancestors: key === "DEMO-1" ? [] : ["DEMO-1"],
        };
    },
    async *memberships() {
      for (const { host, id: sessionId, links } of sessions)
        for (const link of links)
          yield {
            issueKey: link.issue,
            host,
            sessionId,
            title: null,
            role: sessionId === "child" ? "reviewer" : "worker",
            startedAt: link.claimPeriods?.[0]?.from ?? start,
            endedAt: link.claimPeriods?.at(-1)?.to ?? end,
            evidence: link.evidence,
            claimPeriods: link.claimPeriods,
          };
    },
    async *activity() {
      for (const { host, id: sessionId } of sessions)
        yield { host, sessionId, at: lastDay + 40 * minute, count: 1 };
    },
    async *transcriptSpans() {
      for (const { host, id: sessionId } of sessions)
        yield { host, sessionId, from: start, to: end - 1 };
    },
    async *intervalRevisions() {
      for (const { host, id: sessionId } of sessions)
        yield { host, sessionId, revision: "1", certified: true };
    },
    async *intervals() {
      for (const { host, id: sessionId, state = "model" } of sessions)
        yield {
          host,
          sessionId,
          classified: { from: start, to: end },
          intervals: [
            { from: start + 4 * day + 2 * hour, to: start + 4 * day + 3 * hour },
            { from: lastDay, to: lastDay + 2 * hour },
          ].map((period) => ({
            ...period,
            state,
            classifier: workTimeClassification.classifierVersion,
            revision: "1",
          })),
        };
    },
    async *markers() {},
    async coverage() {
      return ["one", "two"].map((host) => ({
        source: "transcripts",
        host,
        through: end,
        state: "complete" as const,
        detail: null,
      }));
    },
    async transcript() {
      return [];
    },
  };
}

const measured = (activeMs: number, sessions: number) => ({ activeMs, sessions });
const windows: { query: Record<string, string>; work: number; claim: number }[] = [
  { query: { hours: "24" }, work: 2 * hour, claim: 30 * minute + 10 },
  { query: { hours: "168" }, work: 3 * hour, claim: 40 * minute + 10 },
  {
    query: {
      from: new Date(lastDay + 30 * minute + 17).toISOString(),
      to: new Date(lastDay + 90 * minute + 51).toISOString(),
    },
    work: hour + 34,
    claim: 30 * minute + 10,
  },
];

test("issue roles partition the row’s own work in three windows and disclose shared sessions once", async () => {
  const sources = fixture();
  const model = openModel(":memory:", migrations);
  try {
    const generation = await model.refresh(sources, cut, AbortSignal.timeout(4000), refresh());
    const handle = createHandler(routes({ model, sources }));
    async function get(path: ApiRoute, query: Record<string, string>) {
      const target = new URL(`http://localhost${path}`);
      target.search = new URLSearchParams({ root: "DEMO-1", ...query }).toString();
      const response = await handle(
        new Request(target, { headers: { "Tailscale-User-Login": "test@example.com" } })
      );
      expect(response.status).toBe(200);
      return response.json();
    }
    for (const { query, work, claim } of windows) {
      const timeline = timelineSchema.parse(await get(apiRoutes.timeline, query));
      expect(timeline.issues.rows.map(({ key }) => key).sort()).toEqual(issues);
      const earlierClaim = query.hours === "168" ? 10 * minute : 0;
      const want = [
        {
          own: measured(2 * work, 2),
          subagents: measured(work, 1),
          sharedSessionMs: earlierClaim > 0 ? 2 * work : work,
        },
        {
          own: measured(work + earlierClaim, earlierClaim > 0 ? 2 : 1),
          subagents: measured(work, 1),
          sharedSessionMs: work + earlierClaim,
        },
        { own: measured(claim, 1), subagents: measured(0, 0), sharedSessionMs: 0 },
        { own: measured(work, 1), subagents: measured(0, 0), sharedSessionMs: 0 },
        { own: measured(0, 0), subagents: measured(work, 1), sharedSessionMs: 0 },
      ];
      for (const [index, key] of issues.entries()) {
        const roles = rolesSchema.parse(
          await get(apiRoutes.timelineRoles, { ...query, issue: key, generation: generation.id })
        );
        expect(roles.issueHours).toEqual(want[index]);
        assert.ok(roles.issueHours);
        const { own, subagents } = roles.issueHours;
        assert.ok(own && subagents);
        expect(timeline.issues.rows.find((row) => row.key === key)?.timeByPart?.work).toBe(
          own.activeMs + subagents.activeMs
        );
      }
      expect(timeline.totals.sessions).toBe(8);
      expect(timeline.totals.timeByPart?.work).toBe(6 * work + claim);
    }
    model.db.run("DELETE FROM timeline_work_generation");
    const roles = rolesSchema.parse(
      await get(apiRoutes.timelineRoles, {
        hours: "24",
        issue: "DEMO-1",
        generation: generation.id,
      })
    );
    expect(roles.issueHours).toEqual({
      own: measured(4 * hour, 2),
      subagents: measured(2 * hour, 1),
      sharedSessionMs: 2 * hour,
    });
    const week = rolesSchema.parse(
      await get(apiRoutes.timelineRoles, {
        hours: "168",
        issue: "DEMO-1",
        generation: generation.id,
      })
    );
    expect(week.issueHours?.sharedSessionMs).toBe(6 * hour);

    model.db.run("DELETE FROM session_work_coverage WHERE host = 'one' AND session_id = 'child'");
    const partial = rolesSchema.parse(
      await get(apiRoutes.timelineRoles, {
        hours: "24",
        issue: "DEMO-1",
        generation: generation.id,
      })
    );
    expect(partial.issueHours).toEqual({
      own: measured(4 * hour, 2),
      subagents: null,
      sharedSessionMs: 2 * hour,
    });

    model.db.run("UPDATE work_hours SET state = 'parked' WHERE host = 'two' AND state = 'model'");
    const waiting = rolesSchema.parse(
      await get(apiRoutes.timelineRoles, {
        hours: "24",
        issue: "DEMO-5",
        generation: generation.id,
      })
    );
    expect(waiting.issueHours).toEqual({
      own: measured(0, 0),
      subagents: measured(0, 0),
      sharedSessionMs: 0,
    });
  } finally {
    model.close();
  }
});

test("an upgraded model drops the retired store split tables", () => {
  const model = openModel(":memory:", [
    {
      id: "issue-time.001",
      sql: "CREATE TABLE issue_time_generation (generation_id TEXT PRIMARY KEY, source_coverage TEXT) WITHOUT ROWID, STRICT",
    },
  ]);
  try {
    const tables = () =>
      model.db
        .query("SELECT name FROM sqlite_schema WHERE type = 'table' AND name GLOB 'issue_time_*'")
        .all();
    expect(tables()).toContainEqual({ name: "issue_time_generation" });
    model.db.run("INSERT INTO issue_time_generation VALUES ('saved', NULL)");
    migrate(model.db, migrations);
    expect(tables()).toEqual([]);
  } finally {
    model.close();
  }
});
