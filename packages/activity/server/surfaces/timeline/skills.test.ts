import { expect, test } from "bun:test";
import type { StoreReader } from "../../sources/store";
import { StoreResponseError } from "../../sources/store";
import { readSessionSkills, skillCallsQuery, skillTreeQuery } from "./skills";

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
  if (sql === skillTreeQuery) {
    expect(params).toEqual(target);
    yield decode({
      sessionId: "worker",
      parentSession: null,
      role: "implementer",
      workerRole: "implementer",
      depth: 0,
      inWindow: 1,
    });
    yield decode({
      sessionId: "child",
      parentSession: "worker",
      role: "docs",
      workerRole: "implementer",
      depth: 1,
      inWindow: 1,
    });
    yield decode({
      sessionId: "historical-child",
      parentSession: "worker",
      role: null,
      workerRole: null,
      depth: null,
      inWindow: 0,
    });
    return;
  }
  expect(sql).toBe(skillCallsQuery);
  expect(params.sessions).toEqual(["worker", "child"]);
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

test("keeps read outcomes, captured offers and roles on the sessions that supplied them", async () => {
  const result = await readSessionSkills(store, target, new AbortController().signal);
  expect(result).toEqual({
    treeObserved: true,
    sessions: [
      {
        sessionId: "worker",
        parentSession: null,
        role: "implementer",
        workerRole: "implementer",
        depth: 0,
        callsObserved: 2,
        offered: ["example", "other"],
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
      {
        sessionId: "child",
        parentSession: "worker",
        role: "docs",
        workerRole: "implementer",
        depth: 1,
        callsObserved: 1,
        offered: null,
        reads: [
          {
            id: "child-call:0",
            at: "2025-01-01T00:00:00.002Z",
            name: "example",
            file: "skills/example/SKILL.md",
            method: "bundled-shell",
            state: "unknown",
            reason: "completion-missing",
          },
        ],
      },
    ],
  });
});

test("keeps confirmed worker reads when a subagent changes after the cut", async () => {
  const changedChild: StoreReader = async function* (sql, params, decode, signal) {
    yield* store(sql, params, decode, signal);
    if (sql === skillCallsQuery) {
      yield decode({
        sessionId: "child",
        changed: 1,
        callsObserved: 0,
        candidates: [],
        payload: null,
      });
    }
  };
  const { sessions } = await readSessionSkills(changedChild, target, new AbortController().signal);
  expect(sessions.find(({ sessionId }) => sessionId === "worker")?.reads[0]?.state).toBe("loaded");
  expect(sessions.find(({ sessionId }) => sessionId === "child")).toMatchObject({
    callsObserved: null,
    reads: [],
    offered: null,
  });
});

test("a transcript append preserves committed reads and marks the coverage partial", async () => {
  const appended: StoreReader = async function* (sql, params, decode, signal) {
    yield* store(sql, params, decode, signal);
    if (sql === skillCallsQuery) {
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

test("a missing transcript tree retains the Timeline's selected role", async () => {
  const noTree: StoreReader = async function* (sql, _params, decode) {
    if (sql === skillCallsQuery) {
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
  const late: StoreReader = async function* (sql, params, decode, signal) {
    if (sql === skillTreeQuery) {
      yield* store(sql, params, decode, signal);
      return;
    }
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
