import { describe, expect, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { bearerCredential } from "../src/bearer";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  type DispatchWriteRetry,
} from "../src/dispatch-http";
import { type FakeDispatchCall, fakeDispatchFetch } from "./fake-dispatch";
import { type KeyedLayerOptions, keyedLayer } from "./keyed-layer";

const SESSION = "01a01111-2222-7333-4444-555555555555";
const ISSUE = "ABC-1";
const CHECK_IN = "c1d2e3f4-0000-4000-8000-000000000001";
const THREAD = "5a660655-04ad-4ce0-8a9b-93dd03c412b7";
const NOW = "2026-06-01T12:00:00Z";
const DUE = "2026-06-01T11:00:00.123456Z";
const NEXT_DUE = "2026-06-01T14:00:00.123456Z";
const REMINDER_KEY = "timer-ABC-1-reminder-01A";
const PROMPT = "What merged or reached production since the last check-in? Give links.";
const CHECK_IN_VIEW = {
  id: CHECK_IN,
  thread_id: THREAD,
  owner: "owner@example.com",
  session_id: SESSION,
  session_title: "Ship the check-ins",
  state: "active",
  interval_hours: 2,
  prompt: PROMPT,
  next_due_at: NEXT_DUE,
  now: NOW,
  mark: { kind: "silent", since: "2026-06-01T11:00:00Z" },
} as const;
const REMINDER = {
  id: "d1e2f3a4-0000-4000-8000-000000000002",
  due_at: DUE,
  recorded_at: NOW,
  message: `Check-in for the thread dispatch://ABC-1/comment/${THREAD}.\n\n${PROMPT}`,
};
const RECORD_BODY = {
  check_in_reminder: { check_in_id: CHECK_IN, due_at: DUE },
  actor: { kind: "session", id: SESSION },
};
const ISSUE_READ = `/api/v2/issues/${ISSUE}`;
const ISSUE_LIST = `/api/v2/issues?check_in=${SESSION}&include=check_in&limit=250`;

function clientAnswering(
  answer: (call: FakeDispatchCall) => Response,
  writeRetry: Partial<DispatchWriteRetry> = {},
  keyedOptions?: KeyedLayerOptions
) {
  const fake = fakeDispatchFetch({ handler: answer });
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    keyedLayer(fake.fetchImpl, keyedOptions) as typeof fetch,
    {
      sleep: async () => undefined,
      writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => undefined, ...writeRetry },
    }
  );
  return { client, calls: fake.calls };
}

