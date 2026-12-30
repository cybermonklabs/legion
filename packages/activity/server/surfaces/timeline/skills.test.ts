import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import type { Coverage } from "../../../shared/contract";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import {
  sessionSkillsSchema,
  skillSubagentsSchema,
  unmatchedSkillOffers,
} from "../../../shared/skills";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import { createSources } from "../../sources";
import { ReplicaCutError } from "../../sources/replica";
import { createReader, type StoreReader, StoreResponseError } from "../../sources/store";
import { replicaStatusRows, storeAnswer } from "../../sources/store.fixture";
import type { CoverageRecord, Sources } from "../../sources/types";
import { migrations, routes } from "./index";
import {
  readSessionSkills,
  skillCallsQuery,
  skillHistoryCallsQuery,
  skillPriorCallsQuery,
  withSkillReplica,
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
        '{"path":"/guides/example/SKILL.md"}',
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
            file: "/guides/example/SKILL.md",
            method: "file-path",
            state: "loaded",
            reason: null,
          },
        ],
      },
    ],
  });
});

test("proof-backed reads with a success flag and no matched result stay unknown", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ ...emptyEvidence, transcript: "present" });
    yield decode({
      ...emptyEvidence,
      callsObserved: 1,
      candidates: [
        [
          "missing-result",
          start + 1,
          "read",
          '{"path":"skill://example"}',
          start + 2,
          false,
          null,
          false,
          null,
          null,
        ],
      ],
    });
  };
  const { sessions } = await readSessionSkills(rows, target, new AbortController().signal);
  expect(sessions[0]?.reads).toEqual([
    {
      id: "missing-result:0",
      at: "2025-01-01T00:00:00.001Z",
      name: "example",
      file: null,
      method: "skill-uri",
      state: "unknown",
      reason: "result-missing",
    },
  ]);
});

test("a complete native URI result without provenance stays Unknown", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ ...emptyEvidence, transcript: "present" });
    yield decode({
      ...emptyEvidence,
      callsObserved: 1,
      candidates: [
        [
          "standalone",
          start + 1,
          "read",
          '{"path":"skill://garden-tools/example/SKILL.md"}',
          start + 2,
          false,
          null,
          false,
          start + 2,
          "output",
        ],
      ],
    });
  };
  const { sessions } = await readSessionSkills(rows, target, new AbortController().signal);
  expect(sessions[0]?.reads).toEqual([
    {
      id: "standalone:0",
      at: "2025-01-01T00:00:00.001Z",
      name: "garden-tools/example",
      file: null,
      method: "skill-uri",
      state: "unknown",
      reason: "reader-not-supported",
    },
  ]);
});

test("keeps unproven qualified reads and excludes a deeper offered path", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ ...emptyEvidence, transcript: "present" });
    yield decode({
      ...emptyEvidence,
      callsObserved: 3,
      candidates: [
        [
          "loaded",
          start + 1,
          "read",
          '{"path":"/guides/watering/SKILL.md"}',
          start + 2,
          false,
          null,
          false,
          start + 2,
          "output",
        ],
        [
          "unfinished",
          start + 3,
          "read",
          '{"path":"skill://garden-tools/sample"}',
          null,
          null,
          null,
          false,
          null,
          null,
        ],
        [
          "wrong-namespace",
          start + 4,
          "read",
          '{"path":"skill://tool-shed/prune"}',
          start + 5,
          false,
          null,
          false,
          start + 5,
          "output",
        ],
        [
          "earlier",
          start - 3,
          "Read",
          '{"file_path":"skill://garden-tools/plans/layout/SKILL.md:raw"}',
          start - 2,
          false,
          null,
          false,
          start - 2,
          "output",
        ],
      ],
    });
    yield decode({
      ...emptyEvidence,
      payload: JSON.stringify(
        "<skills>\n- garden-tools/sample: Sample.\n- garden-tools/prune: Prune.\n</skills>"
      ),
    });
    yield decode({
      ...emptyEvidence,
      payload: JSON.stringify("<skills>\n- garden-tools/plans/layout: Layout.\n</skills>"),
    });
  };
  const {
    sessions: [session],
  } = await readSessionSkills(rows, target, new AbortController().signal);
  expect(session.reads.map(({ id, name, state, reason }) => [id, name, state, reason])).toEqual([
    ["loaded:0", "watering", "loaded", null],
    ["unfinished:0", "garden-tools/sample", "unknown", "completion-missing"],
    ["wrong-namespace:0", "tool-shed/prune", "unknown", "reader-not-supported"],
  ]);
  expect(session.earlierReads).toEqual([]);
  expect(
    unmatchedSkillOffers(session.offered ?? [], [...session.reads, ...(session.earlierReads ?? [])])
  ).toEqual([
    { name: "garden-tools/plans/layout", state: "not_observed" },
    { name: "garden-tools/prune", state: "not_observed" },
  ]);
});

