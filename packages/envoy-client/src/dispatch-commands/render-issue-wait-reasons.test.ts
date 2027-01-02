import { describe, expect, test } from "bun:test";
import type { IssueReadV2, IssueWorkflowSnapshot } from "@legion/contracts/dispatch-api-v2";
import { issueReadBody } from "../__tests__/dispatch-command-surface-responses";
import { issueSummary } from "./render-issue";

const HIDDEN = "PRIV-7";
const WITHHELD = "Wait reason withheld";
const NATIVE_ID = "20270101-0000-4000-8000-000000000021";
const RETAINED_ID = "retained/21";

const issue = issueReadBody("ABC-1", [
  "artifacts",
  "open_asks",
  "progress",
  "reach",
]) as unknown as Parameters<typeof issueSummary>[0];

function answers(native: string, retained: string, shown: string | undefined) {
  const legion = {
    legion: {
      configured: true,
      state: null,
      retained_waits: [
        {
          id: RETAINED_ID,
          task: "legacy-check",
          kind: "step",
          position: 2,
          attempt: 3,
          claim: "legion-abc-abc-1-tester",
          waitingOn: retained,
          declaredAt: "2027-01-01T02:01:00Z",
          wakeAt: "2027-01-01T04:00:00Z",
        },
      ],
    },
  } as unknown as IssueReadV2;
  const workflow = {
    issue: "ABC-1",
    people: {
      waits: [
        {
          id: NATIVE_ID,
          current: true,
          task_wait: {
            id: NATIVE_ID,
            task_key: "ABC-1/plan-md#check",
            attempt: "20270101-0000-4000-8000-000000000031",
            launch: 1,
            session: "waiting-worker",
            waiting_on: native,
            ...(shown === undefined ? {} : { shown_waiting_on: shown }),
            declared_at: "2027-01-01T02:02:00Z",
            wake_at: "2027-01-01T05:00:00Z",
            current: true,
          },
        },
      ],
    },
  } as unknown as IssueWorkflowSnapshot;
  return { legion, workflow };
}

function readAs(native: string, retained: string, shown: string | undefined): string[] {
  const { legion, workflow } = answers(native, retained, shown);
  return issueSummary(
    issue,
    [],
    "unavailable",
    "unavailable",
    [],
    [],
    "unavailable",
    undefined,
    "unavailable",
    legion,
    undefined,
    undefined,
    undefined,
    workflow
  ).split("\n");
}

function rowOf(lines: readonly string[], heading: string, id: string): string {
  const start = lines.indexOf(heading);
  expect(start, lines.join("\n")).toBeGreaterThanOrEqual(0);
  const row = lines.slice(start + 1).find((line) => line.includes(`wait ${id}`));
  expect(row, lines.join("\n")).toBeDefined();
  return row ?? "";
}

describe("dispatch read shows a wait reason as the reader's answer holds it", () => {
  test("a reader who sees the named issue reads both reasons whole", () => {
    const lines = readAs(
      `Waiting on ${HIDDEN} to merge`,
      `Waiting on dispatch://${HIDDEN}`,
      `Waiting on ${HIDDEN} to merge`
    );
    expect(rowOf(lines, "Task waits:", NATIVE_ID)).toContain(
      JSON.stringify(`Waiting on ${HIDDEN} to merge`)
    );
    expect(rowOf(lines, "Retained waits:", RETAINED_ID)).toContain(
      JSON.stringify(`Waiting on dispatch://${HIDDEN}`)
    );
    expect(lines.join("\n")).not.toContain(WITHHELD);
  });

  test("a reader who may not see the named issue reads both rows with the reasons withheld", () => {
    const lines = readAs(WITHHELD, WITHHELD, WITHHELD);
    expect(rowOf(lines, "Task waits:", NATIVE_ID)).toContain(JSON.stringify(WITHHELD));
    expect(rowOf(lines, "Retained waits:", RETAINED_ID)).toContain(JSON.stringify(WITHHELD));
    expect(lines.join("\n")).not.toContain(HIDDEN);
  });

  test("a workflow answer without shown_waiting_on prints the native reason withheld, never its waiting_on", () => {
    const lines = readAs(`Waiting on ${HIDDEN} to merge`, "Waiting on the test results", undefined);
    expect(rowOf(lines, "Task waits:", NATIVE_ID)).toContain(JSON.stringify(WITHHELD));
    expect(lines.join("\n")).not.toContain(HIDDEN);
  });

  test("a workflow answer prints the native shown_waiting_on in place of its waiting_on", () => {
    const shown = "Waiting on a build result";
    const lines = readAs(`Waiting on ${HIDDEN} to merge`, "Waiting on the test results", shown);
    expect(rowOf(lines, "Task waits:", NATIVE_ID)).toContain(JSON.stringify(shown));
    expect(lines.join("\n")).not.toContain(HIDDEN);
  });
});
