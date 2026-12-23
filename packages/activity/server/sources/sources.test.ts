import { expect, test } from "bun:test";

import { createSources, TranscriptObservationError } from "./index";
import { queries } from "./queries";
import type { Sources } from "./types";

const cut = { from: 1_900_000_000_000, to: 1_900_000_060_000, previous: null };
const host = "fixture-host";
const sessionId = "fixture-session";

async function collect<T>(rows: AsyncIterable<T>) {
  const out: T[] = [];
  for await (const row of rows) out.push(row);
  return out;
}

async function fixture(
  run: (source: Sources, requests: FormData[]) => Promise<void>,
  issues: unknown[] = [],
  revisions: unknown[] = []
) {
  const requests: FormData[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      requests.push(form);
      const sql = String(form.get("query"));
      if (sql.replaceAll("\r\n", "\n") === queries.issues)
        return new Response(issues.map((row) => JSON.stringify(row)).join("\n"));
      if (sql.replaceAll("\r\n", "\n") === queries.intervalRevisions)
        return new Response(revisions.map((row) => JSON.stringify(row)).join("\n"));
      if (sql.replaceAll("\r\n", "\n") === queries.intervals)
        return Response.json({
          host,
          sessionId,
          from: cut.from,
          to: cut.to,
          state: "model",
          classifier: "fixture",
          revision: "19000000000000001",
        });
      const rows = sql.includes("events.session_intervals_lag")
        ? [
            {
              host,
              loaded: cut.to - 1,
              classified: cut.to,
              heldSince: null,
              pending: "0",
              refused: "0",
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "2",
            },
            {
              host: "fixture-no-coverage",
              loaded: null,
              classified: null,
              heldSince: null,
              pending: "0",
              refused: "0",
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "0",
            },
            {
              host: "fixture-lagging",
              loaded: cut.to,
              classified: cut.to,
              heldSince: null,
              pending: "2",
              refused: "0",
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "3",
            },
            {
              host: "fixture-held",
              loaded: cut.to,
              classified: cut.to,
              heldSince: cut.to - 1,
              pending: "0",
              refused: "0",
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "0",
            },
          ]
        : sql.includes("transcripts.messages") && form.has("param_session")
          ? form.get("param_session") === "changed"
            ? [{ at: 0, id: "", kind: "source.snapshot_changed", text: "" }]
            : [{ at: cut.from, id: "message-4", kind: "assistant", text: "Synthetic reply." }]
          : sql.includes("events.issue_sessions")
            ? [
                {
                  issueKey: "DEMO-1",
                  host,
                  sessionId,
                  title: null,
                  role: "implementer",
                  startedAt: cut.from,
                  endedAt: null,
                  evidence: ["title", "folder", "parent", "claim"],
                },
              ]
            : null;
      return rows === null
        ? new Response("Unexpected query", { status: 400 })
        : new Response(`${rows.map((row) => JSON.stringify(row)).join("\n")}\n`);
    },
  });
  try {
    await run(createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href }), requests);
  } finally {
    await server.stop(true);
  }
}

test("distinguishes no snapshot from known empty ancestors", async () => {
  await fixture(
    async (source) => {
      expect(await collect(source.issues(cut, new AbortController().signal))).toEqual([
        { key: "DEMO-1", project: "DEMO", title: "Root", status: "todo", ancestors: [] },
        { key: "FARM-DEMO-9", project: "FARM-DEMO", title: null, status: null, ancestors: null },
      ]);
    },
    [
      {
        key: "DEMO-1",
        project: "DEMO",
        title: "Root",
        status: "todo",
        ancestors: [],
        hasSnapshot: true,
      },
      {
        key: "FARM-DEMO-9",
        project: null,
        title: null,
        status: null,
        ancestors: [],
        hasSnapshot: false,
      },
    ]
  );
});

