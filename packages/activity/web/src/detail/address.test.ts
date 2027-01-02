import { expect, test } from "bun:test";
import type { IssueRow, RoleRow, SessionRow } from "../../../shared/timeline";
import type { Target } from "../surfaces/timeline/inspector";
import { detailOfTarget, detailTarget, detailValue } from "./address";

const issueRow: IssueRow = {
  key: "DEMO-5",
  title: "Fix the parser",
  status: "in_progress",
  sessions: 2,
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
  marks: [],
};
const roleRow: RoleRow = {
  role: "architect",
  sessions: 1,
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};
const sessionRow: SessionRow = {
  host: "host-a",
  sessionId: "session-1",
  title: "Read the parser",
  startedAt: "2026-12-31T00:00:00.000Z",
  endedAt: "2026-12-31T01:00:00.000Z",
  evidence: ["claim"],
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};

test.each([
  ["issue:DEMO-5", { kind: "group", group: { kind: "issue", key: "DEMO-5" } }],
  ["experiment:exp-alpha", { kind: "group", group: { kind: "experiment", id: "exp-alpha" } }],
  [
    "role:DEMO-5:architect",
    { kind: "role", group: { kind: "issue", key: "DEMO-5" }, role: "architect" },
  ],
  [
    "experiment-role:exp-alpha:architect",
    { kind: "role", group: { kind: "experiment", id: "exp-alpha" }, role: "architect" },
  ],
  [
    "session:DEMO-5:architect:host-a:session-1",
    {
      kind: "session",
      group: { kind: "issue", key: "DEMO-5" },
      role: "architect",
      host: "host-a",
      session: "session-1",
    },
  ],
  [
    "experiment-session:exp-alpha:architect:host-a:session-1",
    {
      kind: "session",
      group: { kind: "experiment", id: "exp-alpha" },
      role: "architect",
      host: "host-a",
      session: "session-1",
    },
  ],
] as const)("%s names one detail in the address", (value, target) => {
  expect(detailTarget(value)).toEqual(target);
  expect(detailValue(target)).toBe(value);
});

test("a part that holds the separator survives the address", () => {
  const target = {
    kind: "session",
    group: { kind: "issue", key: "DEMO-5" },
    role: "lead",
    host: "host:a b",
    session: "session/1:2",
  } as const;
  const value = detailValue(target);
  expect(value.split(":")).toHaveLength(5);
  expect(detailTarget(value)).toEqual(target);
  const search = new URLSearchParams();
  search.set("detail", value);
  expect(detailTarget(new URLSearchParams(search.toString()).get("detail") ?? "")).toEqual(target);
});

test.each([
  "",
  "issue",
  "issue:",
  "issue:demo-5",
  "issue:DEMO-5:architect",
  "role:DEMO-5",
  "session:DEMO-5:architect:host-a",
  "session:DEMO-5:architect:host-a:session-1:more",
  "pull:DEMO-5:owner/repo:7",
  "group:issue:DEMO-5",
] as const)("%p names no detail", (value) => {
  expect(detailTarget(value)).toBeNull();
});

test("a row's target names its own detail", () => {
  const group = { kind: "issue", key: "DEMO-5", row: issueRow } as const;
  const cases: [Target, string][] = [
    [{ kind: "group", group }, "issue:DEMO-5"],
    [{ kind: "role", group, role: roleRow }, "role:DEMO-5:architect"],
    [
      { kind: "session", group, role: roleRow, session: sessionRow },
      "session:DEMO-5:architect:host-a:session-1",
    ],
  ];
  expect(cases.map(([target]) => detailValue(detailOfTarget(target)))).toEqual(
    cases.map(([, value]) => value)
  );
});