test("a verified list preserves distinct namespaces and keeps offers Unknown", async () => {
  const verifiedPaths = [
    "skill://garden-tools/soil/SKILL.md",
    "skill://pi-envoy/soil",
    "skill://tool-shed/prune",
    "skill://watering",
    "notes/guide skill://garden-tools/hidden draft.md",
  ];
  const listHash = createHash("sha256")
    .update(`5 paths: ${verifiedPaths.join(", ")}`)
    .digest("hex")
    .toUpperCase();
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ ...emptyEvidence, transcript: "present" });
    yield decode({
      ...emptyEvidence,
      callsObserved: 2,
      candidates: [
        [
          "verified",
          start + 1,
          "read",
          JSON.stringify({ path: verifiedPaths.join("; ") }),
          start + 2,
          false,
          null,
          false,
          start + 2,
          "output",
          listHash,
        ],
        [
          "suspected",
          start + 3,
          "read",
          '{"path":"skill://garden-tools/seeds:1-2,5-6, skill://tool-shed/seeds"}',
          start + 4,
          true,
          null,
          false,
          start + 4,
          "file-error",
        ],
      ],
    });
    yield decode({
      ...emptyEvidence,
      payload: JSON.stringify(
        "<skills>\n- garden-tools/soil: Soil.\n- garden-tools/seeds: Seeds.\n- garden-tools/prune: Prune.\n- garden-tools/hidden: Hidden.\n</skills>"
      ),
    });
  };
  const {
    sessions: [session],
  } = await readSessionSkills(rows, target, new AbortController().signal);
  expect(session.reads.map(({ id, name, state, reason }) => [id, name, state, reason])).toEqual([
    ["verified:0", "garden-tools/soil", "unknown", "bundle-result-unattributed"],
    ["verified:1", "pi-envoy/soil", "unknown", "bundle-result-unattributed"],
    ["verified:2", "tool-shed/prune", "unknown", "bundle-result-unattributed"],
    ["verified:3", "watering", "unknown", "bundle-result-unattributed"],
    ["suspected:0", "garden-tools/seeds", "unknown", "bundle-result-unattributed"],
    ["suspected:1", "tool-shed/seeds", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(session.offered ?? [], session.reads)).toEqual([
    { name: "garden-tools/hidden", state: "unknown" },
    { name: "garden-tools/prune", state: "unknown" },
  ]);
});

test("keeps inferred list operands in order without evidence for any member", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ ...emptyEvidence, transcript: "present" });
    yield decode({
      ...emptyEvidence,
      callsObserved: 3,
      candidates: [
        [
          "loaded",
          start + 1,
          "read",
          '{"path":"/guides/watering/SKILL.md"}',
          start + 2,
          false,
          null,
          false,
          start + 2,
          "output",
        ],
        [
          "mixed",
          start + 3,
          "read",
          '{"path":"skill://garden-tools/seeds; notes/a/SKILL.md /tmp/b/SKILL.md"}',
          start + 4,
          false,
          null,
          false,
          start + 4,
          "output",
        ],
        [
          "repeated",
          start + 5,
          "read",
          '{"path":"skill://garden-tools/seeds; skill://tool-shed/roses; notes/a/SKILL.md /tmp/b/SKILL.md skill://garden-tools/seeds"}',
          start + 6,
          false,
          null,
          false,
          start + 6,
          "output",
        ],
      ],
    });
    yield decode({
      ...emptyEvidence,
      payload: JSON.stringify(
        "<skills>\n- garden-tools/seeds: Seeds.\n- garden-tools/roses: Roses.\n</skills>"
      ),
    });
  };
  const {
    sessions: [session],
  } = await readSessionSkills(rows, target, new AbortController().signal);
  expect(session.reads).toContainEqual({
    id: "mixed:0",
    at: "2025-01-01T00:00:00.003Z",
    name: "garden-tools/seeds",
    method: "skill-uri",
    file: null,
    state: "unknown",
    reason: "bundle-result-unattributed",
  });
  expect(session.reads.map(({ id, name, state, reason }) => [id, name, state, reason])).toEqual([
    ["loaded:0", "watering", "loaded", null],
    ["mixed:0", "garden-tools/seeds", "unknown", "bundle-result-unattributed"],
    ["mixed:1", "a", "unknown", "bundle-result-unattributed"],
    ["mixed:2", "b", "unknown", "bundle-result-unattributed"],
    ["repeated:0", "garden-tools/seeds", "unknown", "bundle-result-unattributed"],
    ["repeated:1", "tool-shed/roses", "unknown", "bundle-result-unattributed"],
    ["repeated:2", "a", "unknown", "bundle-result-unattributed"],
    ["repeated:3", "b", "unknown", "bundle-result-unattributed"],
    ["repeated:4", "garden-tools/seeds", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(session.offered ?? [], session.reads)).toEqual([
    { name: "garden-tools/roses", state: "not_observed" },
  ]);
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
          start + 2,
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

test.each([
  ["all", "transcripts.system_prompts", "healthy", "ready"],
  ["all", "transcripts.system_prompts", "hidden", "unknown"],
  ["all", "transcripts.resets", "ambiguous", "unknown"],
  ["window", "transcripts.system_prompts", "queued", "held"],
  ["before", "transcripts.system_prompts", "queued", "ready"],
  ["before", "transcripts.resets", "queued", "held"],
  ["before", "transcripts.tool_calls", "queued after read", "held"],
  ["before", "events.session_invalidations", "hidden", "unknown"],
] as const)("Skill evidence %s with %s %s is %s", async (period, source, fault, outcome) => {
  const statements: string[] = [];
  let evidenceRead = false;
  const incoming = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query"));
      statements.push(sql);
      const isStatus = sql.includes("FROM system.replicas");
      const rows = isStatus
        ? replicaStatusRows(
            sql,
            (table): Record<string, string | number> | null => {
              if (table !== source) return {};
              if (fault === "hidden") return null;
              if (fault === "ambiguous") return { log_pointer: 0, log_max_index: 0 };
              const queued = fault === "queued" || (fault === "queued after read" && evidenceRead);
              return { queue_size: queued ? 1 : 0 };
            },
            ["transcripts.system_prompts"]
          )
        : [
            { ...emptyEvidence, transcript: "present" },
            {
              ...emptyEvidence,
              payload: period === "before" ? null : '"<skills>\\n- example: An offer.\\n</skills>"',
            },
          ];
      if (!isStatus) evidenceRead = true;
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
        headers: { "X-ClickHouse-Server-Display-Name": "skills-replica" },
      });
    },
  });
  try {
    const read = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: incoming.url.href });
    const signal = new AbortController().signal;
    const coverage: Coverage[] = [];
    const result = withSkillReplica(read, signal, coverage, period !== "before", () =>
      readSessionSkills(read, target, signal, period)
    );
    if (outcome === "held") {
      await expect(result).rejects.toMatchObject({
        status: 503,
        code: "skills_replica_held",
        message: expect.stringContaining(`replication is behind for ${source}`),
      });
      expect(evidenceRead).toBe(fault === "queued after read");
    } else {
      const evidence = await result;
      expect(evidence.sessions[0]?.offered).toEqual(period === "before" ? null : ["example"]);
      expect(coverage).toEqual(
        outcome === "unknown"
          ? [
              {
                source,
                host: null,
                through: null,
                state: "unknown",
                detail: "Replica status unavailable. Results may be incomplete.",
              },
            ]
          : []
      );
      expect(statements.map((sql) => sql.includes("FROM system.replicas"))).toEqual([
        true,
        true,
        false,
        true,
        true,
      ]);
    }
    if (period === "before") {
      expect(statements.every((sql) => !sql.includes("system_prompts"))).toBe(true);
    }
  } finally {
    await incoming.stop(true);
  }
});

