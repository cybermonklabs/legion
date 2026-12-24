import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import {
  markersSchema,
  sessionsSchema,
  summarySchema,
  timelineSchema,
  transcriptSchema,
} from "../../shared/timeline";
import { createHandler } from "../http";
import { loadSurfaceModules } from "../surface-modules";
import { registerSurfaces } from "../surface-registry";
import { createSources, TranscriptObservationError } from "./index";
import { createReader } from "./store";

export const at = 1_900_000_020_000;
export const h = "fixture-a";
export const other = "fixture-b";
export const s = "same-id";
export const sqlCut = { from: at + 5, to: at + 120_000, observedAt: at + 130_000 };
export type BoundParameters = readonly (readonly [string, string])[];
export type Recording = { fingerprint: string; params: BoundParameters; ndjson: string };
type ReadSql = (sql: string, params: BoundParameters) => string | Promise<string>;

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
    async read(sql: string, params: BoundParameters) {
      const identity = identifySql(sql, params);
      const key = requestKey(identity);
      const previous = records.get(key);
      if (previous !== undefined) return previous.ndjson;
      const ndjson = await read(sql, params);
      records.set(key, { ...identity, ndjson });
      return ndjson;
    },
    recordings: () =>
      Array.from(records.entries())
        .sort(([a], [b]) => (a < b ? -1 : 1))
        .map(([, row]) => row),
  };
}