test("rejects malformed projects reported by a public event", async () => {
  await fixture(
    async (source) => {
      await expect(collect(source.issues(cut, new AbortController().signal))).rejects.toThrow(
        "The activity store returned an invalid issue row."
      );
    },
    [
      {
        key: "DEMO-1",
        project: "bad project",
        title: null,
        status: null,
        ancestors: [],
        hasSnapshot: false,
      },
    ]
  );
});

test("reads the canonical membership identity and preserves each evidence kind", async () => {
  await fixture(async (source) => {
    expect(await collect(source.memberships(cut, new AbortController().signal))).toEqual([
      {
        issueKey: "DEMO-1",
        host,
        sessionId,
        title: null,
        role: "implementer",
        startedAt: cut.from,
        endedAt: null,
        evidence: ["title", "folder", "parent", "claim"],
      },
    ]);
  });
});

test("binds transcript scope and a tie-breaking cursor as typed parameters", async () => {
  await fixture(async (source, requests) => {
    const requestHost = "fixture'host";
    const rows = await source.transcript(
      requestHost,
      sessionId,
      cut.from,
      cut.to,
      { at: cut.from, id: "message-3" },
      5,
      new AbortController().signal,
      cut.to + 100
    );
    expect(rows).toEqual([
      { at: cut.from, id: "message-4", kind: "assistant", text: "Synthetic reply." },
    ]);
    const [form] = requests;
    if (!form) throw new Error("The transcript reader issued no request.");
    const sql = String(form.get("query"));
    expect(sql).toContain("{host:String}");
    expect(sql).toContain("{session:String}");
    expect(sql).toContain("{afterId:String}");
    expect(sql).not.toContain(requestHost);
    expect(form.get("param_host")).toBe("fixture\\'host");
    expect(form.get("param_afterId")).toBe("message-3");
    expect(form.get("param_limit")).toBe("5");
    expect(form.get("param_observedAt")).toBe(String(cut.to + 100));
  });
});

test("an abort after a yielded row prevents iteration from continuing", async () => {
  await fixture(async (source) => {
    const controller = new AbortController();
    const items = source.memberships(cut, controller.signal)[Symbol.asyncIterator]();
    expect((await items.next()).done).toBe(false);
    const reason = new Error("cancel fixture");
    controller.abort(reason);
    await expect(items.next()).rejects.toBe(reason);
  });
});

test("a changed transcript cannot return an empty page under the old observation", async () => {
  await fixture(async (source) => {
    await expect(
      source.transcript(
        host,
        "changed",
        cut.from,
        cut.to,
        null,
        1,
        new AbortController().signal,
        cut.to
      )
    ).rejects.toBeInstanceOf(TranscriptObservationError);
  });
});

test("a committed transcript load certifies its clean frontier even before the selected end", async () => {
  await fixture(async (source) => {
    const rows = (await source.coverage(cut, new AbortController().signal)).filter(
      (row) => row.source === "transcripts"
    );
    expect(
      rows.map(({ host, state, completeThrough }) => ({ host, state, completeThrough }))
    ).toEqual([
      { host, state: "partial", completeThrough: cut.to - 1 },
      { host: "fixture-no-coverage", state: "unknown", completeThrough: undefined },
      { host: "fixture-lagging", state: "complete", completeThrough: cut.to },
      { host: "fixture-held", state: "partial", completeThrough: undefined },
    ]);
  });
});

test("only a clean interval frontier can certify a historical selection", async () => {
  await fixture(async (source) => {
    const rows = (await source.coverage(cut, new AbortController().signal)).filter(
      (row) => row.source === "intervals"
    );
    expect(
      rows.map(({ host, state, completeThrough }) => ({ host, state, completeThrough }))
    ).toEqual([
      { host, state: "partial", completeThrough: cut.to - 1 },
      { host: "fixture-no-coverage", state: "unknown", completeThrough: undefined },
      { host: "fixture-lagging", state: "partial", completeThrough: undefined },
      { host: "fixture-held", state: "partial", completeThrough: undefined },
    ]);
  });
});

