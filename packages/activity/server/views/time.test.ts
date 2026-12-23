import { expect, test } from "bun:test";
import { type HostCoverageRow, type SplitRow, summarizeTime } from "./time-model";

const hosts: HostCoverageRow[] = [
  { host: "complete", sessions: 2, pending: 0, hasCut: 1 },
  { host: "late", sessions: 3, pending: 9, hasCut: 1 },
  { host: "unknown", sessions: 1, pending: null, hasCut: 0 },
  { host: "no-cut", sessions: 1, pending: 0, hasCut: 0 },
];
const row = (
  host: string,
  attribution: SplitRow["attribution"],
  issue: string,
  workingSeconds: number
): SplitRow => ({
  host,
  attribution,
  issue,
  role: "tester",
  day: "2026-01-01",
  workingSeconds,
  waitingSeconds: 60,
  missingSeconds: 0,
});

test("counts only direct work on complete hosts and keeps contextual time exclusive", () => {
  const result = summarizeTime(
    hosts,
    [
      row("complete", "visit", "A-1", 120),
      row("complete", "claim", "A-2", 180),
      row("complete", "inherited", "A-1", 90),
      row("complete", "shared", "", 30),
      row("complete", "unattributed", "", 45),
      row("late", "claim", "A-1", 9999),
      row("unknown", "claim", "A-1", 9999),
      row("no-cut", "claim", "A-1", 9999),
    ],
    [
      {
        host: "complete",
        sessionId: "one",
        role: "tester",
        workingSeconds: 120,
        waitingSeconds: 60,
      },
      { host: "late", sessionId: "two", role: "tester", workingSeconds: 9999, waitingSeconds: 60 },
    ]
  );
  expect(result.coverage.excludedSessions).toBe(5);
  expect(result.coverage.eligibleSessions).toBe(2);
  expect(result.direct).toEqual({ workingSeconds: 300, waitingSeconds: 120, missingSeconds: 0 });
  expect(result.other?.unattributed.workingSeconds).toBe(45);
  expect(result.other?.shared.workingSeconds).toBe(30);
  expect(result.other?.inherited.workingSeconds).toBe(90);
  expect(result.sessionRows.map(({ sessionId }) => sessionId)).toEqual(["one"]);
  expect(result.rows.some(({ host }) => host !== "complete")).toBe(false);
});
