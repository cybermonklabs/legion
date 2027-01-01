import { describe, expect, test } from "bun:test";
import type { DispatchEvent, IssueDetails } from "@legion/contracts";
import { AT, issueBody } from "../__tests__/dispatch-command-surface-responses";
import { bearerCredential } from "../bearer";
import { DispatchClient, type IssueCheckIn, type IssueCheckInRead } from "../dispatch-http";
import { LEFT_OUT, ReadCut } from "./as-of";
import { issueSummary, logSummary, readIssueCheckIn } from "./render-issue";

const NOW = "2026-06-01T12:00:00Z";
const SESSION = "01a01111-2222-7333-4444-555555555555";
const OTHER_SESSION = "01a06666-7777-7888-9999-000000000000";
const THREADS = [
  "5a660655-04ad-4ce0-8a9b-93dd03c412b7",
  "6b771766-15be-4df1-9b0c-a4ee14d523c8",
  "7c882877-26cf-4e02-8c1d-b5ff25e634d9",
  "8d993988-37d0-4f13-9d2e-c60036f745ea",
] as const;
const PROMPT = "What merged or reached production since the last check-in? Give links.";

const issue = issueBody("ABC-1") as unknown as IssueDetails;

function checkIn(fields: Partial<IssueCheckIn>): IssueCheckIn {
  return {
    id: "c1d2e3f4-0000-4000-8000-000000000001",
    issue_key: "ABC-1",
    thread_id: THREADS[0],
    owner: "owner@example.com",
    session_id: SESSION,
    session_title: "Ship the check-ins",
    state: "active",
    interval_hours: 2,
    prompt: PROMPT,
    next_due_at: "2026-06-01T13:00:00Z",
    now: NOW,
    mark: { kind: "", since: null },
    ...fields,
  };
}

function summaryWith(read: IssueCheckInRead | string | undefined): string[] {
  return issueSummary(
    issue,
    [],
    { refusal: "unavailable", incoming: "unavailable" },
    [],
    "unavailable",
    undefined,
    "unavailable",
    undefined,
    undefined,
    read
  ).split("\n");
}

function clientAnswering(status: number, body: object, requests: string[] = []): DispatchClient {
  return new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    (async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      requests.push(url.pathname + url.search);
      return Response.json(body, { status });
    }) as typeof fetch,
    { sleep: async () => undefined }
  );
}

function checkInSection(lines: readonly string[]): string[] {
  const start = lines.findIndex((line) => line.startsWith("Check-in:"));
  if (start === -1) return [];
  expect(lines[start - 1], "the line follows the open asks").toBe("- none");
  expect(lines[start - 2]).toBe("Open asks:");
  return lines.slice(start, lines.indexOf("References:", start));
}

function event(seq: number, type: string, actor: object, payload: object): DispatchEvent {
  return {
    id: seq,
    issue_key: "ABC-1",
    seq,
    type,
    actor,
    notify: false,
    created_at: AT,
    payload,
  } as unknown as DispatchEvent;
}

