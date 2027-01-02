import { describe, expect, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { BEFORE_THE_FILTER, WITH_THE_FILTER } from "../../test/check-in-answers";
import { issueReadBody } from "../__tests__/dispatch-command-surface-responses";
import { bearerCredential } from "../bearer";
import { DispatchClient, type IssueCheckIn } from "../dispatch-http";
import { LEFT_OUT, ReadCut } from "./as-of";
import { type CheckInRead, issueSummary, readIssueCheckIn } from "./render-issue";

const NOW = "2026-06-01T12:00:00Z";
const SESSION = "01a01111-2222-7333-4444-555555555555";
const OTHER_SESSION = "01a06666-7777-7888-9999-000000000000";
const THREADS = [
  "5a660655-04ad-4ce0-8a9b-93dd03c412b7",
  "6b771766-15be-4df1-9b0c-a4ee14d523c8",
  "7c882877-26cf-4e02-8c1d-b5ff25e634d9",
  "8d993988-37d0-4f13-9d2e-c60036f745ea",
] as const;
const NOT_GIVEN = "Check-in: not shown: this Dispatch does not give an issue's check-in";

const issue = issueReadBody("ABC-1", [
  "artifacts",
  "open_asks",
  "progress",
  "reach",
]) as unknown as Parameters<typeof issueSummary>[0];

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
    prompt: "What merged since the last check-in?",
    next_due_at: "2026-06-01T13:00:00Z",
    now: NOW,
    mark: { kind: "", since: null },
    ...fields,
  };
}

function summaryWith(read: CheckInRead): string[] {
  return issueSummary(
    issue,
    [],
    { refusal: "unavailable", incoming: "unavailable" },
    [],
    [],
    "unavailable",
    undefined,
    "unavailable",
    "unavailable",
    undefined,
    undefined,
    read
  ).split("\n");
}

function checkInLines(lines: readonly string[]): string[] {
  const start = lines.findIndex((line) => line.startsWith("Check-in:"));
  if (start === -1) return [];
  expect(lines[start - 1], "the line follows the open asks").toBe("- none");
  expect(lines[start - 2]).toBe("Open asks:");
  return lines.slice(start, lines.indexOf("References:", start));
}

function clientAnswering(
  answer: { readonly status: number; readonly body: unknown; readonly content_type?: string },
  requests: string[] = []
): DispatchClient {
  return new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    (async (input: string | URL | Request) => {
      const url = new URL(String(input));
      requests.push(url.pathname + url.search);
      return new Response(JSON.stringify(answer.body), {
        status: answer.status,
        headers: { "Content-Type": answer.content_type ?? "application/json" },
      });
    }) as typeof fetch,
    { sleep: async () => undefined }
  );
}

describe("the check-in line of dispatch read --issue", () => {
  test("shows the agent, the interval, the next due time and a Silent or Not reminded mark", () => {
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
          mark: { kind: "paused", since: null },
        },
        `Check-in: dispatch://ABC-1/comment/${THREADS[2]} · ${SESSION} (Ship the check-ins) · every 2 h · paused`,
      ],
      [
        { thread_id: THREADS[3], interval_hours: 24 },
        `Check-in: dispatch://ABC-1/comment/${THREADS[3]} · ${SESSION} (Ship the check-ins) · every 24 h · active · next due 2026-06-01T13:00:00Z`,
      ],
    ];
    for (const [fields, line] of rows) {
      expect(checkInLines(summaryWith({ check_in: checkIn(fields) }))).toEqual([line]);
    }
  });

  test("reads the check-in from the issue read with include=check_in, as Dispatch answers it", async () => {
    const requests: string[] = [];
    const read = await readIssueCheckIn(
      clientAnswering(WITH_THE_FILTER.issue_read, requests),
      "ANS-1",
      undefined
    );
    const { check_in: answered } = WITH_THE_FILTER.issue_read.body;

    expect(requests).toEqual(["/api/v2/issues/ANS-1?include=check_in"]);
    expect(checkInLines(summaryWith(read))).toEqual([
      `Check-in: dispatch://ANS-1/comment/${answered.thread_id} · ${answered.session_id} · every 2 h · active · next due ${answered.next_due_at}`,
    ]);
  });

  test("a check-in that Dispatch gives without its mark still gets its line", async () => {
    const { mark: _, ...withoutMark } = WITH_THE_FILTER.issue_read.body.check_in;
    const read = await readIssueCheckIn(
      clientAnswering({
        status: 200,
        body: { ...WITH_THE_FILTER.issue_read.body, check_in: withoutMark },
      }),
      "ANS-1",
      undefined
    );

    expect(checkInLines(summaryWith(read))).toEqual([
      `Check-in: dispatch://ANS-1/comment/${withoutMark.thread_id} · ${withoutMark.session_id} · every 2 h · active · next due ${withoutMark.next_due_at}`,
    ]);
  });

  test("an issue without a check-in has no line, and a failed read is named", async () => {
    expect(checkInLines(summaryWith({ check_in: null }))).toEqual([]);

    const refused = await readIssueCheckIn(
      clientAnswering({
        status: 403,
        body: { code: "FORBIDDEN", error: "this token reads no issue" },
      }),
      "ABC-1",
      undefined
    );
    const [line, ...rest] = checkInLines(summaryWith(refused));
    expect(rest).toEqual([]);
    expect(line).toStartWith("Check-in: unavailable: ");
    expect(line).toContain("this token reads no issue");
  });

  test("a Dispatch that does not give an issue's check-in gets plain words, not an empty line", async () => {
    const answers = [
      ["refuses include=check_in", BEFORE_THE_FILTER.issue_read],
      ["answers without the member", { status: 200, body: { key: "ABC-1" } }],
      [
        "refuses include as an unknown key",
        {
          status: 400,
          body: { code: "QUERY_KEY_UNKNOWN", error: "unknown key", key: "include", declared: [] },
        },
      ],
      [
        "has no v2 issue read",
        {
          status: 404,
          body: { code: "NOT_FOUND", error: `${NO_ROUTE_MESSAGE_PREFIX}GET /api/v2/issues/ANS-1` },
        },
      ],
    ] as const;
    for (const [label, answer] of answers) {
      const read = await readIssueCheckIn(clientAnswering(answer), "ANS-1", undefined);
      expect(checkInLines(summaryWith(read)), label).toEqual([NOT_GIVEN]);
    }
  });

  test("a read at a past time leaves the check-in out and asks nothing", async () => {
    const requests: string[] = [];
    const cut = new ReadCut(NOW);
    const read = await readIssueCheckIn(
      clientAnswering({ status: 200, body: {} }, requests),
      "ABC-1",
      cut
    );

    expect(checkInLines(summaryWith(read))).toEqual([`Check-in: left out at ${NOW}`]);
    expect(requests).toEqual([]);
    expect(cut.line()).toBe(`Left out at ${NOW}: ${LEFT_OUT.checkIn}`);
  });
});