const transcriptStates: Record<string, string> = {
  silent: "present",
  loading: "loading",
  "loading-empty": "loading",
  invalidated: "changed",
  reset: "changed",
  worker: "present",
  "visit-only": "present",
  "visit-child": "present",
  "visit-held": "present",
  "experiment-child": "present",
  "experiment-parent": "present",
  "only-loading-parent": "present",
  "undated-call": "present",
  "quiet-experiment": "present",
  "tree-root": "present",
  "tree-child": "present",
  "tree-grandchild": "present",
  "tree-great-grandchild": "present",
  "issue-grandchild": "present",
};
const mapped = [
  "silent",
  "missing",
  "loading",
  "invalidated",
  "reset",
  "worker",
  "mapped-child",
  "undated-call",
];
const issueChildren = [
  { sessionId: "mapped-child", role: "tester" },
  { sessionId: "unmapped-child", role: "reviewer" },
];
const issuePages: Record<string, typeof issueChildren> = {
  missing: issueChildren,
  "unmapped-child": [{ sessionId: "issue-grandchild", role: "tester" }],
  "visit-only": [{ sessionId: "visit-child", role: "tester" }],
};
const heldWorkflowHost = "fixture-held";
const workflowVisitHosts: Record<string, string> = {
  "visit-only": target.host,
  "visit-held": heldWorkflowHost,
};
const greatGrandchildren = [
  { sessionId: "tree-great-grandchild", role: "reviewer" },
  ...Array.from({ length: 20 }, (_, index) => ({
    sessionId: `fixture-descendant-${index + 1}`,
    role: "runner",
  })),
];
const transcriptPages: Record<
  string,
  { rows: { sessionId: string; role: string }[]; loading?: true }
> = {
  "experiment-parent": { rows: [{ sessionId: "experiment-child", role: "runner" }], loading: true },
  loading: { rows: [{ sessionId: "retained-child", role: "runner" }] },
  "missing-with-child": { rows: [{ sessionId: "retained-child", role: "runner" }] },
  "only-loading-parent": { rows: [], loading: true },
  "tree-root": { rows: [{ sessionId: "tree-child", role: "runner" }] },
  "tree-child": { rows: [{ sessionId: "tree-grandchild", role: "tester" }], loading: true },
  "tree-grandchild": { rows: greatGrandchildren },
  "pending-ancestor": { rows: [{ sessionId: "child-of-pending", role: "runner" }] },
  "cycle-a": { rows: [{ sessionId: "cycle-b", role: "runner" }] },
  "cycle-b": { rows: [{ sessionId: "cycle-a", role: "runner" }] },
};

