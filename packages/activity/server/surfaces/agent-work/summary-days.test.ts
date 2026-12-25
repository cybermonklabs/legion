import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createHandler } from "../../http";
import { migrate, openModel, surfacePreparation } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import type { WorkSummary } from "./contract";
import { migrations, refresh, routes } from "./index";
import { publishSummaries, rebuildSummaryDays } from "./summary-snapshot";
import { quarterHourMs } from "./window";

const directories = temporaryDirectories("activity-agent-work-summary-days");
const hour = 60 * 60 * 1000;
const day = 24 * hour;
const start = Date.UTC(2026, 0, 2);
const second = start + day;
const third = start + 2 * day;
const fourth = start + 3 * day;
const end = start + 4 * day;
const from = start + 12 * hour;
const to = fourth + 12 * hour;
const claimFrom = second + 6 * hour + 1000;
const claimTo = fourth + 6 * hour + 1000;
const local = "box-a";
const remote = "box-b";
const sessions = [
  [local, "shared", "Claimed session"],
  [remote, "shared", "Remote session"],
  [local, "other", "Third session"],
  [local, "fourth", "Fourth session"],
  [local, "fifth", "Fifth session"],
  [local, "sixth", "Sixth session"],
  [remote, "outside", "Other project"],
] as const;
const store: StoreReader = () => {
  throw new Error("The summary route must use the read model.");
};
const sources: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: "Demo issue", status: null, ancestors: [] };
    yield { key: "OTHER-1", project: "OTHER", title: "Other issue", status: null, ancestors: [] };
  },
  async *memberships() {
    for (const [host, sessionId, title] of sessions) {
      const claimed = host === local && sessionId === "shared";
      yield {
        issueKey: sessionId === "outside" ? "OTHER-1" : "DEMO-1",
        host,
        sessionId,
        title,
        role: null,
        startedAt: start,
        endedAt: end,
        evidence: claimed ? ["claim"] : ["title"],
        ...(claimed && { claimPeriods: [{ from: claimFrom, to: claimTo }] }),
      };
    }
  },
  async *transcriptSpans(cut) {
    for (const [host, sessionId] of sessions) {
      if (
        !cut.sessions ||
        cut.sessions.some((key) => key.host === host && key.sessionId === sessionId)
      )
        yield { host, sessionId, from: start, to: end - 1 };
    }
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [local, remote].map((host) => ({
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

async function summary(handle: (request: Request) => Promise<Response>) {
  const url = new URL("/api/agent-work", "http://localhost");
  url.search = new URLSearchParams({
    project: "DEMO",
    from: new Date(from).toISOString(),
    to: new Date(to).toISOString(),
  }).toString();
  const response = await handle(new Request(url, { headers: { "Tailscale-User-Login": "test" } }));
  expect(response.status).toBe(200);
  return (await response.json()) as WorkSummary;
}

const expected = {
  subagentUsage: {
    sessions: 6,
    median: 2,
    max: 7,
    top: [
      { name: "Reviewer", count: 5 },
      { name: "Builder", count: 3 },
      { name: "Analyst", count: 2 },
      { name: "Architect", count: 2 },
      { name: "Planner", count: 2 },
    ],
  },
  compactionUsage: {
    sessions: 6,
    median: 3.5,
    max: 7,
    top: [
      { host: local, session: "shared", title: "Claimed session", count: 7 },
      { host: remote, session: "shared", title: "Remote session", count: 5 },
      { host: local, session: "other", title: "Third session", count: 4 },
      { host: local, session: "fourth", title: "Fourth session", count: 3 },
      { host: local, session: "fifth", title: "Fifth session", count: 2 },
    ],
  },
};

test("reads whole UTC days from durable distributions and keeps both quarter edges exact", async () => {
  const model = openModel(":memory:", [...migrations, ...timeline.migrations]);
  try {
    const { id } = await model.refresh(
      sources,
      { from: start, to: end, observedAt: end },
      new AbortController().signal
    );
    const { db } = model;
    const insertLaunch = db.query(`INSERT INTO agent_work_launches
      (host, session_id, child_session, started_at, ended_at, name) VALUES (?, ?, ?, ?, NULL, ?)`);
    const insertRole = db.query("INSERT INTO agent_work_launch_roles VALUES (?, ?, ?, ?)");
    let nextChild = 0;
    const launch = (host: string, session: string, at: number, role: string, count = 1) => {
      for (let index = 0; index < count; index++) {
        const child = `child-${nextChild++}`;
        insertLaunch.run(host, session, child, at + index, `Title of ${child}`);
        insertRole.run(host, session, child, role);
      }
    };
    const insertActivity = db.query(`INSERT INTO agent_work_activity
      VALUES (?1, ?2, ?3, ?4, ?5, ?6, 0, NULL, NULL, ?7, ?8)`);
    const compact = (host: string, session: string, at: number, count: number, last = at) =>
      insertActivity.run(
        host,
        session,
        Math.floor(at / quarterHourMs) * quarterHourMs,
        "compaction",
        "Context compacted",
        count,
        at,
        last
      );

    db.transaction(() => {
      db.run(
        `INSERT INTO agent_work_generation (id, buckets_id, complete_from, complete_to, launch_roles_id)
          VALUES (?1, ?1, ?2, ?3, ?1)`,
        [id, start, end]
      );
      launch(local, "shared", claimFrom, "Reviewer", 2);
      launch(local, "shared", second + 7 * hour, "Builder", 2);
      launch(local, "shared", third, "Reviewer");
      launch(local, "shared", third + hour, "Tester");
      launch(local, "shared", claimTo - 1, "Reviewer");
      launch(local, "shared", claimTo, "After claim", 9);
      launch(remote, "shared", from, "Builder");
      launch(remote, "shared", second, "Reviewer");
      launch(remote, "shared", third, "Planner");
      launch(remote, "shared", fourth, "Architect");
      launch(local, "other", second, "Architect");
      launch(local, "other", third, "Tester");
      launch(local, "other", fourth, "Planner");
      launch(local, "fourth", third, "Writer");
      launch(local, "fifth", second, "Analyst");
      launch(local, "sixth", fourth, "Analyst");
      launch(remote, "outside", second, "Other project", 15);
      launch(remote, "shared", from - 1, "Before selection");
      launch(remote, "shared", to, "After selection");

      compact(local, "shared", claimFrom - 1, 8, claimFrom + 1);
      compact(local, "shared", second + 7 * hour, 4);
      compact(local, "shared", third, 2);
      compact(local, "shared", claimTo - 1, 1);
      compact(remote, "shared", from, 1);
      compact(remote, "shared", second, 2);
      compact(remote, "shared", third, 1);
      compact(remote, "shared", fourth, 1);
      compact(local, "other", second, 3);
      compact(local, "other", third, 1);
      compact(local, "fourth", third, 3);
      compact(local, "fifth", second, 2);
      compact(local, "sixth", fourth, 1);
      compact(remote, "outside", second, 15);
      compact(remote, "shared", from - 1, 9);
      compact(remote, "shared", to, 9);
      publishSummaries(db, id, start, end);
    })();

    const handle = createHandler(routes({ model, sources, store }));
    const baseline = await summary(handle);
    expect(baseline.totals).toMatchObject({ subagents: 17, compactions: 22 });
    expect(baseline).toMatchObject(expected);
    expect(baseline.availability.uncertain).toEqual(["compactions"]);

    db.exec(`DROP TABLE agent_work_summary_days;
      DROP TABLE agent_work_summary_day_state;
      DELETE FROM schema_migrations WHERE id = 'agent-work.010';`);
    expect(await summary(handle)).toEqual(baseline);
    expect(rebuildSummaryDays(db, id)).toBe(false);
    migrate(db, migrations);
    expect(rebuildSummaryDays(db, "older-generation")).toBe(false);
    expect(rebuildSummaryDays(db, id)).toBe(true);

    expect(
      db.run("DELETE FROM agent_work_launches WHERE started_at >= ? AND started_at < ?", [
        second,
        fourth,
      ]).changes
    ).toBeGreaterThan(0);
    expect(
      db.run("DELETE FROM agent_work_activity WHERE bucket_at >= ? AND bucket_at < ?", [
        second,
        fourth,
      ]).changes
    ).toBeGreaterThan(0);
    expect(await summary(handle)).toMatchObject(expected);

    db.run("UPDATE agent_work_summary_day_state SET generation_id = 'older-generation'");
    const stale = await summary(handle);
    expect(stale.subagentUsage).toMatchObject({ sessions: 4, median: 1, max: 2 });
    expect(stale.compactionUsage).toMatchObject({ sessions: 3, median: 1, max: 2 });
  } finally {
    model.close();
  }
});

test("registered warm publish applies changed facts, claim bounds and launch roles by session day", async () => {
  let updated = false;
  const child = "review-child";
  const warmSources: Sources = {
    ...sources,
    async *memberships(cut, signal) {
      for await (const link of sources.memberships(cut, signal)) {
        yield updated && link.host === local && link.sessionId === "fifth"
          ? { ...link, evidence: ["claim"], claimPeriods: [{ from: third, to: end }] }
          : link;
      }
    },
    async *changedSessions() {
      yield { host: local, sessionId: "shared" };
      yield { host: local, sessionId: "fifth" };
      yield { host: remote, sessionId: child };
    },
  };
  const warmStore: StoreReader = async function* (sql, params, decode) {
    const hosts = params.hosts as readonly string[];
    const selected = params.sessions as readonly string[];
    const includes = (host: string, sessionId: string) =>
      selected?.some((id, i) => id === sessionId && hosts[i] === host);
    const activities = [
      ["shared", second + 7 * hour, "compaction", updated ? 7 : 2],
      ["fifth", claimFrom, "command", 3],
      ["other", third, "compaction", 4],
      ["other", third, "command", 5],
    ] as const;
    const within = (at: number) => Number(params.from) <= at && at < Number(params.to);
    if (sql.includes("sumOrNull(f.durationMs)")) {
      for (const [sessionId, at, kind, count] of activities) {
        const bucketAt = Math.floor(at / quarterHourMs) * quarterHourMs;
        if (
          !includes(local, sessionId) ||
          !within(bucketAt) ||
          bucketAt < Number(params.bucketFrom)
        )
          continue;
        yield decode({
          host: local,
          sessionId,
          bucketAt,
          kind,
          name: kind === "command" ? "git" : "Context compacted",
          count,
          timed: 0,
          durationMs: null,
          outputTokens: null,
          channel: null,
          peerSession: null,
          firstAt: at,
          lastAt: at,
        });
      }
    } else if (
      sql.includes("session_id AS id, title") &&
      includes(remote, "shared") &&
      within(second)
    ) {
      yield decode({
        host: remote,
        sessionId: "shared",
        id: child,
        title: "Review API",
        role: updated ? "Planner" : "Reviewer",
        at: second,
        endedAt: null,
        format: "omp",
      });
    } else if (sql.includes("FROM events.session_batches AS b") && updated) {
      yield decode({ host: local, sessionId: "shared" });
      yield decode({ host: remote, sessionId: child });
    } else if (
      updated &&
      sql.includes("SELECT DISTINCT host, sessionId FROM (") &&
      sql.includes("FROM transcripts.resets FINAL")
    ) {
      yield decode({ host: remote, sessionId: child });
    } else if (sql.includes("AS launchTouched") && includes(local, "shared")) {
      const at = second + 7 * hour;
      yield decode({
        host: local,
        sessionId: "shared",
        partAt: at,
        earliestAt: at,
        wholeSession: 0,
        launchTouched: 0,
        replayTouched: 1,
      });
    } else if (sql.includes("AS parentSession") && includes(remote, child)) {
      yield decode({
        host: remote,
        sessionId: child,
        parentSession: "shared",
        at: second,
        endedAt: null,
        title: "Review API",
        role: "Planner",
      });
    } else if (selected === undefined) {
      if (
        sql.includes("FROM transcripts.tool_calls") ||
        sql.includes("FROM transcripts.messages")
      ) {
        for (const [sessionId, at] of activities)
          if (within(at)) yield decode({ host: local, sessionId });
      } else if (sql.includes("FROM transcripts.sessions") && within(second)) {
        yield decode({ host: remote, sessionId: "shared" });
      }
    }
  };
  const model = registerSurfaces([{ migrations, refresh, routes }, timeline], warmStore).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    const signal = new AbortController().signal;
    const handle = createHandler(routes({ model, sources: warmSources, store }));
    await model.refresh(warmSources, { from: start, to: end, observedAt: end }, signal);
    while (true) {
      const completeFrom = surfacePreparation(model.db, "agent-work")?.completeFrom;
      if (completeFrom === null) break;
      if (completeFrom === undefined) throw new Error("The foreground did not publish Agent work.");
      await model.fillHistory(Date.now() + 60_000, signal);
      const next = surfacePreparation(model.db, "agent-work")?.completeFrom;
      expect(next === null || (next !== undefined && next < completeFrom)).toBe(true);
    }
    const before = await summary(handle);
    expect(before.totals).toMatchObject({ subagents: 1, compactions: 6, commands: 8 });
    expect(before.subagentUsage?.top).toEqual([{ name: "Reviewer", count: 1 }]);
    expect(
      model.db
        .query(`SELECT command_starts FROM agent_work_summary_days
        WHERE scope_kind = 'project' AND scope_id = 'DEMO' AND day_at = ?
          AND host = ? AND session_id = 'fifth'`)
        .get(second, local)
    ).toEqual({ command_starts: 3 });

    model.db.exec(`CREATE TEMP TRIGGER keep_unaffected_agent_work_day
      BEFORE DELETE ON agent_work_summary_days WHEN old.day_at = ${third} BEGIN
        SELECT RAISE(ABORT, 'an unchanged UTC day was rebuilt');
      END`);
    updated = true;
    const { id } = await model.refresh(
      warmSources,
      { from: start, to: end, observedAt: end + 1 },
      signal
    );
    expect((await summary(handle)).totals.subagents).toBe(0);
    expect(
      model.db
        .query(`SELECT 1 FROM temp.agent_work_refresh_quarters
        WHERE (host = ?1 AND session_id = 'shared') OR (host = ?2 AND session_id = 'fifth')`)
        .get(remote, local)
    ).toBeNull();
    await model.fillHistory(Date.now() + 60_000, signal);
    const after = await summary(handle);
    expect(after.receipt.generation).toBe(id);
    expect(after.totals).toMatchObject({ subagents: 1, compactions: 11, commands: 5 });
    expect(after.subagentUsage?.top).toEqual([{ name: "Planner", count: 1 }]);
    expect(after.compactionUsage).toMatchObject({ sessions: 2, median: 5.5, max: 7 });
    expect(
      model.db
        .query(`SELECT launch_roles, command_starts, compactions FROM agent_work_summary_days
        WHERE scope_kind = 'project' AND scope_id = 'DEMO' AND day_at = ? ORDER BY host`)
        .all(second)
    ).toEqual([
      { launch_roles: "{}", command_starts: 0, compactions: 7 },
      { launch_roles: '{"Planner":1}', command_starts: 0, compactions: 0 },
    ]);
  } finally {
    model.close();
  }
});
