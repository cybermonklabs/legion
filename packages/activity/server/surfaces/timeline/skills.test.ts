import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import { StoreResponseError } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { migrations, routes } from "./index";
import {
  readSessionSkills,
  skillCallsQuery,
  skillHistoryCallsQuery,
  skillPriorCallsQuery,
  workflowSkillSessionsQuery,
} from "./skills";

const start = Date.parse("2025-01-01T00:00:00Z");
const target = {
  host: "example-host",
  session: "worker",
  issue: "DEMO-1",
  from: start,
  to: start + 60_000,
  observedAt: start + 90_000,
};

const emptyEvidence = {
  sessionId: target.session,
  callsObserved: 0,
  changed: 0,
  payload: null,
  candidates: [],
  present: 0,
};

const retainedCalls: StoreReader = async function* (sql, params, decode) {
  expect(sql).toBe(skillHistoryCallsQuery);
  expect(params).toEqual(target);
  if (Array.isArray(params.sessions) && params.sessions.includes("child"))
    yield decode({
      sessionId: "child",
      callsObserved: "1",
      changed: 0,
      present: 0,
      payload: null,
      candidates: [
        [
          "child-call",
          start + 2,
          "exec_command",
          "cat skills/example/SKILL.md",
          null,
          null,
          null,
          true,
          null,
          null,
        ],
      ],
    });
  yield decode({
    sessionId: "worker",
    callsObserved: "2",
    changed: 0,
    present: 0,
    payload: null,
    candidates: [
      [
        "worker-call",
        start + 1,
        "read",
        '{"path":"skill://example"}',
        start + 2,
        false,
        null,
        false,
        start + 2,
        "output",
      ],
    ],
  });
  yield decode({
    sessionId: "worker",
    callsObserved: "0",
    changed: 0,
    present: 0,
    candidates: [],
    payload: JSON.stringify("<skills>\n- example: An example.\n- other: Another offer.\n</skills>"),
  });
};

const store: StoreReader = async function* (sql, params, decode, signal) {
  yield decode({ ...emptyEvidence, present: 1 });
  yield* retainedCalls(sql, params, decode, signal);
};

test("opening the worker loads one session even when subagent metadata exists", async () => {
  const requested: string[] = [];
  const traced: StoreReader = async function* (sql, params, decode, signal) {
    if (sql === skillHistoryCallsQuery) {
      requested.push(
        ...(Array.isArray(params.sessions) ? params.sessions.map(String) : [String(params.session)])
      );
    }
    yield* store(sql, params, decode, signal);
  };
  const result = await readSessionSkills(traced, target, new AbortController().signal);
  expect(requested).toEqual(["worker"]);
  expect(result.sessions.map(({ sessionId }) => sessionId)).toEqual(["worker"]);
});

test("keeps in-window results and earlier results separate for the selected session", async () => {
  const result = await readSessionSkills(
    store,
    { ...target, selectedRole: "implementer" },
    new AbortController().signal
  );
  expect(result).toEqual({
    sessions: [
      {
        sessionId: "worker",
        parentSession: null,
        role: null,
        workerRole: "implementer",
        depth: null,
        callsObserved: 2,
        offered: ["example", "other"],
        earlierReads: [],
        reads: [
          {
            id: "worker-call:0",
            at: "2025-01-01T00:00:00.001Z",
            name: "example",
            file: null,
            method: "skill-uri",
            state: "loaded",
            reason: null,
          },
        ],
      },
    ],
  });
});

test("a reset after the cutoff clears skill evidence for the selected session", async () => {
  const changedChild: StoreReader = async function* (sql, params, decode, signal) {
    yield* store(sql, params, decode, signal);
    if (sql === skillHistoryCallsQuery) {
      yield decode({
        ...emptyEvidence,
        changed: 1,
      });
    }
  };
  const { sessions } = await readSessionSkills(changedChild, target, new AbortController().signal);
  expect(sessions[0]).toMatchObject({
    callsObserved: null,
    reads: [],
    offered: null,
    earlierReads: null,
  });
});

