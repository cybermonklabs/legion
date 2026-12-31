import { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { markersSchema, timelineSchema } from "../../shared/timeline";
import { createHandler } from "../http";
import { withSelection } from "../selection";
import type { MarkerRecord, ReadCut, Sources } from "../sources/types";
import { exploreTables } from "../surfaces/ask/evidence";
import { readModel as readAskModel } from "../surfaces/ask/read";
import { checkReplayEvidence } from "../surfaces/ask/replay";
import { routes } from "../surfaces/timeline";
import { TimelineRead } from "../surfaces/timeline/read";
import { migrations } from "../surfaces/timeline/storage";
import { type Model, openModel, openReadModel } from "./index";
import {
  answerWithholds,
  IssueTimelineReadError,
  issueTimelineReplayVisibility,
  issueTimelineVisibility,
  withheldSessionSql,
} from "./issue-timeline";
import { migrate } from "./schema";

async function expectMarkerDenial(response: Response) {
  expect(response.status).toBe(403);
  expect(await response.json()).toEqual({
    error: { code: "access_denied", message: "Current access could not be verified." },
  });
}

function savedMarkerView(model: Model, issue: string) {
  return withSelection(
    model,
    { scope: { kind: "roots", roots: [issue] }, window: { hours: 24 } },
    (selection) => {
      const read = new TimelineRead(model, selection, issue);
      return {
        ids: read.markers(issue, null, null, null, 50).map(({ id }) => id),
        receipt: read.coverage({ issue }),
      };
    }
  );
}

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
      const request = (generation: string) => {
        const query = `issue=DEMO-1&root=DEMO-1&hours=24&generation=${generation}`;
        return fetch(new URL(`/api/timeline/markers?${query}`, server.url), { headers });
      };
      const get = async (generation: string) => {
        const response = await request(generation);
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
      await expectMarkerDenial(await request(saved.id));
      const held = savedMarkerView(model, "DEMO-1");
      expect(held.ids).toEqual([]);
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
      expect(readIssueEvents).toThrow(expect.objectContaining({ code: "access_denied" }));

      failEarlier = true;
      await expect(model.refresh(data, second, signal())).rejects.toThrow("reading issues");
      await expectMarkerDenial(await request(saved.id));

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
const timelineStorage = (model: Model) => ({
  checkpoint: model.db.query("SELECT * FROM issue_timeline_checkpoint").get(),
  histories: model.db
    .query("SELECT * FROM issue_timeline_versions ORDER BY project, issue_key")
    .all(),
  marks: model.db.query("SELECT * FROM markers ORDER BY issue_key, id").all(),
});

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

test.each([
  "scoped withdrawal",
  "scoped repository withdrawal",
  "moved issue",
  "opt-in visibility revision",
] as const)("the marker route handles %s while keeping the saved generation", async (scenario) => {
  const model = openModel(":memory:", migrations);
  const paused = Promise.withResolvers<void>();
  const resume = Promise.withResolvers<void>();
  const opens = { ...pull, id: "pull-open-opened", label: "Open project pull" };
  const moved = scenario === "moved issue";
  const repositoryWithdrawal = scenario === "scoped repository withdrawal";
  const failureStage = repositoryWithdrawal ? "reading markers" : "reading issues";
  const withdrawn = moved ? "FORMER" : "DEMO";
  let withdrawing = false;
  const visible = [
    { project: "DEMO", issueKey: "DEMO-1" },
    { project: "OPEN", issueKey: "OPEN-1" },
    ...(moved ? [{ project: "FORMER", issueKey: "FORMER-1" }] : []),
  ];
  const refuseReplacement = async () => {
    paused.resolve();
    await resume.promise;
    throw new Error("Fixture refuses the replacement read");
  };
  const data: Sources = {
    async *issues() {
      if (withdrawing && !repositoryWithdrawal) await refuseReplacement();
      for (const { project, issueKey: key } of visible)
        yield { key, project, title: key, status: null, ancestors: [] };
    },
    async visibleProjects() {
      return visible.filter(
        ({ project }) => !withdrawing || repositoryWithdrawal || project !== withdrawn
      );
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {
      if (withdrawing && repositoryWithdrawal) await refuseReplacement();
      yield* [];
    },
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
    async issueTimeline(cut) {
      return {
        base: null,
        checkpoint: {
          cursor: "fixture-saved",
          visibilityGeneration: withdrawing ? "fixture-withdrawn" : "fixture-visible",
          observedAt: cut.observedAt ?? 0,
        },
        ...(withdrawing && repositoryWithdrawal && { withdrawnProjects: [withdrawn] }),
        replacements: [
          old,
          { project: "OPEN", issueKey: "OPEN-1", version: "open", marks: [opens] },
          ...(moved
            ? [
                {
                  project: "FORMER",
                  issueKey: "DEMO-1",
                  version: "former",
                  marks: [{ ...pull, at: 35, label: "Former project pull" }],
                },
              ]
            : []),
        ],
      };
    },
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: createHandler(routes({ model, sources: data })),
  });
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const request = (issue: string, generation: string, visibility = false) => {
    const url = new URL("/api/timeline/markers", server.url);
    url.search = new URLSearchParams({
      root: "DEMO-1",
      related: "OPEN-1",
      hours: "24",
      issue,
      generation,
      ...(visibility ? { visibilityRevision: "1" } : {}),
    }).toString();
    return fetch(url, { headers: { "Tailscale-User-Login": "reader@example.com" } });
  };
  const get = async (issue: string, generation: string, visibility = false) => {
    const response = await request(issue, generation, visibility);
    expect(response.status).toBe(200);
    return (await response.json()) as Record<string, unknown>;
  };
  const coverage = (raw: unknown) =>
    markersSchema
      .parse(raw)
      .receipt.coverage.find(({ source }) => source === "issue timeline visibility");
  const savedStorage = () => timelineStorage(model);
  let attempted: Promise<unknown> | undefined;
  try {
    const generation = await model.refresh(data, first, signal());
    const demo = await get("DEMO-1", generation.id);
    const open = await get("OPEN-1", generation.id);
    expect(markersSchema.parse(demo).markers.rows.map(({ id }) => id)).toEqual([stage.id, pull.id]);
    if (moved)
      expect(markersSchema.parse(demo).markers.rows[1]?.label).toEqual("Former project pull");
    expect(markersSchema.parse(open).markers.rows.map(({ id }) => id)).toEqual([opens.id]);
    const raw = savedStorage();
    const beforeRevision =
      scenario === "opt-in visibility revision" ? await get("DEMO-1", generation.id, true) : null;

    withdrawing = true;
    attempted = model.refresh(data, second, signal()).catch((error: unknown) => error);
    await Promise.race([
      paused.promise,
      attempted.then((result) => {
        throw new Error(`The writer did not reach ${failureStage}`, { cause: result });
      }),
    ]);
    try {
      await expectMarkerDenial(await request("DEMO-1", generation.id));
      if (beforeRevision) await expectMarkerDenial(await request("DEMO-1", generation.id, true));
      const stillOpen = await get("OPEN-1", generation.id);
      expect(markersSchema.parse(stillOpen).markers).toEqual(markersSchema.parse(open).markers);
      expect(coverage(stillOpen)).toBeUndefined();
      const held = savedMarkerView(model, "DEMO-1");
      expect(
        held.receipt.coverage.find(({ source }) => source === "issue timeline visibility")
      ).toMatchObject({ code: "visibility_proof_lost", state: "unknown", through: null });
      expect(held.ids).toEqual(moved ? [stage.id] : []);
      expect(savedStorage()).toEqual(raw);
    } finally {
      resume.resolve();
    }
    expect(await attempted).toMatchObject({ message: expect.stringContaining(failureStage) });
    const afterFailure = await get("OPEN-1", generation.id);
    expect(markersSchema.parse(afterFailure).markers).toEqual(markersSchema.parse(open).markers);
    expect(model.current()?.id).toBe(generation.id);
    expect(savedStorage()).toEqual(raw);
    if (beforeRevision) {
      withdrawing = false;
      const restored = await model.refresh(data, second, signal());
      const after = await get("DEMO-1", restored.id);
      const afterRevision = await get("DEMO-1", restored.id, true);
      const { visibilityRevision: beforeToken, ...beforeOldShape } = beforeRevision;
      const { visibilityRevision: afterToken, ...afterOldShape } = afterRevision;
      expect(typeof beforeToken).toBe("string");
      expect(typeof afterToken).toBe("string");
      expect(afterToken).not.toBe(beforeToken);
      expect(beforeOldShape).toEqual(demo);
      expect(afterOldShape).toEqual(after);
      expect(Object.keys(after).sort()).toEqual(["markers", "receipt"]);
    }
  } finally {
    resume.resolve();
    await attempted;
    errors.mockRestore();
    await server.stop(true);
    model.close();
  }
});

test.each(["Timeline", "Ask"] as const)(
  "a held project outside the certified population does not force a full history read for %s",
  async (reader) => {
    const model = openModel(":memory:");
    let projects = ["DEMO", "OPEN"];
    const bases: (string | null)[] = [];
    const visible = () => projects.map((project) => ({ project, issueKey: `${project}-1` }));
    const data: Sources = {
      async *issues() {
        for (const { project, issueKey: key } of visible())
          yield { key, project, title: key, status: null, ancestors: [] };
      },
      async visibleProjects() {
        return visible();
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
      async issueTimeline(cut, previous) {
        const base = previous?.cursor ?? null;
        bases.push(base);
        return {
          base,
          checkpoint: {
            cursor: base ?? `cut-${cut.observedAt}`,
            visibilityGeneration: "fixture-proof",
            observedAt: cut.observedAt ?? 0,
          },
          replacements:
            base === null
              ? [
                  {
                    project: "OPEN",
                    issueKey: "OPEN-1",
                    version: "only",
                    marks: [{ ...stage, id: "stage-open" }],
                  },
                  ...(projects.includes("DEMO") ? [old] : []),
                ]
              : [],
        };
      },
    };
    const visibleMarks = () =>
      model.db.query("SELECT id FROM visible_markers ORDER BY id").values().flat();
    try {
      await model.refresh(data, first, signal());
      expect(visibleMarks()).toEqual([pull.id, stage.id, "stage-open"]);
      projects = ["OPEN"];
      await model.refresh(data, second, signal());
      expect(visibleMarks()).toEqual(["stage-open"]);
      const third = { ...second, observedAt: 400 };
      await model.refresh(data, third, signal());
      expect(bases).toEqual([null, null, "cut-300"]);
      expect(checkpoint(model)).toEqual({ cursor: "cut-300", observed_at: third.observedAt });
      expect(visibleMarks()).toEqual(["stage-open"]);
      withSelection(model, { scope: { kind: "all" }, window: { hours: 24 } }, (read) => {
        if (reader === "Timeline") {
          expect(new TimelineRead(model, read).receipt.coverage).not.toContainEqual(
            expect.objectContaining({ code: "visibility_proof_lost" })
          );
        } else {
          expect(
            readAskModel(model, {
              generation: read.receipt.generation,
              statements: [],
              explore: {
                tables: exploreTables(model.db, read, []).tables,
                rows: [],
                sql: "SELECT id FROM issue_events ORDER BY id",
                limit: 2,
              },
            }).explore?.rows
          ).toEqual([{ id: "stage-open" }]);
        }
      });
      projects = ["DEMO", "OPEN"];
      await model.refresh(data, { ...third, observedAt: 500 }, signal());
      expect(bases).toEqual([null, null, "cut-300", null]);
      expect(visibleMarks()).toEqual([future.id, pull.id, stage.id, "stage-open"]);
    } finally {
      model.close();
    }
  }
);

test.each(["project hold", "legacy singleton hold"] as const)(
  "a %s survives publication with an incomplete stage read",
  async (hold) => {
    const model = openModel(":memory:");
    let publicWitness = true;
    let failIssues = false;
    let failStages = false;
    const data: Sources = {
      async visibleProjects() {
        return publicWitness ? [{ project: "DEMO", issueKey: "DEMO-1" }] : [];
      },
      async *issues() {
        if (failIssues) throw new Error("Issue source refused");
        yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
      },
      async *memberships() {},
      async *activity() {},
      async *intervals() {},
      async *markers() {
        yield { ...pull, issueKey: "DEMO-1" };
      },
      async *stageMarkers() {
        if (failStages) throw new Error("Stage source refused");
        yield { ...stage, issueKey: "DEMO-1" };
      },
      async coverage() {
        return [];
      },
      async transcript() {
        return [];
      },
    };
    const visible = () =>
      model.db.query("SELECT id FROM visible_markers ORDER BY id").values().flat();
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const saved = await model.refresh(data, first, signal());
      expect(visible()).toEqual([pull.id, stage.id]);
      if (hold === "project hold") {
        publicWitness = false;
        failIssues = true;
        await expect(model.refresh(data, second, signal())).rejects.toThrow("reading issues");
        expect(model.current()?.id).toBe(saved.id);
      } else {
        model.db.run("INSERT INTO issue_timeline_visibility_hold VALUES (1, ?)", [saved.id]);
      }
      expect(visible()).toEqual([]);
      publicWitness = true;
      failIssues = false;
      failStages = true;
      const incomplete = await model.refresh(data, second, signal());
      expect(incomplete.id).not.toBe(saved.id);
      expect(marks(model)).toEqual([pull.id]);
      expect(visible()).toEqual([]);
      failStages = false;
      await model.refresh(data, { ...second, observedAt: second.observedAt + 1 }, signal());
      expect(visible()).toEqual([pull.id, stage.id]);
    } finally {
      errors.mockRestore();
      model.close();
    }
  }
);

const visibilityFiles = temporaryDirectories("activity-visibility", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});

test.each(["core.034", "core.035"] as const)(
  "marker reads preserve the saved visibility of a database at %s through an upgrade",
  async (schema) => {
    const path = join(await visibilityFiles(), "visibility.sqlite");
    const held = schema === "core.035";
    const data: Sources = {
      async *issues() {
        yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
      },
      async *memberships() {},
      async *activity() {},
      async *intervals() {},
      async *markers() {
        if (!held) yield { ...pull, issueKey: "DEMO-1" };
      },
      async coverage() {
        return [];
      },
      async transcript() {
        return [];
      },
      ...(held && {
        async issueTimeline({ observedAt }: ReadCut) {
          return {
            base: null,
            checkpoint: {
              cursor: "legacy-cursor",
              visibilityGeneration: "legacy-public",
              observedAt: observedAt ?? first.observedAt,
            },
            replacements: [old],
          };
        },
      }),
    };
    const writer = openModel(path, migrations);
    const read = async () => {
      const reader = openReadModel(path, { preload: false });
      try {
        const url = new URL(
          "http://localhost/api/timeline/markers?issue=DEMO-1&root=DEMO-1&hours=24"
        );
        url.searchParams.set("generation", reader.current()?.id ?? "");
        return await createHandler(routes({ model: reader, sources: data }))(
          new Request(url, { headers: { "Tailscale-User-Login": "reader@example.com" } })
        );
      } finally {
        reader.close();
      }
    };
    const before = await writer.refresh(data, first, signal());
    const storageBefore = timelineStorage(writer);
    expect(storageBefore.marks).toHaveLength(held ? 2 : 1);
    expect(storageBefore.checkpoint === null).toBe(!held);
    try {
      writer.db.exec(`DROP VIEW IF EXISTS issue_timeline_held_scope;
        DROP TABLE IF EXISTS issue_timeline_withdrawal_scope;
        DROP VIEW IF EXISTS visible_markers;
        DROP VIEW IF EXISTS issue_timeline_marker_projects;
        DROP TABLE IF EXISTS issue_timeline_project_holds;
        DELETE FROM schema_migrations WHERE id IN (
          'issue-timeline-withdrawal-scope.001', 'issue-timeline-project-holds.001'
        );`);
      if (held) {
        writer.db.exec(`CREATE VIEW visible_markers AS SELECT m.* FROM markers m
          WHERE (m.id NOT GLOB 'stage-*' AND m.id NOT GLOB 'pull-*')
          OR NOT EXISTS (
            SELECT 1 FROM issue_timeline_visibility_hold h JOIN generation g ON g.id = h.generation_id
          );
          INSERT INTO issue_timeline_visibility_hold SELECT 1, id FROM generation;`);
      } else {
        writer.db.exec(`DROP TABLE issue_timeline_visibility_hold;
          DELETE FROM schema_migrations WHERE id = 'core.035';`);
      }
    } finally {
      writer.close();
    }
    const legacyResponse = await read();
    const legacy = legacyResponse.clone();
    if (held) {
      await expectMarkerDenial(legacyResponse);
    } else {
      expect(legacyResponse.status).toBe(200);
      const open = markersSchema.parse(await legacyResponse.json());
      expect(open.receipt.generation).toBe(before.id);
      expect(open.markers.rows.map(({ id }) => id)).toEqual([pull.id]);
      expect(open.receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "issue timeline visibility",
          state: "unknown",
          code: "no_coverage_record",
        })
      );
    }
    const upgraded = openModel(path, migrations);
    try {
      const beforeRefresh = await read();
      expect(beforeRefresh.status).toBe(legacy.status);
      expect(await beforeRefresh.json()).toEqual(await legacy.json());
      expect(timelineStorage(upgraded)).toEqual(storageBefore);
      const updated = await upgraded.refresh(data, second, signal());
      const response = await read();
      expect(response.status).toBe(200);
      const current = markersSchema.parse(await response.json());
      expect(current.receipt.generation).toBe(updated.id);
      expect(current.markers.rows.map(({ id }) => id)).toEqual(
        held ? [stage.id, pull.id, future.id] : [pull.id]
      );
    } finally {
      upgraded.close();
    }
  }
);

