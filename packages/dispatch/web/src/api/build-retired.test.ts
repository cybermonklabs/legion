import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { ApiError, createApiClient, type FetchImplementation, isBuildRetired } from "./client";
import { type ReloadReason, subscribeReload } from "./event-compatibility";
import { queryRetry } from "./query-client";

/** A fetch that answers every request with `answer`, counting the requests it was sent. */
function answering(answer: () => Response): { fetch: FetchImplementation; sent: () => number } {
  let sent = 0;
  return {
    fetch: async () => {
      sent += 1;
      return answer();
    },
    sent: () => sent,
  };
}

/** The reasons the shell is told a reload is needed while `run` runs. */
async function reasonsDuring(run: () => Promise<unknown>): Promise<ReloadReason[]> {
  const reasons: ReloadReason[] = [];
  const stop = subscribeReload((reason) => {
    reasons.push(reason);
  });
  try {
    await run();
  } finally {
    stop();
  }
  return reasons;
}

/** A query client whose reads are retried as the app's are (`queryRetry`), at once. */
function appQueries(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } } });
}

// Once Dispatch has retired the page's build it answers each of the page's requests 410
// BUILD_RETIRED, and would answer the same request so again: the page reads it once, never asks
// again, and tells the shell, which saves and reloads, or offers Reload where the page holds
// what a reload would lose (`DeploymentResilience`).
test("a read answered 410 BUILD_RETIRED is sent once and tells the shell the page's build is retired", async () => {
  const stub = answering(() =>
    Response.json(
      { code: "BUILD_RETIRED", error: "this page's version of Dispatch is retired" },
      { status: 410 }
    )
  );
  const client = createApiClient(stub.fetch);
  let failure: unknown;
  const reasons = await reasonsDuring(async () => {
    failure = await appQueries()
      .fetchQuery({ queryKey: ["projects"], queryFn: () => client.listProjects() })
      .catch((error: unknown) => error);
  });

  expect(failure).toBeInstanceOf(ApiError);
  expect(isBuildRetired(failure)).toBe(true);
  expect(stub.sent()).toBe(1);
  expect(reasons).toEqual(["build-retired"]);
});

// Every other refusal is the route's own: a 410 of another code (a deleted document) tells the
// shell nothing.
test("a 410 of any other code tells the shell nothing", async () => {
  const stub = answering(() =>
    Response.json({ code: "ARTIFACT_DELETED", error: "the document was deleted" }, { status: 410 })
  );
  const client = createApiClient(stub.fetch);
  let failure: unknown;
  const reasons = await reasonsDuring(async () => {
    failure = await client.listProjects().catch((error: unknown) => error);
  });

  expect(isBuildRetired(failure)).toBe(false);
  expect(reasons).toEqual([]);
});
