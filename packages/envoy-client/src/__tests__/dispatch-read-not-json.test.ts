import { describe, expect, test } from "bun:test";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

describe("a JSON read whose 2xx is not JSON is no answer of Dispatch's", () => {
  const answers: readonly (readonly [string, string, string])[] = [
    ["a 200 HTML page", "<html><body>Sign in to this network</body></html>", "text/html"],
    ["a 200 text page", "session closed", "text/plain"],
    ["an empty 200 that says JSON", "", "application/json"],
  ];
  for (const [label, body, type] of answers) {
    test(`${label} fails the read rather than being read as its answer`, async () => {
      const client = new DispatchClient(
        "https://dispatch.example",
        bearerCredential("secret"),
        (async () =>
          new Response(body, {
            status: 200,
            headers: { "content-type": type },
          })) as unknown as typeof fetch,
        { retryNoRoute: false }
      );
      await expect(client.openAsks("ses_acc")).rejects.toThrow();
    });
  }
  test("a JSON 200 is still read as the answer", async () => {
    const served = { human: [], agent: [] };
    const client = new DispatchClient(
      "https://dispatch.example",
      bearerCredential("secret"),
      (async () =>
        new Response(JSON.stringify(served), {
          status: 200,
          headers: { "content-type": "application/json" },
        })) as unknown as typeof fetch,
      { retryNoRoute: false }
    );
    expect(await client.openAsks("ses_acc")).toEqual(served as never);
  });
});
