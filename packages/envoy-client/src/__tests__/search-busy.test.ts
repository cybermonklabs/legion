import { expect, test } from "bun:test";

import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient, DispatchServiceError } from "../dispatch-http";
import { fakeSearchResponse } from "./fake-search-response";

function busyResponse(): Response {
  return Response.json(
    {
      code: "SEARCH_BUSY",
      error:
        "every meaning-search slot was held, so the meaning half of this search never ran, and a search by keywords alone found nothing: its result is unknown, and this is not an empty result",
    },
    { headers: { "Retry-After": "1" }, status: 503 }
  );
}

test("search waits for a busy response and returns the retried answer", async () => {
  const answer = fakeSearchResponse([
    {
      href: "/issues/ACME-1",
      id: "ACME-1",
      kind: "issue",
      owner: { kind: "issue", key: "ACME-1", status: "open", title: "Navigation" },
      rank: 1,
      snippet: "Navigation",
    },
  ]);
  let waited = false;
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("fixture"),
    Object.assign(async () => (waited ? Response.json(answer) : busyResponse()), {
      preconnect: fetch.preconnect,
    }),
    {
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        pause: async (ms) => {
          expect(ms).toBeGreaterThanOrEqual(1000);
          waited = true;
        },
      },
    }
  );
  await expect(client.search("navigation")).resolves.toEqual(answer);
});

test("a persistently busy search stops after two retries", async () => {
  let attempts = 0;
  const waits: number[] = [];
  const client = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("fixture"),
    Object.assign(
      async () => {
        attempts++;
        return busyResponse();
      },
      { preconnect: fetch.preconnect }
    ),
    {
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        pause: async (ms) => {
          waits.push(ms);
        },
      },
    }
  );
  const error = await client.search("navigation").catch((failure: unknown) => failure);
  expect(error).toBeInstanceOf(DispatchServiceError);
  expect(error).toMatchObject({ code: "SEARCH_BUSY", retryAfterMs: 1000, status: 503 });
  expect(attempts).toBe(3);
  expect(waits).toHaveLength(2);
  expect(waits.every((wait) => wait >= 1000)).toBe(true);
  expect(error).toMatchObject({ message: expect.stringContaining("try again") });
});