const routeStore: StoreReader = async function* (sql, params, decode, signal) {
  const host = String(params.host);
  const session = String(params.session);
  const observedAt = Number(params.observedAt);
  const transcript = transcriptStates[session] ?? "absent";
  expect(observedAt).toBe(target.observedAt);
  if (Array.isArray(params.hosts) && sql.includes("transcripts.load_starts")) return;
  if (params.limit === undefined && sql.includes("events.stage_visits_public")) return;
  if (sql.includes("parent_session") && params.child && params.session === undefined) {
    if (host !== target.host) return;
    const pages = params.issue
      ? Object.entries(issuePages)
      : Object.entries(transcriptPages).map(([id, page]) => [id, page.rows] as const);
    const link = pages.find(([, children]) =>
      children.some(({ sessionId }) => sessionId === params.child)
    );
    if (link) yield decode({ parent: link[0] });
    return;
  }
  if (sql === workflowSkillSessionsQuery) {
    const visitHost = workflowVisitHosts[session];
    if (visitHost && params.issue === target.issue && (!host || host === visitHost))
      yield decode({
        host: visitHost,
        sessionId: session,
        role: "reviewer",
        replaced: 0,
        transcriptUnproved: 0,
      });
    return;
  }
  expect(host).toBe(workflowVisitHosts[session] ?? target.host);
  if (sql === skillHistoryCallsQuery || sql === skillCallsQuery || sql === skillPriorCallsQuery) {
    if (session === "worker") {
      yield* retainedCalls(sql, params, decode, signal);
    }
    if (session === "undated-call") {
      yield decode({ ...emptyEvidence, sessionId: session, undated: 1 });
      if (sql !== skillPriorCallsQuery)
        yield decode({
          ...emptyEvidence,
          sessionId: session,
          payload: JSON.stringify("<skills>\n</skills>"),
        });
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
    const candidates = params.issue ? (issuePages[session] ?? []) : (experimentPage?.rows ?? []);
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
          (!params.child ||
            (session === "experiment-parent" &&
              ["pending-child", "pending-ancestor"].includes(String(params.child))) ||
            (session === "tree-child" && params.child === "pending-descendant"))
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
  path: ApiRoute,
  session: string,
  params?: Record<string, string>
) => Promise<Response>;

async function withSkillRoutes(
  run: (get: GetSkillRoute) => Promise<void>,
  transcriptCoverage?: CoverageRecord,
  options: {
    oldestSessionAt?: number;
    otherCoverage?: CoverageRecord[];
    refreshOnAncestor?: boolean;
    hostLoadTimesOut?: boolean;
    proveReplica?: StoreReader["proveReplica"];
  } = {}
) {
  const from = options.oldestSessionAt === undefined ? target.from : options.oldestSessionAt - 1;
  const startedAt = options.oldestSessionAt ?? start + 1;
  const endedAt = options.oldestSessionAt === undefined ? target.to : startedAt + 1;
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
          startedAt,
          endedAt,
          evidence: ["title"],
        };
      }
      yield {
        issueKey: target.issue,
        host: target.host,
        sessionId: "unmapped-child",
        title: null,
        role: "reviewer",
        startedAt: from - 2,
        endedAt: from - 1,
        evidence: ["parent"],
      };
    },
    experimentHosts: { modern: target.host, legacy: null },
    async *experiments() {
      for (const sessionId of [
        "experiment-parent",
        "missing",
        "missing-with-child",
        "invalidated",
        "loading",
        "loading-empty",
        "only-loading-parent",
        "quiet-experiment",
        "tree-root",
      ]) {
        yield {
          experimentId: "trial",
          host: target.host,
          sessionId,
          title: null,
          role: "runner",
          startedAt,
          endedAt,
          evidence: "experiment_path",
        };
      }
    },
    async *activity() {},
    async *transcriptSpans() {
      for (const sessionId of [
        ...mapped,
        "experiment-parent",
        "missing-with-child",
        "only-loading-parent",
        "loading-empty",
        "quiet-experiment",
        "tree-root",
      ]) {
        yield { host: target.host, sessionId, from: startedAt, to: endedAt };
      }
      yield { host: target.host, sessionId: "unmapped-child", from: from - 2, to: from - 1 };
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
        ...(options.otherCoverage ?? []),
      ];
    },
    async transcript() {
      return [];
    },
  };
  const model = openModel(":memory:", migrations);
  try {
    const cut = { ...target, from };
    const { id } = await model.refresh(sources, cut, new AbortController().signal);
    const store: StoreReader = async function* (sql, params, decode, signal) {
      if (options.hostLoadTimesOut && sql.includes("transcripts.load_starts"))
        throw new StoreResponseError(408, 159);
      yield* routeStore(sql, params, decode, signal);
      if (options.refreshOnAncestor && params.child && params.session === undefined)
        await model.refresh(sources, { ...cut, observedAt: cut.observedAt + 1 }, signal);
    };
    if (options.proveReplica) store.proveReplica = options.proveReplica;
    const handle = createHandler(routes({ model, sources, store }));
    await run((path, session, params = {}) => {
      const scope: Record<string, string> = params.experiment
        ? { experimentId: params.experiment }
        : { project: "DEMO", issue: target.issue };
      const query = new URLSearchParams({
        from: new Date(from).toISOString(),
        to: new Date(target.to).toISOString(),
        generation: id,
        host: target.host,
        session,
        ...scope,
        ...params,
      });
      return handle(
        new Request(`http://activity.test${path}?${query}`, {
          headers: { "Tailscale-User-Login": "fixture@example.com" },
        })
      );
    });
  } finally {
    model.close();
  }
}

test.each([
  [
    apiRoutes.timelineSkillSubagents,
    "missing",
    { experiment: "trial" },
    409,
    "skill_transcript_absent",
  ],
  [apiRoutes.timelineSkills, "missing-everywhere", {}, 404, "session_not_in_scope"],
] as const)(
  "Skills checks the replica before returning the %s absence",
  async (path, session, params, status, code) => {
    let checks = 0;
    let loseParts = false;
    await withSkillRoutes(
      async (get) => {
        const healthy = await get(path, session, params);
        expect(healthy.status).toBe(status);
        expect(await healthy.json()).toMatchObject({ error: { code } });
        const healthyChecks = checks;
        checks = 0;
        loseParts = true;
        const refused = await get(path, session, params);
        expect(refused.status).toBe(503);
        expect(await refused.json()).toMatchObject({
          error: {
            code: "skills_replica_held",
            message: expect.stringContaining("transcripts.sessions has reported lost parts"),
          },
        });
        expect(healthyChecks).toBe(2);
        expect(checks).toBe(2);
      },
      undefined,
      {
        async proveReplica() {
          checks++;
          if (loseParts && checks === 2)
            throw new ReplicaCutError("transcripts.sessions has reported lost parts");
        },
      }
    );
  }
);

