import { expect, jest, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { turn } from "@legion/test-fixtures/fake-clock";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { answeredByOlderBuild, DispatchClient, DispatchServiceError } from "../dispatch-http";
import { heldMessages } from "../host/held-messages";

const SESSION = "ses_asked";
const ROW = {
  event_id: "dispatch-7",
  topics: ["notifications.dispatch.issue.CORE-2.>"],
  requested_at: "2026-12-30T12:00:00Z",
};
const HELD = "http://dispatch.test/api/v2/agents/ses_asked";
const NO_PATCH = () =>
  Response.json(
    {
      code: "NO_ROUTE",
      error: `${NO_ROUTE_MESSAGE_PREFIX}PATCH /api/v2/agents/ses_asked`,
      hint: "GET /api/v2 lists every route",
    },
    { status: 404 }
  );

function client(answer: () => Response) {
  const sent: { readonly method: string; readonly url: string; readonly body: unknown }[] = [];
  const dispatch = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("test"),
    keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
      const body = init?.body == null ? undefined : JSON.parse(String(init.body));
      sent.push({ method: init?.method ?? "GET", url: String(input), body });
      return answer();
    }) as typeof fetch,
    { sleep: async () => {} }
  );
  return { dispatch, sent };
}

test("the open unsubscribe requests are read until no next page is named, however few a page holds", async () => {
  const list = "/api/internal/agents/ses_asked/unsubscribe-requests?limit=200";
  const second = { ...ROW, event_id: "dispatch-8" };
  const third = { ...ROW, event_id: "dispatch-9" };
  const pages = [
    { items: [ROW], total: 3, next: `${list}&page_token=after-7` },
    { items: [second], total: 3, next: `${list}&page_token=after-8` },
    { items: [third], total: 3, next: null },
  ];
  const { dispatch, sent } = client(() => Response.json(pages[sent.length - 1]));
  expect(await dispatch.unsubscribeRequests(SESSION)).toEqual([ROW, second, third]);
  expect(sent.map(({ method, url }) => `${method} ${url}`)).toEqual([
    `GET http://dispatch.test${list}`,
    `GET http://dispatch.test${list}&page_token=after-7`,
    `GET http://dispatch.test${list}&page_token=after-8`,
  ]);
});

test.each([
  ["204", () => new Response(null, { status: 204 })],
  ["200 with a body", () => Response.json({ value: null })],
] as const)("a report that Dispatch answers with %s is taken", async (_, answer) => {
  const { dispatch, sent } = client(answer);
  await dispatch.reportUnsubscribeRequest(SESSION, "dispatch-7");
  expect(sent).toEqual([
    {
      method: "PUT",
      url: "http://dispatch.test/api/internal/agents/ses_asked/unsubscribe-requests/dispatch-7/report",
      body: { actor: { kind: "session", id: SESSION } },
    },
  ]);
});

test.each([
  [2, { count: 2, reason: "record_unsaved" }],
  [0, { count: 0 }],
] as const)(
  "a report of %i held messages states the whole value, with a reason only above 0",
  async (count, stated) => {
    const { dispatch, sent } = client(() => Response.json({ outcome: "changed" }));
    await dispatch.reportHeldMessages(SESSION, count, "record_unsaved");
    expect(sent).toEqual([
      {
        method: "PATCH",
        url: HELD,
        body: { actor: { kind: "session", id: SESSION }, held_messages: stated },
      },
    ]);
  }
);

test("a report of held messages to a Dispatch without the PATCH is an older build's answer", async () => {
  const { dispatch } = client(NO_PATCH);
  const refusal = await dispatch
    .reportHeldMessages(SESSION, 1, "record_unsaved")
    .catch((error: unknown) => error);
  expect(answeredByOlderBuild(refusal)).toBe(true);
});

test.each([
  ["404 NO_ROUTE, as a Dispatch without the PATCH answers", NO_PATCH, false],
  [
    "405",
    () => Response.json({ code: "METHOD_NOT_ALLOWED", error: "no PATCH here" }, { status: 405 }),
    false,
  ],
  [
    "410 API_ROUTE_ENDED",
    () =>
      Response.json(
        { code: "API_ROUTE_ENDED", error: "the route ended", hint: "GET /api/v2" },
        { status: 410 }
      ),
    false,
  ],
  ["503", () => Response.json({ code: "UNAVAILABLE", error: "starting" }, { status: 503 }), true],
] as const)(
  "a session whose Dispatch answers its report with %s asks again only where that is an outage",
  async (_, answer, isAskedAgain) => {
    const { dispatch, sent } = client(answer);
    jest.useFakeTimers();
    try {
      const report = heldMessages({
        sessionID: SESSION,
        dispatch: async () => dispatch,
        log: () => undefined,
      });
      for (let turns = 0; turns < 20; turns++) await turn();
      const asked = sent.length;
      expect(asked).toBeGreaterThan(0);
      report.holds({});
      for (let passed = 0; passed < 60_000; passed += 1_000) {
        jest.advanceTimersByTime(1_000);
        await turn();
      }
      expect(sent.length > asked).toBe(isAskedAgain);
    } finally {
      jest.useRealTimers();
    }
  }
);

test("a report of held messages that Dispatch refuses as another session's is a 403", async () => {
  const { dispatch } = client(() =>
    Response.json({ code: "SESSION_SCOPE", error: "not this session" }, { status: 403 })
  );
  const refusal = await dispatch
    .reportHeldMessages(SESSION, 1, "record_unsaved")
    .catch((error: unknown) => error);
  expect(refusal).toBeInstanceOf(DispatchServiceError);
  expect({
    status: (refusal as DispatchServiceError).status,
    olderBuild: answeredByOlderBuild(refusal),
  }).toEqual({ status: 403, olderBuild: false });
});