function sent(calls: readonly FakeDispatchCall[]): string[] {
  return calls.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`);
}

async function recordAnswered(status: number, body: object) {
  const { client } = clientAnswering(() => Response.json(body, { status }));
  return await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE);
}

describe("the check-in calls", () => {
  test("issueCheckIn reads the issue with the check-in included", async () => {
    const { client, calls } = clientAnswering(() =>
      Response.json({ key: ISSUE, check_in: CHECK_IN_VIEW })
    );
    expect(await client.issueCheckIn(ISSUE)).toEqual({
      check_in: { ...CHECK_IN_VIEW, issue_key: ISSUE },
    });
    expect(sent(calls)).toEqual([`GET ${ISSUE_READ}?include=check_in`]);
  });

  test.each(["next link", "offset"])(
    "sessionCheckIns reads all pages using the %s",
    async (paging) => {
      const next = paging === "next link" ? `${ISSUE_LIST}&page_token=two%2B%2F` : undefined;
      const last = paging === "next link" ? null : undefined;
      const { client, calls } = clientAnswering((call) => {
        if (call.url.searchParams.has("page_token") || call.url.searchParams.has("offset")) {
          return Response.json({
            items: [
              {
                key: "ABC-2",
                check_in: { ...CHECK_IN_VIEW, id: "second", state: "paused", next_due_at: null },
              },
            ],
            next: last,
            total: 2,
            offset: 1,
          });
        }
        return Response.json({
          items: [{ key: ISSUE, check_in: CHECK_IN_VIEW }],
          next,
          total: 2,
          offset: 0,
        });
      });

      const listed = await client.sessionCheckIns(SESSION);
      expect(
        listed.check_ins.map(({ id, issue_key, next_due_at, now }) => ({
          id,
          issue_key,
          next_due_at,
          now,
        }))
      ).toEqual([
        { id: CHECK_IN, issue_key: ISSUE, next_due_at: NEXT_DUE, now: NOW },
        { id: "second", issue_key: "ABC-2", next_due_at: null, now: NOW },
      ]);
      expect(sent(calls)).toEqual([`GET ${ISSUE_LIST}`, `GET ${next ?? `${ISSUE_LIST}&offset=1`}`]);
    }
  );

  test("sessionCheckIns accepts a null items member on an empty page", async () => {
    const { client, calls } = clientAnswering(() =>
      Response.json({ items: null, total: 0, limit: 250, offset: 0 })
    );
    expect(await client.sessionCheckIns(SESSION)).toEqual({ check_ins: [] });
    expect(sent(calls)).toEqual([`GET ${ISSUE_LIST}`]);
  });

  test("sessionCheckIns refuses an offset walk that repeats a row and misses another", async () => {
    const { client, calls } = clientAnswering((call) =>
      Response.json({
        items: [{ key: ISSUE, check_in: CHECK_IN_VIEW }],
        total: 2,
        offset: Number(call.url.searchParams.get("offset") ?? 0),
      })
    );

    await expect(client.sessionCheckIns(SESSION)).rejects.toThrow("The list kept changing");
    expect(sent(calls)).toEqual([`GET ${ISSUE_LIST}`, `GET ${ISSUE_LIST}&offset=1`]);
  });

  test.each([false, true])(
    "recordCheckInReminder sends one unkeyed PATCH with the exact due time and preserves repeated=%s",
    async (repeated) => {
      const reminder = { ...REMINDER, repeated };
      const { client, calls } = clientAnswering(() =>
        Response.json({ key: ISSUE, check_in: CHECK_IN_VIEW, check_in_reminder: reminder })
      );

      expect(await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, null)).toEqual({
        kind: "recorded",
        reminder,
        next_due_at: NEXT_DUE,
        now: NOW,
      });
      expect(sent(calls)).toEqual([`PATCH ${ISSUE_READ}`]);
      expect(calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBeNull();
      expect(JSON.parse(calls[0]?.body ?? "")).toEqual(RECORD_BODY);
    }
  );

  test("recordCheckInReminder does not retry an unkeyed PATCH after a connection reset", async () => {
    const { client, calls } = clientAnswering(() => {
      throw Object.assign(new TypeError("The socket connection was closed"), {
        code: "ECONNRESET",
      });
    });

    await expect(
      client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, null)
    ).rejects.toThrow();
    expect(sent(calls)).toEqual([`PATCH ${ISSUE_READ}`]);
    expect(calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBeNull();
    expect(JSON.parse(calls[0]?.body ?? "")).toEqual(RECORD_BODY);
  });

  test("recordCheckInReminder retries the same keyed PATCH and keeps the saved ownership grant", async () => {
    const reminder = { ...REMINDER, repeated: false };
    let first = true;
    const { client, calls } = clientAnswering(() => {
      if (first) {
        first = false;
        throw Object.assign(new TypeError("The socket connection was closed"), {
          code: "ECONNRESET",
        });
      }
      return Response.json(
        { key: ISSUE, check_in: CHECK_IN_VIEW, check_in_reminder: reminder },
        {
          headers: { [IDEMPOTENCY_KEY_HEADER]: REMINDER_KEY, [IDEMPOTENCY_REPLAYED_HEADER]: "?1" },
        }
      );
    });

    expect(await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, REMINDER_KEY)).toEqual(
      {
        kind: "recorded",
        reminder,
        next_due_at: NEXT_DUE,
        now: NOW,
      }
    );
    expect(sent(calls)).toEqual([`PATCH ${ISSUE_READ}`, `PATCH ${ISSUE_READ}`]);
    expect(calls.map(({ headers }) => headers.get(IDEMPOTENCY_KEY_HEADER))).toEqual([
      REMINDER_KEY,
      REMINDER_KEY,
    ]);
    expect(JSON.parse(calls[0]?.body ?? "")).toEqual(RECORD_BODY);
    expect(calls[1]?.body).toBe(calls[0]?.body);
  });

  test.each([undefined, null, "false"])(
    "recordCheckInReminder rejects a successful reminder with repeated=%s",
    async (repeated) => {
      const body = {
        key: ISSUE,
        check_in: CHECK_IN_VIEW,
        check_in_reminder: { ...REMINDER, repeated },
      };
      await expect(recordAnswered(200, body)).rejects.toThrow();

      const { client, calls } = clientAnswering(() =>
        Response.json(body, { headers: { [IDEMPOTENCY_KEY_HEADER]: REMINDER_KEY } })
      );
      await expect(
        client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, REMINDER_KEY)
      ).rejects.toThrow();
      expect(sent(calls)).toEqual([`PATCH ${ISSUE_READ}`]);
    }
  );

  test.each([
    [IDEMPOTENCY_KEY_COMMITTED, "answer_lost", 409, false],
    [IDEMPOTENCY_ANSWER_NOT_KEPT, "answer_unavailable", 200, true],
  ] as const)(
    "recordCheckInReminder maps %s to %s with the echoed key",
    async (code, kind, status, replayed) => {
      const answer = (key?: string) =>
        Response.json(
          { code, error: "Dispatch has no kept answer for this request" },
          {
            status,
            headers: {
              ...(replayed ? { [IDEMPOTENCY_REPLAYED_HEADER]: "?1" } : {}),
              ...(key === undefined ? {} : { [IDEMPOTENCY_KEY_HEADER]: key }),
            },
          }
        );
      const { client, calls } = clientAnswering(() => answer(REMINDER_KEY));
      expect(
        await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, REMINDER_KEY)
      ).toEqual({ kind });
      expect(sent(calls)).toEqual([`PATCH ${ISSUE_READ}`]);
      expect(calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBe(REMINDER_KEY);

      for (const wrongKey of [undefined, "another-process-key"]) {
        const { client } = clientAnswering(() => answer(wrongKey), {}, { namesNoKey: true });
        await expect(
          client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, REMINDER_KEY)
        ).rejects.toThrow();
      }
      const { client: unkeyed } = clientAnswering(() => answer(REMINDER_KEY));
      await expect(
        unkeyed.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, null)
      ).rejects.toThrow();
    }
  );

  test("recordCheckInReminder returns in_flight when an earlier keyed attempt is still running", async () => {
    const { client, calls } = clientAnswering(
      () =>
        Response.json(
          {
            code: IDEMPOTENCY_KEY_IN_FLIGHT,
            error: "an earlier request with this key is still running",
          },
          { status: 409, headers: { [IDEMPOTENCY_KEY_HEADER]: REMINDER_KEY } }
        ),
      { now: () => 0, lastAskAt: 0, runWithinMs: 0 }
    );

    expect(await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, REMINDER_KEY)).toEqual(
      {
        kind: "in_flight",
      }
    );
    expect(sent(calls)).toEqual([`PATCH ${ISSUE_READ}`]);
    expect(calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBe(REMINDER_KEY);
  });

  test.each([undefined, null, REMINDER_KEY])(
    "recordCheckInReminder honors an aborted signal with key=%s",
    async (key) => {
      const { client, calls } = clientAnswering(() => Response.json({}));
      const controller = new AbortController();
      controller.abort();
      await expect(
        client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE, key, controller.signal)
      ).rejects.toThrow();
      expect(calls).toHaveLength(0);
    }
  );

  test.each([
    [{ id: "replacement" }, { kind: "replaced" }],
    [{ session_id: "another-session" }, { kind: "refused", code: "CHECK_IN_OTHER_SESSION" }],
  ] as const)(
    "a successful record answer does not deliver when the check-in changed to %o",
    async (change, expected) => {
      const { client } = clientAnswering(() =>
        Response.json({
          key: ISSUE,
          check_in: { ...CHECK_IN_VIEW, ...change },
          check_in_reminder: { ...REMINDER, repeated: false },
        })
      );

      expect(await client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE)).toEqual(expected);
    }
  );

  test("an unknown list query or an ignored patch disables check-ins", async () => {
    const { client, calls } = clientAnswering(({ method }) =>
      method === "GET"
        ? Response.json(
            { code: "QUERY_KEY_UNKNOWN", error: "unknown query key check_in" },
            { status: 400 }
          )
        : Response.json({ key: ISSUE })
    );
    await expect(client.sessionCheckIns(SESSION)).rejects.toThrow(
      "Dispatch does not support check-ins"
    );
    await expect(client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE)).rejects.toThrow(
      "Dispatch does not support check-ins"
    );
    expect(sent(calls)).toEqual([`GET ${ISSUE_LIST}`, `PATCH ${ISSUE_READ}`]);
  });

  test("recordCheckInReminder maps schedule changes and final refusals", async () => {
    expect(
      await recordAnswered(409, {
        code: "CHECK_IN_NOT_DUE",
        error: "the due time moved",
        due_at: NEXT_DUE,
        now: NOW,
      })
    ).toEqual({ kind: "not_due", due_at: NEXT_DUE, now: NOW });

    for (const [status, code] of [
      [403, "CHECK_IN_OTHER_SESSION"],
      [403, "PROJECT_SCOPE"],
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

  test("recordCheckInReminder throws malformed or unexpected answers", async () => {
    for (const [status, body] of [
      [409, { code: "CHECK_IN_NOT_DUE", error: "not due" }],
      [409, { code: "SOMETHING_NEW", error: "a refusal unknown here" }],
      [500, { code: "INTERNAL", error: "internal server error" }],
      [
        200,
        {
          key: ISSUE,
          check_in: CHECK_IN_VIEW,
          check_in_reminder: { ...REMINDER, message: undefined, repeated: false },
        },
      ],
    ] as const) {
      await expect(recordAnswered(status, body)).rejects.toThrow();
    }
    const { client } = clientAnswering(() => {
      throw new TypeError("fetch failed");
    });
    await expect(client.recordCheckInReminder(SESSION, ISSUE, CHECK_IN, DUE)).rejects.toThrow();
  });
});
