import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { errorSchema } from "../../shared/contract";
import { type ApiRoute, apiRoutes } from "../../shared/routes";
import {
  markersSchema,
  rolesSchema,
  sessionsSchema,
  summarySchema,
  timelineSchema,
  transcriptSchema,
} from "../../shared/timeline";
import { createHandler } from "../http";
import { registerSurfaces } from "../surface-registry";
import * as timeline from "../surfaces/timeline";
import { createSources, TranscriptObservationError } from "./index";
import { createReader } from "./store";
import { storeAnswer, withReplicaFixture } from "./store.fixture";
import type { SessionRowNote } from "./types";

export const at = 1_900_000_020_000;
export const h = "fixture-a";
export const other = "fixture-b";
export const s = "same-id";
export const experimentHost = "linux-experiments";
export const experimentId = "fixture-experiment";
export const experimentSession = "fixture-run";
export const experimentRole = "runner";
export const legacyHost = "fixture-legacy";
export const legacyRoot = "/fixture/legacy-trials";
export const legacyId = "Trial-Case";
export const legacySession = "fixture-legacy-run";
export const hostlessSession = "hostless-claim";
export const sqlCut = { from: at + 5, to: at + 120_000, observedAt: at + 130_000 };
export type BoundParameters = readonly (readonly [string, string])[];
export type Recording = { fingerprint: string; params: BoundParameters; ndjson: string };
export type ReadSql = (
  sql: string,
  params: BoundParameters,
  signal?: AbortSignal
) => string | Promise<string>;

function identifySql(sql: string, params: BoundParameters) {
  return {
    fingerprint: createHash("sha256").update(sql).digest("hex"),
    params: [...params].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)),
  };
}

function requestKey({ fingerprint, params }: Pick<Recording, "fingerprint" | "params">) {
  return JSON.stringify([fingerprint, params]);
}

export function recordSql(read: ReadSql) {
  const records = new Map<string, Recording>();
  return {
    async read(sql: string, params: BoundParameters, signal?: AbortSignal) {
      signal?.throwIfAborted();
      const identity = identifySql(sql, params);
      const key = requestKey(identity);
      const previous = records.get(key);
      if (previous !== undefined) return previous.ndjson;
      const ndjson = await read(sql, params, signal);
      records.set(key, { ...identity, ndjson });
      return ndjson;
    },
    recordings: () =>
      Array.from(records.entries())
        .sort(([a], [b]) => (a < b ? -1 : 1))
        .map(([, row]) => row),
  };
}

/** Recorded answers: `read` refuses an unrecorded request, and `assertUsed` an unused recording. */
export type SqlReplay = {
  read(sql: string, params: BoundParameters): string;
  assertUsed(): void;
};

export function replaySql(recordings: readonly Recording[]): SqlReplay {
  const records = new Map(recordings.map((record) => [requestKey(record), record.ndjson]));
  assert.equal(records.size, recordings.length, "Duplicate recorded SQL request");
  const used = new Set<string>();
  return {
    read(sql: string, params: BoundParameters) {
      const key = requestKey(identifySql(sql, params));
      const result = records.get(key);
      assert(result !== undefined, `Unrecorded SQL request: ${key}`);
      used.add(key);
      return result;
    },
    assertUsed() {
      assert(records.size > 0, "No SQL requests recorded");
      assert.equal(used.size, records.size, "Some SQL recordings were not used");
    },
  };
}

/**
 * The steps of the SQL workload in the order it runs them. Each step checks its own facts and
 * starts from the state the steps before it left.
 */
export const sqlWorkloadSteps = [
  "revision-cuts",
  "modern-only",
  "disabled-legacy",
  "configured",
  "issue-pages",
  "recovered-work",
  "issue-transcript",
  "unavailable-transcripts",
  "experiment-pages",
  "out-of-scope",
  "scope-summaries",
  "memberships",
  "changes",
  "coverage",
  "after-commit",
] as const;
export type SqlWorkloadStep = (typeof sqlWorkloadSteps)[number];
/** The membership counts that the last step of the workload returns. */
export type SqlWorkloadCounts = { modernOnly: number; configured: number; afterCut: number };
export type SqlWorkload = AsyncGenerator<SqlWorkloadStep, SqlWorkloadCounts, undefined>;

/** Runs every step of the SQL workload and returns its membership counts. */
export async function runSqlWorkload(read: ReadSql, fixtureRequestDeadlineMs?: number) {
  const steps = sqlWorkload(read, fixtureRequestDeadlineMs);
  for (;;) {
    const next = await steps.next();
    if (next.done) return next.value;
  }
}

/**
 * Runs the SQL workload one step at a time: each `next()` runs one step and yields its name once
 * its facts hold, and the last one returns the membership counts. A failed step ends the workload.
 */
