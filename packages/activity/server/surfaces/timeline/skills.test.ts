import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { unmatchedSkillOffers } from "../../../shared/skills";
import type { StoreReader } from "../../sources/store";
import { StoreResponseError } from "../../sources/store";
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
        [],
        [],
        "",
        "/guides/example/SKILL.md",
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

test("proof-backed reads with a success flag and no matched result stay unknown", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({
      sessionId: "worker",
      callsObserved: 1,
      changed: 0,
      payload: null,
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

test("proof-backed standalone reads use the resolved first header without a list receipt", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({
      sessionId: "worker",
      callsObserved: 1,
      changed: 0,
      payload: null,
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
          [],
          [],
          "",
          "/guides/garden-tools/skills/example/SKILL.md",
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
      state: "loaded",
      reason: null,
    },
  ]);
});

test("keeps unproven qualified reads and excludes a deeper offered path", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({
      sessionId: "worker",
      callsObserved: 3,
      changed: 0,
      payload: null,
      candidates: [
        [
          "loaded",
          start + 1,
          "read",
          '{"path":"skill://watering"}',
          start + 2,
          false,
          null,
          false,
          start + 2,
          "output",
          [],
          [],
          "",
          "/guides/watering/SKILL.md",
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
          [],
          [],
          "",
          "/guides/garden-tools/skills/prune/SKILL.md",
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
      sessionId: "worker",
      callsObserved: 0,
      changed: 0,
      candidates: [],
      payload: JSON.stringify(
        "<skills>\n- garden-tools/sample: Sample.\n- garden-tools/prune: Prune.\n</skills>"
      ),
    });
    yield decode({
      sessionId: "worker",
      callsObserved: 0,
      changed: 0,
      candidates: [],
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

test("a verified list loads two namespaces with the same guide basename in order", async () => {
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
    yield decode({
      sessionId: "worker",
      callsObserved: 2,
      changed: 0,
      payload: null,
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
          [
            "Skill file: /guides/garden-tools/skills/soil/SKILL.md",
            "Skill file: /guides/pi-envoy/dist/skills/soil/SKILL.md",
            "Skill file: /guides/tool-shed/skills/prune/SKILL.md",
            "Skill file: /guides/watering/SKILL.md",
          ],
          [],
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
      sessionId: "worker",
      callsObserved: 0,
      changed: 0,
      candidates: [],
      payload: JSON.stringify(
        "<skills>\n- garden-tools/soil: Soil.\n- garden-tools/seeds: Seeds.\n- garden-tools/prune: Prune.\n- garden-tools/hidden: Hidden.\n</skills>"
      ),
    });
  };
  const {
    sessions: [session],
  } = await readSessionSkills(rows, target, new AbortController().signal);
  expect(session.reads.map(({ id, name, state, reason }) => [id, name, state, reason])).toEqual([
    ["verified:0", "garden-tools/soil", "loaded", null],
    ["verified:1", "pi-envoy/soil", "loaded", null],
    ["verified:2", "tool-shed/prune", "loaded", null],
    ["verified:3", "watering", "loaded", null],
    ["suspected:0", "garden-tools/seeds", "unknown", "bundle-result-unattributed"],
    ["suspected:1", "tool-shed/seeds", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(session.offered ?? [], session.reads)).toEqual([
    { name: "garden-tools/hidden", state: "not_observed" },
    { name: "garden-tools/prune", state: "not_observed" },
  ]);
});

test("keeps inferred list operands in order without evidence for any member", async () => {
  const rows: StoreReader = async function* (_sql, _params, decode) {
    yield decode({
      sessionId: "worker",
      callsObserved: 3,
      changed: 0,
      payload: null,
      candidates: [
        [
          "loaded",
          start + 1,
          "read",
          '{"path":"skill://watering"}',
          start + 2,
          false,
          null,
          false,
          start + 2,
          "output",
          [],
          [],
          "",
          "/guides/watering/SKILL.md",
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
      sessionId: "worker",
      callsObserved: 0,
      changed: 0,
      candidates: [],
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
          start + 2,
          false,
          null,
          false,
          target.to + 1,
          "output",
          [],
          [],
          "",
          "/guides/late/SKILL.md",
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
