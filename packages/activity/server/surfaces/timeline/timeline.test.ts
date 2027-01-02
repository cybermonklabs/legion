import { expect, spyOn, test } from "bun:test";
import { errorSchema } from "../../../shared/contract";
import {
  finishedIssueStatus,
  type Marker,
  type Markers,
  markerLabelCharacters,
  markersSchema,
  rolesSchema,
  sessionsSchema,
  summarySchema,
  type TimeParts,
  timelineMoreSchema,
  timelinePageSchema,
  timelineSchema,
  transcriptSchema,
  workTimeClassification,
} from "../../../shared/timeline";
import { coverageOffset } from "../../../web/src/surfaces/timeline/plot";
import { classifiedWaitingLabel } from "../../../web/src/surfaces/timeline/present";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import { idleHostDetail } from "../../selection";
import { createSources, TranscriptObservationError } from "../../sources";
import { queries } from "../../sources/queries";
import { createReader, StoreResponseError } from "../../sources/store";
import { replicaStatusRows, storeAnswer } from "../../sources/store.fixture";
import type { Evidence, MarkerRecord, RecoverableWorkCut, Sources } from "../../sources/types";
import { migrations, routes, refresh as timelineRefresh } from "./index";
import { skillHistoryCallsQuery } from "./skills";
import { effortByKey, storedEffort, targetWork } from "./target-work";

const refresh = timelineRefresh();

const t = Date.parse("2025-01-01T00:00:00Z");
const minute = 60_000;
const span = { from: t, to: t + 4 * minute, observedAt: t + 4 * minute + 1_000 };
const header = { "Tailscale-User-Login": "operator@example.com" };
const window = "from=2025-01-01T00:01:00.000Z&to=2025-01-01T00:03:00.000Z";
const { classifierVersion } = workTimeClassification;
const classifiedParts: TimeParts = {
  work: 60_017,
  waiting: 0,
  stalled: 59_983,
  interrupted: 0,
  outsideClassifier: 0,
  residualGap: 0,
  unknown: 0,
};

function fixture(): Sources {
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
      yield { key: "DEMO-2", project: "DEMO", title: "Child", status: null, ancestors: ["DEMO-1"] };
      yield { key: "ELSE-1", project: "ELSE", title: null, status: null, ancestors: [] };
      for (let i = 100; i < 160; i++)
        yield {
          key: `DEMO-${i}`,
          project: "DEMO",
          title: null,
          status: null,
          ancestors: ["DEMO-1"],
        };
    },
    async *memberships() {
      yield {
        issueKey: "DEMO-1",
        host: "good",
        sessionId: "same",
        title: null,
        role: "lead",
        startedAt: t,
        endedAt: span.to,
        evidence: ["title"],
      };
      yield {
        issueKey: "DEMO-2",
        host: "good",
        sessionId: "same",
        title: null,
        role: "lead",
        startedAt: t,
        endedAt: span.to,
        evidence: ["parent"],
      };
      yield {
        issueKey: "DEMO-2",
        host: "lag",
        sessionId: "same",
        title: null,
        role: "worker",
        startedAt: t,
        endedAt: span.to,
        evidence: ["folder"],
      };
      yield {
        issueKey: "ELSE-1",
        host: "good",
        sessionId: "exclusive",
        title: null,
        role: "worker",
        startedAt: t,
        endedAt: null,
        evidence: ["claim"],
      };
      for (let i = 0; i < 2050; i++)
        yield {
          issueKey: "DEMO-2",
          host: "good",
          sessionId: `worker-${i}`,
          title: null,
          role: "worker",
          startedAt: t + 2 * minute,
          endedAt: null,
          evidence: ["title"],
        };
      yield {
        issueKey: "DEMO-2",
        host: "good",
        sessionId: "outside",
        title: null,
        role: "worker",
        startedAt: t,
        endedAt: t + minute,
        evidence: ["title"],
      };
      yield {
        issueKey: "DEMO-2",
        host: "good",
        sessionId: "old-open",
        title: null,
        role: "worker",
        startedAt: t,
        endedAt: null,
        evidence: ["title"],
      };
      yield {
        issueKey: "DEMO-2",
        host: "good",
        sessionId: "upper",
        title: null,
        role: "worker",
        startedAt: t + 3 * minute,
        endedAt: null,
        evidence: ["title"],
      };
    },
    async *activity() {
      for (const [host, sessionId] of [
        ["good", "same"],
        ["lag", "same"],
        ["good", "exclusive"],
      ] as const) {
        yield { host, sessionId, at: t + minute, count: 5 };
      }
      yield { host: "good", sessionId: "same", at: t + minute + 10, count: 1 };
      yield { host: "good", sessionId: "same", at: t + 2 * minute, count: 3 };
      yield { host: "good", sessionId: "same", at: t + 3 * minute, count: 9 };
    },
    // Each span ends one millisecond before its stored membership end, so the stored and the
    // observed windows agree in this fixture. "same" on "good" starts at its first interval.
    async *transcriptSpans() {
      yield { host: "good", sessionId: "same", from: t + 1, to: span.to - 1 };
      yield { host: "lag", sessionId: "same", from: t, to: span.to - 1 };
      yield { host: "good", sessionId: "exclusive", from: t, to: span.to - 1 };
      for (let i = 0; i < 2050; i++)
        yield { host: "good", sessionId: `worker-${i}`, from: t + 2 * minute, to: span.to - 1 };
      yield { host: "good", sessionId: "outside", from: t, to: t + minute - 1 };
      yield { host: "good", sessionId: "old-open", from: t, to: span.to - 1 };
      yield { host: "good", sessionId: "upper", from: t + 3 * minute, to: span.to - 1 };
    },
    async *intervalRevisions() {
      yield { host: "good", sessionId: "same", revision: "1", certified: true };
      yield { host: "lag", sessionId: "same", revision: "1", certified: false };
    },
    async *intervals() {
      yield {
        host: "good",
        sessionId: "same",
        classified: { from: t + 1, to: t + 4 * minute },
        intervals: [
          {
            from: t + 1,
            to: t + 2 * minute + 17,
            state: "model",
            classifier: classifierVersion,
            revision: "1",
          },
          {
            from: t + 2 * minute + 17,
            to: t + 4 * minute,
            state: "stalled",
            classifier: classifierVersion,
            revision: "1",
          },
        ],
      };
      yield {
        host: "lag",
        sessionId: "same",
        classified: { from: t, to: t + 4 * minute },
        intervals: [
          {
            from: t,
            to: t + 4 * minute,
            state: "tool",
            classifier: classifierVersion,
            revision: "1",
          },
        ],
      };
    },
    async *markers() {
      yield {
        issueKey: "DEMO-2",
        id: "issue-mark",
        at: t + minute,
        kind: "comment",
        label: "Recorded comment",
        href: null,
      };
      yield {
        issueKey: "DEMO-2",
        id: "session-mark",
        at: t + minute,
        kind: "compaction",
        label: "Recorded compaction",
        href: null,
        host: "good",
        sessionId: "same",
      };
      for (let i = 0; i < 50; i++) {
        yield {
          issueKey: "DEMO-2",
          id: `z-${String(i).padStart(2, "0")}`,
          at: t + minute,
          kind: "comment",
          label: "Recorded comment",
          href: null,
        };
      }
    },
    async coverage() {
      return [
        { source: "intervals", host: "good", through: span.to, state: "complete", detail: null },
        { source: "transcripts", host: "good", through: span.to, state: "complete", detail: null },
        {
          source: "intervals",
          host: "lag",
          through: span.from,
          state: "partial",
          detail: "Import is behind.",
        },
      ];
    },
    async transcript(host, id, from, to, after, limit, _signal, observedAt) {
      expect(observedAt).toBe(span.observedAt);
      if (
        host !== "good" ||
        id !== "same" ||
        from !== t + minute ||
        to !== t + 3 * minute ||
        limit !== 51
      )
        throw new Error("Transcript request escaped its scope.");
      if (after) {
        expect(after).toEqual({ at: t + minute, id: "line-49" });
        return [{ at: t + minute, id: "line-50", kind: "text", text: "Recorded text" }];
      }
      return Array.from({ length: 51 }, (_, i) => ({
        at: t + minute,
        id: `line-${String(i).padStart(2, "0")}`,
        kind: "text",
        text: "Recorded text",
      }));
    },
  };
}

test.each([
  ["missing load starts", "no replication status for transcripts.load_starts", 0],
  ["queued reset after read", "replication is behind for transcripts.resets", 1],
  ["lost part before read", "transcripts.messages", 0],
  ["lost part after read", "transcripts.messages", 1],
  ["changed backend", "the backend changed", 1],
  ["ambiguous messages after read", "transcripts.messages", 1],
  ["hidden invalidations", "events.session_invalidations", 1],
] as const)("Timeline transcript handles %s", async (fault, detail, expectedReads) => {
  let transcriptReads = 0;
  const incoming = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      const headers = { "X-ClickHouse-Server-Display-Name": "transcript-replica" };
      if (sql.includes("FROM system.replicas")) {
        const rows = replicaStatusRows(sql, (table): Record<string, string | number> | null => {
          if (table === "transcripts.load_starts" && fault === "missing load starts") return null;
          if (table === "events.session_invalidations" && fault === "hidden invalidations")
            return null;
          if (
            table === "transcripts.messages" &&
            (fault === "lost part before read" ||
              (fault === "lost part after read" && transcriptReads > 0))
          )
            return { lost_part_count: 1 };
          if (transcriptReads === 0) return {};
          if (table === "transcripts.resets" && fault === "queued reset after read")
            return { queue_size: 1 };
          if (table === "transcripts.messages" && fault === "ambiguous messages after read")
            return { log_pointer: 0, log_max_index: 0 };
          return {};
        });
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
      }
      if (sql !== queries.transcript) return new Response(null, { status: 422 });
      transcriptReads++;
      if (fault === "changed backend") headers["X-ClickHouse-Server-Display-Name"] = "other";
      return storeAnswer(
        JSON.stringify({ id: "message-1", at: t + minute, kind: "user", text: "One entry" }),
        { headers }
      );
    },
  });
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(fixture(), span, new AbortController().signal, refresh);
    const env = { ACTIVITY_TRANSCRIPT_STORE_URL: incoming.url.href };
    const store = createReader(env);
    const handle = createHandler(routes({ model, sources: createSources(env, store), store }));
    const response = await handle(
      new Request(
        `http://localhost/api/timeline/transcript?root=DEMO-1&issue=DEMO-2&host=good&session=same&generation=${id}&${window}`,
        { headers: header }
      )
    );
    if (fault === "ambiguous messages after read" || fault === "hidden invalidations") {
      expect(response.status).toBe(200);
      const body = transcriptSchema.parse(await response.json());
      expect(body.entries.rows.map(({ text }) => text)).toEqual(["One entry"]);
      expect(body.receipt.coverage).toContainEqual({
        source: detail,
        host: null,
        through: null,
        state: "unknown",
        detail: "Replica status unavailable. Results may be incomplete.",
      });
    } else {
      expect(response.status).toBe(503);
      const retry = response.headers.get("Retry-After");
      if (fault === "queued reset after read") expect(Number(retry)).toBeGreaterThan(0);
      else expect(retry).toBeNull();
      expect(errorSchema.parse(await response.json()).error).toMatchObject({
        code: "unavailable",
        message: expect.stringContaining(detail),
      });
    }
    expect(transcriptReads).toBe(expectedReads);
  } finally {
    model.close();
    await incoming.stop(true);
  }
});

test("Timeline Skills advertises a retry for transient replica lag", async () => {
  type ReplicaStatus = Record<string, number>;
  type ReplicaRows = Record<string, ReplicaStatus>;
  const resets = "transcripts.resets";
  const lagging = { log_pointer: 19, log_max_index: 20 };
  const lost = { lost_part_count: 1 };
  let statuses: ReplicaRows = {};
  let finalStatuses: ReplicaRows | null = null;
  let reads = 0;
  let switchedGuard = 0;
  let guards = 0;
  const incoming = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      const headers = { "X-ClickHouse-Server-Display-Name": "skills-replica" };
      if (sql.includes("FROM system.replicas")) {
        const rows = replicaStatusRows(sql, (table) => statuses[table] ?? {}, [
          "transcripts.system_prompts",
        ]);
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
      }
      if (sql.includes("FROM transcripts.load_starts AS s")) {
        guards++;
        const backend = guards === switchedGuard ? "other-skills-replica" : "skills-replica";
        return storeAnswer(JSON.stringify({ host: "good", starts: 1, latest: "1", open: 0 }), {
          headers: { "X-ClickHouse-Server-Display-Name": backend },
        });
      }
      if (sql !== skillHistoryCallsQuery) return new Response(null, { status: 422 });
      reads++;
      if (finalStatuses !== null) statuses = finalStatuses;
      const evidence = { sessionId: "same", callsObserved: 0, candidates: [], changed: 0 };
      const rows = [
        { ...evidence, transcript: "present", payload: null },
        { ...evidence, transcript: null, payload: '"<skills>\\n- example: An offer.\\n</skills>"' },
      ];
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
    },
  });
  const model = openModel(":memory:", migrations);
  try {
    const sources = fixture();
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: incoming.url.href });
    const handle = createHandler(routes({ model, sources, store }));
    const request = new Request(
      `http://localhost/api/timeline/skills?root=DEMO-1&issue=DEMO-2&host=good&session=same&generation=${id}&${window}`,
      { headers: header }
    );
    const checkHeld = async (before: ReplicaRows, after: ReplicaRows | null = null) => {
      statuses = before;
      finalStatuses = after;
      reads = 0;
      const response = await handle(request.clone());
      expect(response.status).toBe(503);
      const { code, message } = errorSchema.parse(await response.json()).error;
      expect(code).toBe("skills_replica_held");
      expect(reads).toBe(after === null ? 0 : 1);
      return { retry: response.headers.get("Retry-After"), message };
    };

    const transientFaults: ReplicaStatus[] = [{ queue_size: 1 }, { parts_to_check: 1 }, lagging];
    for (const fault of transientFaults) {
      const held = await checkHeld({ [resets]: fault });
      expect(Number(held.retry)).toBeGreaterThan(0);
    }

    const afterDrain = await checkHeld({ [resets]: lost });
    expect(afterDrain.retry).toBeNull();
    const crossTable = { "transcripts.loads": lagging, [resets]: lost };
    const mixedFaults: ReplicaRows[] = [
      { [resets]: { ...lost, queue_size: 1 } },
      { [resets]: { ...lost, ...lagging } },
      crossTable,
    ];
    for (const fault of mixedFaults) {
      expect(await checkHeld(fault)).toEqual(afterDrain);
    }
    const durableFaults: ReplicaStatus[] = [{ is_readonly: 1 }, { is_session_expired: 1 }];
    for (const fault of durableFaults) {
      expect((await checkHeld({ [resets]: fault })).retry).toBeNull();
    }
    expect(await checkHeld({}, crossTable)).toEqual(afterDrain);

    statuses = {};
    finalStatuses = null;
    reads = 0;
    const ready = await handle(request.clone());
    expect(ready.status).toBe(200);
    expect(reads).toBe(1);
    expect(ready.headers.get("Retry-After")).toBeNull();
    expect(await ready.json()).toMatchObject({ sessions: [{ offered: ["example"] }] });
    for (const guard of [1, 2]) {
      switchedGuard = guards + guard;
      const refused = await checkHeld({}, guard === 2 ? {} : null);
      expect(refused.retry).toBeNull();
      expect(refused.message).toContain("the backend changed");
      expect(guards).toBe(switchedGuard);
    }
  } finally {
    model.close();
    await incoming.stop(true);
  }
});