test("a transcript append preserves committed reads and marks the coverage partial", async () => {
  const appended: StoreReader = async function* (sql, params, decode, signal) {
    yield* store(sql, params, decode, signal);
    if (sql === skillHistoryCallsQuery) {
      yield decode({
        ...emptyEvidence,
        appended: 1,
      });
    }
  };
  const { sessions } = await readSessionSkills(appended, target, new AbortController().signal);
  expect(sessions[0]).toMatchObject({
    callsObserved: 2,
    appended: true,
    reads: [{ state: "loaded" }],
  });
});

test("retained reads survive when the session transcript cannot be seen at the cutoff", async () => {
  const { sessions, transcriptIssue } = await readSessionSkills(
    retainedCalls,
    target,
    new AbortController().signal
  );
  expect(sessions[0]).toMatchObject({
    callsObserved: null,
    offered: null,
    reads: [{ name: "example", state: "loaded" }],
  });
  expect(transcriptIssue).toMatch(/no retained transcript/i);
});

test("the evidence uses the role supplied by Timeline selection", async () => {
  const noTree: StoreReader = async function* (sql, _params, decode) {
    if (sql === skillHistoryCallsQuery) {
      yield decode({ ...emptyEvidence, present: 1 });
      yield decode({
        ...emptyEvidence,
        callsObserved: 1,
      });
    }
  };
  const selection = { ...target, selectedRole: "tester" };
  const result = await readSessionSkills(noTree, selection, new AbortController().signal);
  expect(result.sessions[0]).toMatchObject({ sessionId: "worker", workerRole: "tester" });
});

test("ClickHouse timeout leaves a specific recoverable error for the tab", async () => {
  const timeout: StoreReader = () => {
    throw new StoreResponseError(408, 159);
  };
  await expect(
    readSessionSkills(timeout, target, new AbortController().signal)
  ).rejects.toMatchObject({
    status: 503,
    code: "skills_timeout",
  });
});

test("a tool result after the window end cannot prove a load inside it", async () => {
  const late: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ ...emptyEvidence, present: 1 });
    yield decode({
      ...emptyEvidence,
      callsObserved: 1,
      candidates: [
        [
          "late",
          start + 1,
          "read",
          '{"path":"skill://late"}',
          target.to + 1,
          false,
          null,
          false,
          target.to + 1,
          "output",
        ],
      ],
    });
  };
  const result = await readSessionSkills(late, target, new AbortController().signal);
  expect(result.sessions[0]?.reads[0]).toMatchObject({
    name: "late",
    state: "unknown",
    reason: "completion-missing",
  });
});

const transcriptBatches = [
  { host: target.host, session: "silent", batch: 1 },
  { host: target.host, session: "pending", batch: 2 },
  { host: target.host, session: "loading", batch: 3 },
  { host: "other-host", session: "missing", batch: 1 },
  { host: target.host, session: "invalidated", batch: 1 },
  { host: target.host, session: "reset", batch: 1 },
  { host: target.host, session: "worker", batch: 1 },
  { host: target.host, session: "visit-only", batch: 1 },
  { host: target.host, session: "experiment-child", batch: 1 },
  { host: target.host, session: "experiment-parent", batch: 1 },
];
const loads = new Map([
  [1, start + 80_000],
  [2, target.observedAt],
]);
const mapped = [
  "silent",
  "missing",
  "pending",
  "loading",
  "invalidated",
  "reset",
  "worker",
  "mapped-child",
];
const issueChildren = [
  { parent: "missing", sessionId: "mapped-child", role: "tester" },
  { parent: "missing", sessionId: "unmapped-child", role: "reviewer" },
];

function storeChanged(session: string, observedAt: number) {
  return (
    (session === "invalidated" && observedAt <= target.observedAt) ||
    (session === "reset" && !loads.has(3))
  );
}

function storeHasTranscript(host: string, session: string, observedAt: number) {
  return transcriptBatches.some(
    (row) =>
      row.host === host &&
      row.session === session &&
      (loads.get(row.batch) ?? Infinity) < observedAt
  );
}