describe("render-issue check-in", () => {
  test("issue summary shows the issue's check-in on one line with its mark", () => {
    const rows: [Partial<IssueCheckIn>, string][] = [
      [
        { mark: { kind: "silent", since: "2026-06-01T09:00:00Z" } },
        `Check-in: dispatch://ABC-1/comment/${THREADS[0]} · ${SESSION} (Ship the check-ins) · every 2 h · active · next due 2026-06-01T13:00:00Z · Silent 3 h`,
      ],
      [
        {
          thread_id: THREADS[1],
          session_id: OTHER_SESSION,
          session_title: "",
          interval_hours: 4,
          next_due_at: "2026-06-01T09:50:00Z",
          mark: { kind: "not_reminded", since: "2026-06-01T09:50:00Z" },
        },
        `Check-in: dispatch://ABC-1/comment/${THREADS[1]} · ${OTHER_SESSION} · every 4 h · active · next due 2026-06-01T09:50:00Z · Not reminded 2 h 10 min`,
      ],
      [
        {
          thread_id: THREADS[2],
          state: "paused",
          next_due_at: null,
          mark: { kind: "paused", since: "2026-06-01T08:00:00Z" },
        },
        `Check-in: dispatch://ABC-1/comment/${THREADS[2]} · ${SESSION} (Ship the check-ins) · every 2 h · paused`,
      ],
      [
        { thread_id: THREADS[3], interval_hours: 24 },
        `Check-in: dispatch://ABC-1/comment/${THREADS[3]} · ${SESSION} (Ship the check-ins) · every 24 h · active · next due 2026-06-01T13:00:00Z`,
      ],
    ];
    for (const [fields, line] of rows) {
      const read = { check_in: checkIn(fields) };
      expect(checkInSection(summaryWith(read))).toEqual([line]);
    }
  });

  test("issue summary leaves the line out when there is no current check-in", () => {
    expect(checkInSection(summaryWith({ check_in: null }))).toEqual([]);
    expect(checkInSection(summaryWith(undefined))).toEqual([]);
    expect(checkInSection(summaryWith("unavailable: Dispatch answered 500"))).toEqual([
      "Check-in: unavailable: Dispatch answered 500",
    ]);
  });

  test("a Dispatch without check-in support leaves the line out, another failure is named, and a cut leaves the check-in out", async () => {
    const route = "/api/v2/issues/ABC-1?include=check_in";
    const requests: string[] = [];
    const older = clientAnswering(200, { key: "ABC-1" }, requests);
    expect(await readIssueCheckIn(older, "ABC-1", undefined)).toBeUndefined();
    expect(requests).toEqual([route]);

    const olderWithInclude = clientAnswering(400, {
      code: "INVALID_QUERY",
      error: 'include takes billing_owner_email; "check_in" is none of them',
    });
    expect(await readIssueCheckIn(olderWithInclude, "ABC-1", undefined)).toBeUndefined();

    const refused = clientAnswering(403, { code: "FORBIDDEN", error: "this token reads no issue" });
    const [line, ...rest] = checkInSection(
      summaryWith(await readIssueCheckIn(refused, "ABC-1", undefined))
    );
    expect(rest).toEqual([]);
    expect(line).toStartWith("Check-in: unavailable: ");
    expect(line).toContain("this token reads no issue");

    const atCutRequests: string[] = [];
    const cut = new ReadCut(NOW);
    const atCut = await readIssueCheckIn(clientAnswering(200, {}, atCutRequests), "ABC-1", cut);
    expect(checkInSection(summaryWith(atCut))).toEqual([`Check-in: left out at ${NOW}`]);
    expect(atCutRequests).toEqual([]);
    expect(cut.line()).toBe(`Left out at ${NOW}: ${LEFT_OUT.checkIn}`);
  });

  test("the event log shows check-in events", () => {
    const events = [
      event(
        5,
        "check_in.reminded",
        { kind: "session", id: SESSION },
        {
          check_in_id: "c1d2e3f4-0000-4000-8000-000000000001",
          thread_id: THREADS[0],
          session_id: SESSION,
          due_at: "2026-06-01T10:00:00Z",
          recorded_at: "2026-06-01T10:00:01Z",
          text: "What merged since the last check-in?\nGive links.",
        }
      ),
      event(
        6,
        "check_in.changed",
        { kind: "user", id: "owner@example.com" },
        {
          check_in_id: "c1d2e3f4-0000-4000-8000-000000000001",
          thread_id: THREADS[0],
          session_id: OTHER_SESSION,
          previous_session_id: SESSION,
          state: "active",
          change: "agent",
        }
      ),
    ];

    expect(logSummary(issue, events).split("\n")).toEqual([
      "Key: ABC-1",
      "Events:",
      `- #5 check_in.reminded · session ${SESSION} · ${AT} · check-in for ${SESSION}: What merged since the last check-in?`,
      `- #6 check_in.changed · user owner@example.com · ${AT} · agent · ${OTHER_SESSION}`,
    ]);
  });
});