test("serves SQLite-backed pages, exact measured time, and scoped expansion through checked HTTP routes", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    const generation = await model.refresh(sources, span, new AbortController().signal, refresh);
    let sourceReads = 0;
    const onDemand = new Proxy(sources, {
      get(target, field) {
        if (field === "proveReplica") return target.proveReplica;
        sourceReads++;
        if (field !== "transcript")
          throw new Error(`Unexpected request-time source read: ${String(field)}`);
        return target.transcript;
      },
    });
    const handle = createHandler(
      routes({ model, sources: onDemand, dispatchOrigin: "https://dispatch.example.com" })
    );
    const get = (path: string, query = "", root = "DEMO-1") =>
      handle(
        new Request(`http://localhost/api/${path}?root=${root}&${window}&${query}`, {
          headers: header,
        })
      );
    const first = timelineSchema.parse(await (await get("timeline")).json());
    expect(first).toMatchObject({
      totals: {
        issues: 62,
        sessions: 2053,
        timeByState: { model: 60017, stalled: 59983 },
        timeByPart: classifiedParts,
        partialWorkSessions: 2052,
      },
      density: [2, 1],
    });
    expect(first.issues.rows).toHaveLength(50);
    expect(first.issues.rows[0]?.key).toBe("DEMO-1");
    expect(first.issues.rows[0]).toMatchObject({
      href: "https://dispatch.example.com/issues/DEMO-1",
    });
    const next = encodeURIComponent(first.issues.next ?? "missing");
    const second = timelineMoreSchema.parse(await (await get("timeline", `cursor=${next}`)).json());
    expect(second.issues.rows).toHaveLength(12);
    const rows = [...first.issues.rows, ...second.issues.rows];
    expect(new Set(rows.map(({ key }) => key)).size).toBe(62);
    // Both pages follow one order: active effort in the window, highest first, then the key.
    const order = rows.map(({ key, timeByPart }) => [timeByPart?.work ?? 0, key] as const);
    expect(order).toEqual(
      order.toSorted(([a, x], [b, y]) => b - a || (x < y ? -1 : x > y ? 1 : 0))
    );
    expect(order[0]?.[0]).toBeGreaterThan(order.at(-1)?.[0] ?? 0);
    expect((await get("timeline", `cursor=${next}`, "DEMO-2")).status).toBe(400);
    const overview = summarySchema.parse(await (await get("timeline/summary")).json());
    expect(overview.totals).toEqual(first.totals);
    expect(sourceReads).toBe(0);
    const wrong = timelineSchema.parse(await (await get("timeline", "", "DEMO-999")).json());
    expect(wrong).toMatchObject({
      totals: {
        issues: 0,
        sessions: 0,
        timeByState: null,
        timeByPart: null,
        partialWorkSessions: 0,
        activityThrough: "2025-01-01T00:03:00.000Z",
      },
      density: [0, 0],
      issues: { rows: [], next: null },
    });
    const detail = `issue=DEMO-2&generation=${generation.id}`;
    const roles = rolesSchema.parse(await (await get("timeline/roles", detail)).json());
    expect(roles.roles.rows).toEqual([
      {
        role: "lead",
        sessions: 1,
        buckets: [1, 1],
        timeByState: { model: 60017, stalled: 59983 },
        timeByPart: classifiedParts,
        partialWorkSessions: 0,
        activityThrough: "2025-01-01T00:04:00.000Z",
      },
      {
        role: "worker",
        sessions: 2052,
        buckets: [1, 0],
        timeByState: null,
        timeByPart: null,
        partialWorkSessions: 2052,
        activityThrough: null,
      },
    ]);
    const workerPage = sessionsSchema.parse(
      await (await get("timeline/sessions", `${detail}&role=worker`)).json()
    );
    expect(workerPage.sessions.rows).toHaveLength(50);
    expect(workerPage.sessions.rows[0]).toMatchObject({
      host: "good",
      sessionId: "old-open",
      endedAt: new Date(span.to).toISOString(),
    });
    const nextWorkers = encodeURIComponent(workerPage.sessions.next ?? "missing");
    const moreWorkers = sessionsSchema.parse(
      await (await get("timeline/sessions", `${detail}&role=worker&cursor=${nextWorkers}`)).json()
    );
    expect(moreWorkers.sessions.rows).toHaveLength(50);
    expect(
      new Set(
        [...workerPage.sessions.rows, ...moreWorkers.sessions.rows].map(
          ({ sessionId }) => sessionId
        )
      ).size
    ).toBe(100);
    expect(
      (await get("timeline/sessions", `${detail}&role=lead&cursor=${nextWorkers}`)).status
    ).toBe(400);
    const markers = markersSchema.parse(
      await (await get("timeline/markers", `${detail}&host=good&session=same`)).json()
    );
    expect(markers.markers.rows.map(({ id }) => id)).toEqual(["session-mark"]);
    const issueMarks = markersSchema.parse(await (await get("timeline/markers", detail)).json());
    expect(issueMarks.markers.rows).toHaveLength(50);
    const moreMarks = markersSchema.parse(
      await (await get("timeline/markers", `${detail}&cursor=${issueMarks.markers.next}`)).json()
    );
    expect(moreMarks.markers.rows.map(({ id }) => id)).toEqual(["session-mark", "issue-mark"]);
    const malformed = await get("timeline/markers", `${detail}&cursor=not.a.cursor`);
    expect(malformed.status).toBe(400);
    expect(await malformed.json()).toMatchObject({ error: { code: "invalid_cursor" } });
    const transcript = transcriptSchema.parse(
      await (await get("timeline/transcript", `${detail}&host=good&session=same`)).json()
    );
    expect(transcript.entries.rows).toHaveLength(50);
    const moreEntries = transcriptSchema.parse(
      await (
        await get(
          "timeline/transcript",
          `${detail}&host=good&session=same&cursor=${transcript.entries.next}`
        )
      ).json()
    );
    expect(moreEntries.entries.rows.map(({ id }) => id)).toEqual(["line-50"]);
    const wrongRoute = await get(
      "timeline/markers",
      `${detail}&host=good&session=same&cursor=${transcript.entries.next}`
    );
    expect(wrongRoute.status).toBe(400);
    expect(await wrongRoute.json()).toMatchObject({ error: { code: "invalid_cursor" } });
    expect((await get("timeline/transcript", `${detail}&host=good&session=exclusive`)).status).toBe(
      404
    );
    expect(sourceReads).toBe(2);
    sources.transcript = async () => {
      throw new TranscriptObservationError();
    };
    const changedTranscript = await get(
      "timeline/transcript",
      `${detail}&host=good&session=same&cursor=${transcript.entries.next}`
    );
    expect(changedTranscript.status).toBe(409);
    expect(await changedTranscript.json()).toMatchObject({ error: { code: "stale_generation" } });
    expect((await get("timeline/roles", `issue=ELSE-1&generation=${generation.id}`)).status).toBe(
      404
    );
    await model.refresh(sources, span, new AbortController().signal, refresh);
    expect((await get("timeline", `cursor=${next}`)).status).toBe(409);
    expect((await get("timeline/roles", detail)).status).toBe(409);
  } finally {
    model.close();
  }
});

const hour = 60 * minute;
// Three days of work on one host. The last day and the last 7 days (clipped to the three days)
// rank the rows in different orders, and neither order is the key order.
// [kind, row key, session, first record, last record]; each session is model time throughout.
const rankedSessions = [
  ["issue", "DEMO-2", "two-early", t + hour, t + 11 * hour],
  ["issue", "DEMO-2", "two-late", t + 60 * hour, t + 61 * hour],
  ["issue", "DEMO-3", "three-late", t + 50 * hour, t + 53 * hour],
  ["issue", "DEMO-4", "four-early", t + 5 * hour, t + 11 * hour],
  ["issue", "DEMO-4", "four-late", t + 55 * hour, t + 57 * hour],
  ["experiment", "trial-a", "a-late", t + 60 * hour, t + 61 * hour],
  ["experiment", "trial-b", "b-late", t + 50 * hour, t + 54 * hour],
  ["experiment", "trial-c", "c-early", t + hour, t + 21 * hour],
  ["experiment", "trial-c", "c-late", t + 62 * hour, t + 64 * hour],
] as const;
const threeDays = { from: t, to: t + 72 * hour, observedAt: t + 72 * hour + 1_000 };

function rankedFixture(): Sources {
  const sources = fixture();
  sources.issues = async function* () {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    for (const key of ["DEMO-2", "DEMO-3", "DEMO-4"])
      yield { key, project: "DEMO", title: null, status: null, ancestors: ["DEMO-1"] };
  };
  sources.memberships = async function* () {
    for (const [kind, issueKey, sessionId, startedAt, endedAt] of rankedSessions)
      if (kind === "issue")
        yield {
          issueKey,
          host: "good",
          sessionId,
          title: null,
          role: "worker",
          startedAt,
          endedAt,
          evidence: ["title"],
        };
  };
  sources.experimentHosts = { modern: "good", legacy: null };
  sources.experiments = async function* () {
    for (const [kind, experimentId, sessionId, startedAt, endedAt] of rankedSessions)
      if (kind === "experiment")
        yield {
          experimentId,
          host: "good",
          sessionId,
          title: null,
          role: "worker",
          startedAt,
          endedAt,
          evidence: "experiment_path",
        };
  };
  sources.transcriptSpans = async function* () {
    for (const [, , sessionId, from, to] of rankedSessions)
      yield { host: "good", sessionId, from, to };
  };
  sources.activity = async function* () {
    for (const [, , sessionId, , to] of rankedSessions)
      yield { host: "good", sessionId, at: to - 1, count: 1 };
  };
  sources.intervalRevisions = async function* () {
    for (const [, , sessionId] of rankedSessions)
      yield { host: "good", sessionId, revision: "1", certified: true };
  };
  sources.intervals = async function* () {
    for (const [, , sessionId, from, to] of rankedSessions)
      yield {
        host: "good",
        sessionId,
        classified: { from, to },
        intervals: [{ from, to, state: "model", classifier: classifierVersion, revision: "1" }],
      };
  };
  sources.markers = async function* () {};
  sources.coverage = async () => [
    { source: "intervals", host: "good", through: threeDays.to, state: "complete", detail: null },
    { source: "transcripts", host: "good", through: threeDays.to, state: "complete", detail: null },
  ];
  return sources;
}

/** Every row of a Timeline scope, across its pages: its key and the active effort it shows. */
async function rowOrder(handle: (request: Request) => Promise<Response>, query: string) {
  const rows: [string, number][] = [];
  let cursor = "";
  do {
    const response = await handle(
      new Request(`http://localhost/api/timeline?${query}${cursor}`, { headers: header })
    );
    expect(response.status).toBe(200);
    const page = timelinePageSchema.parse(await response.json());
    const group = page.experiments ?? page.issues;
    for (const row of group.rows)
      rows.push(["key" in row ? row.key : row.id, row.timeByPart?.work ?? 0]);
    cursor = group.next
      ? `&generation=${page.receipt.generation}&cursor=${encodeURIComponent(group.next)}`
      : "";
  } while (cursor);
  return rows;
}

test("the effort order stored at publish for each rolling window is the order the pages use", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(
      rankedFixture(),
      threeDays,
      new AbortController().signal,
      refresh
    );
    // Each stored effort equals the effort read live from the work sums, target by target, in
    // both windows: the last day, and the last 7 days clipped to the generation's start.
    for (const kind of ["issue", "experiment"] as const) {
      const targets = model.db
        .query<{ target: string }, [string]>(
          "SELECT DISTINCT target FROM timeline_ties WHERE kind = ?"
        )
        .all(kind)
        .map(({ target }) => target);
      for (const from of [threeDays.to - 24 * hour, threeDays.from]) {
        const live = effortByKey(targetWork(model.db, id, kind, targets, from, threeDays.to) ?? []);
        expect([...live.values()].filter((ms) => ms > 0).length).toBeGreaterThan(2);
        expect(storedEffort(model.db, id, kind, targets, from, threeDays.to)).toEqual(
          new Map(targets.map((target) => [target, live.get(target) ?? 0]))
        );
      }
    }
    const handle = createHandler(routes({ model, sources: rankedFixture() }));
    const day = () => rowOrder(handle, "root=DEMO-1&hours=24");
    const week = () => rowOrder(handle, "root=DEMO-1&hours=168");
    const liveDay: [string, number][] = [
      ["DEMO-3", 3 * hour],
      ["DEMO-4", 2 * hour],
      ["DEMO-2", hour],
      ["DEMO-1", 0],
    ];
    const liveWeek: [string, number][] = [
      ["DEMO-2", 11 * hour],
      ["DEMO-4", 8 * hour],
      ["DEMO-3", 3 * hour],
      ["DEMO-1", 0],
    ];
    expect(await day()).toEqual(liveDay);
    expect(await week()).toEqual(liveWeek);
    // A changed stored effort moves the row: the page ranks by the stored effort, while the
    // row still shows the effort that the work sums give.
    model.db.run(
      "UPDATE timeline_target_ranks SET work_ms = ? WHERE kind = 'issue' AND target = 'DEMO-2' AND from_at = ?",
      [10 * hour, threeDays.to - 24 * hour]
    );
    expect(await day()).toEqual([
      ["DEMO-2", hour],
      ["DEMO-3", 3 * hour],
      ["DEMO-4", 2 * hour],
      ["DEMO-1", 0],
    ]);
    expect(await week()).toEqual(liveWeek);
    // Without the stored ranking, the read ranks every row from the work sums.
    model.db.run("DROP TABLE timeline_rank_windows");
    expect([await day(), await week()]).toEqual([liveDay, liveWeek]);
  } finally {
    model.close();
  }
});

test("experiment rows come by their own stored effort, and a ranking of another generation is not used", async () => {
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(rankedFixture(), threeDays, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources: rankedFixture() }));
    const scope = "experiment=trial-a&experiment=trial-b&experiment=trial-c";
    const day = () => rowOrder(handle, `${scope}&hours=24`);
    // Neither the key order nor the issues' ranking (no issue has these keys, so each would
    // rank 0 and come by key): the experiments' own effort in the window.
    const liveDay: [string, number][] = [
      ["trial-b", 4 * hour],
      ["trial-c", 2 * hour],
      ["trial-a", hour],
    ];
    expect(await day()).toEqual(liveDay);
    expect(await rowOrder(handle, `${scope}&hours=168`)).toEqual([
      ["trial-c", 22 * hour],
      ["trial-b", 4 * hour],
      ["trial-a", hour],
    ]);
    // The experiments' stored effort decides their order.
    model.db.run(
      "UPDATE timeline_target_ranks SET work_ms = ? WHERE kind = 'experiment' AND target = 'trial-a' AND from_at = ?",
      [10 * hour, threeDays.to - 24 * hour]
    );
    expect(await day()).toEqual([
      ["trial-a", hour],
      ["trial-b", 4 * hour],
      ["trial-c", 2 * hour],
    ]);
    // A stored ranking stamped with another generation is not used, even where its rows exist.
    model.db.run("UPDATE timeline_rank_windows SET generation_id = 'another-generation'");
    expect(await day()).toEqual(liveDay);
  } finally {
    model.close();
  }
});

test("a later experiments page has only its rows and the selection's receipt", async () => {
  const model = openModel(":memory:", migrations);
  // 52 experiments with one session each, so the scope has two pages.
  const ids = Array.from({ length: 52 }, (_, i) => `trial-${String(i).padStart(2, "0")}`);
  const sources = rankedFixture();
  sources.experiments = async function* () {
    for (const [i, experimentId] of ids.entries())
      yield {
        experimentId,
        host: "good",
        sessionId: `many-${i}`,
        title: null,
        role: "worker",
        startedAt: t + 50 * hour,
        endedAt: t + 51 * hour,
        evidence: "experiment_path",
      };
  };
  sources.transcriptSpans = async function* () {
    for (const [i] of ids.entries())
      yield { host: "good", sessionId: `many-${i}`, from: t + 50 * hour, to: t + 51 * hour };
  };
  try {
    await model.refresh(sources, threeDays, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const query = `${ids.map((id) => `experiment=${id}`).join("&")}&hours=24`;
    const read = async (cursor: string) => {
      const response = await handle(
        new Request(`http://localhost/api/timeline?${query}${cursor}`, { headers: header })
      );
      expect(response.status).toBe(200);
      return response.json();
    };
    const first = timelineSchema.parse(await read(""));
    expect([first.totals.experiments, first.experiments?.rows.length]).toEqual([52, 50]);
    const body = await read(
      `&generation=${first.receipt.generation}&cursor=${encodeURIComponent(first.experiments?.next ?? "")}`
    );
    // Only the page with totals contains host and work coverage notices.
    expect(Object.keys(body).sort()).toEqual(["experiments", "issues", "receipt"]);
    const second = timelineMoreSchema.parse(body);
    expect(second.experiments?.rows.map(({ id }) => id)).toEqual(["trial-50", "trial-51"]);
    expect(first.receipt.coverage.some(({ source }) => source === "transcripts")).toBe(true);
    expect(first.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "work not measured yet",
        detail: "52 sessions are not measured yet and not counted.",
      })
    );
    expect(second.receipt).toEqual({
      ...first.receipt,
      coverage: first.receipt.coverage.filter(
        ({ source }) => !["intervals", "transcripts", "work not measured yet"].includes(source)
      ),
    });
  } finally {
    model.close();
  }
});

