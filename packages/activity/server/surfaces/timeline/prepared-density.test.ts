import { expect, spyOn, test } from "bun:test";
import { selectionFrom, selectionParams } from "../../../shared/contract";
import { rolesSchema, timelineSchema } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import { openModel } from "../../model";
import { iso, withSelection } from "../../selection";
import type { Sources } from "../../sources/types";
import { routes } from ".";
import { preparedIssueDensity } from "./prepared-density";
import { TimelineRead } from "./read";
import { migrations, refresh } from "./storage";

test("Timeline migrations keep the detail indexes and drop the stored-span index", () => {
  const model = openModel(":memory:", migrations);
  try {
    const indexes = model.db.query<{ columns: string }, [string]>(`
      SELECT group_concat(info.name, ',' ORDER BY info.seqno) AS columns
      FROM pragma_index_list(?) indexes, pragma_index_info(indexes.name) info
      GROUP BY indexes.name
    `);
    expect(indexes.all("markers").map(({ columns }) => columns)).toEqual(
      expect.arrayContaining(["issue_key,at,kind", "issue_key,at,id"])
    );
    const memberships = indexes.all("memberships").map(({ columns }) => columns);
    expect(memberships).toContain("issue_key,role,started_at,host,session_id");
    expect(memberships).not.toContain("issue_key,host,session_id,started_at,ended_at");
  } finally {
    model.close();
  }
});

const minute = 60_000;
const hour = 60 * minute;
const to = 8 * 24 * hour + 123;
const day = to - 24 * hour;
const week = to - 168 * hour;
const span = { from: to - 192 * hour, to, observedAt: to };
const keys = ["DEMO-1", "DEMO-2", "DEMO-3"];

const sources: Sources = {
  async *issues() {
    for (const key of keys)
      yield { key, project: "DEMO", title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const [issueKey, host, sessionId, startedAt, endedAt] of [
      ["DEMO-1", "alpha", "same", week, null],
      ["DEMO-1", "beta", "same", day + 1, null],
      ["DEMO-2", "alpha", "same", week, null],
      ["DEMO-1", "alpha", "ended-at-day", week, day],
      ["DEMO-1", "alpha", "starts-at-to", to, null],
      ["DEMO-3", "alpha", "quiet", week, null],
    ] as const) {
      yield {
        issueKey,
        host,
        sessionId,
        startedAt,
        endedAt,
        title: null,
        role: null,
        evidence: ["title", "parent"],
      };
    }
  },
  async *activity() {
    for (const [host, sessionId, points] of [
      ["alpha", "same", [week - 1, week, day - 1, day, day + 1, day + 9 * minute, to - 1, to]],
      ["beta", "same", [day, day + 9 * minute]],
      ["alpha", "ended-at-day", [day]],
      ["alpha", "starts-at-to", [to - 1]],
    ] as const) {
      for (const at of points) yield { host, sessionId, at, count: 7 };
    }
  },
  async *markers() {},
  async *intervals() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

// Each session's observed span comes from its activity here. The stored spans of `ended-at-day`
// and `starts-at-to` do not cover their points, and `quiet` has none.
test("publish counts one session per issue and bucket inside each exact window", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const generation = await model.refresh(sources, span, new AbortController().signal, refresh());
    const read = (from: number, bucket: number, issueKeys: string[] = keys) =>
      preparedIssueDensity(model.db, generation.id, from, to, bucket, issueKeys);
    expect(read(day, 9 * minute)).toEqual([
      { rowKey: "DEMO-1", bucket: 0, count: 3 },
      { rowKey: "DEMO-1", bucket: 1, count: 2 },
      { rowKey: "DEMO-1", bucket: 159, count: 2 },
      { rowKey: "DEMO-2", bucket: 0, count: 1 },
      { rowKey: "DEMO-2", bucket: 1, count: 1 },
      { rowKey: "DEMO-2", bucket: 159, count: 1 },
    ]);
    expect(read(week, hour)).toEqual([
      { rowKey: "DEMO-1", bucket: 0, count: 1 },
      { rowKey: "DEMO-1", bucket: 143, count: 1 },
      { rowKey: "DEMO-1", bucket: 144, count: 3 },
      { rowKey: "DEMO-1", bucket: 167, count: 2 },
      { rowKey: "DEMO-2", bucket: 0, count: 1 },
      { rowKey: "DEMO-2", bucket: 143, count: 1 },
      { rowKey: "DEMO-2", bucket: 144, count: 1 },
      { rowKey: "DEMO-2", bucket: 167, count: 1 },
    ]);
    expect(read(day, 9 * minute, ["DEMO-3"])).toEqual([]);
    expect(read(day, 9 * minute, ["DEMO-3", "DEMO-999"])).toBeUndefined();
    expect(read(day, 10 * minute)).toBeUndefined();
  } finally {
    model.close();
  }
});