test("a saved project hold preserves exact marker origins through a withdrawal scope upgrade", async () => {
  const path = join(await visibilityFiles(), "project-hold.sqlite");
  const withdrawal = "saved-former-withdrawal";
  const rebuildCut = { ...second, observedAt: 400 };
  const witnesses = [
    { project: "DEMO", issueKey: "DEMO-1" },
    { project: "FORMER", issueKey: "FORMER-1" },
  ];
  const data: Sources = {
    async *issues() {
      for (const { project, issueKey: key } of witnesses)
        yield { key, project, title: key, status: null, ancestors: [] };
    },
    async visibleProjects() {
      return witnesses;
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
    async issueTimeline({ observedAt }, previous) {
      if (observedAt === rebuildCut.observedAt) expect(previous).toBeNull();
      const moved = observedAt !== first.observedAt;
      return {
        base: null,
        checkpoint: {
          cursor: `cut-${observedAt}`,
          visibilityGeneration: "fixture-public",
          observedAt: observedAt ?? 0,
        },
        replacements: [
          { ...old, marks: moved ? [stage] : [stage, pull] },
          {
            project: "FORMER",
            issueKey: "DEMO-1",
            version: "moved",
            marks: moved ? [pull, { ...stage, label: "Conflicting former copy" }] : [],
          },
          {
            project: "FORMER",
            issueKey: "FORMER-1",
            version: "native",
            marks: [{ ...stage, id: "stage-former", label: "Former stage" }],
          },
        ],
      };
    },
  };
  const prepareLegacy = async () => {
    const writer = openModel(path, migrations);
    try {
      const original = await writer.refresh(data, first, signal());
      const saved = withSelection(
        writer,
        { scope: { kind: "all" }, window: { hours: 24 } },
        (read) =>
          readAskModel(writer, {
            generation: original.id,
            statements: [],
            explore: {
              tables: exploreTables(writer.db, read, ["DEMO-1"]).tables,
              rows: [],
              sql: "SELECT id FROM issue_events ORDER BY id",
              limit: 2,
            },
          })
      );
      expect(saved.explore?.rows).toEqual([{ id: "pull-old-opened" }, { id: "stage-history" }]);
      const proof = saved.issueEventsProof;
      if (!proof) throw new Error("The original Ask read did not capture its event proof");
      expect(proof).toMatchObject({
        projects: ["DEMO"],
        issueKeys: ["DEMO-1"],
        namedScope: { issueKeys: ["DEMO-1"], projects: ["DEMO"] },
        witnesses: [{ project: "DEMO", issueKey: "DEMO-1" }],
        withdrawalSequence: 0,
      });
      expect(proof.events?.keys.toSorted()).toEqual([
        ["DEMO-1", "pull-old-opened"],
        ["DEMO-1", "stage-history"],
      ]);

      const movedGeneration = await writer.refresh(data, second, signal());
      expect(
        writer.db
          .query(`SELECT issue_key, id, project FROM issue_timeline_marker_projects
            ORDER BY issue_key, id, project`)
          .values()
      ).toEqual([
        ["DEMO-1", "pull-old-opened", "FORMER"],
        ["DEMO-1", "stage-history", "DEMO"],
        ["FORMER-1", "stage-former", "FORMER"],
      ]);
      writer.db.transaction(() => {
        writer.db.exec(`DROP VIEW issue_timeline_held_scope;
          DROP TABLE issue_timeline_withdrawal_scope;
          DELETE FROM schema_migrations WHERE id = 'issue-timeline-withdrawal-scope.001';`);
        writer.db.run("INSERT INTO issue_timeline_project_holds VALUES ('FORMER', ?, 1)", [
          withdrawal,
        ]);
      })();
      return { generation: movedGeneration.id, proof, storage: timelineStorage(writer) };
    } finally {
      writer.close();
    }
  };
  const visible = () => {
    const reader = openReadModel(path, { preload: false });
    try {
      return {
        generation: reader.current()?.id,
        marks: reader.db
          .query("SELECT issue_key, id, label FROM visible_markers ORDER BY issue_key, id")
          .values(),
      };
    } finally {
      reader.close();
    }
  };
  const { generation, proof, storage } = await prepareLegacy();
  const held = { generation, marks: [["DEMO-1", "stage-history", "pass"]] };
  expect(visible()).toEqual(held);

  const upgraded = openModel(path, migrations);
  try {
    expect(visible()).toEqual(held);
    expect(timelineStorage(upgraded)).toEqual(storage);
    const projectHolds = upgraded.db.query(
      "SELECT project, withdrawal, active FROM issue_timeline_project_holds ORDER BY project"
    );
    expect(projectHolds.all()).toEqual([{ project: "FORMER", withdrawal, active: 1 }]);
    expect(
      upgraded.db
        .query(`SELECT issue_key, mark_id, project, withdrawal, sequence
          FROM issue_timeline_withdrawal_scope ORDER BY issue_key, mark_id, project`)
        .values()
    ).toEqual([
      ["DEMO-1", "pull-old-opened", "FORMER", withdrawal, 1],
      ["FORMER-1", "", "FORMER", withdrawal, 1],
      ["FORMER-1", "stage-former", "FORMER", withdrawal, 1],
    ]);
    expect(issueTimelineReplayVisibility(upgraded.db, proof.projects, proof)).toMatchObject({
      generation,
      held: true,
      withdrawalSequence: 1,
    });

    const restored = await upgraded.refresh(data, rebuildCut, signal());
    expect(restored.id).not.toBe(generation);
    expect(projectHolds.all()).toEqual([{ project: "FORMER", withdrawal, active: 0 }]);
    expect(visible()).toEqual({
      generation: restored.id,
      marks: [
        ["DEMO-1", "pull-old-opened", "opened"],
        ["DEMO-1", "stage-history", "pass"],
        ["FORMER-1", "stage-former", "Former stage"],
      ],
    });
    expect(issueTimelineReplayVisibility(upgraded.db, proof.projects, proof)).toMatchObject({
      generation: restored.id,
      held: false,
      withdrawalSequence: 1,
      needsRevalidation: true,
      witnessesMatch: true,
    });
    expect(checkReplayEvidence(upgraded.db, proof)).toMatchObject({
      generation: restored.id,
      state: "confirmed",
    });
  } finally {
    upgraded.close();
  }
});

// Fails if the check of a withheld session reads every membership for each session it checks,
// which slows a read that lists many sessions with the square of the model's size while a hold is
// recorded: each check looks up the session's own memberships.
test("the check of a withheld session looks up that session's memberships by host and session", () => {
  using db = new Database(":memory:");
  migrate(db);
  db.run(
    "INSERT INTO issue_timeline_project_holds (project, withdrawal, active) VALUES ('DEMO', 'w', 1)"
  );
  const plan = db
    .query<{ detail: string }, []>(
      `EXPLAIN QUERY PLAN SELECT q.host FROM (SELECT 'alpha' AS host, 'one' AS session_id) q
       WHERE ${withheldSessionSql(db, "q.host", "q.session_id")}`
    )
    .all()
    .map(({ detail }) => detail);
  expect(plan).toContainEqual(
    expect.stringMatching(
      /^SEARCH held_link USING COVERING INDEX memberships_session \(host=\? AND session_id=\?\)/
    )
  );
});

// Fails if a saved Ask answer's listed sessions are not checked against the holds, if a session of
// another project counts as withheld, if an answer that kept only its first read's withdrawal
// revision and generation is still served after a hold, or after a new generation while a hold is
// recorded, or if it is refused after a new generation while no hold is recorded: then no session
// is withheld.
test("an Ask answer's shown sessions, or its first read's snapshot, tell whether a hold now withholds what it showed", () => {
  using db = new Database(":memory:");
  migrate(db);
  db.run(
    "INSERT INTO generation (singleton, id) VALUES (1, 'g1') ON CONFLICT (singleton) DO UPDATE SET id = excluded.id"
  );
  db.run(
    "INSERT INTO issues VALUES ('DEMO-1', 'DEMO', NULL, NULL), ('OTHER-1', 'OTHER', NULL, NULL)"
  );
  db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('DEMO-1', 'alpha', 'held', 'Held run', NULL, 0, NULL, '[]'),
       ('OTHER-1', 'alpha', 'open', 'Open run', NULL, 0, NULL, '[]')`
  );
  const held = { sessions: [["alpha", "held"] as [string, string]] };
  const open = { sessions: [["alpha", "open"] as [string, string]] };
  const snapshot = { revision: issueTimelineVisibility(db).revision, generation: "g1" };
  const check = () => [held, open, snapshot].map((shown) => answerWithholds(db, shown));
  expect(check()).toEqual([false, false, false]);
  db.run("INSERT INTO issue_timeline_project_holds VALUES ('DEMO', 'w', 1)");
  expect(check()).toEqual([true, false, true]);
  db.run("DELETE FROM issue_timeline_project_holds");
  expect(check()).toEqual([false, false, false]);
  db.run("UPDATE generation SET id = 'g2'");
  expect(check()).toEqual([false, false, false]);
  db.run("INSERT INTO issue_timeline_project_holds VALUES ('ZZZ', 'w2', 1)");
  expect(check()).toEqual([false, false, true]);
  db.run("DELETE FROM issue_timeline_project_holds");
  expect(check()).toEqual([false, false, false]);
});