test("reports missing model coverage, clips partial windows, and serves the last good result after a source fails", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    const handle = createHandler(routes({ model, sources }));
    const get = (from: string, to: string) =>
      handle(
        new Request(`http://localhost/api/timeline?root=DEMO-1&from=${from}&to=${to}`, {
          headers: header,
        })
      );
    const from = "2024-12-31T23:59:00.000Z";
    const to = "2025-01-01T00:03:00.000Z";
    expect((await get(from, to)).status).toBe(503);
    const generation = await model.refresh(sources, span, new AbortController().signal, refresh);
    sources.coverage = async () => {
      throw new Error("token=fixture-secret; path=/private/fixture.txt");
    };
    await expect(
      model.refresh(sources, span, new AbortController().signal, refresh)
    ).rejects.toThrow("reading coverage");
    expect((await get(from, "2024-12-31T23:59:30.000Z")).status).toBe(416);
    const data = timelineSchema.parse(await (await get(from, to)).json());
    expect(data.receipt).toMatchObject({
      generation: generation.id,
      window: { from: "2025-01-01T00:00:00.000Z", to },
      refreshError: "The activity data refresh failed.",
      coverage: expect.arrayContaining([
        expect.objectContaining({ source: "read model", state: "partial" }),
      ]),
    });
    expect(data.density).toEqual([0, 2, 1]);
  } finally {
    model.close();
  }
});

test("clips work to the verified session frontier rather than the host interval frontier", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  // Host "good" also runs ELSE-1's session "exclusive": certified, but no interval was read. It is
  // outside DEMO-1, so DEMO-1's receipt for "good" names only DEMO-1's uncertified members (the
  // 2,050 workers and "old-open"), not a session classified but not measured.
  sources.intervalRevisions = async function* () {
    yield { host: "good", sessionId: "same", revision: "1", certified: true };
    yield { host: "good", sessionId: "exclusive", revision: "1", certified: true };
    yield { host: "lag", sessionId: "same", revision: "1", certified: false };
  };
  sources.coverage = async () => [
    {
      source: "intervals",
      host: "good",
      through: t + 3 * minute,
      state: "partial",
      detail: null,
      completeThrough: t + 3 * minute,
    },
    {
      source: "intervals",
      host: "lag",
      through: span.to,
      state: "partial",
      detail: "One session has not finished classification.",
    },
    {
      source: "transcripts",
      host: "good",
      through: t + 3 * minute + 13,
      completeThrough: t + 3 * minute + 13,
      state: "partial",
      detail: null,
    },
  ];
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const earlier = await handle(
      new Request(`http://localhost/api/timeline/summary?root=DEMO-1&${window}`, {
        headers: header,
      })
    );
    const historical = summarySchema.parse(await earlier.json());
    expect(historical.totals.timeByState).toEqual({ model: 60017, stalled: 59983 });
    expect(historical.receipt.coverage).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          source: "intervals",
          host: "good",
          state: "partial",
          detail: `2051 sessions waiting for the classifier. Classifier versions in this generation: ${classifierVersion}.`,
        }),
        expect.objectContaining({
          source: "intervals",
          host: "lag",
          state: "partial",
          detail:
            "1 session waiting for the classifier. One session has not finished classification.",
        }),
      ])
    );
    const latest = await handle(
      new Request(
        `http://localhost/api/timeline/summary?root=DEMO-1&${window.replace("00:03:00", "00:04:00")}`,
        { headers: header }
      )
    );
    expect(summarySchema.parse(await latest.json()).totals.timeByState).toEqual({
      model: 60017,
      stalled: 59996,
    });
  } finally {
    model.close();
  }
});

// One host. Each entry: issue or experiment, session, classifier result, revision of the intervals read.
const hostCountSessions = [
  { group: "DEMO-9", session: "measured", result: "certified", read: "1" },
  { group: "DEMO-1", session: "counted", result: "certified", read: "1" },
  { group: "DEMO-1", session: "stale", result: "uncertified", read: "1" },
  { group: "DEMO-1", session: "unclassified", result: null, read: null },
  { group: "DEMO-1", session: "refused", result: "refused", read: null },
  { group: "DEMO-1", session: "raced", result: "certified", read: "2" },
  { group: "DEMO-1", session: "unread", result: "certified", read: null },
  { group: "DEMO-1", session: "quiet", result: "uncertified", read: null },
  { group: "ELSE-1", session: "elsewhere", result: "uncertified", read: null },
  { group: "trial", session: "run", result: "uncertified", read: null },
] as const;

function hostCountSources(): Sources {
  const member = (session: string) => ({
    host: "shared",
    sessionId: session,
    title: null,
    role: "worker",
    startedAt: t,
    endedAt: span.to,
  });
  return {
    ...fixture(),
    async *issues() {
      for (const key of ["DEMO-1", "DEMO-9", "ELSE-1"])
        yield { key, project: key.split("-")[0] ?? key, title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const { group, session } of hostCountSessions)
        if (group !== "trial") yield { ...member(session), issueKey: group, evidence: ["title"] };
    },
    experimentHosts: { modern: "shared", legacy: null },
    async *experiments() {
      for (const { group, session } of hostCountSessions)
        if (group === "trial")
          yield { ...member(session), experimentId: group, evidence: "experiment_path" };
    },
    async *activity() {
      for (const { session } of hostCountSessions)
        yield {
          host: "shared",
          sessionId: session,
          at: session === "quiet" ? t + 1_000 : t + 2 * minute,
          count: 1,
        };
    },
    async *intervalRevisions() {
      for (const { session, result } of hostCountSessions)
        if (result !== null)
          yield {
            host: "shared",
            sessionId: session,
            revision: "1",
            certified: result === "certified",
            refused: result === "refused",
          };
    },
    async *intervals() {
      for (const { session, read } of hostCountSessions)
        if (read !== null)
          yield {
            host: "shared",
            sessionId: session,
            classified: { from: t, to: span.to },
            intervals: [
              {
                from: t,
                to: t + 2 * minute,
                state: "model",
                classifier: classifierVersion,
                revision: read,
              },
              {
                from: t + 2 * minute,
                to: span.to,
                state: "message_wait",
                classifier: classifierVersion,
                revision: read,
              },
            ],
          };
    },
    async *markers() {},
    async coverage() {
      return [
        {
          source: "transcripts",
          host: "shared",
          through: span.to,
          state: "complete",
          detail: null,
        },
        { source: "intervals", host: "shared", through: span.to, state: "complete", detail: null },
      ];
    },
  };
}

async function hostCountReceipt(selection: string) {
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(hostCountSources(), span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources: hostCountSources() }));
    const response = await handle(
      new Request(`http://localhost/api/timeline/summary?${selection}&${window}`, {
        headers: header,
      })
    );
    expect(response.status).toBe(200);
    const { receipt, totals } = summarySchema.parse(await response.json());
    return {
      totals,
      coverage: receipt.coverage,
      intervals: receipt.coverage.find(
        ({ source, host }) => source === "intervals" && host === "shared"
      ),
    };
  } finally {
    model.close();
  }
}

const versions = `Classifier versions in this generation: ${classifierVersion}.`;

test("a host receipt ignores uncounted sessions outside its own scope", async () => {
  const measured = await hostCountReceipt("root=DEMO-9");
  expect(measured.intervals).toEqual({
    source: "intervals",
    host: "shared",
    through: new Date(span.to).toISOString(),
    state: "complete",
    detail: versions,
    classifierVersions: [classifierVersion],
  });
  expect(measured.totals.partialWorkSessions).toBe(0);
  expect(classifiedWaitingLabel(measured.totals)).toBe("<0.1 h");
  expect((await hostCountReceipt("root=ELSE-1")).intervals).toMatchObject({
    state: "partial",
    detail: `1 session waiting for the classifier. ${versions}`,
  });
});

test("a host receipt names its own uncounted sessions by cause, experiment members included", async () => {
  expect((await hostCountReceipt("root=DEMO-1")).intervals).toMatchObject({
    state: "partial",
    detail: `2 sessions waiting for the classifier. 1 session refused by the classifier. 2 sessions classified but not measured. ${versions}`,
  });
  expect((await hostCountReceipt("experiment=trial")).intervals).toMatchObject({
    state: "partial",
    detail: `1 session waiting for the classifier. ${versions}`,
  });
});

test("every Timeline receipt states one work rule apart from its source coverage", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const detail = `root=DEMO-1&issue=DEMO-2&generation=${id}&${window}`;
    const rules = new Set<string>();
    for (const [path, schema] of [
      [`timeline/summary?root=DEMO-1&${window}`, summarySchema],
      [`timeline/summary?scope=all&${window}`, summarySchema],
      [`timeline?project=DEMO&${window}`, timelineSchema],
      [`timeline/roles?${detail}`, rolesSchema],
      [`timeline/sessions?${detail}&role=worker`, sessionsSchema],
      [`timeline/markers?${detail}`, markersSchema],
    ] as const) {
      const response = await handle(
        new Request(`http://localhost/api/${path}`, { headers: header })
      );
      expect(response.status).toBe(200);
      const { receipt } = schema.parse(await response.json());
      expect(receipt.coverage.map(({ source }) => source)).not.toContain("work time");
      expect(receipt.workRule?.length).toBeGreaterThan(0);
      rules.add(receipt.workRule ?? "");
    }
    expect(rules.size).toBe(1);
  } finally {
    model.close();
  }
});

function workRefreshSources(sessionIds: readonly string[]): Sources {
  return {
    ...fixture(),
    async *memberships() {
      for (const sessionId of sessionIds)
        yield {
          issueKey: "DEMO-1",
          host: "worker",
          sessionId,
          title: null,
          role: "worker",
          startedAt: t,
          endedAt: span.to,
          evidence: ["title"],
        };
    },
    async *activity() {},
    async *markers() {},
    async *changedSessions() {},
    async *transcriptSpans(cut) {
      for (const sessionId of sessionIds)
        if (!cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId))
          yield { host: "worker", sessionId, from: t, to: span.to - 1 };
    },
    async coverage() {
      return [
        {
          source: "transcripts",
          host: "worker",
          through: span.to,
          state: "complete",
          detail: null,
        },
      ];
    },
  };
}

function workGroup(sessionId: string, end: number, revision: string) {
  return {
    host: "worker",
    sessionId,
    classified: { from: t + 60_000, to: end },
    intervals: [
      { from: t + 60_000, to: end, state: "model", classifier: classifierVersion, revision },
    ],
  };
}

test("recovers Timeline work for a published pending session with no saved coverage", async () => {
  const model = openModel(":memory:", migrations);
  const base = workRefreshSources(["pending", "never", "fresh"]);
  let pendingCertified = false;
  const sources = {
    ...base,
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "pending", revision: "5", certified: pendingCertified };
      yield { host: "worker", sessionId: "fresh", revision: "5", certified: true };
    },
    async *intervals(cut: { sessions?: readonly { sessionId: string }[] }) {
      if (!cut.sessions || cut.sessions.some(({ sessionId }) => sessionId === "pending"))
        yield workGroup("pending", t + 240_000, "5");
      if (!cut.sessions || cut.sessions.some(({ sessionId }) => sessionId === "fresh"))
        yield workGroup("fresh", t + 210_000, "5");
    },
  };
  const signal = new AbortController().signal;
  try {
    await model.refresh(sources, span, signal, refresh);
    expect(
      model.db.query("SELECT session_id FROM session_work_coverage ORDER BY session_id").all()
    ).toEqual([{ session_id: "fresh" }]);
    expect(
      model.db.query("SELECT DISTINCT session_id FROM work_hours ORDER BY session_id").all()
    ).toEqual([{ session_id: "fresh" }]);
    const recovering = {
      ...sources,
      async *recoverableWork(cut: RecoverableWorkCut) {
        expect(cut.sessions.map(({ sessionId, revision }) => [sessionId, revision])).toEqual(
          pendingCertified
            ? [["never", undefined]]
            : [
                ["never", undefined],
                ["pending", "5"],
              ]
        );
        if (!pendingCertified)
          yield { ...workGroup("pending", t + 195_000, "4"), completeThrough: t + 180_000 };
      },
    };
    const publish = (offset: number) =>
      model.refresh(recovering, { ...span, observedAt: span.observedAt + offset }, signal, refresh);
    await publish(1);
    const { id } = await publish(2);
    const handle = createHandler(routes({ model, sources: recovering }));
    const detail = `root=DEMO-1&issue=DEMO-1&role=worker&generation=${id}`;
    const getRows = async (bounds: string) => {
      const response = await handle(
        new Request(`http://localhost/api/timeline/sessions?${detail}&${bounds}`, {
          headers: header,
        })
      );
      expect(response.status).toBe(200);
      const { rows } = sessionsSchema.parse(await response.json()).sessions;
      return Object.fromEntries(rows.map((row) => [row.sessionId, row]));
    };
    const inside = await getRows(window);
    expect(inside.pending).toMatchObject({
      timeByState: { model: 120_000 },
      partialWorkSessions: 0,
    });
    const after = await getRows(window.replace("00:03:00.000", "00:04:00.000"));
    expect(after.pending).toMatchObject({
      timeByState: { model: 120_000 },
      partialWorkSessions: 1,
    });
    expect(after.never).toMatchObject({ timeByState: null, partialWorkSessions: 1 });
    expect(after.fresh).toMatchObject({ timeByPart: { work: 150_000 }, partialWorkSessions: 0 });
    expect(
      model.db
        .query(
          `SELECT r.revision, c.complete_through FROM session_work_coverage c
           JOIN interval_revisions r USING (host, session_id) WHERE c.session_id = 'pending'`
        )
        .get()
    ).toEqual({ revision: "4", complete_through: 1_735_689_780_000 });
    pendingCertified = true;
    await publish(3);
    expect(
      model.db.query("SELECT revision FROM interval_revisions WHERE session_id = 'pending'").get()
    ).toEqual({ revision: "5" });
    const response = await handle(
      new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
    );
    expect(response.status).toBe(200);
    expect(summarySchema.parse(await response.json()).totals).toMatchObject({
      timeByPart: { work: 330_000 },
      partialWorkSessions: 1,
    });
  } finally {
    model.close();
  }
});

