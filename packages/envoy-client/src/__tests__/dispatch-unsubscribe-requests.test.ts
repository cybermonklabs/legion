import { expect, test } from "bun:test";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

const SESSION = "ses_asked";
const ROW = {
  event_id: "dispatch-7",
  topics: ["notifications.dispatch.issue.CORE-2.>"],
  requested_at: "2026-12-30T12:00:00Z",
};

function client(answer: () => Response) {
  const sent: { readonly method: string; readonly url: string; readonly body: unknown }[] = [];
  const dispatch = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("test"),
    keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
      const body = init?.body == null ? undefined : JSON.parse(String(init.body));
      sent.push({ method: init?.method ?? "GET", url: String(input), body });
      return answer();
    }) as typeof fetch
  );
  return { dispatch, sent };
}

test("the open unsubscribe requests are read page by page for the session", async () => {
  const { dispatch, sent } = client(() =>
    Response.json({ items: [ROW], total: 201, limit: 200, offset: 200 })
  );
  expect(await dispatch.unsubscribeRequests(SESSION, { limit: 200, offset: 200 })).toEqual([ROW]);
  expect(sent.map(({ method, url }) => `${method} ${url}`)).toEqual([
    "GET http://dispatch.test/api/v2/agents/ses_asked/unsubscribe-requests?limit=200&offset=200",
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
      url: "http://dispatch.test/api/v2/agents/ses_asked/unsubscribe-requests/dispatch-7/report",
      body: { actor: { kind: "session", id: SESSION } },
    },
  ]);
});
