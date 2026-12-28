import { expect, test } from "bun:test";
import { createReader, type StoreReader, StoreResponseError } from "../../sources/store";
import { replicaStatusRows, storeAnswer } from "../../sources/store.fixture";
import { readSessionSkills, skillHistoryCallsQuery } from "./skills";

const start = Date.parse("2025-01-01T00:00:00Z");
const target = {
  host: "example-host",
  session: "worker",
  issue: "DEMO-1",
  from: start,
  to: start + 60_000,
  observedAt: start + 90_000,
};

// The store double stops at the SQL boundary. The reader still decodes, parses and attributes the returned rows.
const store: StoreReader = async function* (sql, params, decode) {
  if (sql !== skillHistoryCallsQuery) {
    yield decode({ sessionId: "worker", parentSession: null });
    yield decode({ sessionId: "child", parentSession: "worker" });
    return;
  }
  expect(params).toEqual(target);
  if (Array.isArray(params.sessions) && params.sessions.includes("child"))
    yield decode({
      sessionId: "child",
      callsObserved: "1",
      changed: 0,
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
    candidates: [],
    payload: JSON.stringify("<skills>\n- example: An example.\n- other: Another offer.\n</skills>"),
  });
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
        sessionId: "worker",
        changed: 1,
        callsObserved: 0,
        candidates: [],
        payload: null,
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
        sessionId: "worker",
        changed: 0,
        appended: 1,
        callsObserved: 0,
        candidates: [],
        payload: null,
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

test("the evidence uses the role supplied by Timeline selection", async () => {
  const noTree: StoreReader = async function* (sql, _params, decode) {
    if (sql === skillHistoryCallsQuery) {
      yield decode({
        sessionId: "worker",
        callsObserved: 1,
        candidates: [],
        changed: 0,
        payload: null,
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
    yield decode({
      sessionId: "worker",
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
      changed: 0,
      payload: null,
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
  ["all", "healthy"],
  ["all", "hidden"],
  ["window", "lagging"],
  ["before", "lagging"],
] as const)("Skill evidence %s handles %s prompt replication", async (period, replica) => {
  const statements: string[] = [];
  const incoming = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query"));
      statements.push(sql);
      const rows = sql.includes("FROM system.replicas")
        ? replicaStatusRows(
            sql,
            (table) =>
              table !== "transcripts.system_prompts"
                ? { queue_size: 0 }
                : replica === "hidden"
                  ? null
                  : { queue_size: replica === "lagging" ? 1 : 0 },
            ["transcripts.system_prompts"]
          )
        : [
            {
              sessionId: "worker",
              callsObserved: 0,
              candidates: [],
              changed: 0,
              payload: period === "before" ? null : '"<skills>\\n- example: An offer.\\n</skills>"',
            },
          ];
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
        headers: { "X-ClickHouse-Server-Display-Name": "skills-replica" },
      });
    },
  });
  try {
    const read = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: incoming.url.href });
    const result = readSessionSkills(read, target, new AbortController().signal, period);
    if (period === "window") {
      await expect(result).rejects.toMatchObject({
        code: "skills_replica_held",
        message: expect.stringContaining("replication is behind for transcripts.system_prompts"),
      });
      expect(statements.some((sql) => sql.includes("AS p FINAL"))).toBe(false);
    } else if (period === "before") {
      expect((await result).sessions[0]?.offered).toBeNull();
      expect(statements).toHaveLength(1);
      expect(statements[0]).not.toContain("system_prompts");
    } else {
      expect((await result).sessions[0]?.offered).toEqual(["example"]);
      expect((await result).replicaCoverage ?? []).toEqual(
        replica === "hidden"
          ? [
              {
                source: "transcripts.system_prompts",
                host: null,
                through: null,
                state: "unknown",
                detail: "Replica status unavailable. Results may be incomplete.",
              },
            ]
          : []
      );
    }
  } finally {
    await incoming.stop(true);
  }
});
