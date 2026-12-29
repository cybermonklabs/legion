import { expect, spyOn, test } from "bun:test";
import { markersSchema, timelineSchema } from "../../shared/timeline";
import { createHandler } from "../http";
import { withSelection } from "../selection";
import type { MarkerRecord, ReadCut, Sources } from "../sources/types";
import { readModel as readAskModel } from "../surfaces/ask/read";
import { routes } from "../surfaces/timeline";
import { TimelineRead } from "../surfaces/timeline/read";
import { migrations } from "../surfaces/timeline/storage";
import { type Model, openModel } from "./index";
import { IssueTimelineReadError } from "./issue-timeline";

test.each(["project", "repository", "repository with rejected update", "legacy project"] as const)(
  "holds saved Timeline marks after the source withdraws %s visibility proof",
  async (scope) => {
    const model = openModel(":memory:", migrations);
    let proved = true;
    let failEarlier = false;
    let publicIssueKey = "DEMO-1";
    const savedStage = {
      id: "stage-native",
      at: 20,
      kind: "stage.review",
      label: "Review",
      href: null,
    };
    const savedPull = {
      id: "pull-example/widgets-7-opened",
      at: 30,
      kind: "pull.opened",
      label: "#7 opened",
      href: "https://github.com/example/widgets/pull/7",
    };
    const data: Sources = {
      async *issues() {
        if (failEarlier) throw new Error("Issue read failed");
        yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
      },
      async visibleProjects() {
        return !proved && (scope === "project" || scope === "legacy project")
          ? []
          : [{ project: "DEMO", issueKey: publicIssueKey }];
      },
      async *memberships() {},
      async *activity() {},
      async *intervals() {},
      markers() {
        if (!proved && scope === "repository") throw new Error("Marker read failed");
        return (async function* () {})();
      },
      async coverage() {
        return [];
      },
      async transcript() {
        return [];
      },
      async issueTimeline(cut) {
        const observedAt = cut.observedAt ?? 0;
        if (!proved)
          return scope === "project"
            ? null
            : {
                base: scope === "repository with rejected update" ? "saved" : null,
                checkpoint: {
                  cursor: "withdrawn",
                  visibilityGeneration: "repository-withdrawn",
                  observedAt,
                },
                replacements: [],
              };
        return {
          base: null,
          checkpoint: { cursor: "saved", visibilityGeneration: "visible", observedAt },
          replacements: [
            {
              project: "DEMO",
              issueKey: "DEMO-1",
              version: "saved",
              marks: [savedStage, savedPull],
            },
          ],
        };
      },
    };
    if (scope === "legacy project") {
      delete data.issueTimeline;
      data.markers = async function* () {
        yield { ...savedPull, issueKey: "DEMO-1" };
      };
      data.stageMarkers = async function* () {
        yield { ...savedStage, issueKey: "DEMO-1" };
      };
    }
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: createHandler(routes({ model, sources: data })),
    });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const headers = { "Tailscale-User-Login": "operator@example.com" };
    try {
      const saved = await model.refresh(data, first, signal());
      const get = async (generation: string) => {
        const query = `issue=DEMO-1&root=DEMO-1&hours=24&generation=${generation}`;
        const response = await fetch(new URL(`/api/timeline/markers?${query}`, server.url), {
          headers,
        });
        expect(response.status).toBe(200);
        return markersSchema.parse(await response.json());
      };
      const getLane = async (generation: string) => {
        const query = `root=DEMO-1&hours=24&generation=${generation}`;
        const response = await fetch(new URL(`/api/timeline?${query}`, server.url), { headers });
        expect(response.status).toBe(200);
        return timelineSchema.parse(await response.json()).issues.rows.map(({ marks }) => marks);
      };
      const readIssueEvents = () =>
        readAskModel(model, {
          generation: saved.id,
          statements: [],
          explore: {
            tables: [{ name: "issue_events", sql: "SELECT id FROM visible_markers", params: {} }],
            rows: [],
            sql: "SELECT id FROM issue_events ORDER BY id",
            limit: 2,
          },
        });
      const allowed = await get(saved.id);
      expect(allowed.markers.rows.map(({ id }) => id)).toEqual([
        "stage-native",
        "pull-example/widgets-7-opened",
      ]);
      expect(await getLane(saved.id)).toEqual([[{ bucket: 0, kind: "pull.opened" }]]);
      expect(readIssueEvents().explore?.rows).toEqual([
        { id: "pull-example/widgets-7-opened" },
        { id: "stage-native" },
      ]);
      if (scope === "legacy project") {
        failEarlier = true;
        await expect(model.refresh(data, second, signal())).rejects.toThrow("reading issues");
        const stillVisible = await get(saved.id);
        expect(stillVisible.markers.rows).toEqual(allowed.markers.rows);
        expect(stillVisible.receipt.coverage).toContainEqual(
          expect.objectContaining({
            source: "issue timeline visibility",
            state: "unknown",
            code: "no_coverage_record",
          })
        );
      }
      if (scope === "project") {
        publicIssueKey = "DEMO-2";
        failEarlier = true;
        await expect(model.refresh(data, second, signal())).rejects.toThrow("reading issues");
        expect((await get(saved.id)).markers.rows).toEqual(allowed.markers.rows);
        expect(await getLane(saved.id)).toEqual([[{ bucket: 0, kind: "pull.opened" }]]);
        failEarlier = false;
      }
      proved = false;
      const refused = expect(model.refresh(data, second, signal())).rejects;
      if (scope === "project" || scope === "repository with rejected update")
        await refused.toMatchObject({ cause: expect.any(IssueTimelineReadError) });
      else await refused.toThrow(scope === "repository" ? "reading markers" : "reading issues");
      const held = await get(saved.id);
      expect(held.markers).toEqual({ rows: [], next: null });
      expect(held.receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "issue timeline visibility",
          state: "unknown",
          through: null,
          code: "visibility_proof_lost",
        })
      );
      expect(held.receipt.generation).toBe(saved.id);
      expect(checkpoint(model)).toEqual(
        scope === "legacy project" ? null : { cursor: "saved", observed_at: first.observedAt }
      );
      expect(marks(model)).toEqual(["pull-example/widgets-7-opened", "stage-native"]);
      expect(await getLane(saved.id)).toEqual([[]]);
      expect(readIssueEvents).toThrow("The result is unknown");

      failEarlier = true;
      await expect(model.refresh(data, second, signal())).rejects.toThrow("reading issues");
      expect((await get(saved.id)).markers).toEqual({ rows: [], next: null });

      failEarlier = false;
      proved = true;
      const repaired = await model.refresh(data, second, signal());
      expect((await get(repaired.id)).markers.rows).toEqual(allowed.markers.rows);
    } finally {
      errors.mockRestore();
      await server.stop(true);
      model.close();
    }
  }
);