test("keeps per-session certification distinct from host lag", async () => {
  const lagging = "fixture-lagging";
  await fixture(
    async (source, requests) => {
      const signal = new AbortController().signal;
      const coverage = await source.coverage(cut, signal);
      expect(
        coverage.find((row) => row.source === "intervals" && row.host === lagging)?.state
      ).toBe("partial");
      const revisions = source.intervalRevisions;
      if (!revisions) throw new Error("The source does not report interval revisions.");
      const observedAt = cut.to + 100;
      expect(await collect(revisions({ ...cut, observedAt }, signal))).toEqual([
        { host: lagging, sessionId: "current", revision: "10", certified: true },
        { host: lagging, sessionId: "stale-load", revision: "11", certified: false },
        { host: lagging, sessionId: "stale-epoch", revision: "12", certified: false },
      ]);
      expect(requests.at(-1)?.get("param_observedAt")).toBe(String(observedAt));
    },
    [],
    [
      { host: lagging, sessionId: "current", revision: "10", certified: 1 },
      { host: lagging, sessionId: "stale-load", revision: "11", certified: 0 },
      { host: lagging, sessionId: "stale-epoch", revision: "12", certified: 0 },
    ]
  );
});

test("refuses an interval revision without a certification decision", async () => {
  await fixture(
    async (source) => {
      const revisions = source.intervalRevisions;
      if (!revisions) throw new Error("The source does not report interval revisions.");
      await expect(collect(revisions(cut, new AbortController().signal))).rejects.toThrow(
        "The activity store returned an invalid interval revision row."
      );
    },
    [],
    [{ host, sessionId, revision: "10" }]
  );
});

test("raw interval rows carry the exact classifier revision used to read them", async () => {
  await fixture(async (source) => {
    const rows = await collect(
      source.intervals({ ...cut, sessions: [{ host, sessionId }] }, new AbortController().signal)
    );
    expect(rows).toEqual([
      {
        host,
        sessionId,
        from: cut.from,
        to: cut.to,
        state: "model",
        classifier: "fixture",
        revision: "19000000000000001",
      },
    ]);
  });
});

test("a non-host source receipt reports the observation without claiming complete data", async () => {
  await fixture(async (source) => {
    const observedAt = cut.to + 100;
    const rows = (
      await source.coverage({ ...cut, observedAt }, new AbortController().signal)
    ).filter((row) => row.host === null && row.source !== "issue links");
    expect(rows.map((row) => row.source)).toEqual([
      "dispatch",
      "memberships",
      "stage_visits",
      "pull_requests",
    ]);
    for (const row of rows) {
      expect(row.state).toBe("unknown");
      expect(row.through).toBeNull();
      expect(row.detail).toContain(new Date(observedAt).toISOString());
    }
  });
});

test("issue link coverage reports rejected memberships without certifying claims", async () => {
  await fixture(async (source) => {
    const rows = await source.coverage(cut, new AbortController().signal);
    expect(rows.find((row) => row.source === "issue links")).toMatchObject({
      host: null,
      through: null,
      state: "unknown",
      detail:
        "Rejected membership rows with invalid issue keys: 5. The store does not link sessions from claims or inherit links from claimed parents (Dispatch INFRA-979, row 32).",
    });
  });
});

test("an empty replacement set does not open heavy reads", async () => {
  await fixture(async (source, requests) => {
    const emptyCut = { ...cut, sessions: [] };
    const signal = new AbortController().signal;
    expect(await collect(source.activity(emptyCut, signal))).toEqual([]);
    expect(await collect(source.intervals(emptyCut, signal))).toEqual([]);
    expect(requests).toHaveLength(0);
  });
});

test("a lone signal aborts an outstanding store request", async () => {
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch() {
      entered.resolve();
      await release.promise;
      return new Response("");
    },
  });
  const controller = new AbortController();
  try {
    const source = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
    const read = collect(source.issues(cut, controller.signal));
    await entered.promise;
    const reason = new Error("abort active request");
    controller.abort(reason);
    await expect(read).rejects.toBe(reason);
  } finally {
    release.resolve();
    await server.stop(true);
  }
});
