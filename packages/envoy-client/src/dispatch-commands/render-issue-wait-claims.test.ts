import { describe, expect, test } from "bun:test";
import type { IssueReadV2, IssueWorkflowSnapshot } from "@legion/contracts/dispatch-api-v2";
import { issueReadBody } from "../__tests__/dispatch-command-surface-responses";
import { issueSummary } from "./render-issue";

const TASK = "ABC-1/plan-md#check";
const ATTEMPT = "20270101-0000-4000-8000-000000000031";
const FIRST = "20270101-0000-4000-8000-000000000021";
const SECOND = "20270101-0000-4000-8000-000000000022";
const REASON = "the integration job";

const issue = issueReadBody("ABC-1", [
  "artifacts",
  "open_asks",
  "progress",
  "reach",
]) as unknown as Parameters<typeof issueSummary>[0];

type Launch = { launch: number; session: string };
type Claim = { task: string; attempt: string; launch: number; session: string; claim: string };
type NativeWait = IssueWorkflowSnapshot["people"]["waits"][number];

function nativeWait(id: string, { launch, session }: Launch): NativeWait {
  return {
    id,
    current: true,
    task_wait: {
      id,
      task_key: TASK,
      attempt: ATTEMPT,
      launch,
      session,
      waiting_on: REASON,
      shown_waiting_on: REASON,
      declared_at: "2027-01-01T02:02:00Z",
      wake_at: "2027-01-01T05:00:00Z",
      current: true,
    },
  } as unknown as NativeWait;
}

function claimOf({ launch, session }: Launch, claim: string): Claim {
  return { task: TASK, attempt: ATTEMPT, launch, session, claim };
}

function nativeLines(legion: IssueReadV2 | string, ...waits: NativeWait[]): string[] {
  const workflow = { issue: "ABC-1", people: { waits } } as unknown as IssueWorkflowSnapshot;
  const lines = issueSummary(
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
  const start = lines.indexOf("Task waits:");
  expect(start).toBeGreaterThanOrEqual(0);
  return lines.slice(start + 1, start + 1 + waits.length);
}

function legionWith(claims: Claim[] | undefined): IssueReadV2 {
  return {
    legion: {
      configured: true,
      state: null,
      retained_waits: [],
      ...(claims === undefined ? {} : { task_launch_claims: claims }),
    },
  } as unknown as IssueReadV2;
}

const first: Launch = { launch: 1, session: "first-worker" };
const second: Launch = { launch: 2, session: "second-worker" };

describe("dispatch read names the claim of each native task wait", () => {
  test("the native line names the claim of the launch that declared the wait, right after its session", () => {
    const [line] = nativeLines(legionWith([claimOf(first, "legion-abc-abc-1-tester")]), nativeWait(FIRST, first));
    expect(line).toBe(
      `- ${TASK} · attempt ${ATTEMPT} · launch 1 · session first-worker · claim legion-abc-abc-1-tester · wait ${FIRST} · "${REASON}" · declared 2027-01-01T02:02:00Z · due 2027-01-01T05:00:00Z`
    );
  });

  test("two native waits with the same reason each name their own launch's claim", () => {
    const claims = [claimOf(second, "legion-abc-abc-1-reviewer"), claimOf(first, "legion-abc-abc-1-tester")];
    const lines = nativeLines(legionWith(claims), nativeWait(FIRST, first), nativeWait(SECOND, second));
    expect(lines[0]).toContain(`session first-worker · claim legion-abc-abc-1-tester · wait ${FIRST} ·`);
    expect(lines[1]).toContain(`session second-worker · claim legion-abc-abc-1-reviewer · wait ${SECOND} ·`);
  });

  test("a legion read without the list says the claim is unavailable", () => {
    const [line] = nativeLines(legionWith(undefined), nativeWait(FIRST, first));
    expect(line).toContain(`session first-worker · claim unavailable · wait ${FIRST} ·`);
  });

  test("a legion read that failed says the claim is unavailable", () => {
    const [line] = nativeLines("unavailable", nativeWait(FIRST, first));
    expect(line).toContain(`session first-worker · claim unavailable · wait ${FIRST} ·`);
  });

  test("a list that names no launch of the wait says the claim is unknown", () => {
    const [line] = nativeLines(legionWith([]), nativeWait(FIRST, first));
    expect(line).toContain(`session first-worker · claim unknown · wait ${FIRST} ·`);
  });

  test("a claim of another launch or session of the attempt is not taken for the wait's own", () => {
    const claims = [
      claimOf({ launch: 1, session: "second-worker" }, "legion-abc-abc-1-session-twin"),
      claimOf({ launch: 2, session: "first-worker" }, "legion-abc-abc-1-launch-twin"),
      { ...claimOf(first, "legion-abc-abc-1-other-attempt"), attempt: "20270101-0000-4000-8000-000000000099" },
      { ...claimOf(first, "legion-abc-abc-1-other-task"), task: "ABC-1/plan-md#build" },
    ];
    const [line] = nativeLines(legionWith(claims), nativeWait(FIRST, first));
    expect(line).toContain(`session first-worker · claim unknown · wait ${FIRST} ·`);
  });
});