const routeStore: StoreReader = async function* (sql, params, decode, signal) {
  const host = String(params.host);
  const session = String(params.session);
  const observedAt = Number(params.observedAt);
  expect(host).toBe(target.host);
  expect(observedAt).toBe(target.observedAt);
  if (sql === workflowSkillSessionsQuery) {
    if (session === "visit-only" && storeHasTranscript(host, session, observedAt)) {
      yield decode({ host, sessionId: session, role: "reviewer" });
    }
  } else if (
    sql === skillHistoryCallsQuery ||
    sql === skillCallsQuery ||
    sql === skillPriorCallsQuery
  ) {
    if (session === "worker") {
      yield* retainedCalls(sql, params, decode, signal);
    }
    if (storeChanged(session, observedAt)) {
      yield decode({ ...emptyEvidence, sessionId: session, changed: 1 });
    }
    if (
      sql.includes("FROM transcripts.sessions") &&
      storeHasTranscript(host, session, observedAt)
    ) {
      yield decode({ ...emptyEvidence, sessionId: session, present: 1 });
    }
  } else if (sql.includes("events.session_invalidations")) {
    yield decode({
      present: Number(storeHasTranscript(host, session, observedAt)),
      changed: Number(storeChanged(session, observedAt)),
    });
  } else if (sql.includes("parent_session")) {
    const children = params.issue
      ? issueChildren
      : [{ parent: "experiment-parent", sessionId: "experiment-child", role: "runner" }];
    const rows = children.filter(
      (row) => row.parent === session && (!params.child || params.child === row.sessionId)
    );
    const offset = Number(params.offset);
    for (const { sessionId, role } of rows.slice(offset, offset + Number(params.limit))) {
      yield decode({ sessionId, role, total: rows.length });
    }
  } else {
    throw new Error("Unrecognized Skills store read");
  }
};

type GetSkillRoute = (
  path: string,
  session: string,
  params?: Record<string, string>
) => Promise<Response>;

async function withSkillRoutes(run: (get: GetSkillRoute) => Promise<void>) {
  const sources: Sources = {
    async *issues() {
      yield { key: target.issue, project: "DEMO", title: "Example", status: "open", ancestors: [] };
    },
    async *memberships() {
      for (const sessionId of mapped) {
        yield {
          issueKey: target.issue,
          host: target.host,
          sessionId,
          title: null,
          role: sessionId === "mapped-child" ? "tester" : "worker",
          startedAt: start + 1,
          endedAt: target.to,
          evidence: ["title"],
        };
      }
    },
    experimentHosts: { modern: target.host, legacy: null },
    async *experiments() {
      for (const sessionId of ["experiment-parent", "missing", "invalidated"]) {
        yield {
          experimentId: "trial",
          host: target.host,
          sessionId,
          title: null,
          role: "runner",
          startedAt: start + 1,
          endedAt: target.to,
          evidence: "experiment_path",
        };
      }
    },
    async *activity() {},
    async *transcriptSpans() {
      for (const sessionId of [...mapped, "experiment-parent"]) {
        yield { host: target.host, sessionId, from: start + 1, to: target.to };
      }
    },
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [
        {
          source: "transcripts",
          host: target.host,
          through: target.to,
          state: "complete",
          detail: null,
        },
      ];
    },
    async transcript() {
      return [];
    },
  };
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(sources, target, new AbortController().signal);
    const handle = createHandler(routes({ model, sources, store: routeStore }));
    await run((path, session, params = {}) => {
      const scope: Record<string, string> = params.experiment
        ? { experimentId: params.experiment }
        : { project: "DEMO", issue: target.issue };
      const query = new URLSearchParams({
        from: new Date(target.from).toISOString(),
        to: new Date(target.to).toISOString(),
        generation: id,
        host: target.host,
        session,
        ...scope,
        ...params,
      });
      return handle(
        new Request(`http://activity.test/api/timeline/${path}?${query}`, {
          headers: { "Tailscale-User-Login": "fixture@example.com" },
        })
      );
    });
  } finally {
    model.close();
  }
}

