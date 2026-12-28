import { expect, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { type RoleRow, rolesSchema, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import { withSelection } from "../../selection";
import type { Sources } from "../../sources/types";
import { migrations, refresh, routes } from ".";
import { TimelineRead } from "./read";

const from = Date.parse("2025-01-01T00:00:00.000Z");
const to = from + 3_600_000;
const host = "role-host";
const window = { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
const headers = { "Tailscale-User-Login": "operator" };

const fixture = Array.from({ length: 53 }, (_, i) => ({
  role: i === 52 ? null : `role-${String(i).padStart(2, "0")}`,
  sessionId: `session-${i}`,
  work: i === 52 ? null : ((i % 26) + 1) * 1_000,
}));
const byEffortThenName = fixture
  .map(({ role, work }) => ({ name: role ?? "(not recorded)", work }))
  .sort(
    (a, b) => (b.work ?? 0) - (a.work ?? 0) || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0)
  );

const sources: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: "Issue", status: "open", ancestors: [] };
  },
  async *memberships() {
    for (const { role, sessionId } of fixture)
      yield {
        issueKey: "DEMO-1",
        host,
        sessionId,
        title: null,
        role,
        startedAt: from,
        endedAt: to,
        evidence: ["title"],
      };
  },
  experimentHosts: { modern: host, legacy: null },
  async *experiments() {
    for (const { role, sessionId } of fixture)
      yield {
        experimentId: "big",
        host,
        sessionId,
        title: null,
        role,
        startedAt: from,
        endedAt: to,
        evidence: "experiment_path",
      };
  },
  async *activity() {
    for (const { sessionId } of fixture) yield { host, sessionId, at: from + 1, count: 1 };
  },
  async *transcriptSpans() {
    for (const { sessionId } of fixture) yield { host, sessionId, from, to: from + 60_000 };
  },
  async *intervalRevisions() {
    for (const { sessionId, work } of fixture)
      if (work !== null) yield { host, sessionId, revision: "1", certified: true };
  },
  async *intervals() {
    for (const { sessionId, work } of fixture) {
      if (work === null) continue;
      yield {
        host,
        sessionId,
        classified: { from, to: from + work },
        intervals: [
          {
            from,
            to: from + work,
            state: "model",
            classifier: workTimeClassification.classifierVersion,
            revision: "1",
          },
        ],
      };
    }
  },
  async *markers() {},
  async coverage() {
    return [
      { source: "transcripts", host, through: to, state: "complete", detail: null },
      { source: "intervals", host, through: to, state: "complete", detail: null },
    ];
  },
  async transcript() {
    return [];
  },
};

async function withRoles(
  run: (
    get: (params: Record<string, string>) => Promise<Response>,
    unbounded: (selection: Selection, key: string) => RoleRow[]
  ) => Promise<void>
) {
  const model = openModel(":memory:", migrations);
  try {
    const generation = await model.refresh(
      sources,
      { from, to },
      new AbortController().signal,
      refresh()
    );
    const handle = createHandler(routes({ model, sources }));
    const get = (params: Record<string, string>) => {
      const url = new URL("http://activity.test/api/timeline/roles");
      url.search = new URLSearchParams({
        ...window,
        ...params,
        generation: generation.id,
      }).toString();
      return handle(new Request(url, { headers }));
    };
    const unbounded = (selection: Selection, key: string) =>
      withSelection(model, selection, (read) =>
        new TimelineRead(model, read)
          .roles(key, null, Number.POSITIVE_INFINITY)
          .roles.map(({ effort: _, ...row }) => row)
      );
    await run(get, unbounded);
  } finally {
    model.close();
  }
}

async function pages(
  get: (params: Record<string, string>) => Promise<Response>,
  params: Record<string, string>
) {
  const first = await get(params);
  expect(first.status).toBe(200);
  const head = rolesSchema.parse(await first.json());
  expect(typeof head.roles.next).toBe("string");
  const second = await get({ ...params, cursor: head.roles.next ?? "" });
  expect(second.status).toBe(200);
  const tail = rolesSchema.parse(await second.json());
  return { head, tail };
}

// Fails if the roles read returns every role at once (the read is unbounded), orders them by name
// instead of by active effort, counts only the page's roles, drops the sessions with no recorded
// role from a page, shows unmeasured work as zero, or measures a page's roles differently from
// one read of all of them.
test("the roles read pages 50 roles by active effort, with the number of roles, and its pages join to the unbounded rows", async () => {
  await withRoles(async (get, unbounded) => {
    const { head, tail } = await pages(get, { experiment: "big", experimentId: "big" });
    expect([head.roles.rows.length, head.total]).toEqual([50, fixture.length]);
    expect([tail.roles.rows.length, tail.roles.next, tail.total]).toEqual([
      3,
      null,
      fixture.length,
    ]);
    const joined = [...head.roles.rows, ...tail.roles.rows];
    expect(
      joined.map(({ role, sessions, timeByPart }) => [role, sessions, timeByPart?.work ?? null])
    ).toEqual(byEffortThenName.map(({ name, work }) => [name, 1, work]));
    expect(joined.at(-1)).toMatchObject({ timeByPart: null, partialWorkSessions: 1 });
    expect(unbounded({ scope: { kind: "experiments", ids: ["big"] }, window }, "big")).toEqual(
      joined
    );
  });
});

// Fails if an issue's own and subagent hours count only the roles on the page.
test("each page of an issue's roles keeps the issue's hours over all its sessions", async () => {
  await withRoles(async (get, unbounded) => {
    const { head, tail } = await pages(get, { root: "DEMO-1", issue: "DEMO-1" });
    const measured = fixture.filter(({ work }) => work !== null);
    const issueHours = {
      own: {
        activeMs: measured.reduce((sum, { work }) => sum + (work ?? 0), 0),
        sessions: measured.length,
      },
      subagents: { activeMs: 0, sessions: 0 },
      sharedSessionMs: 0,
    };
    expect([head.issueHours, tail.issueHours]).toEqual([issueHours, issueHours]);
    expect([...head.roles.rows, ...tail.roles.rows]).toEqual(
      unbounded({ scope: { kind: "roots", roots: ["DEMO-1"] }, window }, "DEMO-1")
    );
  });
});