test("reclaims Timeline work when the same revision becomes certified without source changes", async () => {
  const model = openModel(":memory:", migrations);
  const sources = {
    ...workRefreshSources(["pending"]),
    async *intervalRevisions(cut: { observedAt?: number }) {
      yield {
        host: "worker",
        sessionId: "pending",
        revision: "4",
        certified: cut.observedAt !== span.observedAt,
      };
    },
    async *intervals(cut: { sessions?: readonly { sessionId: string }[] }) {
      if (!cut.sessions || cut.sessions.some(({ sessionId }) => sessionId === "pending"))
        yield workGroup("pending", t + 210_000, "4");
    },
  };
  const signal = new AbortController().signal;
  try {
    await model.refresh(sources, span, signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const totals = async () => {
      const response = await handle(
        new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
      );
      expect(response.status).toBe(200);
      return summarySchema.parse(await response.json()).totals;
    };
    expect(await totals()).toMatchObject({ timeByPart: null, partialWorkSessions: 1 });
    await model.refresh(sources, { ...span, observedAt: span.observedAt + 1 }, signal, refresh);
    expect(await totals()).toMatchObject({ timeByPart: { work: 150_000 }, partialWorkSessions: 0 });
  } finally {
    model.close();
  }
});

test("keeps verified waiting work without interval reads until a newer revision is usable", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  const payloads: string[] = [];
  let observed = "5";
  let available = "4";
  let certified = false;
  let appended = false;
  let frontier = t + 180_000;
  const sources = {
    ...workRefreshSources(["pending"]),
    async *transcriptSpans() {},
    async *changedSessions() {
      if (appended) yield { host: "worker", sessionId: "pending" };
    },
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "pending", revision: observed, certified };
    },
    async *intervals(cut: { sessions?: readonly { sessionId: string }[] }) {
      if (cut.sessions?.length === 0) return;
      payloads.push("normal");
      yield workGroup("pending", t + 240_000, observed);
    },
    async *recoverableWorkProofs(cut: RecoverableWorkCut) {
      expect(cut.sessions).toEqual([{ host: "worker", sessionId: "pending", revision: observed }]);
      yield {
        host: "worker",
        sessionId: "pending",
        revision: available,
        completeThrough: frontier,
      };
    },
    async *recoverableWork() {
      payloads.push("recovery");
      yield {
        ...workGroup("pending", t + (available === "4" ? 195_000 : 150_000), available),
        completeThrough: frontier,
      };
    },
  };
  const publish = (offset: number, to = span.to) =>
    model.refresh(sources, { ...span, to, observedAt: span.observedAt + offset }, signal, refresh);
  try {
    const handle = createHandler(routes({ model, sources }));
    const totals = async () => {
      const response = await handle(
        new Request(
          "http://localhost/api/timeline/summary?root=DEMO-1&from=2025-01-01T00:01:00.017Z&to=2025-01-01T00:03:00.023Z",
          { headers: header }
        )
      );
      expect(response.status).toBe(200);
      return summarySchema.parse(await response.json()).totals;
    };
    await publish(0, t + 150_000);
    expect(payloads).toContain("recovery");
    payloads.length = 0;
    await publish(1);
    expect(payloads).toEqual(["recovery"]);
    expect(await totals()).toMatchObject({ timeByPart: { work: 119_983 }, partialWorkSessions: 1 });
    payloads.length = 0;
    await publish(2);
    await publish(3);
    expect(payloads).toEqual([]);
    expect(await totals()).toMatchObject({ timeByPart: { work: 119_983 }, partialWorkSessions: 1 });

    available = "3";
    frontier = t + 120_000;
    await publish(4);
    expect(payloads).toEqual([]);
    expect(await totals()).toMatchObject({ timeByPart: { work: 119_983 }, partialWorkSessions: 1 });
    expect(
      model.db.query("SELECT revision FROM interval_revisions WHERE session_id = 'pending'").get()
    ).toEqual({ revision: "4" });

    available = "4";
    frontier = t + 180_000;
    appended = true;
    await publish(5);
    expect(payloads).toEqual([]);
    expect(await totals()).toMatchObject({ timeByPart: { work: 119_983 }, partialWorkSessions: 1 });
    appended = false;

    observed = "6";
    available = "5";
    await publish(6);
    expect(payloads).toEqual(["recovery"]);
    expect(await totals()).toMatchObject({ timeByPart: { work: 89_983 }, partialWorkSessions: 1 });

    payloads.length = 0;
    certified = true;
    await publish(7);
    expect(payloads).toEqual(["normal"]);
    expect(await totals()).toMatchObject({ timeByPart: { work: 120_006 }, partialWorkSessions: 0 });
  } finally {
    model.close();
  }
});

test("a host load reads only the session it changed", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  const sessionIds = ["changed", "stable", "unmeasured"];
  const payloads: string[][] = [];
  let loaded = false;
  const sources = {
    ...workRefreshSources(sessionIds),
    async *changedSessions() {
      if (loaded) yield { host: "worker", sessionId: "changed" };
    },
    async *intervalRevisions() {
      for (const sessionId of sessionIds)
        yield { host: "worker", sessionId, revision: "1", certified: true };
    },
    async *intervals(cut: { sessions?: readonly { sessionId: string }[] }) {
      const requested = cut.sessions?.map(({ sessionId }) => sessionId) ?? sessionIds;
      payloads.push(requested);
      for (const sessionId of requested)
        if (sessionId !== "unmeasured") yield workGroup(sessionId, t + 120_000, "1");
    },
    async *recoverableWorkProofs() {},
    async *recoverableWork() {},
    async coverage() {
      return [
        {
          source: "transcripts",
          host: "worker",
          through: t + (loaded ? 240_500 : 180_000),
          state: "complete" as const,
          detail: null,
        },
      ];
    },
  };
  try {
    await model.refresh(sources, span, signal, refresh);
    expect(payloads).toEqual([sessionIds]);
    loaded = true;
    await model.refresh(
      sources,
      { ...span, to: t + 5 * minute, observedAt: t + 5 * minute + 1_000 },
      signal,
      refresh
    );
    expect(payloads).toEqual([sessionIds, ["changed"]]);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request(`http://localhost/api/timeline/summary?root=DEMO-1&${window}`, {
        headers: header,
      })
    );
    expect(response.status).toBe(200);
    expect(summarySchema.parse(await response.json()).totals.timeByPart?.work).toBe(120_000);
  } finally {
    model.close();
  }
});

test("reads certified intervals past the prior window when its host was already ahead", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  const payloads: number[] = [];
  let through = t + 290_000;
  const sources = {
    ...workRefreshSources(["stable"]),
    async *transcriptSpans() {
      yield { host: "worker", sessionId: "stable", from: t, to: t + 289_999 };
    },
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "stable", revision: "3", certified: true };
    },
    async *intervals(cut: { to: number }) {
      payloads.push(cut.to);
      const group = workGroup("stable", t + 120_000, "3");
      if (cut.to > t + 255_000) {
        group.classified.to = t + 285_000;
        group.intervals.push({
          from: t + 255_000,
          to: t + 285_000,
          state: "model",
          classifier: classifierVersion,
          revision: "3",
        });
      }
      yield group;
    },
    async *recoverableWorkProofs() {},
    async *recoverableWork() {},
    async coverage() {
      return [
        {
          source: "transcripts",
          host: "worker",
          through,
          state: "complete" as const,
          detail: null,
        },
      ];
    },
  };
  const firstEnd = span.to;
  const secondEnd = t + 300_000;
  try {
    await model.refresh(sources, { ...span, observedAt: t + 295_000 }, signal, refresh);
    through = t + 299_000;
    await model.refresh(
      sources,
      { ...span, to: secondEnd, observedAt: t + 301_000 },
      signal,
      refresh
    );
    expect(payloads).toEqual([firstEnd, secondEnd]);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
    );
    expect(response.status).toBe(200);
    expect(summarySchema.parse(await response.json()).totals.timeByPart?.work).toBe(90_000);
  } finally {
    model.close();
  }
});

test("keeps saved work when an eligible recovery payload retreats during window expansion", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  const requested: (string | undefined)[] = [];
  let catalogRevision = "7";
  let payloadRevision = "7";
  let payloadFrontier = t + 180_000;
  const sources = {
    ...workRefreshSources(["pending"]),
    async *transcriptSpans() {},
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "pending", revision: "10", certified: false };
    },
    async *intervals() {},
    async *recoverableWorkProofs() {
      yield {
        host: "worker",
        sessionId: "pending",
        revision: catalogRevision,
        completeThrough: t + 180_000,
      };
    },
    async *recoverableWork(cut: RecoverableWorkCut) {
      requested.push(cut.sessions[0]?.revision);
      yield {
        ...workGroup("pending", t + (payloadRevision === "8" ? 150_000 : 195_000), payloadRevision),
        completeThrough: payloadFrontier,
      };
    },
  };
  const publish = (offset: number, to = span.to) =>
    model.refresh(sources, { ...span, to, observedAt: span.observedAt + offset }, signal, refresh);
  try {
    await publish(0, t + 160_000);
    catalogRevision = "9";
    payloadRevision = "6";
    payloadFrontier = t + 140_000;
    await publish(1);
    const saved = model.db.query(
      `SELECT r.revision, c.complete_through FROM interval_revisions r
       JOIN session_work_coverage c USING (host, session_id)`
    );
    expect(saved.get()).toEqual({ revision: "7", complete_through: 1_735_689_780_000 });
    expect(
      model.db.query("SELECT to_at FROM session_work_history WHERE session_id = 'pending'").get()
    ).toEqual({ to_at: 1_735_689_760_000 });
    const handle = createHandler(routes({ model, sources }));
    const total = async () => {
      const response = await handle(
        new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
      );
      expect(response.status).toBe(200);
      return summarySchema.parse(await response.json()).totals.timeByPart?.work;
    };
    expect(await total()).toBe(100_000);
    payloadRevision = "8";
    payloadFrontier = t + 200_000;
    await publish(2);
    expect(saved.get()).toEqual({ revision: "8", complete_through: 1_735_689_800_000 });
    expect(await total()).toBe(90_000);
    expect(requested).toEqual(["7", "9", "9"]);
  } finally {
    model.close();
  }
});

test("keeps saved work with a remeasurement notice when the reset fence blocks recovery", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  let reset = false;
  let payloads = 0;
  const sources = {
    ...workRefreshSources(["pending"]),
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "pending", revision: "5", certified: false };
    },
    async *intervals() {},
    async *recoverableWorkProofs() {
      if (!reset)
        yield { host: "worker", sessionId: "pending", revision: "4", completeThrough: t + 180_000 };
    },
    async *recoverableWork() {
      payloads++;
      yield { ...workGroup("pending", t + 195_000, "4"), completeThrough: t + 180_000 };
    },
    async *workReplacements() {
      if (reset) yield { host: "worker", sessionId: "pending" };
    },
  };
  try {
    await model.refresh(sources, span, signal, refresh);
    expect(
      model.db.query("SELECT sum(ms) AS work FROM work_hours WHERE state = 'model'").get()
    ).toEqual({ work: 120_000 });
    reset = true;
    await model.refresh(sources, { ...span, observedAt: span.observedAt + 1 }, signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
    );
    expect(response.status).toBe(200);
    const result = summarySchema.parse(await response.json());
    expect(result.totals).toMatchObject({
      timeByPart: { work: 120_000 },
      partialWorkSessions: 1,
    });
    expect(result.receipt.coverage.map(({ source }) => source)).toContain(
      "work being measured again"
    );
    expect(payloads).toBe(1);
    expect(model.db.query("SELECT complete_through FROM session_work_coverage").all()).toEqual([
      { complete_through: t + 180_000 },
    ]);
  } finally {
    model.close();
  }
});

test.each([
  "proof",
  "payload",
  "payload without proof",
  "proof on full refresh",
  "proof on cold start",
] as const)(
  "publishes saved work and retries when the recovery %s runs out of memory",
  async (kind) => {
    const model = openModel(":memory:", migrations);
    const signal = new AbortController().signal;
    let phase: "fresh" | "failure" | "reset" | "recertified" = "fresh";
    let refusals = 0;
    let freshReads = 0;
    const expanded = kind === "proof on full refresh";
    const cold = kind === "proof on cold start";
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        if (sql === queries.intervalSizes) return storeAnswer("");
        if (
          sql === queries.recoverableWorkProofs &&
          !kind.startsWith("proof") &&
          phase === "failure"
        ) {
          const ids = String(form.get("param_sessions")).match(/saved|cold/g) ?? [];
          return storeAnswer(
            ids
              .map((sessionId) =>
                JSON.stringify({
                  host: "worker",
                  sessionId,
                  revision: "8",
                  completeThrough: t + 180_000,
                })
              )
              .join("\n")
          );
        }
        expect([queries.recoverableWorkProofs, queries.recoverableWork]).toContain(sql);
        if (phase !== "failure") return storeAnswer("");
        refusals++;
        return new Response("Memory limit", {
          status: 500,
          headers: { "X-ClickHouse-Exception-Code": "241" },
        });
      },
    });
    const recovery = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
    const sources: Sources = {
      ...workRefreshSources(["saved", "cold"]),
      ...(kind !== "payload without proof" &&
        recovery.recoverableWorkProofs && {
          recoverableWorkProofs: recovery.recoverableWorkProofs,
        }),
      ...(recovery.recoverableWork && { recoverableWork: recovery.recoverableWork }),
      async coverage() {
        return ["transcripts", "intervals"].map((source) => ({
          source,
          host: "worker",
          through: phase === "fresh" ? t + 150_000 : span.to,
          state: "complete" as const,
          detail: null,
        }));
      },
      async *workReplacements() {
        if (phase === "reset") yield { host: "worker", sessionId: "saved" };
      },
      async *intervalRevisions() {
        yield {
          host: "worker",
          sessionId: "saved",
          revision: phase === "fresh" ? "7" : phase === "recertified" ? "9" : "8",
          certified: phase === "fresh" || phase === "recertified",
        };
        if (phase !== "fresh")
          yield { host: "worker", sessionId: "cold", revision: "8", certified: false };
      },
      async *intervals(cut) {
        if (
          (phase === "fresh" || phase === "recertified") &&
          (!cut.sessions || cut.sessions.some((key) => key.sessionId === "saved"))
        ) {
          freshReads++;
          yield phase === "recertified"
            ? workGroup("saved", t + 120_000, "9")
            : workGroup("saved", t + 180_000, "7");
        }
      },
    };
    const publish = (offset: number) =>
      model.refresh(
        sources,
        {
          from: expanded && offset === 0 ? t + 90_000 : span.from,
          to: expanded && offset > 0 ? span.to : t + 150_000,
          observedAt: span.observedAt + offset,
        },
        signal,
        refresh
      );
    const handle = createHandler(routes({ model, sources }));
    const bounds = "from=2025-01-01T00:01:00Z&to=2025-01-01T00:02:29Z";
    const get = async (path: string, selection: string) => {
      const response = await handle(
        new Request(`http://localhost/api/timeline${path}?${selection}&${bounds}`, {
          headers: header,
        })
      );
      expect(response.status).toBe(200);
      return response.json();
    };
    const summary = async (selection = "root=DEMO-1") =>
      summarySchema.parse(await get("/summary", selection));
    try {
      const before = cold ? null : await publish(0);
      phase = "failure";
      const failedGeneration = await publish(1);
      expect(failedGeneration.id).not.toBe(before?.id);
      expect(refusals).toBe(3);
      const failed = await summary();
      expect(failed.totals).toMatchObject({
        timeByPart: cold ? null : { work: expanded ? 59_000 : 89_000 },
        partialWorkSessions: 2,
      });
      expect(failed.receipt.coverage.find(({ source }) => source === "intervals")).toMatchObject({
        state: "partial",
        detail: expect.stringContaining("2 sessions with a failed work recovery read."),
      });
      expect(
        model.db.query("SELECT session_id, complete_through FROM session_work_coverage").all()
      ).toEqual(cold ? [] : [{ session_id: "saved", complete_through: 1_735_689_750_000 }]);
      expect(
        model.db.query("SELECT session_id, cause FROM uncounted_work ORDER BY session_id").all()
      ).toEqual([
        { session_id: "cold", cause: "recovery_unavailable" },
        { session_id: "saved", cause: "recovery_unavailable" },
      ]);
      if (expanded) {
        expect((await summary("project=DEMO")).totals).toMatchObject({
          timeByPart: { work: 59_000 },
          partialWorkSessions: 2,
        });
        const issue = timelineSchema.parse(await get("", "root=DEMO-1")).issues.rows[0];
        expect(issue).toMatchObject({ timeByPart: { work: 59_000 }, partialWorkSessions: 2 });
        const detail = `root=DEMO-1&issue=DEMO-1&generation=${failedGeneration.id}`;
        expect(rolesSchema.parse(await get("/roles", detail)).roles.rows).toMatchObject([
          { role: "worker", timeByPart: { work: 59_000 }, partialWorkSessions: 2 },
        ]);
        const { rows } = sessionsSchema.parse(
          await get("/sessions", `${detail}&role=worker`)
        ).sessions;
        expect(rows.find((row) => row.sessionId === "saved")).toMatchObject({
          timeByPart: { work: 59_000 },
          partialWorkSessions: 1,
        });
      }

      phase = "fresh";
      await publish(2);
      expect(freshReads).toBe(cold ? 1 : 2);
      expect((await summary()).totals).toMatchObject({
        timeByPart: { work: 89_000 },
        partialWorkSessions: 1,
      });

      phase = "reset";
      await publish(3);
      const reset = await summary();
      expect(reset.totals).toMatchObject({ timeByPart: { work: 89_000 }, partialWorkSessions: 1 });
      expect(reset.receipt.coverage.map(({ source }) => source)).toContain(
        "work being measured again"
      );
      expect(model.db.query("SELECT session_id FROM session_work_coverage").all()).toEqual([
        { session_id: "saved" },
      ]);
      expect(refusals).toBe(3);
      phase = "recertified";
      await publish(4);
      const recertified = await summary();
      expect(recertified.totals).toMatchObject({
        timeByPart: { work: 60_000 },
        partialWorkSessions: 1,
      });
      expect(recertified.receipt.coverage.map(({ source }) => source)).not.toContain(
        "work being measured again"
      );
      expect(freshReads).toBe(cold ? 2 : 3);
      expect(refusals).toBe(3);
    } finally {
      model.close();
      await server.stop(true);
    }
  }
);

