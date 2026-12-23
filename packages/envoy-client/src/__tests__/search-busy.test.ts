import { expect, test } from "bun:test";

import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient, DispatchServiceError } from "../dispatch-http";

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

test("a busy search is sent once, and its refusal reaches the caller with no wait", async () => {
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
  expect(attempts).toBe(1);
  expect(waits).toEqual([]);
});
