import { expect, test } from "bun:test";
import { sessionSkillsSchema } from "../../../shared/skills";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import { StoreResponseError } from "../../sources/store";
import type { CoverageRecord, Sources } from "../../sources/types";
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
  transcript: null,
};

const retainedCalls: StoreReader = async function* (sql, params, decode) {
  expect(sql).toBe(skillHistoryCallsQuery);
  expect(params).toEqual(target);
  yield decode({
    sessionId: "worker",
    callsObserved: "2",
    changed: 0,
    transcript: null,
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
    transcript: null,
    candidates: [],
    payload: JSON.stringify("<skills>\n- example: An example.\n- other: Another offer.\n</skills>"),
  });
};

const store: StoreReader = async function* (sql, params, decode, signal) {
  yield decode({ ...emptyEvidence, transcript: "present" });
  yield* retainedCalls(sql, params, decode, signal);
};

test("opening the worker loads only the selected session", async () => {
  const requested: string[] = [];
  const traced: StoreReader = async function* (sql, params, decode, signal) {
    if (sql === skillHistoryCallsQuery) {
      requested.push(String(params.session));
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

test("a transcript append preserves committed reads but leaves the count unknown", async () => {
  const appended: StoreReader = async function* (sql, params, decode, signal) {
    yield* store(sql, params, decode, signal);
    if (sql === skillHistoryCallsQuery) {
      yield decode({
        ...emptyEvidence,
        appended: 1,
      });
    }
  };
  const { sessions, transcriptIssue } = await readSessionSkills(
    appended,
    target,
    new AbortController().signal
  );
  expect(transcriptIssue?.source).toBe("skill transcript loading");
  expect(sessions[0]).toMatchObject({
    callsObserved: null,
    appended: true,
    reads: [{ state: "loaded" }],
  });
});

test("retained reads survive while a new transcript batch waits to commit", async () => {
  const storeWithLoadingBatch: StoreReader = async function* (sql, params, decode, signal) {
    yield decode({ ...emptyEvidence, transcript: "loading" });
    yield* retainedCalls(sql, params, decode, signal);
  };
  const { sessions, transcriptIssue } = await readSessionSkills(
    storeWithLoadingBatch,
    target,
    new AbortController().signal
  );
  expect(sessions[0]).toMatchObject({
    callsObserved: null,
    offered: null,
    reads: [{ name: "example", state: "loaded" }],
  });
  expect(transcriptIssue?.source).toBe("skill transcript loading");
});

test("the evidence uses the role supplied by Timeline selection", async () => {
  const noTree: StoreReader = async function* (sql, _params, decode) {
    if (sql === skillHistoryCallsQuery) {
      yield decode({ ...emptyEvidence, transcript: "present" });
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
    yield decode({ ...emptyEvidence, transcript: "present" });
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

const transcriptStates: Record<string, string> = {
  silent: "present",
  loading: "loading",
  "loading-empty": "loading",
  invalidated: "changed",
  reset: "changed",
  worker: "present",
  "visit-only": "present",
  "experiment-child": "present",
  "experiment-parent": "present",
  "only-loading-parent": "present",
};
const mapped = ["silent", "missing", "loading", "invalidated", "reset", "worker", "mapped-child"];
const issueChildren = [
  { sessionId: "mapped-child", role: "tester" },
  { sessionId: "unmapped-child", role: "reviewer" },
];
const transcriptPages: Record<
  string,
  { rows: { sessionId: string; role: string }[]; loading?: true }
> = {
  "experiment-parent": { rows: [{ sessionId: "experiment-child", role: "runner" }], loading: true },
  loading: { rows: [{ sessionId: "retained-child", role: "runner" }] },
  "only-loading-parent": { rows: [], loading: true },
};

const routeStore: StoreReader = async function* (sql, params, decode, signal) {
  const host = String(params.host);
  const session = String(params.session);
  const observedAt = Number(params.observedAt);
  const transcript = transcriptStates[session] ?? "absent";
  expect(host).toBe(target.host);
  expect(observedAt).toBe(target.observedAt);
  if (sql === workflowSkillSessionsQuery) {
    if (session === "visit-only") {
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
    if (transcript === "changed") {
      yield decode({ ...emptyEvidence, sessionId: session, changed: 1 });
    }
    yield decode({
      ...emptyEvidence,
      sessionId: session,
      transcript: transcript === "changed" ? "present" : transcript,
    });
  } else if (sql.includes("parent_session")) {
    const experimentPage = transcriptPages[session];
    const candidates = params.issue
      ? session === "missing"
        ? issueChildren
        : []
      : (experimentPage?.rows ?? []);
    const rows = params.child
      ? candidates.filter((row) => params.child === row.sessionId)
      : candidates;
    const offset = Number(params.offset);
    yield decode({
      sessionId: "",
      role: null,
      total: rows.length,
      transcript: params.issue ? null : transcript,
      loading: Number(
        !params.issue &&
          experimentPage?.loading === true &&
          (!params.child || (session === "experiment-parent" && params.child === "pending-child"))
      ),
    });
    for (const { sessionId, role } of rows.slice(offset, offset + Number(params.limit))) {
      yield decode({ sessionId, role, total: null, transcript: null, loading: 0 });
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

async function withSkillRoutes(
  run: (get: GetSkillRoute) => Promise<void>,
  transcriptCoverage?: CoverageRecord
) {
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
      for (const sessionId of [
        "experiment-parent",
        "missing",
        "invalidated",
        "loading",
        "loading-empty",
        "only-loading-parent",
      ]) {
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
      for (const sessionId of [
        ...mapped,
        "experiment-parent",
        "only-loading-parent",
        "loading-empty",
      ]) {
        yield { host: target.host, sessionId, from: start + 1, to: target.to };
      }
    },
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [
        transcriptCoverage ?? {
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
    for (const [session, source, period] of [
      ["missing", "skill transcript absent", undefined],
      ["loading", "skill transcript loading", "window"],
    ] as const) {
      const response = await get("skills", session, period ? { period } : undefined);
      expect(response.status).toBe(200);
      const body = await response.json();
      expect(body.sessions).toMatchObject([
        { callsObserved: null, reads: [], earlierReads: null, offered: null },
      ]);
      expect(body.receipt.coverage).toEqual(
        expect.arrayContaining([
          expect.objectContaining({ source: "transcripts", state: "complete" }),
          expect.objectContaining({
            source,
            host: target.host,
            state: "unknown",
            detail: expect.stringMatching(/\S/),
          }),
        ])
      );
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
              source: "skill transcript changed",
              state: "unknown",
              detail: expect.stringMatching(/\S/),
            }),
          ]),
        },
        sessions: [{ callsObserved: null, reads: [], offered: null }],
      });
    }
  });
});

test("the Skills response requires exactly one typed reason for an unknown count", async () => {
  await withSkillRoutes(async (get) => {
    const response = await get("skills", "missing");
    expect(response.status).toBe(200);
    const body = await response.json();
    expect(sessionSkillsSchema.safeParse(body).success).toBe(true);
    const coverage = body.receipt.coverage.filter(
      (row: { source: string }) => !row.source.startsWith("skill transcript")
    );
    const reason = {
      source: "skill transcript absent",
      host: target.host,
      through: null,
      state: "unknown",
      detail: "Fixture transcript evidence is unavailable.",
    };
    for (const reasons of [
      [],
      [{ ...reason, host: null }],
      [{ ...reason, detail: " " }],
      [reason, reason],
    ]) {
      const receipt = { ...body.receipt, coverage: [...coverage, ...reasons] };
      expect(sessionSkillsSchema.safeParse({ ...body, receipt }).success).toBe(false);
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
      receipt: {
        coverage: expect.arrayContaining([
          expect.objectContaining({ source: "skill subagents loading", state: "partial" }),
        ]),
      },
    });
    const child = await get("skill-subagents", "experiment-child", {
      ...experiment,
      parent: "experiment-parent",
    });
    expect(child.status).toBe(200);
    expect(await child.json()).toMatchObject({ subagents: [], total: 0, next: null });
    const loadingParent = await get("skill-subagents", "loading", experiment);
    expect(loadingParent.status).toBe(200);
    expect(await loadingParent.json()).toMatchObject({
      subagents: [{ sessionId: "retained-child", role: "runner" }],
      receipt: {
        coverage: expect.arrayContaining([
          expect.objectContaining({ source: "skill transcript loading", state: "partial" }),
        ]),
      },
      total: 1,
    });
    for (const [session, code] of [
      ["missing", "skill_transcript_absent"],
      ["invalidated", "skill_transcript_changed"],
      ["loading-empty", "skill_transcript_loading"],
      ["only-loading-parent", "skill_subagents_loading"],
    ] as const) {
      const response = await get("skill-subagents", session, experiment);
      expect(response.status).toBe(409);
      const { error } = await response.json();
      expect(error).toMatchObject({
        code,
        message: expect.stringMatching(/\S/),
      });
    }
  });
});

test("an empty issue-map page keeps the total of all its child rows", async () => {
  await withSkillRoutes(async (get) => {
    const response = await get("skill-subagents", "missing", { offset: "20" });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({ subagents: [], total: 2, next: null });
  });
});

test("both Skills routes distinguish a pending child of a verified experiment parent", async () => {
  await withSkillRoutes(async (get) => {
    for (const route of ["skills", "skill-subagents"]) {
      const response = await get(route, "pending-child", {
        experiment: "trial",
        parent: "experiment-parent",
      });
      expect(response.status).toBe(409);
      expect(await response.json()).toMatchObject({ error: { code: "skill_subagents_loading" } });
      const unrelated = await get(route, "pending-child", {
        experiment: "trial",
        parent: "missing",
      });
      expect(unrelated.status).toBe(404);
    }
  });
});

test.each([
  { name: "has a held load", completeThrough: undefined, status: 409 },
  { name: "has a known import boundary", completeThrough: target.to - 1, status: 200 },
] as const)(
  "experiment child coverage when the host $name",
  async ({ completeThrough, status }) => {
    const detail = "The fixture host has an in-flight load.";
    await withSkillRoutes(
      async (get) => {
        const response = await get("skill-subagents", "experiment-child", {
          experiment: "trial",
          parent: "experiment-parent",
        });
        expect(response.status).toBe(status);
        expect(await response.json()).toMatchObject(
          status === 409
            ? { error: { code: "skill_subagents_loading", message: detail } }
            : { subagents: [], total: 0, next: null }
        );
      },
      {
        source: "transcripts",
        host: target.host,
        through: target.to - 1,
        ...(completeThrough === undefined ? {} : { completeThrough }),
        state: "partial",
        detail: completeThrough === undefined ? detail : null,
      }
    );
  }
);