test("shares the recovery budget across recovery stages and resumes newest work first", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  const sessionIds = ["a-old", "b-tie", "c-tie", "fresh", "y-membership", "z-new"];
  const base = workRefreshSources(sessionIds);
  const ends = new Map([
    ["a-old", t + 150_000],
    ["b-tie", t + 180_000],
    ["c-tie", t + 180_000],
    ["fresh", t + 235_000],
    ["z-new", t + 225_000],
  ]);
  const initialWork = new Map([
    ["a-old", t + 70_000],
    ["b-tie", t + 80_000],
    ["c-tie", t + 90_000],
    ["fresh", t + 70_000],
    ["z-new", t + 100_000],
  ]);
  const proofReads: string[][] = [];
  const payloadReads: string[][] = [];
  const completed: string[] = [];
  let elapsed = 0;
  let attempt = 0;
  const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
  const log = spyOn(console, "error").mockImplementation(() => {});
  const sources: Sources = {
    ...base,
    async coverage(cut, signal) {
      const rows = await base.coverage(cut, signal);
      return attempt === 0 ? rows.map((row) => ({ ...row, through: t + 150_000 })) : rows;
    },
    async *memberships(cut, signal) {
      for await (const row of base.memberships(cut, signal))
        yield row.sessionId === "y-membership" ? { ...row, endedAt: t + 210_000 } : row;
    },
    async *transcriptSpans(cut) {
      for (const [sessionId, end] of ends)
        if (!cut.sessions || cut.sessions.some((row) => row.sessionId === sessionId))
          yield { host: "worker", sessionId, from: t, to: end };
      if (
        attempt > 0 &&
        (!cut.sessions || cut.sessions.some((row) => row.sessionId === "y-membership"))
      )
        yield { host: "worker", sessionId: "y-membership", from: t, to: t + 210_000 };
    },
    async *intervalRevisions() {
      for (const sessionId of sessionIds)
        if (attempt > 0 || initialWork.has(sessionId))
          yield {
            host: "worker",
            sessionId,
            revision: attempt > 0 ? "9" : "7",
            certified: attempt === 0 || sessionId === "fresh",
          };
    },
    async *intervals(cut) {
      if (attempt > 0) elapsed += 45_000;
      for (const [sessionId, end] of initialWork)
        if (!cut.sessions || cut.sessions.some((row) => row.sessionId === sessionId))
          yield workGroup(sessionId, end, attempt > 0 ? "9" : "7");
    },
    async *recoverableWorkProofs(cut) {
      proofReads.push(cut.sessions.map(({ sessionId }) => sessionId));
      if (attempt === 1) elapsed += 10_000;
      for (const { host, sessionId } of cut.sessions)
        yield { host, sessionId, revision: "9", completeThrough: t + 180_000 };
    },
    async *recoverableWork(cut) {
      payloadReads.push(cut.sessions.map(({ sessionId }) => sessionId));
      for (const { sessionId } of cut.sessions) {
        cut.recoveryDeadline?.throwIfAborted();
        completed.push(sessionId);
        const group = workGroup(sessionId, t + 120_000, "9");
        let staged = false;
        yield {
          ...group,
          get intervals() {
            if (attempt === 1 && !staged) {
              elapsed += 20_000;
              staged = true;
            }
            return group.intervals;
          },
          completeThrough: t + 180_000,
        };
      }
    },
  };
  const publish = () =>
    model.refresh(sources, { ...span, observedAt: span.observedAt + attempt }, signal, refresh);
  try {
    await publish();
    attempt = 1;
    await publish();
    const order = ["z-new", "y-membership", "b-tie", "c-tie", "a-old"];
    expect(proofReads).toEqual([order]);
    expect(payloadReads).toEqual([order]);
    expect(completed).toEqual(["z-new"]);
    const summed = model.db.query("SELECT sum(ms) AS work FROM work_hours WHERE state = 'model'");
    expect(summed.get()).toEqual({ work: 130_000 });
    expect(
      model.db
        .query(
          "SELECT session_id FROM uncounted_work WHERE cause = 'recovery_unavailable' ORDER BY session_id"
        )
        .all()
    ).toEqual([
      { session_id: "a-old" },
      { session_id: "b-tie" },
      { session_id: "c-tie" },
      { session_id: "y-membership" },
    ]);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request(
        "http://localhost/api/timeline/summary?root=DEMO-1&from=2025-01-01T00:01:00Z&to=2025-01-01T00:02:29Z",
        { headers: header }
      )
    );
    expect(response.status).toBe(200);
    expect(summarySchema.parse(await response.json()).totals).toMatchObject({
      timeByPart: { work: 130_000 },
      partialWorkSessions: 4,
    });

    attempt = 2;
    await publish();
    expect(payloadReads).toEqual([order, order.slice(1)]);
    expect(completed).toEqual(order);
    expect(summed.get()).toEqual({ work: 310_000 });
    expect(model.db.query("SELECT session_id FROM uncounted_work").all()).toEqual([]);
  } finally {
    clock.mockRestore();
    log.mockRestore();
    model.close();
  }
});

test("logs the recovery operation and ClickHouse refusal without logging the raw error message", async () => {
  const model = openModel(":memory:", migrations);
  const log = spyOn(console, "error").mockImplementation(() => {});
  const refused = new StoreResponseError(500, 241);
  refused.message = "raw-response-body-with-credentials";
  let budgetExhausted = false;
  const sources: Sources = {
    ...workRefreshSources(["private-session-key"]),
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "private-session-key", revision: "9", certified: false };
    },
    async *recoverableWorkProofs(cut) {
      cut.onReadFailure?.(cut.sessions, refused, "proofs", budgetExhausted);
      yield* [];
    },
    recoverableWork() {
      throw new Error("Unverified work should not reach the payload reader.");
    },
  };
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh);
    budgetExhausted = true;
    await model.refresh(sources, span, new AbortController().signal, refresh);
    expect(log).toHaveBeenCalledTimes(2);
    const diagnostics = log.mock.calls.map((call) => JSON.stringify(call));
    for (const diagnostic of diagnostics) {
      expect(diagnostic).toContain("proofs");
      expect(diagnostic).toContain(String(refused.clickHouseCode));
      expect(diagnostic).not.toContain("raw-response-body");
      expect(diagnostic).not.toContain("private-session-key");
    }
    expect(diagnostics[0]).not.toBe(diagnostics[1]);
  } finally {
    log.mockRestore();
    model.close();
  }
});

test.each([
  "proof",
  "payload",
  "payload without proof",
  "equal after left expansion",
  "fresh certificate",
  "fresh certificate without proof",
] as const)(
  "keeps saved work incomplete until a failed recovery can be repaired through %s",
  async (kind) => {
    const model = openModel(":memory:", migrations);
    const signal = new AbortController().signal;
    const expanded = kind === "equal after left expansion";
    const freshRetry = kind.startsWith("fresh certificate");
    let phase: "fresh" | "failed" | "older" | "repaired" | "reset" | "recertified" = "fresh";
    const recoveryPayloads: string[] = [];
    const normalPayloads: string[] = [];
    const sources: Sources = {
      ...workRefreshSources(["saved"]),
      async coverage() {
        return [
          {
            source: "transcripts",
            host: "worker",
            through: phase === "fresh" ? t + 150_000 : span.to,
            state: "complete",
            detail: null,
          },
        ];
      },
      async *workReplacements() {
        if (phase === "reset") yield { host: "worker", sessionId: "saved" };
      },
      async *intervalRevisions() {
        yield {
          host: "worker",
          sessionId: "saved",
          revision:
            phase === "fresh"
              ? "9"
              : freshRetry && phase === "older"
                ? "7"
                : phase === "recertified"
                  ? "12"
                  : "11",
          certified:
            phase === "fresh" ||
            phase === "recertified" ||
            (freshRetry && (phase === "older" || phase === "repaired")),
        };
      },
      async *intervals(cut) {
        if (
          phase !== "fresh" &&
          phase !== "recertified" &&
          !(freshRetry && (phase === "older" || phase === "repaired"))
        )
          return;
        if (cut.sessions?.every(({ sessionId }) => sessionId !== "saved")) return;
        const [revision, end] =
          phase === "recertified"
            ? (["12", t + 130_000] as const)
            : phase === "fresh"
              ? (["9", t + 180_000] as const)
              : phase === "older"
                ? (["7", t + 120_000] as const)
                : (["11", t + 125_000] as const);
        normalPayloads.push(revision);
        yield workGroup("saved", end, revision);
      },
      ...(!kind.endsWith("without proof") && {
        async *recoverableWorkProofs() {
          if (phase === "reset") return;
          if (phase === "failed" && (kind === "proof" || expanded || freshRetry))
            throw new StoreResponseError(500, 241);
          const revision = phase === "older" && kind === "proof" ? "7" : expanded ? "9" : "11";
          yield { host: "worker", sessionId: "saved", revision, completeThrough: t + 180_000 };
        },
      }),
      async *recoverableWork() {
        if (phase === "failed") throw new StoreResponseError(500, 241);
        const revision = phase === "older" ? "7" : expanded ? "9" : "11";
        const end = phase === "older" ? t + 120_000 : expanded ? t + 180_000 : t + 125_000;
        recoveryPayloads.push(revision);
        yield { ...workGroup("saved", end, revision), completeThrough: t + 180_000 };
      },
    };
    const publish = (offset: number) =>
      model.refresh(
        sources,
        {
          from: expanded && offset === 0 ? t + 90_000 : span.from,
          to: t + 150_000,
          observedAt: span.observedAt + offset,
        },
        signal,
        refresh
      );
    const savedState = model.db.query(
      `SELECT r.revision, w.complete_through, u.cause
       FROM session_work_coverage w JOIN interval_revisions r USING (host, session_id)
       LEFT JOIN uncounted_work u USING (host, session_id)`
    );
    const handle = createHandler(routes({ model, sources }));
    const totals = async () => {
      const response = await handle(
        new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
      );
      expect(response.status).toBe(200);
      return summarySchema.parse(await response.json()).totals;
    };
    try {
      await publish(0);
      phase = "failed";
      await publish(1);
      const retained = {
        revision: "9",
        complete_through: 1_735_689_750_000,
        cause: "recovery_unavailable",
      };
      expect(savedState.get()).toEqual(retained);
      if (!expanded) {
        phase = "older";
        await publish(2);
        expect(savedState.get()).toEqual(retained);
        expect(normalPayloads).toEqual(["9"]);
        expect(await totals()).toMatchObject({
          timeByPart: { work: 90_000 },
          partialWorkSessions: 1,
        });
      }

      phase = "repaired";
      await publish(3);
      expect(savedState.get()).toEqual({
        revision: expanded ? "9" : "11",
        complete_through: freshRetry ? 1_735_689_840_000 : 1_735_689_780_000,
        cause: null,
      });
      expect(await totals()).toMatchObject({
        timeByPart: { work: expanded ? 90_000 : 65_000 },
        partialWorkSessions: 0,
      });
      expect(recoveryPayloads).toEqual(
        freshRetry ? [] : expanded ? ["9"] : kind === "proof" ? ["11"] : ["7", "11"]
      );
      expect(normalPayloads).toEqual(freshRetry ? ["9", "11"] : ["9"]);
      if (kind === "proof") {
        phase = "failed";
        await publish(4);
        expect(savedState.get()).toMatchObject({ revision: "11", cause: "recovery_unavailable" });
        phase = "reset";
        await publish(5);
        expect(savedState.get()).toMatchObject({ revision: "11", cause: null });
        expect(await totals()).toMatchObject({ timeByPart: { work: 65_000 } });
        const response = await handle(
          new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
        );
        const receipt = summarySchema.parse(await response.json()).receipt;
        expect(receipt.coverage.map(({ source }) => source)).toContain("work being measured again");
        expect(recoveryPayloads).toEqual(["11"]);
        phase = "recertified";
        await publish(6);
        expect(savedState.get()).toMatchObject({ revision: "12", cause: null });
        expect(await totals()).toMatchObject({
          timeByPart: { work: 70_000 },
          partialWorkSessions: 0,
        });
        const updated = await handle(
          new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
        );
        expect(
          summarySchema.parse(await updated.json()).receipt.coverage.map(({ source }) => source)
        ).not.toContain("work being measured again");
        expect(normalPayloads).toEqual(["9", "12"]);
        expect(recoveryPayloads).toEqual(["11"]);
      }
    } finally {
      model.close();
    }
  }
);

test("preflights uncached waiting sessions before either interval payload reader", async () => {
  const model = openModel(":memory:", migrations);
  const normal: string[][] = [];
  const historical: string[][] = [];
  const sources = {
    ...workRefreshSources(["pending", "unproven", "unseen"]),
    async *intervals(cut: { sessions?: readonly { sessionId: string }[] }) {
      normal.push(cut.sessions?.map(({ sessionId }) => sessionId) ?? ["all"]);
    },
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "pending", revision: "5", certified: false };
      yield { host: "worker", sessionId: "unproven", revision: "6", certified: false };
    },
    async *recoverableWorkProofs(cut: RecoverableWorkCut) {
      expect(cut.sessions.map(({ sessionId }) => sessionId)).toEqual(["pending", "unproven"]);
      yield { host: "worker", sessionId: "pending", revision: "4", completeThrough: t + 180_000 };
    },
    async *recoverableWork(cut: RecoverableWorkCut) {
      historical.push(cut.sessions.map(({ sessionId }) => sessionId));
      yield { ...workGroup("pending", t + 195_000, "4"), completeThrough: t + 180_000 };
    },
  };
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh);
    expect(normal).toEqual([]);
    expect(historical).toEqual([["pending"]]);
    expect(model.db.query("SELECT session_id FROM session_work_coverage").all()).toEqual([
      { session_id: "pending" },
    ]);
  } finally {
    model.close();
  }
});

test("leaves unchanged unmeasured and never-classified sessions out of refresh reads", async () => {
  const model = openModel(":memory:", migrations);
  const perSessionReads: string[] = [];
  const noteRead = (source: string, cut: { sessions?: readonly { sessionId: string }[] }) => {
    if (cut.sessions?.length !== 0) perSessionReads.push(source);
  };
  const sources = {
    ...workRefreshSources(["unmeasured", "unseen", "waiting"]),
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "unmeasured", revision: "4", certified: true };
      yield { host: "worker", sessionId: "waiting", revision: "5", certified: false };
    },
    async *activity(cut: { sessions?: readonly { sessionId: string }[] }) {
      noteRead("activity", cut);
      yield* [];
    },
    async *markers(cut: { sessions?: readonly { sessionId: string }[] }) {
      noteRead("session marks", cut);
      yield* [];
    },
    async *transcriptSpans(cut: { sessions?: readonly { sessionId: string }[] }) {
      noteRead("span", cut);
      yield* [];
    },
    async *intervals(cut: { sessions?: readonly { sessionId: string }[] }) {
      noteRead("normal payload", cut);
      yield* [];
    },
    async *recoverableWorkProofs(cut: RecoverableWorkCut) {
      perSessionReads.push(`proof for ${cut.sessions.map(({ sessionId }) => sessionId).join(",")}`);
      yield* [];
    },
    async *recoverableWork(cut: RecoverableWorkCut) {
      noteRead("recovery payload", cut);
      yield* [];
    },
  };
  const signal = new AbortController().signal;
  try {
    await model.refresh(sources, span, signal, refresh);
    perSessionReads.length = 0;
    await model.refresh(sources, { ...span, observedAt: span.observedAt + 1 }, signal, refresh);
    expect(perSessionReads).toEqual(["proof for waiting"]);
    expect(
      model.db.query("SELECT session_id, cause FROM uncounted_work ORDER BY session_id").all()
    ).toEqual([
      { session_id: "unmeasured", cause: "unmeasured" },
      { session_id: "unseen", cause: "waiting" },
      { session_id: "waiting", cause: "waiting" },
    ]);
  } finally {
    model.close();
  }
});

