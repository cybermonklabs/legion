import { describe, expect, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { bearerCredential } from "../src/bearer";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  type RecordReminderResult,
  type SessionCheckIn,
} from "../src/dispatch-http";
import { BEFORE_THE_FILTER, WITH_THE_FILTER } from "./check-in-answers";
import { type FakeDispatchCall, fakeDispatchFetch } from "./fake-dispatch";

const SESSION = "01a01111-2222-7333-4444-555555555555";
const ISSUE = "ABC-1";
const CHECK_IN = "c1d2e3f4-0000-4000-8000-000000000001";
const THREAD = "5a660655-04ad-4ce0-8a9b-93dd03c412b7";
const NOW = "2026-06-01T12:00:00Z";
const PROMPT = "What merged or reached production since the last check-in? Give links.";
const NO_WAITS = {
  sleep: async () => undefined,
  writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => undefined },
};

function clientAnswering(
  answer: (call: FakeDispatchCall) => Response,
  { echoKey = true }: { readonly echoKey?: boolean } = {}
) {
  const fake = fakeDispatchFetch({
    handler: (call) => {
      const response = answer(call);
      const key = call.headers.get(IDEMPOTENCY_KEY_HEADER);
      if (key !== null && echoKey) response.headers.set(IDEMPOTENCY_KEY_HEADER, key);
      return response;
    },
  });
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    fake.fetchImpl,
    NO_WAITS
  );
  return { client, calls: fake.calls };
}

function sent(calls: readonly FakeDispatchCall[]): string[] {
  return calls.map((call) => `${call.method} ${call.url.pathname}`);
}

async function recordAnswered(status: number, body: object): Promise<RecordReminderResult> {
  const { client } = clientAnswering(() => Response.json(body, { status }));
  return await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN);
}

const CAPTURED_SESSION = "session-answers";
const CAPTURED_ISSUE = "ANS-1";

interface Captured {
  readonly status: number;
  readonly content_type: string;
  readonly body: unknown;
}

function capturedResponse({ status, content_type, body }: Captured): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": content_type } });
}

function answersOf(form: typeof BEFORE_THE_FILTER | typeof WITH_THE_FILTER) {
  return (call: FakeDispatchCall): Response => {
    switch (call.url.pathname) {
      case "/api/v2/issues":
        return capturedResponse(form.filter);
      case `/api/v2/agents/${CAPTURED_SESSION}/check-ins`:
        return capturedResponse(form.session_list);
      case `/api/v2/issues/${CAPTURED_ISSUE}`:
        return capturedResponse(form.issue_read);
      default:
        return Response.json({ code: "NOT_FOUND", error: "no such route" }, { status: 404 });
    }
  };
}

function listedRow(
  key: string,
  fields: { readonly closed_at?: string | null },
  checkIn: object | null
) {
  const [row] = WITH_THE_FILTER.filter.body.items;
  return {
    ...row,
    key,
    ...fields,
    check_in: checkIn === null ? null : { ...row.check_in, ...checkIn },
  };
}

function listing(rows: readonly object[]) {
  return (call: FakeDispatchCall): Response => {
    const limit = Number(call.url.searchParams.get("limit"));
    const offset = Number(call.url.searchParams.get("offset"));
    return Response.json({
      items: rows.slice(offset, offset + limit),
      total: rows.length,
      limit,
      offset,
    });
  };
}

function sessionCheckIn(fields: Partial<SessionCheckIn>): SessionCheckIn {
  const { check_in: listed } = WITH_THE_FILTER.filter.body.items[0];
  return {
    id: listed.id,
    issue_key: CAPTURED_ISSUE,
    thread_id: listed.thread_id,
    state: "active",
    issue_open: true,
    interval_hours: 2,
    prompt: listed.prompt,
    next_due_at: listed.next_due_at,
    now: listed.now,
    ...fields,
  };
}

