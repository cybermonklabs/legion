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
  type SessionCheckIns,
} from "../src/dispatch-http";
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

function clientAnswering(answer: (call: FakeDispatchCall) => Response) {
  const fake = fakeDispatchFetch({
    handler: (call) => {
      const response = answer(call);
      const key = call.headers.get(IDEMPOTENCY_KEY_HEADER);
      if (key !== null) response.headers.set(IDEMPOTENCY_KEY_HEADER, key);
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

describe("the check-in calls", () => {
  test("sessionCheckIns reads the check-ins that name the session", async () => {
    const answer: SessionCheckIns = {
      now: NOW,
      check_ins: [
        {
          id: CHECK_IN,
          issue_key: "ABC-1",
          thread_id: THREAD,
          thread_url: `dispatch://ABC-1/comment/${THREAD}`,
          state: "active",
          issue_open: true,
          interval_hours: 2,
          prompt: PROMPT,
          next_due_at: "2026-06-01T13:00:00Z",
        },
      ],
    };
    const { client, calls } = clientAnswering(() => Response.json(answer));

    expect(await client.sessionCheckIns(SESSION)).toEqual(answer);
    expect(sent(calls)).toEqual([`GET /api/v2/agents/${SESSION}/check-ins`]);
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

  test("recordCheckInReminder throws an answer that is no check-in refusal, as the other calls do", async () => {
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
      ["409 CHECK_IN_NOT_DUE without due_at", 409, { code: "CHECK_IN_NOT_DUE", error: "not due" }],
      ["409 SOMETHING_NEW", 409, { code: "SOMETHING_NEW", error: "a refusal unknown here" }],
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
});