test("keeps saved work when fresh certification agrees within the saved window", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  const retained = { ...span, to: t + 150_000 };
  let certified = false;
  let reads = 0;
  const sources = {
    ...workRefreshSources(["pending"]),
    async *intervalRevisions() {
      yield { host: "worker", sessionId: "pending", revision: "4", certified };
    },
    async *intervals() {
      if (certified) reads++;
      yield workGroup("pending", t + 190_000, "4");
    },
    async *recoverableWorkProofs() {
      yield { host: "worker", sessionId: "pending", revision: "4", completeThrough: t + 180_000 };
    },
    async *recoverableWork() {
      yield { ...workGroup("pending", t + 190_000, "4"), completeThrough: t + 180_000 };
    },
  };
  try {
    await model.refresh(sources, retained, signal, refresh);
    certified = true;
    await model.refresh(
      sources,
      { ...retained, observedAt: retained.observedAt + 1 },
      signal,
      refresh
    );
    expect(reads).toBe(0);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request("http://localhost/api/timeline/summary?root=DEMO-1", { headers: header })
    );
    expect(response.status).toBe(200);
    expect(summarySchema.parse(await response.json()).totals).toMatchObject({
      timeByPart: { work: 90_000 },
      partialWorkSessions: 0,
    });
  } finally {
    model.close();
  }
});

test("measures certified sessions on a pending host without counting stale intervals", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const frontier = t + 3 * minute;
  const sessions = [
    ["lag", "certified", "model", t + 140_000],
    ["lag", "stale", "stalled", span.to],
    ["good", "certified", "tool", span.to],
  ] as const;
  sources.intervalRevisions = async function* () {
    yield { host: "lag", sessionId: "certified", revision: "1", certified: true };
    yield { host: "lag", sessionId: "stale", revision: "1", certified: false };
    yield { host: "good", sessionId: "certified", revision: "1", certified: false };
  };
  sources.memberships = async function* () {
    for (const [host, sessionId] of sessions) {
      yield {
        issueKey: "DEMO-2",
        host,
        sessionId,
        title: null,
        role: "worker",
        startedAt: t,
        endedAt: span.to,
        evidence: ["title"],
      };
    }
  };
  sources.intervals = async function* () {
    for (const [host, sessionId, state, to] of sessions) {
      yield {
        host,
        sessionId,
        classified: { from: t, to },
        intervals: [{ from: t, to, state, classifier: classifierVersion, revision: "1" }],
      };
    }
  };
  sources.transcriptSpans = async function* () {
    for (const [host, sessionId] of sessions) yield { host, sessionId, from: t, to: span.to };
  };
  sources.coverage = async () => [
    { source: "intervals", host: "lag", through: span.to, state: "partial", detail: "Pending." },
    { source: "intervals", host: "good", through: span.to, state: "complete", detail: null },
    { source: "transcripts", host: "lag", through: frontier, state: "complete", detail: null },
    { source: "transcripts", host: "good", through: span.to, state: "complete", detail: null },
  ];
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const states = (session: string) =>
      model.db
        .query("SELECT DISTINCT state FROM work_hours WHERE host = 'lag' AND session_id = ?")
        .all(session);
    expect(states("stale")).toEqual([]);
    expect(states("certified")).toEqual([{ state: "model" }, { state: "outside_classifier" }]);

    const handle = createHandler(routes({ model, sources }));
    const get = (path: string) =>
      handle(new Request(`http://localhost/api/${path}`, { headers: header }));
    const detail = `root=DEMO-1&issue=DEMO-2&generation=${id}`;
    const earlier = timelineSchema.parse(
      await (await get(`timeline?root=DEMO-1&${window}`)).json()
    );
    const work = {
      timeByState: { model: 80_000, outside_classifier: 40_000 },
      timeByPart: {
        work: 80_000,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 40_000,
        residualGap: 0,
        unknown: 0,
      },
      partialWorkSessions: 2,
      activityThrough: "2025-01-01T00:03:00.000Z",
    };
    expect(earlier.totals).toMatchObject({ sessions: 3, ...work });
    expect(earlier.issues.rows.find(({ key }) => key === "DEMO-2")).toMatchObject(work);
    expect(earlier.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "intervals",
        host: "lag",
        state: "partial",
        detail: expect.stringContaining("Pending."),
      })
    );
    const roles = rolesSchema.parse(await (await get(`timeline/roles?${detail}&${window}`)).json());
    expect(roles.roles.rows).toMatchObject([{ role: "worker", ...work }]);
    const rows = sessionsSchema.parse(
      await (await get(`timeline/sessions?${detail}&role=worker&${window}`)).json()
    ).sessions.rows;
    expect(rows).toMatchObject([
      {
        host: "good",
        sessionId: "certified",
        timeByState: null,
        timeByPart: null,
        partialWorkSessions: 1,
      },
      { host: "lag", sessionId: "certified", ...work, partialWorkSessions: 0 },
      {
        host: "lag",
        sessionId: "stale",
        timeByState: null,
        timeByPart: null,
        partialWorkSessions: 1,
      },
    ]);

    const laterWindow = window.replace("00:03:00.000", "00:03:00.001");
    const later = summarySchema.parse(
      await (await get(`timeline/summary?root=DEMO-1&${laterWindow}`)).json()
    );
    expect(later.totals).toMatchObject({ ...work, partialWorkSessions: 3 });
    const uncoveredWindow = laterWindow.replace("00:01:00.000", "00:03:00.000");
    const uncovered = summarySchema.parse(
      await (await get(`timeline/summary?root=DEMO-1&${uncoveredWindow}`)).json()
    );
    expect(uncovered.totals).toMatchObject({
      ...work,
      timeByState: null,
      timeByPart: null,
      partialWorkSessions: 3,
    });
    expect((await get(`timeline/sessions?${detail}&role=wrong&${window}`)).status).toBe(404);

    // A generation that an older writer publishes has no observed spans, so no window can place
    // a session in it.
    model.db.run("UPDATE generation SET id = 'republished-by-older-writer'");
    const republished = await get(`timeline/summary?root=DEMO-1&${window}`);
    expect(republished.status).toBe(503);
    expect(errorSchema.parse(await republished.json()).error.code).toBe("model_unavailable");
  } finally {
    model.close();
  }
});

test("a session is incomplete only when its own work in the window may be missing, not for the import's lag", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const long = { from: t, to: t + 120 * minute, observedAt: t + 120 * minute + 1_000 };
  // Host `h` is imported through t + 100 min; host `behind` only through t + 50 min.
  // [host, session, first record, last record]
  const sessions = [
    ["h", "ended", t + 10 * minute, t + 30 * minute],
    ["h", "running", t + 60 * minute, t + 95 * minute],
    ["behind", "certified-early", t + 20 * minute, t + 60 * minute],
  ] as const;
  sources.memberships = async function* () {
    for (const [host, sessionId, from] of sessions)
      yield {
        issueKey: "DEMO-2",
        host,
        sessionId,
        title: null,
        role: "worker",
        startedAt: from,
        endedAt: null,
        evidence: ["title"],
      };
  };
  sources.intervalRevisions = async function* () {
    for (const [host, sessionId] of sessions)
      yield { host, sessionId, revision: "1", certified: true };
  };
  sources.intervals = async function* () {
    for (const [host, sessionId, from, to] of sessions)
      yield {
        host,
        sessionId,
        classified: { from, to },
        intervals: [{ from, to, state: "model", classifier: classifierVersion, revision: "1" }],
      };
  };
  sources.transcriptSpans = async function* () {
    for (const [host, sessionId, from, to] of sessions) yield { host, sessionId, from, to };
  };
  sources.activity = async function* () {
    for (const [host, sessionId, , to] of sessions) yield { host, sessionId, at: to - 1, count: 1 };
  };
  sources.coverage = async () =>
    (
      [
        ["h", t + 100 * minute],
        ["behind", t + 50 * minute],
      ] as const
    ).flatMap(([host, through]) => [
      { source: "intervals", host, through, state: "complete" as const, detail: null },
      { source: "transcripts", host, through, state: "complete" as const, detail: null },
    ]);
  try {
    const { id } = await model.refresh(sources, long, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const partial = async (to: string) => {
      const window = `from=2025-01-01T00:00:00.000Z&to=${to}`;
      const response = await handle(
        new Request(
          `http://localhost/api/timeline/sessions?root=DEMO-1&issue=DEMO-2&generation=${id}&role=worker&${window}`,
          { headers: header }
        )
      );
      expect(response.status).toBe(200);
      const { rows } = sessionsSchema.parse(await response.json()).sessions;
      return Object.fromEntries(rows.map((row) => [row.sessionId, row.partialWorkSessions]));
    };
    // The window ends 10 min after host `h`'s import, as a rolling window ends after the import's
    // newest record. The ended session is complete; the session whose last record is 5 min
    // before the import may still run; the session certified before its own last record is not.
    expect(await partial("2025-01-01T01:50:00.000Z")).toEqual({
      ended: 0,
      running: 1,
      "certified-early": 1,
    });
    // A window that ends before the import misses no work of the running session.
    expect(await partial("2025-01-01T01:39:00.000Z")).toEqual({
      ended: 0,
      running: 0,
      "certified-early": 1,
    });
  } finally {
    model.close();
  }
});

test("a host past the idle threshold leaves measured-through, and its line says since when", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const hour = 60 * minute;
  const day = { from: t, to: t + 24 * hour, observedAt: t + 24 * hour + 1_000 };
  // Host `busy` has a record 30 min before the window's end; host `idle` none after t + 2 h, and
  // its later imports found nothing newer. [host, session, first record, last record, import]
  const sessions = [
    ["busy", "recent", t + 20 * hour, t + 23.5 * hour, t + 23.8 * hour],
    ["idle", "old", t + hour, t + 2 * hour, t + 3 * hour],
  ] as const;
  sources.memberships = async function* () {
    for (const [host, sessionId, from] of sessions)
      yield {
        issueKey: "DEMO-2",
        host,
        sessionId,
        title: null,
        role: "worker",
        startedAt: from,
        endedAt: null,
        evidence: ["title"],
      };
  };
  sources.transcriptSpans = async function* () {
    for (const [host, sessionId, from, to] of sessions) yield { host, sessionId, from, to };
  };
  sources.activity = async function* () {
    for (const [host, sessionId, , to] of sessions) yield { host, sessionId, at: to - 1, count: 1 };
  };
  sources.coverage = async () =>
    sessions.flatMap(([host, , , , through]) => [
      { source: "intervals", host, through, state: "complete" as const, detail: null },
      { source: "transcripts", host, through, state: "complete" as const, detail: null },
    ]);
  try {
    await model.refresh(sources, day, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const summary = async (to: string) => {
      const response = await handle(
        new Request(
          `http://localhost/api/timeline/summary?root=DEMO-1&from=2025-01-01T00:00:00.000Z&to=${to}`,
          { headers: header }
        )
      );
      expect(response.status).toBe(200);
      const body = summarySchema.parse(await response.json());
      const idle = body.receipt.coverage.find(
        ({ source, host }) => source === "transcripts" && host === "idle"
      );
      return [body.totals.activityThrough, idle?.detail ?? null];
    };
    // At the day's end, the idle host's import time does not bound "measured through".
    expect(await summary("2025-01-02T00:00:00.000Z")).toEqual([
      new Date(t + 23.8 * hour).toISOString(),
      idleHostDetail(t + 2 * hour),
    ]);
    // A window that ends within the idle margin keeps the host's cutoff.
    expect(await summary("2025-01-01T10:00:00.000Z")).toEqual([
      new Date(t + 3 * hour).toISOString(),
      null,
    ]);
  } finally {
    model.close();
  }
});

test("a host that still imports is not idle, and a scope whose hosts are all idle states no lag and shades nothing", async () => {
  const hour = 60 * minute;
  const day = { from: t, to: t + 24 * hour, observedAt: t + 24 * hour + 1_000 };
  // [host, session, first record, last record, import]
  type Session = readonly [string, string, number, number, number];
  const busy: Session = ["busy", "recent", t + 20 * hour, t + 23.5 * hour, t + 23.8 * hour];
  // No linked record after t + 2 h, but its import ran 1 h before the end: it still imports.
  const quiet: Session = ["quiet", "linked-early", t + hour, t + 2 * hour, t + 23 * hour];
  const idle: Session = ["idle", "old", t + hour, t + 2 * hour, t + 3 * hour];
  const summary = async (sessions: readonly Session[], host: string) => {
    const model = openModel(":memory:", migrations);
    const sources = fixture();
    sources.memberships = async function* () {
      for (const [host, sessionId, from] of sessions)
        yield {
          issueKey: "DEMO-2",
          host,
          sessionId,
          title: null,
          role: "worker",
          startedAt: from,
          endedAt: null,
          evidence: ["title"],
        };
    };
    sources.transcriptSpans = async function* () {
      for (const [host, sessionId, from, to] of sessions) yield { host, sessionId, from, to };
    };
    sources.activity = async function* () {
      for (const [host, sessionId, , to] of sessions)
        yield { host, sessionId, at: to - 1, count: 1 };
    };
    sources.coverage = async () =>
      sessions.flatMap(([host, , , , through]) => [
        { source: "intervals", host, through, state: "complete" as const, detail: null },
        { source: "transcripts", host, through, state: "complete" as const, detail: null },
      ]);
    try {
      await model.refresh(sources, day, new AbortController().signal, refresh);
      const response = await createHandler(routes({ model, sources }))(
        new Request(
          "http://localhost/api/timeline?root=DEMO-2&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z",
          { headers: header }
        )
      );
      expect(response.status).toBe(200);
      const body = timelineSchema.parse(await response.json());
      const line = body.receipt.coverage.find(
        (item) => item.source === "transcripts" && item.host === host
      );
      const [row] = body.issues.rows;
      expect(row?.key).toBe("DEMO-2");
      // Where the minimap and the issue's lane start to shade: null shades nothing.
      const shade = [body.totals.activityThrough, row?.activityThrough ?? null].map((through) =>
        coverageOffset(through, day.from, day.to - day.from)
      );
      return [body.totals.activityThrough, line?.detail ?? null, shade];
    } finally {
      model.close();
    }
  };
  // The quiet host's import is recent, so it bounds "measured through" and is not called idle;
  // the page shades the window after it.
  expect(await summary([busy, quiet], "quiet")).toEqual([
    new Date(t + 23 * hour).toISOString(),
    null,
    [23 * hour, 23 * hour],
  ]);
  // Every host is idle: none bounds "measured through", which is the window's end, so the page
  // states no lag and shades nothing, and the idle line's sentence stays true.
  expect(await summary([idle], "idle")).toEqual([
    new Date(day.to).toISOString(),
    idleHostDetail(t + 2 * hour),
    [null, null],
  ]);
});