describe("the check-in calls", () => {
  test("sessionCheckIns lists the issues whose check-in names the session, each check-in with its clock", async () => {
    const { client, calls } = clientAnswering(answersOf(WITH_THE_FILTER));

    expect(await client.sessionCheckIns(CAPTURED_SESSION)).toEqual({
      check_ins: [sessionCheckIn({})],
    });
    expect(sent(calls)).toEqual(["GET /api/v2/issues"]);
    expect(calls[0]?.url.searchParams.get("check_in")).toBe(CAPTURED_SESSION);
    expect(calls[0]?.url.searchParams.get("include")).toBe("check_in");
  });

  test("against a Dispatch that refuses the filter as an unknown query key, sessionCheckIns reads the session list", async () => {
    const { client, calls } = clientAnswering(answersOf(BEFORE_THE_FILTER));
    const [listed] = BEFORE_THE_FILTER.session_list.body.check_ins;

    expect(await client.sessionCheckIns(CAPTURED_SESSION)).toEqual({
      check_ins: [
        sessionCheckIn({
          id: listed.id,
          thread_id: listed.thread_id,
          next_due_at: listed.next_due_at,
          now: BEFORE_THE_FILTER.session_list.body.now,
        }),
      ],
    });
    expect(sent(calls)).toEqual([
      "GET /api/v2/issues",
      `GET /api/v2/agents/${CAPTURED_SESSION}/check-ins`,
    ]);
  });

  test("sessionCheckIns reads every page, skips rows whose check-in names no session or another, and takes an issue with closed_at as closed", async () => {
    const filler = Array.from({ length: 200 }, (_, at) => listedRow(`ANS-${at + 2}`, {}, null));
    const rows = [
      listedRow(CAPTURED_ISSUE, {}, {}),
      ...filler,
      listedRow("ANS-300", {}, { session_id: "session-other" }),
      listedRow(
        "ANS-301",
        { closed_at: "2026-12-30T08:00:00Z" },
        { id: "a1b2c3d4-0000-4000-8000-000000000301", next_due_at: null }
      ),
    ];
    const { client, calls } = clientAnswering(listing(rows));

    expect(await client.sessionCheckIns(CAPTURED_SESSION)).toEqual({
      check_ins: [
        sessionCheckIn({}),
        sessionCheckIn({
          id: "a1b2c3d4-0000-4000-8000-000000000301",
          issue_key: "ANS-301",
          issue_open: false,
          next_due_at: null,
        }),
      ],
    });
    expect(calls.map((call) => call.url.searchParams.get("offset"))).toEqual(["0", "199"]);
  });

  test("sessionCheckIns throws another refusal of the filter, and a row that lacks check_in", async () => {
    for (const [label, answer] of [
      [
        "400 INVALID_INPUT",
        () => Response.json({ code: "INVALID_INPUT", error: "no session id" }, { status: 400 }),
      ],
      [
        "400 QUERY_KEY_UNKNOWN of include",
        () =>
          Response.json(
            { code: "QUERY_KEY_UNKNOWN", error: "unknown key", key: "include", declared: [] },
            { status: 400 }
          ),
      ],
      [
        "a row without check_in",
        () => {
          const { check_in: _, ...row } = listedRow(CAPTURED_ISSUE, {}, {});
          return Response.json({ items: [row], total: 1, limit: 200, offset: 0 });
        },
      ],
    ] as const) {
      const { client, calls } = clientAnswering(answer);
      await expect(client.sessionCheckIns(CAPTURED_SESSION), label).rejects.toThrow();
      expect(sent(calls), label).toEqual(["GET /api/v2/issues"]);
    }
  });

  test("recordCheckInReminder names the session and maps 201, 409 CHECK_IN_NOT_DUE and other refusals", async () => {
    const recorded = {
      reminder: {
        id: "d1e2f3a4-0000-4000-8000-000000000002",
        due_at: "2026-06-01T12:00:00Z",
        recorded_at: "2026-06-01T12:00:01Z",
        message: `Check-in for the thread dispatch://ABC-1/comment/${THREAD}. Answer in that thread: dispatch comment --issue ABC-1 --reply-to ${THREAD} --body '<your answer>'\n\n${PROMPT}`,
      },
      next_due_at: "2026-06-01T14:00:01Z",
      now: "2026-06-01T12:00:01Z",
    };
    const { client, calls } = clientAnswering(() => Response.json(recorded, { status: 201 }));
    const key = "078084aa-e2de-44ba-bb9c-d9b6e42a091d";

    expect(await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, key)).toEqual({
      kind: "recorded",
      ...recorded,
    });
    expect(sent(calls)).toEqual(["POST /api/v2/issues/ABC-1/check-in/reminders"]);
    expect(calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBe(key);
    expect(JSON.parse(calls[0]?.body ?? "")).toEqual({
      check_in_id: CHECK_IN,
      actor: { kind: "session", id: SESSION },
    });

    expect(
      await recordAnswered(409, {
        code: "CHECK_IN_NOT_DUE",
        error: "the check-in is not due yet",
        due_at: "2026-06-01T13:00:00Z",
        now: NOW,
      })
    ).toEqual({ kind: "not_due", due_at: "2026-06-01T13:00:00Z", now: NOW });

    for (const [status, code] of [
      [403, "CHECK_IN_OTHER_SESSION"],
      [409, "CHECK_IN_REMOVED"],
      [409, "ISSUE_CLOSED"],
      [409, "CHECK_IN_PAUSED"],
      [404, "CHECK_IN_NOT_FOUND"],
      [404, "ISSUE_NOT_FOUND"],
      [409, "SOMETHING_NEW"],
      [400, "INVALID_INPUT"],
      [403, "OAUTH_SCOPE_REQUIRED"],
      [403, "READ_ONLY_TOKEN"],
      [409, "CHECK_IN_NOT_DUE"],
    ] as const) {
      expect(await recordAnswered(status, { code, error: `refused: ${code}` }), code).toEqual({
        kind: "refused",
        code,
      });
    }
  });

  test.each([
    [IDEMPOTENCY_KEY_COMMITTED, 409, false],
    [IDEMPOTENCY_ANSWER_NOT_KEPT, 200, true],
  ] as const)(
    "recordCheckInReminder reports %s without another request",
    async (code, status, replayed) => {
      const key = "check-in-attempt";
      const { client, calls } = clientAnswering(() =>
        Response.json(
          { code, error: "Dispatch kept no answer to the write" },
          {
            status,
            headers: replayed ? { [IDEMPOTENCY_REPLAYED_HEADER]: "?1" } : {},
          }
        )
      );

      expect(await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, key)).toEqual({
        kind: "answer_unavailable",
      });
      expect(sent(calls)).toEqual(["POST /api/v2/issues/ABC-1/check-in/reminders"]);
      expect(calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBe(key);
    }
  );

  test("recordCheckInReminder throws an answer that Dispatch does not keep under the key, as the other calls do", async () => {
    const withoutMessage = {
      reminder: {
        id: "d1e2f3a4-0000-4000-8000-000000000002",
        due_at: "2026-06-01T12:00:00Z",
        recorded_at: "2026-06-01T12:00:01Z",
        text: PROMPT,
      },
      next_due_at: "2026-06-01T14:00:01Z",
      now: "2026-06-01T12:00:01Z",
    };
    for (const [label, status, body] of [
      ["401 UNAUTHORIZED", 401, { code: "UNAUTHORIZED", error: "the token is not valid" }],
      ["429 RATE_LIMITED", 429, { code: "RATE_LIMITED", error: "slow down" }],
      ["500 INTERNAL", 500, { code: "INTERNAL", error: "internal server error" }],
      ["201 with no message", 201, withoutMessage],
    ] as const) {
      const { client } = clientAnswering(() => Response.json(body, { status }));
      await expect(client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN), label).rejects.toThrow();
    }
    const { client } = clientAnswering(() => {
      throw new TypeError("fetch failed");
    });
    await expect(client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN)).rejects.toThrow();
  });

  test("recordCheckInReminder throws a refusal that does not echo the request's key, since Dispatch kept nothing under it", async () => {
    for (const [status, code] of [
      [403, "READ_ONLY_TOKEN"],
      [403, "CHECK_IN_OTHER_SESSION"],
      [404, "CHECK_IN_NOT_FOUND"],
      [409, "CHECK_IN_PAUSED"],
    ] as const) {
      const { client, calls } = clientAnswering(
        () => Response.json({ code, error: `refused: ${code}` }, { status }),
        { echoKey: false }
      );
      await expect(client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN), code).rejects.toThrow(
        `refused: ${code}`
      );
      expect(sent(calls), code).toEqual(["POST /api/v2/issues/ABC-1/check-in/reminders"]);
    }
  });
});
