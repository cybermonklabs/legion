import { describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { DispatchClient, DispatchGatewayError } from "../dispatch-http";

// From the acceptance of #4140 at be17859eca (AcceptE2-2). be17859eca's A3 rules that every
// Dispatch write answers JSON or a bodiless 204 or 205, so a 2xx that is empty or not JSON is no
// answer of Dispatch's. A read of a JSON route is the same: Dispatch writes every such answer with
// WriteJSON. Today `#response` hands a read's non-JSON 2xx back as its text, cast to the route's
// type, so on the real stack, against a Dispatch URL that a captive portal or proxy answered with
// a 200 text page, `dispatch open-asks` and Claude Code's session hook (open-asks) printed
// "undefined unanswered asks you authored on active issues and project documents. Waiting on
// human (0):", which tells the session that nothing waits on it.
describe("a JSON read whose 2xx is not JSON is no answer of Dispatch's", () => {
  const answers: readonly (readonly [string, string, string])[] = [
    ["a 200 HTML page", "<html><body>Sign in to this network</body></html>", "text/html"],
    ["a 200 text page", "session closed", "text/plain"],
    ["an empty 200 that says JSON", "", "application/json"],
    ["truncated JSON", '{"human":', "application/json"],
  ];
  for (const [label, body, type] of answers) {
    test(`${label} fails the read rather than being read as its answer`, async () => {
      const { calls, fetchImpl } = fakeDispatchFetch({
        handler: () => new Response(body, { status: 200, headers: { "content-type": type } }),
      });
      const client = new DispatchClient(
        "https://dispatch.example",
        bearerCredential(fixtureSecret("dsp")),
        fetchImpl,
        { retryNoRoute: false }
      );
      const read = client.openAsks("ses_acc");
      await expect(read).rejects.toBeInstanceOf(DispatchGatewayError);
      await expect(read).rejects.toMatchObject({
        status: 200,
        code: "HTTP_200",
        fromDispatch: false,
        transient: true,
      });
      expect(calls[0]?.url.pathname).toBe("/api/v1/asks/open");
      expect(calls[0]?.url.searchParams.get("author_session")).toBe("ses_acc");
    });
  }
  test("a JSON 200 is still read as the answer", async () => {
    const served = {
      as_of: "2026-09-13T00:00:00Z",
      asks: [],
      count: 0,
      opened_since: false,
      session_id: "ses_acc",
      waiting_on_agent: 0,
      waiting_on_human: 0,
    };
    const { fetchImpl } = fakeDispatchFetch({ handler: () => Response.json(served) });
    const client = new DispatchClient(
      "https://dispatch.example",
      bearerCredential(fixtureSecret("dsp")),
      fetchImpl,
      { retryNoRoute: false }
    );
    expect(await client.openAsks("ses_acc")).toEqual(served);
  });
});