export async function* sqlWorkload(read: ReadSql, fixtureRequestDeadlineMs?: number): SqlWorkload {
  const { from, to, observedAt } = sqlCut;
  const controller = new AbortController();
  const signal = AbortSignal.any([AbortSignal.timeout(600_000), controller.signal]);
  let storeFailure: unknown;
  let requests = 0;
  const passed = (step: SqlWorkloadStep) => {
    if (storeFailure !== undefined) throw storeFailure;
    return step;
  };
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: withReplicaFixture(async (request) => {
      requests++;
      const readSignal = AbortSignal.any([signal, request.signal]);
      try {
        const form = await request.formData();
        const sql = form.get("query");
        assert(typeof sql === "string", "Missing SQL request body");
        form.delete("query");
        const params = Array.from(form, ([key, value]): [string, string] => {
          assert(key.startsWith("param_") && typeof value === "string", "Invalid SQL parameter");
          return [key.slice(6), value];
        });
        assert.equal(
          new Set(params.map(([key]) => key)).size,
          params.length,
          "Duplicate SQL parameter"
        );
        // The multipart transport encodes newlines as CRLF; the source SQL uses LF.
        return storeAnswer(await read(sql.replaceAll("\r\n", "\n"), params, readSignal), {
          headers: { "content-type": "application/x-ndjson" },
        });
      } catch (error) {
        if (!readSignal.aborted) storeFailure ??= error;
        return new Response(null, { status: 422 });
      }
    }),
  });
  const env = { ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href };
  const reader = createReader(env);
  const { recoverableWork: _modernRecovery, ...modernOnly } = createSources(env, reader);
  const { recoverableWorkProofs: _recoveryProofs, ...recoverySources } = createSources(
    {
      ...env,
      ACTIVITY_LEGACY_EXPERIMENT_HOST: legacyHost,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacyRoot,
    },
    reader
  );
  const { recoverableWork: _legacyRecovery, ...sources } = recoverySources;
  const registry = registerSurfaces([timeline], reader);
  const model = registry.openWriter(":memory:");
  const headers = { "Tailscale-User-Login": "fixture@example.com" };
  async function runTogether<const Tasks extends readonly Promise<unknown>[]>(tasks: Tasks) {
    try {
      return await Promise.all(tasks);
    } catch (error) {
      controller.abort(error);
      await Promise.allSettled(tasks);
      throw error;
    }
  }
  try {
    const { intervalRevisions } = sources;
    assert(intervalRevisions);
    const workCut = {
      ...sqlCut,
      previous: null,
      sessions: [s, "old-comment"].map((sessionId) => ({ host: h, sessionId })),
    };
    const workCommit = at + 140_000;
    const workObservations = [
      [workCommit - 1, false],
      [workCommit, false],
      [workCommit + 1, true],
    ] as const;
    const invalidation = at + 130_001;
    const invalidationObservations = [invalidation - 1, invalidation, invalidation + 1];
    const invalidationSessions = ["other-project", "future-invalidation", "compacted-work"].map(
      (sessionId) => ({ host: h, sessionId })
    );
    const checkRevisionCuts = async () => {
      const [workRevisions, invalidationRevisions] = await Promise.all([
        Promise.all(
          workObservations.map(([observedAt]) =>
            Array.fromAsync(intervalRevisions({ ...workCut, observedAt }, signal))
          )
        ),
        Promise.all(
          invalidationObservations.map((observedAt) =>
            Array.fromAsync(
              intervalRevisions({ ...workCut, observedAt, sessions: invalidationSessions }, signal)
            )
          )
        ),
      ]);
      for (const [index, [observation, certified]] of workObservations.entries()) {
        assert.deepEqual(
          workRevisions[index],
          [
            { host: h, sessionId: "old-comment", revision: "3", certified: false, refused: false },
            { host: h, sessionId: s, revision: "2", certified, refused: false },
          ],
          `Work certification relative to native commit (${observation - workCommit} ms)`
        );
      }
      for (const [index, observation] of invalidationObservations.entries()) {
        assert.deepEqual(
          invalidationRevisions[index],
          [
            {
              host: h,
              sessionId: "compacted-work",
              revision: "1",
              certified: false,
              refused: false,
            },
            {
              host: h,
              sessionId: "future-invalidation",
              revision: "1",
              certified: observation > invalidation,
              refused: false,
            },
            {
              host: h,
              sessionId: "other-project",
              revision: "1",
              certified: false,
              refused: false,
            },
          ],
          `Retained proof at invalidation boundary (${observation - invalidation} ms)`
        );
      }
    };

    const publishedExperiments = model.db.query(
      `SELECT session_id AS sessionId, experiment_id AS experimentId, host, title,
              started_at AS startedAt, ended_at AS endedAt, json_extract(evidence, '$[0]') AS evidence
       FROM experiment_memberships ORDER BY sessionId`
    );
    const modern = [
      experimentSession,
      experimentId,
      experimentHost,
      null,
      at + 59_000,
      at + 61_000,
      "experiment_path",
    ];
    const lowerEdge = [
      "fixture-ended-at-from",
      "fixture-edge",
      experimentHost,
      "Unrelated title",
      at,
      from,
      "experiment_path",
    ];
    const startEdge = [
      "fixture-started-at-from",
      "fixture-edge",
      experimentHost,
      null,
      from,
      null,
      "experiment_path",
    ];
    const late = [
      "fixture-late-run",
      "fixture-late",
      experimentHost,
      null,
      at + 100,
      at + 200,
      "experiment_path",
    ];
    const exactLoad = [
      "fixture-at-observation",
      "fixture-load-edge",
      experimentHost,
      null,
      at + 100,
      at + 200,
      "experiment_path",
    ];
    const observedReplacement = [
      experimentSession,
      "fixture-renamed",
      experimentHost,
      "Replacement title",
      at + 59_100,
      null,
      "experiment_path",
    ];
    const legacy = [
      legacySession,
      legacyId,
      legacyHost,
      "Not the trial name",
      at + 100,
      at + 200,
      "trial_folder",
    ];
    const experimentSelection = (id: string, end = to) =>
      new URLSearchParams({
        experiment: id,
        from: new Date(from).toISOString(),
        to: new Date(end).toISOString(),
      });
    await checkRevisionCuts();
    yield passed("revision-cuts");
    const initial = await model.refresh(modernOnly, { from, to: to - 1, observedAt: to }, signal);
    const initialRows = publishedExperiments.values();
    assert.deepEqual(
      initialRows,
      [lowerEdge, modern, startEdge],
      "Modern-only published memberships"
    );
    yield passed("modern-only");
    const disabledApp = createHandler(registry.routes({ model, sources: modernOnly }));
    const disabledLegacy = await disabledApp(
      new Request(
        `http://localhost${apiRoutes.timeline}?${experimentSelection(legacyId, to - 1)}`,
        {
          headers,
        }
      )
    );
    assert.equal(disabledLegacy.status, 200);
    const disabledTimeline = timelineSchema.parse(await disabledLegacy.json());
    assert.equal(disabledTimeline.receipt.generation, initial.id);
    assert.equal(disabledTimeline.totals.sessions, 0);
    const membershipCoverage = (receipt: typeof disabledTimeline.receipt) =>
      receipt.coverage.filter(
        ({ source }) => source === "experiment membership" || source === "legacy trial membership"
      );
    const modernCoverage = {
      source: "experiment membership",
      host: experimentHost,
      through: null,
      state: "unknown",
      detail: "Membership uses transcripts committed before this generation's observation.",
    };
    assert.deepEqual(membershipCoverage(disabledTimeline.receipt), [
      modernCoverage,
      {
        source: "legacy trial membership",
        host: null,
        through: null,
        state: "unknown",
        detail: "Legacy trials are not configured for this service.",
      },
    ]);
    yield passed("disabled-legacy");

    assert(sources.experiments);
    assert(sources.transcriptSpans);
    const selected = {
      ...sqlCut,
      previous: null,
      sessions: [{ host: experimentHost, sessionId: experimentSession }],
    };
    const notes: SessionRowNote[] = [];
    const [generation, afterCut, retainedSpan, openSpan] = await runTogether([
      model.refresh(sources, sqlCut, signal),
      Array.fromAsync(
        sources.experiments({ ...sqlCut, previous: null, observedAt: observedAt + 1 }, signal)
      ),
      Array.fromAsync(sources.transcriptSpans(selected, signal, (note) => notes.push(note))),
      Array.fromAsync(sources.transcriptSpans({ ...selected, observedAt: observedAt + 1 }, signal)),
    ]);
    assert.notEqual(initial.id, generation.id);
    const configuredRows = publishedExperiments.values();
    assert.deepEqual(
      configuredRows,
      [lowerEdge, late, legacy, modern, startEdge],
      "Configured published memberships"
    );
    assert.deepEqual(
      afterCut
        .sort((a, b) => a.sessionId.localeCompare(b.sessionId))
        .map(({ sessionId, experimentId, host, title, startedAt, endedAt, evidence }) => [
          sessionId,
          experimentId,
          host,
          title,
          startedAt,
          endedAt,
          evidence,
        ]),
      [exactLoad, late, legacy, observedReplacement, startEdge],
      "A committed replacement takes effect immediately after its load, not before"
    );
    assert.equal(
      afterCut.find(({ sessionId }) => sessionId === experimentSession)?.role,
      "new-role"
    );
    assert.deepEqual(
      retainedSpan,
      [
        {
          host: experimentHost,
          sessionId: experimentSession,
          from: at + 59_200,
          to: sqlCut.observedAt,
        },
      ],
      "A retained committed row proves the session, and a distinct committed index touch makes the clipped newest span approximate"
    );
    assert.deepEqual(notes, [
      { host: experimentHost, sessionId: experimentSession, state: "approximate" },
    ]);
    assert.deepEqual(openSpan, [], "A visible open span must not revive an older closed span");
    assert.deepEqual(
      model.db
        .query("SELECT host, session_id FROM activity WHERE host = '' OR session_id = ?")
        .all(hostlessSession),
      [],
      "Hostless claim published activity"
    );
    yield passed("configured");
    const app = createHandler(registry.routes({ model, sources }), {
      deadlineMs: fixtureRequestDeadlineMs,
    });
    const selection = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(from).toISOString(),
      to: new Date(to).toISOString(),
    });
    const get = (path: ApiRoute, params: URLSearchParams) =>
      app(new Request(`http://localhost${path}?${params}`, { headers }));
    const response = await get(apiRoutes.timeline, selection);
    assert.equal(response.status, 200);
    const timeline = timelineSchema.parse(await response.json());
    assert.equal(timeline.receipt.generation, generation.id);
    assert.deepEqual(
      timeline.issues.rows.map(({ key, title }) => [key, title]),
      [["DEMO-1", "Child"]]
    );
    assert.equal(timeline.totals.issues, 1);
    // Only the session with transcript rows visible at the observation has an observed span. The
    // folder and parent members have none in this generation, so no window counts them.
    assert.equal(timeline.totals.sessions, 1);
    assert.equal(
      timeline.density.reduce((sum, n) => sum + n, 0),
      2
    );
    assert.equal(timeline.totals.timeByState, null);
    assert.equal(timeline.totals.timeByPart, null);
    assert.equal(timeline.totals.partialWorkSessions, 1);
    assert.equal(timeline.totals.activityThrough, new Date(at + 125_000).toISOString());

    const overview = await get(apiRoutes.timelineSummary, selection);
    assert.equal(overview.status, 200);
    assert.deepEqual(summarySchema.parse(await overview.json()).totals, timeline.totals);
    const details = new URLSearchParams(selection);
    details.set("issue", "DEMO-1");
    details.set("generation", generation.id);
    const roleDetails = new URLSearchParams(details);
    roleDetails.set("role", "worker");
    const sessionResponse = await get(apiRoutes.timelineSessions, roleDetails);
    assert.equal(sessionResponse.status, 200);
    const sessions = sessionsSchema.parse(await sessionResponse.json()).sessions.rows;
    assert.deepEqual(
      sessions.map(({ host, sessionId, startedAt, evidence }) => [
        host,
        sessionId,
        startedAt,
        evidence,
      ]),
      [[h, s, new Date(at + 6).toISOString(), ["title", "folder", "parent", "claim"]]]
    );
    const beforeCommit = sessions.find(({ host, sessionId }) => host === h && sessionId === s);
    assert(beforeCommit);
    assert.equal(beforeCommit.timeByState, null);
    assert.equal(beforeCommit.timeByPart, null);
    assert.equal(beforeCommit.partialWorkSessions, 1);
    // The session has no transcript span or activity to place it in the window.
    const staleSelection = new URLSearchParams(roleDetails);
    staleSelection.set("root", "DEMO-2");
    staleSelection.set("issue", "DEMO-2");
    const staleResponse = await get(apiRoutes.timelineSessions, staleSelection);
    assert.equal(staleResponse.status, 404);
    assert.equal(errorSchema.parse(await staleResponse.json()).error.code, "role_not_in_scope");
    yield passed("issue-pages");
    async function checkRecoveredWork() {
      const recoveredModel = registry.openWriter(":memory:");
      try {
        const recovered = await recoveredModel.refresh(recoverySources, sqlCut, signal);
        staleSelection.set("generation", recovered.id);
        const recoveredApp = createHandler(
          registry.routes({ model: recoveredModel, sources: recoverySources })
        );
        const result = await recoveredApp(
          new Request(`http://localhost${apiRoutes.timelineSessions}?${staleSelection}`, {
            headers,
          })
        );
        assert.equal(result.status, 200);
        const { rows } = sessionsSchema.parse(await result.json()).sessions;
        assert.deepEqual(
          rows.map(({ sessionId, timeByState, partialWorkSessions }) => [
            sessionId,
            timeByState,
            partialWorkSessions,
          ]),
          [["old-comment", { model: 490 }, 0]]
        );
        assert.deepEqual(
          recoveredModel.db
            .query(
              "SELECT complete_through FROM session_work_coverage WHERE host = ? AND session_id = ?"
            )
            .get(h, "old-comment"),
          { complete_through: 1_900_000_145_000 }
        );
        const recoveredTotals = async (scope: Record<string, string>) => {
          const range = { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
          const response = await recoveredApp(
            new Request(
              `http://localhost${apiRoutes.timelineSummary}?${new URLSearchParams({ ...scope, ...range })}`,
              { headers }
            )
          );
          assert.equal(response.status, 200);
          return summarySchema.parse(await response.json()).totals;
        };
        // Only its transcript span puts each of these sessions in the window: the DEMO-6 link
        // ends before the window, and the late experiment run has no activity in it.
        const spanOnly = {
          sessions: 1,
          timeByState: null,
          timeByPart: null,
          partialWorkSessions: 1,
          activityThrough: new Date(at + 125_000).toISOString(),
        };
        assert.deepEqual(await recoveredTotals({ root: "DEMO-6" }), { issues: 1, ...spanOnly });
        assert.deepEqual(await recoveredTotals({ experiment: "fixture-late" }), {
          issues: 0,
          experiments: 1,
          ...spanOnly,
        });
      } finally {
        recoveredModel.close();
      }
    }
    async function checkIssueTranscript() {
      details.set("host", h);
      details.set("session", s);
      const markers = await get(apiRoutes.timelineMarkers, details);
      assert.equal(markers.status, 200);
      assert.deepEqual(
        markersSchema.parse(await markers.json()).markers.rows.map((row) => row.kind),
        ["compaction"]
      );
      const transcript = await get(apiRoutes.timelineTranscript, details);
      assert.equal(transcript.status, 200);
      const page = transcriptSchema.parse(await transcript.json());
      assert.equal(page.receipt.generation, generation.id);
      const entries = page.entries.rows;
      assert.deepEqual(entries.map(({ text }) => text).sort(), [
        "before display bucket boundary",
        "first",
        "included marker",
        "newly observed append",
        "second",
      ]);
      const expectedPair = entries.filter(
        ({ at: time }) => time === new Date(at + 8).toISOString()
      );
      assert.equal(expectedPair.length, 2);
      assert.equal(new Set(expectedPair.map(({ id }) => id)).size, 2);
      const first = (await sources.transcript(h, s, from, to, null, 1, signal, to))[0];
      assert(first);
      assert.deepEqual([first.id, first.text], [expectedPair[0]?.id, expectedPair[0]?.text]);
      const second = (await sources.transcript(h, s, from, to, first, 1, signal, to))[0];
      assert(second);
      assert.deepEqual([second.id, second.text], [expectedPair[1]?.id, expectedPair[1]?.text]);
      const remainder = await sources.transcript(h, s, from, to, second, 10, signal, to);
      assert.deepEqual(
        remainder.map(({ text }) => text),
        ["before display bucket boundary", "included marker"]
      );
    }
    async function checkUnavailableTranscripts() {
      const unavailableTranscripts = [
        [h, "reset", to],
        [h, "late-tool", observedAt],
        [h, "invalidated", at + 110_000],
        ["fixture-loading", s, observedAt],
      ] as const;
      await Promise.all(
        unavailableTranscripts.map(([host, session, cut]) =>
          assert.rejects(
            sources.transcript(host, session, from, to, null, 1, signal, cut),
            TranscriptObservationError,
            `Expected an observation error for ${host}/${session}`
          )
        )
      );
      assert.deepEqual(
        await sources.transcript("wrong-host", s, from, to, null, 1, signal, observedAt),
        []
      );
    }
    await checkRecoveredWork();
    yield passed("recovered-work");
    await checkIssueTranscript();
    yield passed("issue-transcript");
    await checkUnavailableTranscripts();
    yield passed("unavailable-transcripts");

    const experiment = experimentSelection(experimentId);
    const experimentResponse = await get(apiRoutes.timeline, experiment);
    assert.equal(experimentResponse.status, 200);
    const experimentTimeline = timelineSchema.parse(await experimentResponse.json());
    assert.equal(experimentTimeline.receipt.generation, generation.id);
    assert.deepEqual(experimentTimeline.receipt.scope, {
      kind: "experiments",
      ids: [experimentId],
    });
    assert.deepEqual(membershipCoverage(experimentTimeline.receipt), [
      modernCoverage,
      { ...modernCoverage, source: "legacy trial membership", host: legacyHost },
    ]);
    assert.deepEqual(experimentTimeline.issues.rows, []);
    assert.equal(experimentTimeline.totals.issues, 0);
    assert.equal(experimentTimeline.totals.experiments, 1);
    assert.equal(experimentTimeline.totals.sessions, 1);
    assert.equal(experimentTimeline.totals.partialWorkSessions, 1);
    assert.equal(experimentTimeline.totals.timeByState, null);
    assert.equal(experimentTimeline.totals.timeByPart, null);
    assert.equal(
      experimentTimeline.density.reduce((sum, n) => sum + n, 0),
      2
    );
    assert.deepEqual(
      experimentTimeline.experiments?.rows.map(({ id, sessions, marks, timeByState }) => [
        id,
        sessions,
        marks,
        timeByState,
      ]),
      [[experimentId, 1, [], null]]
    );
    const experimentOverview = await get(apiRoutes.timelineSummary, experiment);
    assert.equal(experimentOverview.status, 200);
    assert.deepEqual(
      summarySchema.parse(await experimentOverview.json()).totals,
      experimentTimeline.totals
    );
    const experimentDetails = new URLSearchParams(experiment);
    experimentDetails.set("experimentId", experimentId);
    experimentDetails.set("generation", generation.id);
    const experimentRoles = await get(apiRoutes.timelineRoles, experimentDetails);
    assert.equal(experimentRoles.status, 200);
    assert.deepEqual(
      rolesSchema
        .parse(await experimentRoles.json())
        .roles.rows.map(({ role, sessions }) => [role, sessions]),
      [[experimentRole, 1]]
    );
    const experimentRoleDetails = new URLSearchParams(experimentDetails);
    experimentRoleDetails.set("role", experimentRole);
    const experimentSessions = await get(apiRoutes.timelineSessions, experimentRoleDetails);
    assert.equal(experimentSessions.status, 200);
    assert.deepEqual(
      sessionsSchema
        .parse(await experimentSessions.json())
        .sessions.rows.map((row) => [row.host, row.sessionId, row.evidence, row.timeByState]),
      [[experimentHost, experimentSession, ["experiment_path"], null]]
    );
    experimentDetails.set("host", experimentHost);
    experimentDetails.set("session", experimentSession);

    // The edge sessions' transcript spans end at the window start or have no end, and they have no
    // activity, so neither has an observed span in the window.
    for (const [id, count] of [
      [legacyId, 1],
      ["fixture-edge", 0],
      ["fixture-late", 1],
      ["fixture-load-edge", 0],
    ] as const) {
      const scope = experimentSelection(id);
      const page = await get(apiRoutes.timeline, scope);
      assert.equal(page.status, 200);
      const scoped = timelineSchema.parse(await page.json());
      assert.equal(scoped.receipt.generation, generation.id);
      assert.deepEqual(
        scoped.experiments?.rows.map(({ id, sessions }) => [id, sessions]),
        count ? [[id, count]] : []
      );
      assert.equal(scoped.totals.sessions, count);
      const overview = await get(apiRoutes.timelineSummary, scope);
      assert.equal(overview.status, 200);
      assert.deepEqual(summarySchema.parse(await overview.json()).totals, scoped.totals);
    }
    const legacyDetails = experimentSelection(legacyId);
    legacyDetails.set("experimentId", legacyId);
    legacyDetails.set("generation", generation.id);
    const legacyRoleDetails = new URLSearchParams(legacyDetails);
    legacyRoleDetails.set("role", experimentRole);
    const legacySessions = await get(apiRoutes.timelineSessions, legacyRoleDetails);
    assert.equal(legacySessions.status, 200);
    assert.deepEqual(
      sessionsSchema
        .parse(await legacySessions.json())
        .sessions.rows.map(({ host, sessionId, evidence }) => [host, sessionId, evidence]),
      [[legacyHost, legacySession, ["trial_folder"]]]
    );
    legacyDetails.set("host", legacyHost);
    legacyDetails.set("session", legacySession);
    const [experimentTranscript, legacyTranscript] = await Promise.all([
      get(apiRoutes.timelineTranscript, experimentDetails),
      get(apiRoutes.timelineTranscript, legacyDetails),
    ]);
    assert.equal(experimentTranscript.status, 200);
    assert(
      transcriptSchema
        .parse(await experimentTranscript.json())
        .entries.rows.some(({ text }) => text === "Synthetic experiment activity")
    );
    assert.equal(legacyTranscript.status, 200);
    assert.deepEqual(
      transcriptSchema.parse(await legacyTranscript.json()).entries.rows.map(({ text }) => text),
      ["Synthetic legacy activity"]
    );
    yield passed("experiment-pages");
    const requestsBeforeWrongCorpus = requests;
    legacyDetails.set("host", experimentHost);
    assert.equal((await get(apiRoutes.timelineTranscript, legacyDetails)).status, 404);
    experimentDetails.set("host", legacyHost);
    assert.equal((await get(apiRoutes.timelineTranscript, experimentDetails)).status, 404);
    assert.equal(requests, requestsBeforeWrongCorpus, "Wrong-corpus transcript reached the store");

    const wrongExperiment = new URLSearchParams(experiment);
    wrongExperiment.set("experiment", "wrong-experiment");
    const emptyExperiment = await get(apiRoutes.timeline, wrongExperiment);
    assert.equal(emptyExperiment.status, 200);
    const emptyExperimentTimeline = timelineSchema.parse(await emptyExperiment.json());
    assert.equal(emptyExperimentTimeline.totals.sessions, 0);
    assert.deepEqual(emptyExperimentTimeline.experiments?.rows, []);
    wrongExperiment.set("experimentId", experimentId);
    wrongExperiment.set("generation", generation.id);
    wrongExperiment.set("host", experimentHost);
    wrongExperiment.set("session", experimentSession);
    const requestsBeforeWrongExperiment = requests;
    assert.equal((await get(apiRoutes.timelineTranscript, wrongExperiment)).status, 404);
    const experimentInIssueScope = new URLSearchParams(details);
    experimentInIssueScope.set("host", experimentHost);
    experimentInIssueScope.set("session", experimentSession);
    assert.equal((await get(apiRoutes.timelineTranscript, experimentInIssueScope)).status, 404);
    assert.equal(
      requests,
      requestsBeforeWrongExperiment,
      "Out-of-scope experiment reached the store"
    );
    yield passed("out-of-scope");

    selection.delete("root");
    // DEMO-2 holds one session with an observed span. DEMO-6's link has a stored end before the
    // window, but its session's transcript overlaps the window, so it counts there and above.
    for (const [parameter, value, count] of [
      ["root", "DEMO-2", 1],
      ["root", "DEMO-6", 1],
      ["project", "DEMO", 2],
      ["scope", "all", 2],
    ] as const) {
      selection.set(parameter, value);
      const response = await get(apiRoutes.timelineSummary, selection);
      assert.equal(response.status, 200);
      assert.equal(summarySchema.parse(await response.json()).totals.sessions, count);
      selection.delete(parameter);
    }
    const all = await get(apiRoutes.timeline, selection);
    assert.equal(all.status, 200);
    const allTimeline = timelineSchema.parse(await all.json());
    const rankedIssues = allTimeline.issues.rows.map(({ key }) => key);
    assert(rankedIssues.includes("DEMO-1"));
    assert(rankedIssues.includes("DEMO-6"));
    assert(!rankedIssues.includes("A-DEMO-9"));
    assert(!rankedIssues.includes("DEMO-9"));
    assert(!rankedIssues.includes("DEMO-007"));
    const unknownLinks = allTimeline.receipt.coverage.find(
      ({ source, state, detail }) =>
        source === "sessions unknown at the cut" &&
        state === "unknown" &&
        detail?.includes("have issue links")
    );
    assert.match(unknownLinks?.detail ?? "", /membership-only/);
    assert.match(unknownLinks?.detail ?? "", /other-project/);
    const links = allTimeline.receipt.coverage.find(({ source }) => source === "issue links");
    assert.equal(links?.state, "unknown");
    assert.match(links.detail ?? "", /^Rejected membership rows with invalid issue keys: 1\./);
    assert.match(links.detail ?? "", /Rejected membership rows without a transcript host: 1\./);
    assert.match(links.detail ?? "", /Membership rows this version could not read: 0\./);
    assert.match(links.detail ?? "", /Claim-linked session coverage depends on the store/);
    assert(!allTimeline.receipt.coverage.some(({ host }) => host === ""));
    selection.set("root", "NOT-1");
    const wrong = await get(apiRoutes.timeline, selection);
    assert.equal(wrong.status, 200);
    const wrongTimeline = timelineSchema.parse(await wrong.json());
    assert.equal(wrongTimeline.totals.sessions, 0);
    assert.deepEqual(wrongTimeline.issues.rows, []);
    const requestsBeforeWrongScope = requests;
    details.set("root", "NOT-1");
    assert.equal((await get(apiRoutes.timelineTranscript, details)).status, 404);
    assert.equal(requests, requestsBeforeWrongScope, "Wrong-scope transcript reached the store");
    yield passed("scope-summaries");

    const scope = { ...sqlCut, previous: at, previousTo: to - 1, issueKeys: ["DEMO-1"] };
    // The answer for DEMO-1 holds a hostless claim, which is no membership; its other links are.
    assert.deepEqual(
      (await Array.fromAsync(sources.memberships(scope, signal)))
        .map(({ host, sessionId }) => [host, sessionId])
        .sort(([a, b], [c, d]) => `${a}\t${b}`.localeCompare(`${c}\t${d}`)),
      [
        [h, s],
        [other, s],
        ["uncovered", "farm"],
      ],
      "Hostless claim was accepted as a membership, or a DEMO-1 membership is missing"
    );
    assert.deepEqual(
      await Array.fromAsync(sources.memberships({ ...scope, issueKeys: ["NOT-1"] }, signal)),
      []
    );
    // A link stored before the window enters when its session's transcript overlaps the window,
    // from batches loaded before the observation only: `late-batch`'s transcript is in a batch
    // loaded after every observation of this workload.
    assert.deepEqual(
      (await Array.fromAsync(sources.memberships({ ...scope, issueKeys: ["DEMO-6"] }, signal))).map(
        ({ sessionId }) => sessionId
      ),
      ["stale-link"]
    );
    yield passed("memberships");
    assert(sources.changedSessions);
    const [
      changed,
      sourceMarkers,
      stageVisits,
      otherStageVisits,
      wideRevisions,
      selectedRevisions,
    ] = await runTogether([
      Array.fromAsync(sources.changedSessions({ ...scope, issueKeys: [] }, signal)),
      Array.fromAsync(sources.markers(scope, signal)),
      Array.fromAsync(sources.stageMarkers?.(scope, "DEMO", signal) ?? []),
      Array.fromAsync(sources.stageMarkers?.(scope, "OTHER", signal) ?? []),
      Array.fromAsync(intervalRevisions({ ...sqlCut, from: at, previous: null }, signal)),
      Array.fromAsync(
        intervalRevisions(
          {
            ...scope,
            sessions: [
              { host: h, sessionId: "membership-only" },
              { host: experimentHost, sessionId: experimentSession },
            ],
          },
          signal
        )
      ),
    ]);
    assert.deepEqual(
      changed.map(({ host, sessionId }) => [host, sessionId]),
      [
        ...[
          "compacted-work",
          "corrected",
          "deleted",
          "future-invalidation",
          "invalidated",
          "left-edge",
          "membership-only",
          "old-comment",
          "other-project",
          "reset",
          s,
        ].map((session) => [h, session]),
        ...["future", "future-reset", s].map((session) => [other, session]),
        ["fixture-held", "loading-session"],
        [legacyHost, legacySession],
        [experimentHost, "fixture-late-run"],
        [experimentHost, experimentSession],
        ["uncovered", "farm"],
      ]
    );
    assert.deepEqual(
      sourceMarkers.map(({ kind }) => kind),
      ["issue.claimed", "artifact.created", "pull.opened", "pull.merged", "compaction"]
    );
    assert.deepEqual(
      stageVisits.map(({ id, kind, label }) => [id, kind, label]),
      [["stage-visit-id", "stage.review", "done"]]
    );
    assert.deepEqual(otherStageVisits, []);
    assert.equal(sourceMarkers[1]?.href, "dispatch://DEMO-1/artifact/fixture");
    assert.equal(sourceMarkers[1]?.label, "Current label");

    assert.deepEqual(wideRevisions, [
      { host: h, sessionId: "left-edge", revision: "2", certified: false, refused: true },
      { host: h, sessionId: "membership-only", revision: "1", certified: true, refused: false },
      { host: h, sessionId: "old-comment", revision: "3", certified: false, refused: false },
      { host: h, sessionId: "other-project", revision: "1", certified: false, refused: false },
      { host: h, sessionId: s, revision: "2", certified: false, refused: false },
      { host: other, sessionId: s, revision: "2", certified: false, refused: false },
      { host: "uncovered", sessionId: "farm", revision: "1", certified: false, refused: false },
    ]);
    assert.deepEqual(selectedRevisions, [
      { host: h, sessionId: "membership-only", revision: "1", certified: true, refused: false },
      {
        host: experimentHost,
        sessionId: experimentSession,
        revision: "4",
        certified: false,
        refused: false,
      },
    ]);
    yield passed("changes");

    const coverage = await sources.coverage({ ...sqlCut, previous: null }, signal);
    // The source reports only host inputs; each receipt adds its own uncounted member sessions.
    const host = coverage.find((row) => row.source === "intervals" && row.host === h);
    assert.equal(host?.completeThrough, at + 125_000);
    assert.equal(host.detail, null);
    assert.deepEqual(
      model.db
        .query(
          "SELECT state, complete_through, detail FROM coverage WHERE source = 'intervals' AND host = ?"
        )
        .get(h),
      { state: "complete", complete_through: at + 125_000, detail: null }
    );
    const receipt = timeline.receipt.coverage.find(
      (row) => row.source === "intervals" && row.host === h
    );
    assert.equal(receipt?.state, "partial");
    assert.equal(receipt.detail, "1 session waiting for the classifier.");
    for (const source of ["transcripts", "intervals"]) {
      const clean = coverage.find((row) => row.source === source && row.host === "fixture-clean");
      assert.equal(clean?.state, "partial");
      assert.equal(clean.completeThrough, at + 119_000);
      const loading = coverage.find(
        (row) => row.source === source && row.host === "fixture-loading"
      );
      assert.equal(loading?.state, "partial");
      assert.equal(loading.completeThrough, undefined);
    }
    const heldRows = coverage.filter((row) => row.host === "fixture-held");
    assert.deepEqual(
      heldRows.map(({ source, completeThrough }) => [source, completeThrough]),
      [
        ["transcripts", at + 119_000],
        ["intervals", undefined],
      ]
    );
    const linkOnly = coverage.find(
      (row) => row.source === "transcripts" && row.host === "fixture-late"
    );
    assert.deepEqual(
      [linkOnly?.state, linkOnly?.detail],
      ["unknown", "No committed transcript load."]
    );
    yield passed("coverage");

    const afterCommit = await model.refresh(
      sources,
      { ...sqlCut, to: workCommit + 1, observedAt: workCommit + 1 },
      signal
    );
    roleDetails.set("generation", afterCommit.id);
    for (const end of [to, workCommit + 1]) {
      roleDetails.set("to", new Date(end).toISOString());
      const response = await get(apiRoutes.timelineSessions, roleDetails);
      assert.equal(response.status, 200);
      const session = sessionsSchema
        .parse(await response.json())
        .sessions.rows.find(({ host, sessionId }) => host === h && sessionId === s);
      assert(session);
      assert.deepEqual(session.timeByState, { outside_classifier: 92, stalled: 892 });
      assert.deepEqual(session.timeByPart, {
        work: 0,
        waiting: 0,
        stalled: 892,
        interrupted: 0,
        outsideClassifier: 92,
        residualGap: 0,
        unknown: 0,
      });
      assert.equal(session.partialWorkSessions, end > workCommit ? 1 : 0);
    }
    yield passed("after-commit");
    if (storeFailure !== undefined) throw storeFailure;
    return {
      modernOnly: initialRows.length,
      configured: configuredRows.length,
      afterCut: afterCut.length,
    };
  } catch (error) {
    throw storeFailure ?? error;
  } finally {
    model.close();
    await store.stop(true);
  }
}