test("reports partial live work past the proven frontier even with an observed session end", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const now = spyOn(Date, "now").mockReturnValue(span.to);
  sources.memberships = async function* () {
    for (const [issueKey, host, endedAt] of [
      ["DEMO-1", "good", t + 225_000],
      ["DEMO-2", "good", t + 225_000],
      ["DEMO-2", "lag", t + 199_999],
      ["ELSE-1", "unknown", span.to],
    ] as const) {
      yield {
        issueKey,
        host,
        sessionId: "same",
        title: null,
        role: "worker",
        startedAt: t,
        endedAt,
        evidence: ["title"],
      };
    }
  };
  sources.intervalRevisions = async function* () {
    yield { host: "good", sessionId: "same", revision: "1", certified: true };
    yield { host: "lag", sessionId: "same", revision: "1", certified: true };
    yield { host: "unknown", sessionId: "same", revision: "1", certified: true };
  };
  sources.intervals = async function* () {
    yield {
      host: "good",
      sessionId: "same",
      classified: { from: t, to: t + 210_000 },
      intervals: [
        { from: t, to: t + 210_000, state: "model", classifier: classifierVersion, revision: "1" },
      ],
    };
    for (const host of ["lag", "unknown"]) {
      yield {
        host,
        sessionId: "same",
        classified: { from: t, to: span.to },
        intervals: [
          {
            from: t,
            to: span.to,
            state: host === "unknown" ? "tool_work" : "tool",
            classifier: classifierVersion,
            revision: "1",
          },
        ],
      };
    }
  };
  sources.transcriptSpans = async function* () {
    yield { host: "good", sessionId: "same", from: t, to: span.to };
  };
  sources.coverage = async () => [
    {
      source: "intervals",
      host: "good",
      through: t + 230_000,
      completeThrough: t + 230_000,
      state: "partial",
      detail: null,
    },
    { source: "intervals", host: "lag", through: span.to, state: "complete", detail: null },
    {
      source: "intervals",
      host: "unknown",
      through: span.to,
      state: "partial",
      detail: "Classification is pending.",
    },
    ...(
      [
        ["good", 235_000],
        ["lag", 200_000],
      ] as const
    ).map(([host, offset]) => ({
      source: "transcripts",
      host,
      through: t + offset,
      completeThrough: t + offset,
      state: "partial" as const,
      detail: null,
    })),
    {
      source: "transcripts",
      host: "unknown",
      through: span.to,
      state: "partial",
      detail: "A transcript load has not committed.",
    },
  ];
  sources.activity = async function* () {
    yield { host: "good", sessionId: "same", at: t + 190_000, count: 3 };
    yield { host: "lag", sessionId: "same", at: t + 215_000, count: 4 };
    yield { host: "unknown", sessionId: "same", at: t + 225_000, count: 5 };
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const get = async (path: string, query: string, time = "hours=24") => {
      const response = await handle(
        new Request(`http://localhost/api/${path}?${query}&${time}`, { headers: header })
      );
      expect(response.status).toBe(200);
      return response.json();
    };
    const root = "root=DEMO-1";
    const rolling = timelineSchema.parse(await get("timeline", root));
    expect(rolling.receipt.window).toEqual({
      from: "2025-01-01T00:00:00.000Z",
      to: "2025-01-01T00:04:00.000Z",
    });
    const mixed = {
      sessions: 2,
      timeByState: { model: 210_000, outside_classifier: 25_000, tool: 200_000 },
      timeByPart: {
        work: 210_000,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 25_000,
        residualGap: 0,
        unknown: 200_000,
      },
      partialWorkSessions: 2,
      activityThrough: "2025-01-01T00:03:20.000Z",
    };
    expect(rolling.totals).toMatchObject(mixed);
    expect(rolling.density).toEqual([0, 0, 0, 2]);
    expect(rolling.issues.rows.find(({ key }) => key === "DEMO-1")).toMatchObject({
      sessions: 1,
      partialWorkSessions: 1,
    });
    expect(rolling.issues.rows.find(({ key }) => key === "DEMO-2")).toMatchObject(mixed);
    expect(rolling.issues.rows.find(({ key }) => key === "DEMO-100")).toMatchObject({
      sessions: 0,
      timeByState: null,
      timeByPart: null,
      partialWorkSessions: 0,
      activityThrough: "2025-01-01T00:04:00.000Z",
    });
    const detail = `${root}&issue=DEMO-2&generation=${id}`;
    const roles = rolesSchema.parse(await get("timeline/roles", detail));
    expect(roles.receipt.window).toEqual(rolling.receipt.window);
    expect(roles.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "read model", state: "partial" })
    );
    expect(roles.roles.rows).toMatchObject([{ role: "worker", ...mixed }]);
    const sessions = sessionsSchema.parse(await get("timeline/sessions", `${detail}&role=worker`));
    expect(sessions.sessions.rows).toMatchObject([
      {
        host: "good",
        timeByState: { model: 210_000, outside_classifier: 25_000 },
        partialWorkSessions: 1,
        activityThrough: "2025-01-01T00:03:55.000Z",
      },
      {
        host: "lag",
        timeByState: { tool: 200_000 },
        partialWorkSessions: 1,
        activityThrough: "2025-01-01T00:03:20.000Z",
      },
    ]);
    const endedDetail = `${root}&issue=DEMO-1&generation=${id}`;
    const endedRoles = rolesSchema.parse(await get("timeline/roles", endedDetail));
    expect(endedRoles.roles.rows).toMatchObject([{ role: "worker", partialWorkSessions: 1 }]);
    const ended = sessionsSchema.parse(
      await get("timeline/sessions", `${endedDetail}&role=worker`)
    );
    expect(ended.sessions.rows).toMatchObject([
      {
        host: "good",
        endedAt: new Date(span.to).toISOString(),
        timeByState: { model: 210_000, outside_classifier: 25_000 },
        partialWorkSessions: 1,
        activityThrough: "2025-01-01T00:03:55.000Z",
      },
    ]);
    const historical = summarySchema.parse(await get("timeline/summary", root, window));
    expect(historical.totals).toMatchObject({
      timeByState: { model: 120_000, tool: 120_000 },
      partialWorkSessions: 0,
    });
    const all = timelineSchema.parse(await get("timeline", "scope=all"));
    expect(all.totals).toMatchObject({
      sessions: 3,
      timeByState: { ...mixed.timeByState, tool_work: 240_000 },
      partialWorkSessions: 3,
      activityThrough: null,
    });
    expect(all.density).toEqual([0, 0, 0, 3]);
    expect(all.issues.rows.find(({ key }) => key === "ELSE-1")).toMatchObject({
      sessions: 1,
      timeByState: { tool_work: 240_000 },
      timeByPart: {
        work: 240_000,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      partialWorkSessions: 1,
      activityThrough: null,
    });
  } finally {
    now.mockRestore();
    model.close();
  }
});

test("sums mixed classifiers by raw state but only interprets supported labels", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  sources.intervals = async function* () {
    yield {
      host: "good",
      sessionId: "same",
      classified: { from: t + minute - 9, to: t + 2 * minute + 10_000 },
      intervals: [
        {
          from: t + minute - 9,
          to: t + minute + 20_000,
          state: "model",
          classifier: classifierVersion,
          revision: "1",
        },
        {
          from: t + minute + 20_000,
          to: t + minute + 30_000,
          state: "model",
          classifier: "r7",
          revision: "1",
        },
        {
          from: t + 2 * minute,
          to: t + 2 * minute + 10_000,
          state: "stalled",
          classifier: "r7",
          revision: "1",
        },
      ],
    };
  };
  sources.transcriptSpans = async function* () {
    yield { host: "good", sessionId: "same", from: t, to: t + 3 * minute + 20 };
    yield { host: "lag", sessionId: "same", from: t, to: span.to };
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const path = `http://localhost/api/timeline/summary?root=DEMO-1&${window}`;
    expect(model.hasTimelineIndexes(id)).toBe(true);
    const response = await handle(new Request(path, { headers: header }));
    expect(response.status).toBe(200);
    const data = summarySchema.parse(await response.json());
    expect(data.totals.timeByState).toEqual({
      model: 30_000,
      stalled: 10_000,
      outside_classifier: 50_000,
      residual_gap: 30_000,
    });
    expect(data.totals.timeByPart).toEqual({
      work: 20_000,
      waiting: 0,
      stalled: 0,
      interrupted: 0,
      outsideClassifier: 50_000,
      residualGap: 30_000,
      unknown: 20_000,
    });
    expect(data.receipt.coverage).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          source: "intervals",
          host: "good",
          classifierVersions: [classifierVersion, "r7"],
        }),
      ])
    );
    model.db.run("DELETE FROM timeline_index_generation");
    expect(model.hasTimelineIndexes(id)).toBe(false);
    const fallback = await handle(new Request(path, { headers: header }));
    expect(fallback.status).toBe(200);
    expect(summarySchema.parse(await fallback.json())).toEqual(data);
  } finally {
    model.close();
  }
});

test("discloses minute resolution in a short window and preserves exact markers", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const path =
      "http://localhost/api/timeline?root=DEMO-1&from=2025-01-01T00:00:59.950Z&to=2025-01-01T00:01:00.050Z";
    const data = timelineSchema.parse(
      await (await handle(new Request(path, { headers: header }))).json()
    );
    expect(data.receipt.coverage).toContainEqual({
      source: "activity buckets",
      host: null,
      through: null,
      state: "partial",
      detail: "Density can miss activity in windows shorter than one minute.",
    });
    // A lane gets only the mark it draws in a bucket (the compaction); the comment is not drawn,
    // and the inspector lists both from `/api/timeline/markers`.
    expect(data.issues.rows.find(({ key }) => key === "DEMO-2")?.marks).toEqual([
      { bucket: 0, kind: "compaction" },
    ]);
  } finally {
    model.close();
  }
});

test.each([
  ["timeline", "", "issues", "key", "DEMO-148"],
  ["timeline/sessions", "&issue=DEMO-2&role=worker", "sessions", "sessionId", "worker-1040"],
  ["timeline/markers", "&issue=DEMO-2", "markers", "id", "session-mark"],
  ["timeline/transcript", "&issue=DEMO-2&host=good&session=same", "entries", "id", "line-50"],
] as const)(
  "binds each page of %s to its window selector, and refuses a cursor with another one",
  async (path, detail, list, key, firstKey) => {
    const model = openModel(":memory:", migrations);
    const sources = fixture();
    const now = spyOn(Date, "now").mockReturnValue(t + 3 * minute);
    try {
      const { id } = await model.refresh(
        sources,
        { ...span, from: t + minute, to: t + 3 * minute },
        new AbortController().signal,
        refresh
      );
      const handle = createHandler(routes({ model, sources }));
      const get = (time: string, cursor = "") =>
        handle(
          new Request(
            `http://localhost/api/${path}?root=DEMO-1&generation=${id}${detail}${time}${cursor}`,
            { headers: header }
          )
        );
      for (const time of ["", "&hours=24", "&hours=168", `&${window}`]) {
        now.mockReturnValue(t + 3 * minute);
        const first = await get(time);
        expect(first.status).toBe(200);
        const firstBody = await first.json();
        expect(firstBody[list].rows).toHaveLength(50);
        expect(firstBody[list].next).toBeString();
        const cursor = `&cursor=${firstBody[list].next}`;
        now.mockReturnValue(t + 3 * minute + 1_000);
        const second = await get(time, cursor);
        expect(second.status).toBe(200);
        const secondBody = await second.json();
        if (path === "timeline") {
          // Later Timeline pages keep the generation and observation coverage. Only the page
          // with totals reads coverage for individual hosts and their work.
          expect(secondBody).not.toHaveProperty("totals");
          expect(secondBody).not.toHaveProperty("density");
          expect(firstBody.receipt.coverage.some(({ host }: { host: unknown }) => host)).toBe(true);
          expect(secondBody.receipt).toEqual({
            ...firstBody.receipt,
            coverage: firstBody.receipt.coverage.filter(({ source }: { source: string }) =>
              [
                "read model",
                "observation UTC",
                "issue timeline visibility",
                "issue snapshots",
              ].includes(source)
            ),
          });
        } else expect(secondBody.receipt).toEqual(firstBody.receipt);
        expect(secondBody[list].rows[0][key]).toBe(firstKey);

        const wrongTime = time.includes("from=")
          ? `&${window.replace("00:03:00", "00:02:00")}`
          : time === "&hours=168"
            ? "&hours=24"
            : "&hours=168";
        const wrong = await get(wrongTime, cursor);
        expect(wrong.status).toBe(400);
        expect(await wrong.json()).toMatchObject({ error: { code: "invalid_cursor" } });
      }
    } finally {
      now.mockRestore();
      model.close();
    }
  }
);

test("a rolling window ends at the published cut, not at the caller's clock", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const now = spyOn(Date, "now").mockReturnValue(span.to + 25 * 60 * minute);
    try {
      const response = await handle(
        new Request("http://localhost/api/timeline/summary?root=DEMO-1&hours=24", {
          headers: header,
        })
      );
      expect(response.status).toBe(200);
      const { receipt } = summarySchema.parse(await response.json());
      expect(receipt.window).toEqual({
        from: new Date(span.from).toISOString(),
        to: new Date(span.to).toISOString(),
      });
      expect(receipt.coverage).toContainEqual(
        expect.objectContaining({ source: "read model", state: "partial" })
      );
    } finally {
      now.mockRestore();
    }
  } finally {
    model.close();
  }
});

test("finds a recorded descendant even when the selected ancestor has no issue row", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  sources.issues = async function* () {
    yield { key: "DEMO-2", project: "DEMO", title: "Child", status: null, ancestors: ["DEMO-9"] };
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const get = (path: string, root: string, query = "") =>
      handle(
        new Request(`http://localhost/api/${path}?root=${root}&${window}${query}`, {
          headers: header,
        })
      );
    const wrong = summarySchema.parse(await (await get("timeline/summary", "DEMO-999")).json());
    expect(wrong.totals).toEqual({
      issues: 0,
      sessions: 0,
      timeByState: null,
      timeByPart: null,
      partialWorkSessions: 0,
      activityThrough: "2025-01-01T00:03:00.000Z",
    });
    const timeline = timelineSchema.parse(await (await get("timeline", "DEMO-9")).json());
    expect(timeline.issues.rows.map(({ key }) => key)).toEqual(["DEMO-2"]);
    const detail = await get("timeline/roles", "DEMO-9", `&issue=DEMO-2&generation=${id}`);
    expect(detail.status).toBe(200);
    expect(rolesSchema.parse(await detail.json()).roles.rows.map(({ role }) => role)).toEqual([
      "lead",
      "worker",
    ]);
  } finally {
    model.close();
  }
});

test("includes membership-only issues in Timeline and allows reading their sessions", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  sources.issues = async function* () {
    yield { key: "ELSE-1", project: "ELSE", title: "Other project", status: "open", ancestors: [] };
  };
  sources.memberships = async function* () {
    for (const [issueKey, sessionId] of [
      ["FARM-DEMO-7", "same"],
      ["FARM-DEMO-7", "second"],
      ["ELSE-1", "exclusive"],
    ] as const) {
      yield {
        issueKey,
        host: "good",
        sessionId,
        title: null,
        role: "worker",
        startedAt: t,
        endedAt: span.to,
        evidence: ["folder"],
      };
    }
  };
  sources.markers = async function* () {};
  const fixtureSpans = sources.transcriptSpans;
  sources.transcriptSpans = async function* (cut, signal) {
    yield* fixtureSpans?.(cut, signal) ?? [];
    yield { host: "good", sessionId: "second", from: t, to: span.to - 1 };
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const get = (path: string, query: string) =>
      handle(new Request(`http://localhost/api/${path}?${window}&${query}`, { headers: header }));
    const all = summarySchema.parse(await (await get("timeline/summary", "scope=all")).json());
    expect(all.totals).toMatchObject({ issues: 2, sessions: 3 });
    const project = timelineSchema.parse(await (await get("timeline", "project=FARM-DEMO")).json());
    expect(project.totals).toMatchObject({ issues: 1, sessions: 2 });
    expect(project.issues.rows).toHaveLength(1);
    expect(project.issues.rows[0]).toMatchObject({
      key: "FARM-DEMO-7",
      title: null,
      status: null,
      sessions: 2,
    });
    expect(project.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "issue snapshots", state: "partial" })
    );
    const detail = await get(
      "timeline/sessions",
      `root=FARM-DEMO-7&issue=FARM-DEMO-7&role=worker&generation=${id}`
    );
    const sessions = sessionsSchema.parse(await detail.json());
    // Rows run in order of each session's recorded start: "same" on "good" starts at t + 1.
    expect(sessions.sessions.rows.map(({ sessionId }) => sessionId)).toEqual(["second", "same"]);
  } finally {
    model.close();
  }
});

test("a rollback writer cannot leave stale Timeline indexes active", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    const before = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const path = `http://localhost/api/timeline?root=DEMO-1&${window}`;
    const request = () => handle(new Request(path, { headers: header }));
    const get = async () => timelineSchema.parse(await (await request()).json());
    expect(model.hasTimelineIndexes(before.id)).toBe(true);
    const indexed = await get();
    expect(indexed.density).toEqual([2, 1]);
    expect(indexed.totals.timeByState?.model).toBe(60_017);
    model.db.run("DELETE FROM timeline_index_generation");
    expect(await get()).toEqual(indexed);
    expect(model.ensureTimelineIndexes()).toBe(true);
    expect(await get()).toEqual(indexed);

    model.db.transaction(() => {
      const removed = model.db.run(
        "DELETE FROM activity WHERE host = 'good' AND session_id = 'same' AND at >= ? AND at < ?",
        [t + minute, t + 2 * minute]
      );
      expect(removed.changes).toBe(2);
      // An older artifact writes raw intervals and certifies them with its own column.
      model.db.run("INSERT INTO intervals VALUES ('good', 'same', ?, ?, 'model', ?)", [
        t,
        t + minute,
        classifierVersion,
      ]);
      model.db.run(
        "UPDATE generation SET id = 'from-older-artifact', certified_generation_id = 'from-older-artifact'"
      );
    })();
    // That generation has no observed spans, so the Timeline refuses it, with or without indexes.
    expect(model.hasTimelineIndexes("from-older-artifact")).toBe(false);
    expect((await request()).status).toBe(503);
    expect(model.ensureTimelineIndexes()).toBe(true);
    expect((await request()).status).toBe(503);
    expect(model.ensureTimelineIndexes()).toBe(false);
    await model.refresh(sources, span, new AbortController().signal, refresh);
    const after = await get();
    expect([after.totals, after.density, after.issues.rows]).toEqual([
      indexed.totals,
      indexed.density,
      indexed.issues.rows,
    ]);
  } finally {
    model.close();
  }
});