test("Skills distinguishes a committed transcript with no calls from an unavailable transcript", async () => {
  await withSkillRoutes(async (get) => {
    const silent = await get(apiRoutes.timelineSkills, "silent");
    expect(silent.status).toBe(200);
    expect(await silent.json()).toMatchObject({
      sessions: [{ callsObserved: 0, reads: [], earlierReads: [], offered: null }],
    });
    for (const [session, source, period] of [
      ["missing", "skill transcript absent", undefined],
      ["loading", "skill transcript loading", "window"],
    ] as const) {
      const response = await get(
        apiRoutes.timelineSkills,
        session,
        period ? { period } : undefined
      );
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

test.each([
  { name: "no import has started", heldSince: null },
  { name: "the first import is held", heldSince: target.to - 1 },
])("Skills carries the cause when $name", async ({ heldSince }) => {
  const sources = createSources({}, async function* (_sql, _params, decode) {
    yield decode({
      host: target.host,
      loaded: null,
      classified: null,
      heldSince,
      aboveCut: 0,
      invalidations: 0,
      unverifiedIssueLinks: 0,
    });
  });
  const coverage = (
    await sources.coverage({ ...target, previous: null }, new AbortController().signal)
  ).find(({ source }) => source === "transcripts");
  expect(coverage).toMatchObject({ host: target.host, through: null });
  await withSkillRoutes(async (get) => {
    const response = await get(apiRoutes.timelineSkills, "missing");
    expect(response.status).toBe(200);
    const { receipt, sessions } = sessionSkillsSchema.parse(await response.json());
    expect(sessions[0]).toMatchObject({ callsObserved: null, offered: null });
    expect(receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: heldSince === null ? "skill transcript absent" : "skill transcript loading",
        host: target.host,
        state: "unknown",
      })
    );

    const changed = await get(apiRoutes.timelineSkills, "invalidated");
    expect(changed.status).toBe(200);
    const reset = sessionSkillsSchema.parse(await changed.json());
    expect(reset.sessions[0]).toMatchObject({ callsObserved: null, offered: null, reads: [] });
    expect(reset.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "skill transcript changed",
        host: target.host,
        state: "unknown",
      })
    );
  }, coverage);
});

test("Skills reports an unknown count for a first import held without a certified boundary", async () => {
  const detail = "The fixture's first import is held.";
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkills, "silent");
      expect(response.status).toBe(200);
      const { receipt, sessions } = sessionSkillsSchema.parse(await response.json());
      expect(sessions[0]).toMatchObject({ callsObserved: null, offered: null });
      expect(receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "skill transcript loading",
          host: target.host,
          state: "unknown",
          detail: expect.stringContaining(detail),
        })
      );
    },
    { source: "transcripts", host: target.host, state: "partial", through: null, detail }
  );
});

test("Skills distinguishes unknown host coverage from a pending session", async () => {
  await withSkillRoutes(
    async (get) => {
      const quiet = await get(apiRoutes.timelineSkills, "silent");
      expect(quiet.status).toBe(200);
      const { receipt: quietReceipt, sessions: quietSessions } = sessionSkillsSchema.parse(
        await quiet.json()
      );
      expect(quietSessions[0].callsObserved).toBeNull();
      expect(quietReceipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "skill transcript coverage unknown",
          host: target.host,
          state: "unknown",
          detail: "An unfamiliar fixture diagnostic.",
        })
      );

      const response = await get(apiRoutes.timelineSkills, "loading", { period: "window" });
      expect(response.status).toBe(200);
      const { receipt, sessions } = sessionSkillsSchema.parse(await response.json());
      expect(sessions[0].callsObserved).toBeNull();
      expect(receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: "skill transcript loading",
          host: target.host,
          state: "unknown",
        })
      );
    },
    {
      source: "transcripts",
      host: target.host,
      through: null,
      state: "unknown",
      detail: "An unfamiliar fixture diagnostic.",
    }
  );
});

test("Skills keeps the committed count when the pinned hold belongs to a different host", async () => {
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkills, "silent");
      expect(response.status).toBe(200);
      const { sessions } = sessionSkillsSchema.parse(await response.json());
      expect(sessions[0].callsObserved).toBe(0);
    },
    undefined,
    {
      otherCoverage: [
        {
          source: "transcripts",
          host: heldWorkflowHost,
          state: "partial",
          through: target.to - 1,
          detail: "The other fixture host is held.",
        },
      ],
    }
  );
});

test("Skills child lists report a pinned hold when the mapped parent's transcript is missing", async () => {
  const scope = { experiment: "trial" };
  await withSkillRoutes(async (get) => {
    const response = await get(apiRoutes.timelineSkillSubagents, "missing", scope);
    expect(response.status).toBe(409);
    expect(await response.json()).toMatchObject({ error: { code: "skill_transcript_absent" } });
  });

  const detail = "The fixture import is held while the parent is remapped.";
  await withSkillRoutes(
    async (get) => {
      const empty = await get(apiRoutes.timelineSkillSubagents, "missing", scope);
      const populated = await get(apiRoutes.timelineSkillSubagents, "missing-with-child", scope);
      expect(empty.status).toBe(409);
      expect(populated.status).toBe(200);
      const list = skillSubagentsSchema.parse(await populated.json());
      expect(list.subagents).toEqual([{ sessionId: "retained-child", role: "runner" }]);
      expect(list.total).toBe(1);
      expect(
        list.receipt.coverage.find(
          ({ source, host }) => source === "skill subagents loading" && host === target.host
        )
      ).toMatchObject({ state: "partial", detail: expect.stringContaining(detail) });
      expect([
        await empty.json(),
        list.receipt.coverage.some(({ source }) => source === "skill transcript absent"),
      ]).toEqual([
        { error: { code: "skill_subagents_loading", message: expect.stringContaining(detail) } },
        false,
      ]);
    },
    { source: "transcripts", host: target.host, state: "partial", through: target.to - 1, detail }
  );
});