const signal = () => new AbortController().signal;
const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 10, to: 130, observedAt: 300 };
const stage = { id: "stage-history", at: 20, kind: "stage.testing", label: "pass", href: null };
const pull = { id: "pull-old-opened", at: 30, kind: "pull.opened", label: "opened", href: null };
const future = { id: "pull-new-opened", at: 110, kind: "pull.opened", label: "opened", href: null };
const old = { project: "DEMO", issueKey: "DEMO-1", version: "only", marks: [stage, pull, future] };
const empty = { project: "DEMO", issueKey: "DEMO-1", version: "empty", marks: [] };
const marks = (model: Model) =>
  model.db.query("SELECT id FROM markers ORDER BY id").values().flat();
const checkpoint = (model: Model) =>
  model.db.query("SELECT cursor, observed_at FROM issue_timeline_checkpoint").get();

test("the writer replaces both mark sets and the checkpoint only after a certified read", async () => {
  const model = openModel(":memory:", migrations);
  const cold = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  let mode: "initial" | "unchanged" | "stale" | "missing" | "empty" | "hide" = "initial";
  const reads: Array<string | null> = [];
  const fixture = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers(cut: ReadCut): AsyncIterable<MarkerRecord> {
      if (cut.includePullMarks !== false) yield { ...pull, issueKey: "DEMO-1" };
    },
    async *stageMarkers() {
      yield { ...stage, issueKey: "DEMO-1" };
    },
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
    async issueTimeline(cut: ReadCut, previous: { cursor: string } | null) {
      const base = previous?.cursor ?? null;
      reads.push(base);
      if (mode === "missing") return null;
      if (cut.observedAt === undefined) throw new Error("The writer omitted the observation.");
      return {
        base: mode === "hide" ? null : base,
        checkpoint: {
          cursor: mode === "hide" ? "hidden" : mode === "empty" ? "cleared" : "kept",
          visibilityGeneration: mode === "hide" || mode === "stale" ? "changed" : "same",
          observedAt: mode === "stale" ? first.observedAt : cut.observedAt,
        },
        replacements: mode === "hide" ? [] : mode === "empty" ? [empty] : base ? [] : [old],
      };
    },
  } satisfies Sources;
  const receipt = () =>
    withSelection(
      model,
      {
        scope: { kind: "all" },
        window: { from: new Date(first.from).toISOString(), to: new Date(first.to).toISOString() },
      },
      (selection) => new TimelineRead(model, selection).coverage()
    );
  const visibility = () =>
    receipt().coverage.find(({ source }) => source === "issue timeline visibility");
  try {
    const legacy = await model.refresh({ ...fixture, issueTimeline: undefined }, first, signal());
    expect(marks(model)).toEqual(["pull-old-opened", "stage-history"]);
    expect(visibility()).toMatchObject({
      state: "unknown",
      through: null,
      detail: expect.any(String),
    });
    expect(checkpoint(model)).toBeNull();
    model.db.run("DELETE FROM coverage WHERE source = 'issue timeline visibility'");
    model.db.run("SAVEPOINT before_timeline_migration");
    model.db.run("DROP TABLE issue_timeline_checkpoint");
    const legacyVisibility = visibility();
    model.db.run("ROLLBACK TO before_timeline_migration");
    model.db.run("RELEASE before_timeline_migration");
    expect(legacyVisibility).toMatchObject({ state: "unknown", detail: expect.any(String) });

    mode = "missing";
    await expect(model.refresh(fixture, second, signal())).rejects.toMatchObject({
      cause: expect.any(IssueTimelineReadError),
    });
    expect(model.current()?.id).toBe(legacy.id);
    expect(marks(model)).toEqual(["pull-old-opened", "stage-history"]);
    expect(receipt().generation).toBe(legacy.id);
    expect(visibility()).toEqual(legacyVisibility);
    mode = "initial";
    await model.refresh(fixture, first, signal());
    expect(reads).toEqual([null, null]);
    expect(checkpoint(model)).toEqual({ cursor: "kept", observed_at: 200 });
    expect(visibility()).toBeUndefined();

    mode = "unchanged";
    const kept = await model.refresh(fixture, second, signal());
    expect(reads).toEqual([null, null, "kept"]);
    expect(marks(model)).toEqual(["pull-new-opened", "pull-old-opened", "stage-history"]);
    mode = "stale";
    await expect(model.refresh(fixture, second, signal())).rejects.toMatchObject({
      cause: expect.any(IssueTimelineReadError),
    });
    expect(model.current()?.id).toBe(kept.id);
    expect(checkpoint(model)).toEqual({ cursor: "kept", observed_at: 300 });
    expect(marks(model)).toEqual(["pull-new-opened", "pull-old-opened", "stage-history"]);
    expect(visibility()).toBeUndefined();
    expect(model.db.query("SELECT id FROM visible_markers ORDER BY id").values().flat()).toEqual([
      "pull-new-opened",
      "pull-old-opened",
      "stage-history",
    ]);
    mode = "missing";
    await expect(model.refresh(fixture, second, signal())).rejects.toMatchObject({
      cause: expect.any(IssueTimelineReadError),
    });
    expect(model.current()?.id).toBe(kept.id);
    expect(checkpoint(model)).toEqual({ cursor: "kept", observed_at: 300 });
    expect(receipt().refreshError).toEqual(expect.any(String));
    expect(visibility()).toBeUndefined();
    expect(model.db.query("SELECT id FROM visible_markers ORDER BY id").values().flat()).toEqual([
      "pull-new-opened",
      "pull-old-opened",
      "stage-history",
    ]);

    mode = "empty";
    await model.refresh(fixture, second, signal());
    await cold.refresh(fixture, second, signal());
    expect(checkpoint(model)).toEqual({ cursor: "cleared", observed_at: 300 });
    expect(marks(model)).toEqual([]);
    expect(marks(model)).toEqual(marks(cold));

    mode = "hide";
    await model.refresh(fixture, second, signal());
    expect(checkpoint(model)).toEqual({ cursor: "hidden", observed_at: 300 });
    expect(model.db.query("SELECT issue_key FROM issue_timeline_versions").all()).toEqual([]);
  } finally {
    errors.mockRestore();
    cold.close();
    model.close();
  }
});

test("public history after an issue moves projects keeps one rendered mark per ID", async () => {
  const model = openModel(":memory:");
  const data: Sources = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
    async issueTimeline() {
      return {
        base: null,
        checkpoint: {
          cursor: "first",
          visibilityGeneration: "shown",
          observedAt: first.observedAt,
        },
        replacements: [
          old,
          {
            project: "FORMER",
            issueKey: "DEMO-1",
            version: "former",
            marks: [
              { ...stage, label: "former copy" },
              { ...pull, at: 35 },
            ],
          },
        ],
      };
    },
  };
  try {
    await model.refresh(data, first, signal());
    const shown = withSelection(
      model,
      {
        scope: { kind: "all" },
        window: { from: new Date(first.from).toISOString(), to: new Date(first.to).toISOString() },
      },
      (selection) => new TimelineRead(model, selection).markers("DEMO-1", null, null, null, 50)
    );
    expect(shown.map(({ id, at, label }) => [id, at, label])).toEqual([
      ["stage-history", 20, "pass"],
      ["pull-old-opened", 35, "opened"],
    ]);
  } finally {
    model.close();
  }
});
