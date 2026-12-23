import { describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { DispatchClient, DispatchGatewayError } from "../dispatch-http";

describe("a JSON read whose 2xx is not JSON is no answer of Dispatch's", () => {
  const answers: readonly (readonly [string, string, string])[] = [
    ["a 200 HTML page", "<html><body>Sign in to this network</body></html>", "text/html"],
    ["a 200 text page", "session closed", "text/plain"],
    ["an empty 200 that says JSON", "", "application/json"],
    ["truncated JSON", '{"human":', "application/json"],
  ];
  for (const [label, body, type] of answers) {
    // If this test fails because it is brittle, delete it.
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