test.each([undefined, "window", "before"])(
  "an undated call leaves the count unknown for period %s",
  async (period) => {
    await withSkillRoutes(async (get) => {
      const response = await get(
        apiRoutes.timelineSkills,
        "undated-call",
        period ? { period } : undefined
      );
      expect(response.status).toBe(200);
      const body = await response.json();
      expect(body.sessions[0].callsObserved).toBeNull();
      expect(
        body.receipt.coverage.filter(({ source }: { source: string }) =>
          source.startsWith("skill ")
        )
      ).toEqual([
        expect.objectContaining({
          source: "skill call time unknown",
          host: target.host,
          state: "unknown",
          detail: expect.stringMatching(/\S/),
        }),
      ]);
    });
  }
);

test("Skills gives reset and invalidation evidence a reason distinct from a missing transcript", async () => {
  await withSkillRoutes(async (get) => {
    for (const session of ["reset", "invalidated"]) {
      const response = await get(apiRoutes.timelineSkills, session);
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
    const response = await get(apiRoutes.timelineSkills, "missing");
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
    const loaded = await get(apiRoutes.timelineSkills, "worker");
    expect(loaded.status).toBe(200);
    expect(await loaded.json()).toMatchObject({
      sessions: [{ callsObserved: 2, reads: [{ name: "example", state: "loaded" }] }],
    });
    for (const [session, workerRole] of [
      ["mapped-child", "tester"],
      ["unmapped-child", "reviewer"],
    ] as const) {
      const response = await get(apiRoutes.timelineSkills, session, { parent: "missing" });
      expect(response.status).toBe(200);
      expect(await response.json()).toMatchObject({
        sessions: [{ sessionId: session, workerRole, callsObserved: null }],
      });
    }
    const visit = await get(apiRoutes.timelineSkills, "visit-only");
    expect(visit.status).toBe(200);
    expect(await visit.json()).toMatchObject({
      sessions: [{ sessionId: "visit-only", workerRole: "reviewer", callsObserved: 0 }],
    });
    const wrong = await get(apiRoutes.timelineSkills, "unmapped-child", { parent: "silent" });
    expect(wrong.status).toBe(404);
    expect(await wrong.json()).toMatchObject({ error: { code: "session_not_in_scope" } });
  });
});

test("Skill subagent pagination distinguishes issue links, a known empty transcript page and unknown transcript metadata", async () => {
  await withSkillRoutes(async (get) => {
    const linked = await get(apiRoutes.timelineSkillSubagents, "missing");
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
    const parent = await get(apiRoutes.timelineSkillSubagents, "experiment-parent", experiment);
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
    const child = await get(apiRoutes.timelineSkillSubagents, "experiment-child", {
      ...experiment,
      parent: "experiment-parent",
    });
    expect(child.status).toBe(200);
    expect(await child.json()).toMatchObject({ subagents: [], total: 0, next: null });
    const loadingParent = await get(apiRoutes.timelineSkillSubagents, "loading", experiment);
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
      const response = await get(apiRoutes.timelineSkillSubagents, session, experiment);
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
    const response = await get(apiRoutes.timelineSkillSubagents, "missing", { offset: "20" });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({ subagents: [], total: 2, next: null });
  });
});

test("both Skills routes distinguish a pending child of a verified experiment parent", async () => {
  await withSkillRoutes(async (get) => {
    for (const route of [apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents]) {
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

test("an empty child list refuses when the experiment host has a held load", async () => {
  const detail = "The fixture host has an in-flight load.";
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkillSubagents, "quiet-experiment", {
        experiment: "trial",
      });
      expect(response.status).toBe(409);
      const body = await response.json();
      expect(body.error.code).toBe("skill_subagents_loading");
      expect(body.error.message).toContain(detail);
      expect(body).not.toHaveProperty("total");
    },
    { source: "transcripts", host: target.host, through: target.to - 1, state: "partial", detail }
  );
});

test("a workflow-only host keeps its stored hold reason in an empty child list", async () => {
  const host = heldWorkflowHost;
  const detail = "The fixture import is held by a pending batch.";
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkillSubagents, "visit-held", { host });
      expect(response.status).toBe(409);
      expect(await response.json()).toMatchObject({
        error: { code: "skill_subagents_loading", message: detail },
      });
    },
    { source: "transcripts", host, through: target.to - 1, state: "partial", detail }
  );
});

test("Skills reports import lag on the host of a workflow-only session", async () => {
  const host = heldWorkflowHost;
  const through = target.to - 1;
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkills, "visit-held", { host });
      expect(response.status).toBe(200);
      const body = await response.json();
      expect(body.sessions[0].callsObserved).toBe(0);
      expect(
        body.receipt.coverage.filter(
          (row: { source: string; host: string | null }) =>
            row.source === "transcripts" && row.host === host
        )
      ).toEqual([
        {
          source: "transcripts",
          host,
          through: new Date(through).toISOString(),
          state: "partial",
          detail: null,
        },
      ]);
    },
    {
      source: "transcripts",
      host,
      through,
      completeThrough: through,
      state: "partial",
      detail: null,
    }
  );
});