// The source reads one character past the label limit, so a longer label shows that it was cut.
// Fails if a cut label reads as whole, if a label at the limit reads as cut, or if a character
// outside the Basic Multilingual Plane counts twice.
test("a marker label longer than the limit is cut and marked", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const long = `${"😀".repeat(markerLabelCharacters)}tail`;
  sources.markers = async function* () {
    for (const [id, label] of [
      ["cut", long],
      ["whole", "😀".repeat(markerLabelCharacters)],
    ] as const)
      yield { issueKey: "DEMO-2", id, at: t + minute, kind: "comment", label, href: null };
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request(
        `http://localhost/api/timeline/markers?root=DEMO-1&issue=DEMO-2&generation=${id}&${window}`,
        { headers: header }
      )
    );
    const rows = markersSchema.parse(await response.json()).markers.rows;
    expect(
      rows.map(({ id: key, label, truncated }) => [key, [...label].length, truncated])
    ).toEqual([
      ["whole", markerLabelCharacters, undefined],
      ["cut", markerLabelCharacters, true],
    ]);
  } finally {
    model.close();
  }
});

test("a session outside the window gets 404 before any store read", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    let storeReads = 0;
    sources.transcript = async () => {
      storeReads++;
      return [];
    };
    const handle = createHandler(routes({ model, sources }));
    const get = (path: string, session: string) =>
      handle(
        new Request(
          `http://localhost/api/${path}?root=DEMO-1&issue=DEMO-2&host=good&session=${session}&generation=${id}&${window}`,
          { headers: header }
        )
      );
    // "outside" is a member of DEMO-2 whose span ends before the window starts.
    for (const path of ["timeline/transcript", "timeline/markers"]) {
      const response = await get(path, "outside");
      expect([response.status, (await response.json()).error.code]).toEqual([
        404,
        "session_not_in_scope",
      ]);
    }
    expect(storeReads).toBe(0);
    // The control: a member of DEMO-2 whose span overlaps the window reads the store.
    expect((await get("timeline/transcript", "old-open")).status).toBe(200);
    expect(storeReads).toBe(1);
  } finally {
    model.close();
  }
});

test("session pages order and continue by the same key, also when a claim starts after the span", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  // Fifty sessions whose span and belonging start at t + 2 min, and one that belongs from its
  // first claim at t + 2.5 min but whose span starts at t. Sorted by belonging start, the claimed
  // session comes last; sorted by span start, it comes first. Its root claim row has the store's
  // shape: the session's span in startedAt and endedAt, and two claims, so the
  // session must still be one row.
  const titled = Array.from({ length: 50 }, (_, i) => `titled-${String(i).padStart(2, "0")}`);
  const member = (
    sessionId: string,
    startedAt: number,
    evidence: Evidence[],
    claimPeriods: { from: number; to: number | null }[] = []
  ) => ({
    issueKey: "DEMO-100",
    host: "good",
    sessionId,
    title: null,
    role: "reviewer",
    startedAt,
    endedAt: null,
    evidence,
    claimPeriods,
  });
  const memberships = sources.memberships;
  sources.memberships = async function* (cut, signal) {
    yield* memberships(cut, signal);
    for (const sessionId of titled) yield member(sessionId, t + 2 * minute, ["title"]);
    yield member(
      "claimed",
      t,
      ["claim"],
      [
        { from: t + 2.5 * minute, to: t + 2.6 * minute },
        { from: t + 2.8 * minute, to: null },
      ]
    );
  };
  const spans = sources.transcriptSpans;
  sources.transcriptSpans = async function* (cut, signal) {
    yield* spans?.(cut, signal) ?? [];
    for (const sessionId of titled)
      yield { host: "good", sessionId, from: t + 2 * minute, to: span.to - 1 };
    yield { host: "good", sessionId: "claimed", from: t, to: span.to - 1 };
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const page = async (cursor: string | null) =>
      sessionsSchema.parse(
        await (
          await handle(
            new Request(
              `http://localhost/api/timeline/sessions?root=DEMO-1&issue=DEMO-100&role=reviewer&generation=${id}&${window}${cursor === null ? "" : `&cursor=${encodeURIComponent(cursor)}`}`,
              { headers: header }
            )
          )
        ).json()
      ).sessions;
    const first = await page(null);
    expect(first.rows).toHaveLength(50);
    expect(first.next).not.toBeNull();
    const second = await page(first.next);
    expect(second.next).toBeNull();
    expect([...first.rows, ...second.rows].map(({ sessionId }) => sessionId)).toEqual([
      "claimed",
      ...titled,
    ]);
  } finally {
    model.close();
  }
});

test("only the Timeline route that waits on the transcript store says so", () => {
  const model = openModel(":memory:", migrations);
  try {
    const declared = routes({ model, sources: {} as Sources })
      .filter(({ readsStore }) => readsStore)
      .map(({ path }) => path);
    // The read pool keeps a worker free of store reads only for routes that declare them.
    expect(declared).toEqual(["/api/timeline/transcript"]);
  } finally {
    model.close();
  }
});

test("an issue scope lists the issues that are not done, and finished=1 lists the done ones in pages of the same order", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const done = new Set(["DEMO-2", ...Array.from({ length: 55 }, (_, i) => `DEMO-${100 + i}`)]);
  const issues = sources.issues;
  sources.issues = async function* (cut, signal) {
    for await (const issue of issues(cut, signal))
      yield done.has(issue.key)
        ? { ...issue, status: finishedIssueStatus }
        : issue.key === "DEMO-155"
          ? { ...issue, status: "todo" }
          : issue;
  };
  try {
    await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const get = (query: string) =>
      handle(
        new Request(`http://localhost/api/timeline?root=DEMO-1&${window}&${query}`, {
          headers: header,
        })
      );
    const byEffort = (rows: { key: string; timeByPart: TimeParts | null }[]) => {
      const order = rows.map(({ key, timeByPart }) => [timeByPart?.work ?? 0, key] as const);
      expect(order).toEqual(
        order.toSorted(([a, x], [b, y]) => b - a || (x < y ? -1 : x > y ? 1 : 0))
      );
      return order;
    };
    const active = timelineSchema.parse(await (await get("")).json());
    expect(active.totals.issues).toBe(62);
    expect(active.finishedIssues).toBe(56);
    expect(active.issues.next).toBeNull();
    expect(active.issues.rows.map(({ key }) => key)).toEqual([
      "DEMO-1",
      "DEMO-155",
      "DEMO-156",
      "DEMO-157",
      "DEMO-158",
      "DEMO-159",
    ]);
    expect(byEffort(active.issues.rows)[0]?.[0]).toBeGreaterThan(0);
    expect(timelineSchema.parse(await (await get("finished=0")).json())).toEqual(active);

    const firstBody = await (await get("finished=1")).json();
    const first = timelineMoreSchema.parse(firstBody);
    expect(firstBody).not.toHaveProperty("totals");
    expect(firstBody).not.toHaveProperty("finishedIssues");
    expect(first.issues.rows).toHaveLength(50);
    const cursor = encodeURIComponent(first.issues.next ?? "missing");
    const second = timelineMoreSchema.parse(
      await (await get(`finished=1&cursor=${cursor}`)).json()
    );
    expect(second.issues.next).toBeNull();
    const rows = [...first.issues.rows, ...second.issues.rows];
    expect(rows.map(({ key }) => key).toSorted()).toEqual([...done].toSorted());
    expect(new Set(rows.map(({ status }) => status))).toEqual(new Set([finishedIssueStatus]));
    const order = byEffort(rows);
    expect(order[0]?.[1]).toBe("DEMO-2");
    expect(order[0]?.[0]).toBeGreaterThan(0);

    for (const query of [`cursor=${cursor}`, `finished=0&cursor=${cursor}`]) {
      const refused = await get(query);
      expect(refused.status).toBe(400);
      expect(await refused.json()).toMatchObject({ error: { code: "invalid_cursor" } });
    }
    const invalid = await get("finished=yes");
    expect(invalid.status).toBe(400);
    expect(await invalid.json()).toMatchObject({ error: { code: "invalid_parameter" } });
  } finally {
    model.close();
  }
});

test.each([
  ["with", refresh],
  ["without", undefined],
] as const)(
  "each session row of an issue lists the buckets of its compactions while it belongs to the issue, %s the Timeline's prepared rows",
  async (_, steps) => {
    const model = openModel(":memory:", migrations);
    const sources = fixture();
    const compaction = (issueKey: string, sessionId: string, at: number): MarkerRecord => ({
      issueKey,
      id: `compaction-${sessionId}-${at}`,
      at,
      kind: "compaction",
      label: "Context compacted",
      href: null,
      host: "good",
      sessionId,
    });
    const markers = sources.markers;
    sources.markers = async function* (cut, signal) {
      yield* markers(cut, signal);
      yield compaction("DEMO-2", "same", t);
      yield compaction("DEMO-2", "same", t + minute + 5_000);
      yield compaction("DEMO-2", "same", t + 3 * minute + 5);
      yield compaction("DEMO-1", "same", t + 2 * minute + 5);
      yield compaction("DEMO-2", "outside", t + 30_000);
      yield compaction("DEMO-2", "outside", t + 2 * minute);
    };
    try {
      const { id } = await model.refresh(sources, span, new AbortController().signal, steps);
      const handle = createHandler(routes({ model, sources }));
      const page = async (role: string) =>
        sessionsSchema.parse(
          await (
            await handle(
              new Request(
                `http://localhost/api/timeline/sessions?root=DEMO-1&issue=DEMO-2&role=${role}&generation=${id}&from=2025-01-01T00:00:00.000Z&to=2025-01-01T00:04:00.000Z`,
                { headers: header }
              )
            )
          ).json()
        ).sessions.rows;
      expect(
        (await page("lead")).map(({ host, sessionId, compactions }) => [
          host,
          sessionId,
          compactions,
        ])
      ).toEqual([["good", "same", [1, 3]]]);
      const workers = new Map(
        (await page("worker")).map(({ host, sessionId, compactions }) => [
          `${host}/${sessionId}`,
          compactions,
        ])
      );
      expect([
        workers.get("good/old-open"),
        workers.get("good/outside"),
        workers.get("lag/same"),
      ]).toEqual([[], [0], []]);
    } finally {
      model.close();
    }
  }
);

test("an issue's events come newest first with their authors, and a filter keeps its own pages", async () => {
  const model = openModel(":memory:", migrations);
  const sources = fixture();
  const person = { kind: "user", id: "person@example.com" };
  const mark = (
    id: string,
    at: number,
    kind: string,
    actor?: { kind: string; id: string }
  ): MarkerRecord => ({
    issueKey: "DEMO-2",
    id,
    at,
    kind,
    label: id,
    href: null,
    ...(actor && { actor }),
  });
  const comments = Array.from({ length: 60 }, (_, i) => `dispatch-c${String(i).padStart(2, "0")}`);
  sources.markers = async function* () {
    yield mark("dispatch-1", t + minute, "issue.created", person);
    yield mark("dispatch-2", t + minute + 1, "comment.created", person);
    yield mark("dispatch-3", t + minute + 2, "comment.created", {
      kind: "session",
      id: "old-open",
    });
    yield mark("dispatch-4", t + minute + 3, "issue.updated", { kind: "session", id: "same" });
    yield mark("dispatch-5", t + minute + 4, "ask.opened", { kind: "session", id: "no-member" });
    yield mark("dispatch-6", t + minute + 5, "ask.answered", { kind: "system", id: "dispatch" });
    yield mark("dispatch-7", t + minute + 6, "issue.closed");
    yield mark("dispatch-8", t + minute + 7, "comment.created", { kind: "system", id: "bot" });
    yield mark("pull-example-1-opened", t + minute + 8, "pull.opened");
    yield {
      ...mark("compaction-a", t + minute + 9, "compaction"),
      host: "good",
      sessionId: "same",
    };
    yield mark("dispatch-9", t + minute + 9, "issue.claimed", person);
    for (const [i, id] of comments.entries())
      yield mark(id, t + 2 * minute + i, "comment.created", person);
  };
  try {
    const { id } = await model.refresh(sources, span, new AbortController().signal, refresh);
    const handle = createHandler(routes({ model, sources }));
    const get = (query: string) =>
      handle(
        new Request(
          `http://localhost/api/timeline/markers?root=DEMO-1&issue=DEMO-2&generation=${id}&${window}&${query}`,
          { headers: header }
        )
      );
    const read = async (query: string) => {
      const rows: Marker[] = [];
      let cursor: string | null = null;
      do {
        const page: Markers["markers"] = markersSchema.parse(
          await (
            await get(`${query}${cursor === null ? "" : `&cursor=${encodeURIComponent(cursor)}`}`)
          ).json()
        ).markers;
        rows.push(...page.rows);
        cursor = page.next;
      } while (cursor !== null);
      return rows;
    };
    const personAuthor = { kind: "person", name: "person@example.com" } as const;
    const all = await read("");
    expect(all.map(({ id: key }) => key)).toEqual([
      ...comments.toReversed(),
      "dispatch-9",
      "compaction-a",
      "pull-example-1-opened",
      "dispatch-8",
      "dispatch-7",
      "dispatch-6",
      "dispatch-5",
      "dispatch-4",
      "dispatch-3",
      "dispatch-2",
      "dispatch-1",
    ]);
    expect(Object.fromEntries(all.slice(60).map(({ id: key, author }) => [key, author]))).toEqual({
      "dispatch-9": personAuthor,
      "compaction-a": { kind: "agent", host: "good", sessionId: "same", role: "lead" },
      "pull-example-1-opened": null,
      "dispatch-8": null,
      "dispatch-7": null,
      "dispatch-6": null,
      "dispatch-5": { kind: "agent", host: null, sessionId: "no-member", role: null },
      "dispatch-4": { kind: "agent", host: null, sessionId: "same", role: null },
      "dispatch-3": { kind: "agent", host: "good", sessionId: "old-open", role: "worker" },
      "dispatch-2": personAuthor,
      "dispatch-1": personAuthor,
    });
    expect(all.slice(0, 60).every(({ author }) => author?.kind === "person")).toBe(true);

    const commentsPage = markersSchema.parse(await (await get("filter=comments")).json()).markers;
    expect(commentsPage.rows).toHaveLength(50);
    expect((await read("filter=comments")).map(({ id: key }) => key)).toEqual([
      ...comments.toReversed(),
      "dispatch-2",
    ]);
    expect((await read("filter=status")).map(({ id: key }) => key)).toEqual([
      "dispatch-7",
      "dispatch-4",
      "dispatch-1",
    ]);
    expect((await read("filter=asks")).map(({ id: key }) => key)).toEqual([
      "dispatch-6",
      "dispatch-5",
    ]);
    expect((await read("filter=all")).map(({ id: key }) => key)).toEqual(
      all.map(({ id: key }) => key)
    );
    expect(
      (await read("host=good&session=same")).map(({ id: key, author }) => [key, author?.kind])
    ).toEqual([["compaction-a", "agent"]]);

    const wrongList = await get(`filter=all&cursor=${encodeURIComponent(commentsPage.next ?? "")}`);
    expect(wrongList.status).toBe(400);
    expect(await wrongList.json()).toMatchObject({ error: { code: "invalid_cursor" } });
    const invalid = await get("filter=people");
    expect(invalid.status).toBe(400);
    expect(await invalid.json()).toMatchObject({ error: { code: "invalid_parameter" } });
  } finally {
    model.close();
  }
});