export function replaySql(recordings: readonly Recording[]) {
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

export async function runSqlWorkload(read: ReadSql) {
  const { from, to, observedAt } = sqlCut;
  const signal = AbortSignal.timeout(90_000);
  let storeFailure: unknown;
  let requests = 0;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      requests++;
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
        return new Response(await read(sql.replaceAll("\r\n", "\n"), params), {
          headers: { "content-type": "application/x-ndjson" },
        });
      } catch (error) {
        storeFailure ??= error;
        return new Response(null, { status: 422 });
      }
    },
  });
  const env = { ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href };
  const reader = createReader(env);
  const sources = createSources(env, reader);
  const registry = registerSurfaces(await loadSurfaceModules(), reader);
  const model = registry.openWriter(":memory:");
  const headers = { "Tailscale-User-Login": "fixture@example.com" };
  try {
    const initial = await model.refresh(sources, { from, to: to - 1, observedAt: to }, signal);
    const generation = await model.refresh(sources, sqlCut, signal);
    assert.notEqual(initial.id, generation.id);
    const app = createHandler(registry.routes({ model, sources }));
    const selection = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(from).toISOString(),
      to: new Date(to).toISOString(),
    });
    const get = (path: string, params: URLSearchParams) =>
      app(new Request(`http://localhost${path}?${params}`, { headers }));
    const response = await get("/api/timeline", selection);
    assert.equal(response.status, 200);
    const timeline = timelineSchema.parse(await response.json());
    assert.equal(timeline.receipt.generation, generation.id);
    assert.deepEqual(
      timeline.issues.rows.map(({ key, title }) => [key, title]),
      [["DEMO-1", "Child"]]
    );
    assert.equal(timeline.totals.issues, 1);
    assert.equal(timeline.totals.sessions, 3);
    assert.equal(
      timeline.density.reduce((sum, n) => sum + n, 0),
      2
    );
    assert.deepEqual(timeline.totals.timeByState, { outside_classifier: 92, stalled: 892 });
    assert.equal(timeline.totals.partialWorkSessions, 2);
    assert.equal(timeline.totals.activityThrough, null);

    const overview = await get("/api/timeline/summary", selection);
    assert.equal(overview.status, 200);
    assert.deepEqual(summarySchema.parse(await overview.json()).totals, timeline.totals);
    const details = new URLSearchParams(selection);
    details.set("issue", "DEMO-1");
    details.set("generation", generation.id);
    const roleDetails = new URLSearchParams(details);
    roleDetails.set("role", "worker");
    const sessionResponse = await get("/api/timeline/sessions", roleDetails);
    assert.equal(sessionResponse.status, 200);
    const sessions = sessionsSchema.parse(await sessionResponse.json()).sessions.rows;
    assert.deepEqual(
      sessions.map(({ host, sessionId, startedAt, evidence }) => [
        host,
        sessionId,
        startedAt,
        evidence,
      ]),
      [
        [h, s, new Date(at + 8).toISOString(), ["title", "folder", "parent", "claim"]],
        ["uncovered", "farm", new Date(at + 10).toISOString(), ["folder", "parent"]],
        [other, s, new Date(at + 1000).toISOString(), ["parent"]],
      ]
    );
    const certified = sessions.find(({ host, sessionId }) => host === h && sessionId === s);
    assert(certified);
    assert.deepEqual(certified.timeByState, { outside_classifier: 92, stalled: 892 });
    assert.equal(certified.partialWorkSessions, 0);
    const staleSelection = new URLSearchParams(roleDetails);
    staleSelection.set("root", "DEMO-2");
    staleSelection.set("issue", "DEMO-2");
    const staleResponse = await get("/api/timeline/sessions", staleSelection);
    assert.equal(staleResponse.status, 200);
    const staleRows = sessionsSchema.parse(await staleResponse.json()).sessions.rows;
    assert.deepEqual(
      staleRows.map(({ host, sessionId, timeByState, partialWorkSessions }) => [
        host,
        sessionId,
        timeByState,
        partialWorkSessions,
      ]),
      [[h, "old-comment", null, 1]]
    );
    details.set("host", h);
    details.set("session", s);
    const markers = await get("/api/timeline/markers", details);
    assert.equal(markers.status, 200);
    assert.deepEqual(
      markersSchema.parse(await markers.json()).markers.rows.map((row) => row.kind),
      ["compaction"]
    );
    const transcript = await get("/api/timeline/transcript", details);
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
    const expectedPair = entries.filter(({ at: time }) => time === new Date(at + 8).toISOString());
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

    for (const [host, session, cut] of [
      [h, "reset", to],
      [h, "late-tool", observedAt],
      [h, "invalidated", at + 110_000],
      ["uncovered", s, observedAt],
    ] as const) {
      await assert.rejects(
        sources.transcript(host, session, from, to, null, 1, signal, cut),
        TranscriptObservationError,
        `Expected an observation error for ${host}/${session}`
      );
    }
    assert.deepEqual(
      await sources.transcript("wrong-host", s, from, to, null, 1, signal, observedAt),
      []
    );

    selection.delete("root");
    for (const [parameter, value, count] of [
      ["root", "DEMO-2", 4],
      ["project", "DEMO", 5],
      ["scope", "all", 6],
    ] as const) {
      selection.set(parameter, value);
      const response = await get("/api/timeline/summary", selection);
      assert.equal(response.status, 200);
      assert.equal(summarySchema.parse(await response.json()).totals.sessions, count);
      selection.delete(parameter);
    }
    const all = await get("/api/timeline", selection);
    assert.equal(all.status, 200);
    const allTimeline = timelineSchema.parse(await all.json());
    const rankedIssues = allTimeline.issues.rows.map(({ key }) => key);
    assert.equal(rankedIssues[0], "DEMO-1");
    assert(rankedIssues.includes("A-DEMO-9"));
    assert(rankedIssues.includes("DEMO-9"));
    assert(!rankedIssues.includes("DEMO-007"));
    const links = allTimeline.receipt.coverage.find(({ source }) => source === "issue links");
    assert.equal(links?.state, "unknown");
    assert.match(links.detail ?? "", /^Rejected membership rows with invalid issue keys: 1\./);
    assert.match(
      links.detail ?? "",
      /does not link sessions from claims or inherit links from claimed parents/
    );
    selection.set("root", "NOT-1");
    const wrong = await get("/api/timeline", selection);
    assert.equal(wrong.status, 200);
    const wrongTimeline = timelineSchema.parse(await wrong.json());
    assert.equal(wrongTimeline.totals.sessions, 0);
    assert.deepEqual(wrongTimeline.issues.rows, []);
    const requestsBeforeWrongScope = requests;
    details.set("root", "NOT-1");
    assert.equal((await get("/api/timeline/transcript", details)).status, 404);
    assert.equal(requests, requestsBeforeWrongScope, "Wrong-scope transcript reached the store");

    const scope = { ...sqlCut, previous: at, previousTo: to - 1, issueKeys: ["DEMO-1"] };
    assert.deepEqual(
      await Array.fromAsync(sources.memberships({ ...scope, issueKeys: ["NOT-1"] }, signal)),
      []
    );
    assert(sources.changedSessions);
    assert.deepEqual(
      (await Array.fromAsync(sources.changedSessions({ ...scope, issueKeys: [] }, signal))).map(
        ({ host, sessionId }) => [host, sessionId]
      ),
      [
        ...[
          "corrected",
          "deleted",
          "invalidated",
          "membership-only",
          "old-comment",
          "reset",
          s,
        ].map((session) => [h, session]),
        ["uncovered", "farm"],
      ]
    );
    const sourceMarkers = await Array.fromAsync(sources.markers(scope, signal));
    assert.deepEqual(
      sourceMarkers.map(({ kind }) => kind),
      [
        "issue.claimed",
        "artifact.created",
        "pull.opened",
        "stage.review",
        "pull.merged",
        "compaction",
      ]
    );
    assert.equal(sourceMarkers[1]?.href, "dispatch://DEMO-1/artifact/fixture");
    assert.equal(sourceMarkers[1]?.label, "Current label");

    assert(sources.intervalRevisions);
    assert.deepEqual(
      // This wider source read includes the refused session that ends at the API window's start.
      await Array.fromAsync(
        sources.intervalRevisions({ ...sqlCut, from: at, previous: null }, signal)
      ),
      [
        { host: h, sessionId: "left-edge", revision: "2", certified: false },
        { host: h, sessionId: "membership-only", revision: "1", certified: true },
        { host: h, sessionId: "old-comment", revision: "3", certified: false },
        { host: h, sessionId: "other-project", revision: "1", certified: false },
        { host: h, sessionId: s, revision: "2", certified: true },
        { host: other, sessionId: s, revision: "2", certified: false },
        { host: "uncovered", sessionId: "farm", revision: "1", certified: false },
      ]
    );

    const coverage = await sources.coverage({ ...sqlCut, previous: null }, signal);
    const pending = coverage.find((row) => row.source === "intervals" && row.host === h);
    assert.equal(pending?.state, "partial");
    assert.equal(pending.completeThrough, undefined);
    for (const source of ["transcripts", "intervals"]) {
      const clean = coverage.find((row) => row.source === source && row.host === "fixture-clean");
      assert.equal(clean?.state, "partial");
      assert.equal(clean.completeThrough, at + 119_000);
      const held = coverage.find((row) => row.source === source && row.host === "fixture-held");
      assert.equal(held?.completeThrough, undefined);
    }
    if (storeFailure !== undefined) throw storeFailure;
  } catch (error) {
    throw storeFailure ?? error;
  } finally {
    model.close();
    await store.stop(true);
  }
}