test("Skills distinguishes a committed transcript with no calls from an unavailable transcript", async () => {
  await withSkillRoutes(async (get) => {
    const silent = await get("skills", "silent");
    expect(silent.status).toBe(200);
    expect(await silent.json()).toMatchObject({
      sessions: [{ callsObserved: 0, reads: [], earlierReads: [], offered: null }],
    });
    for (const session of ["missing", "pending", "loading"]) {
      for (const period of [undefined, "window", "before"]) {
        const response = await get("skills", session, period ? { period } : undefined);
        expect(response.status).toBe(200);
        const body = await response.json();
        expect(body.sessions).toMatchObject([
          { callsObserved: null, reads: [], earlierReads: null, offered: null },
        ]);
        expect(body).toMatchObject({
          receipt: {
            coverage: expect.arrayContaining([
              expect.objectContaining({ source: "transcripts", state: "complete" }),
              expect.objectContaining({
                source: "skill transcript",
                host: target.host,
                state: "unknown",
                detail: expect.stringMatching(/\S/),
              }),
            ]),
          },
        });
      }
    }
  });
});

test("Skills gives reset and invalidation evidence a reason distinct from a missing transcript", async () => {
  await withSkillRoutes(async (get) => {
    for (const session of ["reset", "invalidated"]) {
      const response = await get("skills", session);
      expect(response.status).toBe(200);
      expect(await response.json()).toMatchObject({
        receipt: {
          coverage: expect.arrayContaining([
            expect.objectContaining({
              source: "skill transcript",
              state: "unknown",
              detail: expect.stringMatching(/\b(?:reset|invalidat\w*)\b/i),
            }),
          ]),
        },
        sessions: [{ callsObserved: null, reads: [], offered: null }],
      });
    }
  });
});

test("Skills keeps the selected session's evidence independent of parent and workflow membership", async () => {
  await withSkillRoutes(async (get) => {
    const loaded = await get("skills", "worker");
    expect(loaded.status).toBe(200);
    expect(await loaded.json()).toMatchObject({
      sessions: [{ callsObserved: 2, reads: [{ name: "example", state: "loaded" }] }],
    });
    for (const [session, workerRole] of [
      ["mapped-child", "tester"],
      ["unmapped-child", "reviewer"],
    ] as const) {
      const response = await get("skills", session, { parent: "missing" });
      expect(response.status).toBe(200);
      expect(await response.json()).toMatchObject({
        sessions: [{ sessionId: session, workerRole, callsObserved: null }],
      });
    }
    const visit = await get("skills", "visit-only");
    expect(visit.status).toBe(200);
    expect(await visit.json()).toMatchObject({
      sessions: [{ sessionId: "visit-only", workerRole: "reviewer", callsObserved: 0 }],
    });
    const wrong = await get("skills", "unmapped-child", { parent: "silent" });
    expect(wrong.status).toBe(404);
    expect(await wrong.json()).toMatchObject({ error: { code: "session_not_in_scope" } });
  });
});

test("Skill subagent pagination distinguishes issue links, a known empty transcript page and unknown transcript metadata", async () => {
  await withSkillRoutes(async (get) => {
    const linked = await get("skill-subagents", "missing");
    expect(linked.status).toBe(200);
    expect(await linked.json()).toMatchObject({
      subagents: [
        { sessionId: "mapped-child", role: "tester" },
        { sessionId: "unmapped-child", role: "reviewer" },
      ],
      total: 2,
      next: null,
    });
    const experiment = { experiment: "trial" };
    const parent = await get("skill-subagents", "experiment-parent", experiment);
    expect(parent.status).toBe(200);
    expect(await parent.json()).toMatchObject({
      subagents: [{ sessionId: "experiment-child", role: "runner" }],
      total: 1,
      next: null,
    });
    const child = await get("skill-subagents", "experiment-child", {
      ...experiment,
      parent: "experiment-parent",
    });
    expect(child.status).toBe(200);
    expect(await child.json()).toMatchObject({ subagents: [], total: 0, next: null });
    for (const [session, reason] of [
      ["missing", /transcript/i],
      ["invalidated", /\b(?:reset|invalidat\w*)\b/i],
    ] as const) {
      const response = await get("skill-subagents", session, experiment);
      expect(response.status).toBe(409);
      expect(await response.json()).toMatchObject({
        error: { code: "skill_subagents_unknown", message: expect.stringMatching(reason) },
      });
    }
  });
});