test.each([
  { scope: "experiment", session: "quiet-experiment" },
  { scope: "issue", session: "silent" },
])("an empty $scope child list refuses when the host boundary lags", async ({ scope, session }) => {
  const through = target.to - 1;
  await withSkillRoutes(
    async (get) => {
      const params = scope === "experiment" ? { experiment: "trial" } : undefined;
      const response = await get(apiRoutes.timelineSkillSubagents, session, params);
      expect(response.status).toBe(409);
      const body = await response.json();
      expect(body.error.code).toBe("skill_subagents_loading");
      expect(body.error.message).toContain(target.host);
      expect(body.error.message).toContain(new Date(through).toISOString());
      expect(body).not.toHaveProperty("total");
    },
    {
      source: "transcripts",
      host: target.host,
      through,
      completeThrough: through,
      state: "partial",
      detail: null,
    }
  );
});

test("finite host lag adds detail to an empty child list with a missing parent transcript", async () => {
  const through = target.to - 1;
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkillSubagents, "missing", {
        experiment: "trial",
      });
      expect(response.status).toBe(409);
      expect(await response.json()).toMatchObject({
        error: {
          code: "skill_transcript_absent",
          message: expect.stringContaining(new Date(through).toISOString()),
        },
      });
    },
    {
      source: "transcripts",
      host: target.host,
      through,
      completeThrough: through,
      state: "partial",
      detail: null,
    }
  );
});

test.each([
  {
    scope: "experiment",
    parent: "tree-root",
    children: [{ sessionId: "tree-child", role: "runner" }],
  },
  { scope: "issue", parent: "missing", children: issueChildren },
])(
  "a populated $scope child list keeps its verified links and reports host lag",
  async ({ scope, parent, children }) => {
    const through = target.to - 1;
    const at = new Date(through).toISOString();
    const params = scope === "experiment" ? { experiment: "trial" } : undefined;
    await withSkillRoutes(
      async (get) => {
        const response = await get(apiRoutes.timelineSkillSubagents, parent, params);
        expect(response.status).toBe(200);
        const body = await response.json();
        expect(body).toMatchObject({
          subagents: children,
          total: children.length,
          next: null,
          receipt: {
            coverage: expect.arrayContaining([
              expect.objectContaining({
                source: "transcripts",
                host: target.host,
                state: "partial",
              }),
              expect.objectContaining({
                source: "skill subagents loading",
                host: target.host,
                state: "partial",
                detail: expect.stringContaining(at),
              }),
            ]),
          },
        });
        const child = await get(apiRoutes.timelineSkills, body.subagents.at(-1).sessionId, {
          ...params,
          parent,
        });
        expect(child.status).toBe(200);
      },
      {
        source: "transcripts",
        host: target.host,
        through,
        completeThrough: through,
        state: "partial",
        detail: null,
      }
    );
  }
);

test("an idle host's earlier import boundary still leaves its child list incomplete", async () => {
  const lastSession = target.from - 24 * 60 * 60_000;
  const through = lastSession + 2;
  const params = { experiment: "trial" };
  await withSkillRoutes(
    async (get) => {
      const parent = await get(apiRoutes.timelineSkills, "quiet-experiment", params);
      expect(parent.status).toBe(200);
      expect(await parent.json()).toMatchObject({
        receipt: {
          coverage: expect.arrayContaining([
            expect.objectContaining({
              source: "transcripts",
              host: target.host,
              state: "partial",
              detail: expect.stringMatching(/\S/),
            }),
          ]),
        },
      });
      const children = await get(apiRoutes.timelineSkillSubagents, "quiet-experiment", params);
      expect(children.status).toBe(409);
      expect(await children.json()).toMatchObject({
        error: {
          code: "skill_subagents_loading",
          message: expect.stringContaining(new Date(through).toISOString()),
        },
      });
    },
    {
      source: "transcripts",
      host: target.host,
      through,
      completeThrough: through,
      state: "partial",
      detail: null,
    },
    { oldestSessionAt: lastSession }
  );
});

test("an empty list is measured when the host boundary reaches the window end", async () => {
  await withSkillRoutes(async (get) => {
    const response = await get(apiRoutes.timelineSkillSubagents, "quiet-experiment", {
      experiment: "trial",
    });
    expect(response.status).toBe(200);
    const body = await response.json();
    expect(body).toMatchObject({ subagents: [], total: 0, next: null });
    expect(body.receipt.coverage).not.toContainEqual(
      expect.objectContaining({ source: "skill subagents loading" })
    );
  });
});

test.each([apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents])(
  "%s opens listed descendants through their experiment ancestry",
  async (route) => {
    await withSkillRoutes(async (get) => {
      const experiment = { experiment: "trial" };
      const children = await get(apiRoutes.timelineSkillSubagents, "tree-root", experiment);
      expect(children.status).toBe(200);
      const [child] = (await children.json()).subagents;
      const grandchildren = await get(apiRoutes.timelineSkillSubagents, child.sessionId, {
        ...experiment,
        parent: "tree-root",
      });
      expect(grandchildren.status).toBe(200);
      const [grandchild] = (await grandchildren.json()).subagents;
      const grandchildSelection = { ...experiment, parent: child.sessionId };
      const response = await get(route, grandchild.sessionId, grandchildSelection);
      expect(response.status).toBe(200);
      const greatGrandchildren = await get(
        apiRoutes.timelineSkillSubagents,
        grandchild.sessionId,
        grandchildSelection
      );
      expect(greatGrandchildren.status).toBe(200);
      const [greatGrandchild] = (await greatGrandchildren.json()).subagents;
      const great = await get(route, greatGrandchild.sessionId, {
        ...experiment,
        parent: grandchild.sessionId,
      });
      expect(great.status).toBe(200);
      if (route === apiRoutes.timelineSkills) {
        expect(await response.json()).toMatchObject({
          sessions: [{ sessionId: grandchild.sessionId, workerRole: grandchild.role }],
        });
        expect(await great.json()).toMatchObject({
          sessions: [{ sessionId: greatGrandchild.sessionId, workerRole: greatGrandchild.role }],
        });
      }
    });
  }
);