test("ordinary Timeline URLs use prepared density at the published cut", async () => {
  const model = openModel(":memory:", migrations);
  const now = spyOn(Date, "now").mockReturnValue(to + 1_000);
  try {
    const generation = await model.refresh(sources, span, new AbortController().signal, refresh());
    proveMembership(model, to, ["memberships"]);
    const handle = createHandler(routes({ model, sources }));
    const get = (path: string, params: URLSearchParams) =>
      handle(
        new Request(`http://localhost/api/timeline${path}?${params}`, {
          headers: { "Tailscale-User-Login": "operator" },
        })
      );

    // Make the prepared and indexed reads observably different for this fixture only.
    model.db.run("UPDATE timeline_issue_density SET count = 999");
    for (const [query, start] of [
      ["root=DEMO-1", day],
      ["root=DEMO-1&hours=24", day],
      ["root=DEMO-1&hours=168", week],
    ] as const) {
      const params = selectionParams(selectionFrom(new URLSearchParams(query)));
      const response = await get("", params);
      expect(response.status).toBe(200);
      const data = timelineSchema.parse(await response.json());
      expect(Math.max(...(data.issues.rows[0]?.buckets ?? []))).toBe(999);
      expect(data.receipt.window).toEqual({ from: iso(start), to: iso(to) });
      expect(data.receipt.coverage).toContainEqual(
        expect.objectContaining({ source: "read model", state: "complete" })
      );

      params.set("issue", "DEMO-1");
      params.set("generation", generation.id);
      const details = await get("/roles", params);
      expect(details.status).toBe(200);
      expect(rolesSchema.parse(await details.json()).receipt).toMatchObject({
        generation: generation.id,
        scope: data.receipt.scope,
        window: data.receipt.window,
      });
    }

    const historical = { from: iso(day + 1), to: iso(to - 1) };
    const explicit = selectionParams(
      selectionFrom(new URLSearchParams({ root: "DEMO-1", ...historical }))
    );
    const response = await get("", explicit);
    expect(response.status).toBe(200);
    const data = timelineSchema.parse(await response.json());
    expect(data.receipt.window).toEqual(historical);
    expect(Math.max(...(data.issues.rows[0]?.buckets ?? []))).toBe(2);
  } finally {
    now.mockRestore();
    model.close();
  }
});

test("shifted and clipped windows use exact reads when no prepared window matches", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const generation = await model.refresh(sources, span, new AbortController().signal, refresh());
    proveMembership(model, to, ["memberships"]);
    const shifted = { from: day - 1, to: to - 1 };
    expect(
      preparedIssueDensity(model.db, generation.id, shifted.from, shifted.to, 9 * minute, keys)
    ).toBeUndefined();
    withSelection(
      model,
      { scope: { kind: "all" }, window: { from: iso(shifted.from), to: iso(shifted.to) } },
      (selection) => {
        const read = new TimelineRead(model, selection);
        const totals = read.totals(true).buckets;
        expect(totals.slice(0, 2)).toEqual([3, 2]);
        expect(totals.at(-1)).toBe(0);
        expect(read.issueMeasures(["DEMO-3"]).get("DEMO-3")).toBeUndefined();
      }
    );
    const short = await model.refresh(
      sources,
      { ...span, from: day + 1 },
      new AbortController().signal,
      refresh()
    );
    expect(preparedIssueDensity(model.db, short.id, day, to, 9 * minute, keys)).toBeUndefined();
    expect(
      preparedIssueDensity(model.db, short.id, short.from, to, 9 * minute, keys)
    ).toBeUndefined();
  } finally {
    model.close();
  }
});

test("publication by an older artifact cannot reuse prepared rows from another generation", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const signal = new AbortController().signal;
    const first = await model.refresh(sources, span, signal, refresh());
    expect(preparedIssueDensity(model.db, first.id, day, to, 9 * minute, keys)).toHaveLength(6);
    const oldArtifact = await model.refresh(sources, span, signal);
    for (const { id } of [first, oldArtifact])
      expect(preparedIssueDensity(model.db, id, day, to, 9 * minute, keys)).toBeUndefined();
    const current = await model.refresh(
      { ...sources, async *activity() {} },
      span,
      signal,
      refresh()
    );
    expect(preparedIssueDensity(model.db, current.id, day, to, 9 * minute, keys)).toEqual([]);
  } finally {
    model.close();
  }
});
