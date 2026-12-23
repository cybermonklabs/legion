import { expect, test } from "bun:test";
import {
  markersSchema,
  rolesSchema,
  sessionsSchema,
  summarySchema,
  timelineSchema,
  transcriptSchema,
} from "../../../shared/timeline";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import { TranscriptObservationError } from "../../sources";
import type { Sources } from "../../sources/types";
import { routes } from "./index";

const t = Date.parse("2025-01-01T00:00:00Z");
const minute = 60_000;
const span = { from: t, to: t + 4 * minute, observedAt: t + 4 * minute + 1_000 };
const header = { "Tailscale-User-Login": "operator@example.com" };
const window = "from=2025-01-01T00:01:00.000Z&to=2025-01-01T00:03:00.000Z";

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
    async *intervals() {
      yield {
        host: "good",
        sessionId: "same",
        from: t + 1,
        to: t + 2 * minute + 17,
        state: "model",
        classifier: "v1",
      };
      yield {
        host: "good",
        sessionId: "same",
        from: t + 2 * minute + 17,
        to: t + 4 * minute,
        state: "stalled",
        classifier: "v1",
      };
      yield {
        host: "lag",
        sessionId: "same",
        from: t,
        to: t + 4 * minute,
        state: "tool",
        classifier: "v1",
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

test("serves SQLite-backed pages, exact measured time, and scoped expansion through checked HTTP routes", async () => {
  const model = openModel(":memory:");
  const sources = fixture();
  try {
    const generation = await model.refresh(sources, span, new AbortController().signal);
    let sourceReads = 0;
    const onDemand = new Proxy(sources, {
      get(target, field) {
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
      totals: { issues: 62, sessions: 2052, work: { model: 60017, stalled: 59983 } },
      density: [2, 1],
    });
    expect(first.issues.rows).toHaveLength(50);
    expect(first.issues.rows[0]?.key).toBe("DEMO-2");
    expect(first.issues.rows[0]).toMatchObject({
      href: "https://dispatch.example.com/issues/DEMO-2",
    });
    const next = encodeURIComponent(first.issues.next ?? "missing");
    const second = timelineSchema.parse(await (await get("timeline", `cursor=${next}`)).json());
    expect(second.issues.rows).toHaveLength(12);
    expect(new Set([...first.issues.rows, ...second.issues.rows].map(({ key }) => key)).size).toBe(
      62
    );
    expect((await get("timeline", `cursor=${next}`, "DEMO-2")).status).toBe(400);
    const overview = summarySchema.parse(await (await get("overview")).json());
    expect(overview.totals).toEqual(first.totals);
    expect(sourceReads).toBe(0);
    const wrong = timelineSchema.parse(await (await get("timeline", "", "DEMO-999")).json());
    expect(wrong).toMatchObject({
      totals: { issues: 0, sessions: 0, work: null },
      density: [0, 0],
      issues: { rows: [], next: null },
    });
    const detail = `issue=DEMO-2&generation=${generation.id}`;
    const roles = rolesSchema.parse(await (await get("timeline/roles", detail)).json());
    expect(roles.roles).toEqual([
      { role: "lead", sessions: 1, buckets: [1, 1], work: { model: 60017, stalled: 59983 } },
      { role: "worker", sessions: 2051, buckets: [1, 0], work: null },
    ]);
    const workerPage = sessionsSchema.parse(
      await (await get("timeline/sessions", `${detail}&role=worker`)).json()
    );
    expect(workerPage.sessions.rows).toHaveLength(50);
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
    expect(moreMarks.markers.rows.map(({ id }) => id)).toEqual(["z-48", "z-49"]);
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
    await model.refresh(sources, span, new AbortController().signal);
    expect((await get("timeline", `cursor=${next}`)).status).toBe(409);
    expect((await get("timeline/roles", detail)).status).toBe(409);
  } finally {
    model.close();
  }
});

test("reports missing model coverage, clips partial windows, and serves the last good result after a source fails", async () => {
  const model = openModel(":memory:");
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
    const generation = await model.refresh(sources, span, new AbortController().signal);
    sources.coverage = async () => {
      throw new Error("token=fixture-secret; path=/private/fixture.txt");
    };
    await expect(model.refresh(sources, span, new AbortController().signal)).rejects.toThrow(
      "reading coverage"
    );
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

test("counts work only where a positive coverage frontier reaches the selected end", async () => {
  const model = openModel(":memory:");
  const sources = fixture();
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
  ];
  try {
    await model.refresh(sources, span, new AbortController().signal);
    const handle = createHandler(routes({ model, sources }));
    const earlier = await handle(
      new Request(`http://localhost/api/overview?root=DEMO-1&${window}`, { headers: header })
    );
    const historical = summarySchema.parse(await earlier.json());
    expect(historical.totals.work).toEqual({ model: 60017, stalled: 59983 });
    expect(historical.receipt.coverage).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ host: "good", state: "complete" }),
        expect.objectContaining({ host: "lag", state: "partial" }),
      ])
    );
    const latest = await handle(
      new Request(
        `http://localhost/api/overview?root=DEMO-1&${window.replace("00:03:00", "00:04:00")}`,
        { headers: header }
      )
    );
    expect(summarySchema.parse(await latest.json()).totals.work).toBeNull();
  } finally {
    model.close();
  }
});

test("preserves native time and reports only witnessed time outside the classifier", async () => {
  const model = openModel(":memory:");
  const sources = fixture();
  sources.intervals = async function* () {
    yield {
      host: "good",
      sessionId: "same",
      from: t + minute - 9,
      to: t + minute + 20_000,
      state: "model",
      classifier: "r6",
    };
    yield {
      host: "good",
      sessionId: "same",
      from: t + 2 * minute,
      to: t + 2 * minute + 10_000,
      state: "stalled",
      classifier: "r7",
    };
  };
  sources.transcriptSpans = async function* () {
    yield { host: "good", sessionId: "same", from: t, to: t + 3 * minute + 20 };
    yield { host: "lag", sessionId: "same", from: t, to: span.to };
  };
  try {
    await model.refresh(sources, span, new AbortController().signal);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request(`http://localhost/api/overview?root=DEMO-1&${window}`, { headers: header })
    );
    const data = summarySchema.parse(await response.json());
    expect(data.totals.work).toEqual({
      model: 20_000,
      stalled: 10_000,
      outside_classifier: 90_000,
    });
    expect(data.receipt.coverage).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          source: "intervals",
          host: "good",
          detail: expect.stringContaining("r6, r7"),
        }),
      ])
    );
  } finally {
    model.close();
  }
});

test("discloses minute resolution in a short window and preserves exact markers", async () => {
  const model = openModel(":memory:");
  const sources = fixture();
  try {
    await model.refresh(sources, span, new AbortController().signal);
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
    expect(data.issues.rows.find(({ key }) => key === "DEMO-2")?.marks).toEqual([
      { bucket: 0, kind: "comment" },
      { bucket: 0, kind: "compaction" },
    ]);
  } finally {
    model.close();
  }
});