test("a descendant opened through its parent keeps the child total across pages", async () => {
  await withSkillRoutes(async (get) => {
    const experiment = { experiment: "trial" };
    const childList = await get(apiRoutes.timelineSkillSubagents, "tree-root", experiment);
    expect(childList.status).toBe(200);
    const [child] = (await childList.json()).subagents;
    const grandchildList = await get(apiRoutes.timelineSkillSubagents, child.sessionId, {
      ...experiment,
      parent: "tree-root",
    });
    expect(grandchildList.status).toBe(200);
    const [grandchild] = (await grandchildList.json()).subagents;
    const selection = { ...experiment, parent: child.sessionId };
    const first = await get(apiRoutes.timelineSkillSubagents, grandchild.sessionId, selection);
    expect(first.status).toBe(200);
    const firstPage = await first.json();
    expect(firstPage).toMatchObject({
      subagents: greatGrandchildren.slice(0, 20),
      total: greatGrandchildren.length,
      next: 20,
    });
    const last = await get(apiRoutes.timelineSkillSubagents, grandchild.sessionId, {
      ...selection,
      offset: String(firstPage.next),
    });
    expect(last.status).toBe(200);
    expect(await last.json()).toMatchObject({
      subagents: greatGrandchildren.slice(20),
      total: greatGrandchildren.length,
      next: null,
    });
  });
});

test.each([apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents])(
  "%s opens a descendant through the selected issue's retained links",
  async (route) => {
    await withSkillRoutes(async (get) => {
      const list = await get(apiRoutes.timelineSkillSubagents, "unmapped-child", {
        parent: "missing",
      });
      expect(list.status).toBe(200);
      const [descendant] = (await list.json()).subagents;
      const response = await get(route, descendant.sessionId, { parent: "unmapped-child" });
      expect(response.status).toBe(200);
      if (route === apiRoutes.timelineSkills)
        expect(await response.json()).toMatchObject({
          sessions: [{ sessionId: descendant.sessionId, workerRole: descendant.role }],
        });
    });
  }
);

test.each([apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents])(
  "%s opens a child from a verified workflow session's list",
  async (route) => {
    await withSkillRoutes(async (get) => {
      const list = await get(apiRoutes.timelineSkillSubagents, "visit-only");
      expect(list.status).toBe(200);
      const [child] = (await list.json()).subagents;
      const wrongHost = await get(route, child.sessionId, {
        parent: "visit-only",
        host: "other-host",
      });
      expect(wrongHost.status).toBe(404);
      expect(await wrongHost.json()).toMatchObject({ error: { code: "session_not_in_scope" } });
      const response = await get(route, child.sessionId, { parent: "visit-only" });
      expect(response.status).toBe(200);
      if (route === apiRoutes.timelineSkills) {
        expect(await response.json()).toMatchObject({
          sessions: [{ sessionId: child.sessionId, workerRole: child.role, callsObserved: 0 }],
        });
      } else {
        expect(await response.json()).toMatchObject({ subagents: [], total: 0, next: null });
      }
    });
  }
);

test.each([apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents])(
  "%s refuses a direct experiment request on the wrong host before reading the store",
  async (route) => {
    await withSkillRoutes(
      async (get) => {
        const experiment = { experiment: "trial" };
        const selected = await get(route, "quiet-experiment", experiment);
        expect(selected.status).toBe(503);
        expect(await selected.json()).toMatchObject({ error: { code: "skills_timeout" } });

        const wrongHost = await get(route, "quiet-experiment", {
          ...experiment,
          host: "other-host",
        });
        expect(wrongHost.status).toBe(404);
        expect(await wrongHost.json()).toEqual({
          error: { code: "session_not_in_scope", message: expect.stringMatching(/\S/) },
        });
      },
      undefined,
      { hostLoadTimesOut: true }
    );
  }
);

test("experiment ancestry only verifies retained links on the selected host", async () => {
  await withSkillRoutes(async (get) => {
    const experiment = { experiment: "trial" };
    for (const route of [apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents]) {
      for (const [session, parent, host] of [
        ["tree-grandchild", "tree-root", target.host],
        ["tree-grandchild", "tree-child", "other-host"],
        ["child-of-pending", "pending-ancestor", target.host],
        ["cycle-child", "cycle-a", target.host],
      ] as const) {
        const response = await get(route, session, { ...experiment, parent, host });
        expect(response.status).toBe(404);
        expect(await response.json()).toMatchObject({ error: { code: "session_not_in_scope" } });
      }
      const pending = await get(route, "pending-descendant", {
        ...experiment,
        parent: "tree-child",
      });
      expect(pending.status).toBe(409);
      expect(await pending.json()).toMatchObject({ error: { code: "skill_subagents_loading" } });
    }
  });
});

test("a generation change during a parent read refuses descendant evidence", async () => {
  await withSkillRoutes(
    async (get) => {
      const response = await get(apiRoutes.timelineSkills, "tree-grandchild", {
        experiment: "trial",
        parent: "tree-child",
      });
      expect(response.status).toBe(409);
      expect(await response.json()).toMatchObject({ error: { code: "stale_generation" } });
    },
    undefined,
    { refreshOnAncestor: true }
  );
});
