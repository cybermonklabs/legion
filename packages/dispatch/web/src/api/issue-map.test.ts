import { expect, test } from "bun:test";

import {
  ApiError,
  createApiClient,
  type FetchImplementation,
  isRetryableQueryError,
} from "./client";
import { issueMapQuery } from "./issue-map";

/** A fetch that answers each request with the next of `answers`, recording the paths it was sent
 *  to. */
function scriptedFetch(answers: readonly (() => Response)[]): {
  fetch: FetchImplementation;
  paths: string[];
} {
  const paths: string[] = [];
  return {
    fetch: async (input) => {
      paths.push(input.toString());
      const answer = answers[paths.length - 1];
      if (answer === undefined) throw new Error(`unexpected request ${paths.length}`);
      return answer();
    },
    paths,
  };
}

const EMPTY_MAP = { arrows: [], lanes: [], outside: [] };

test("the map read asks the issue's map route once", async () => {
  const stub = scriptedFetch([() => Response.json(EMPTY_MAP)]);
  const api = createApiClient(stub.fetch);

  expect(await api.getIssueMap("CORE-1")).toEqual(EMPTY_MAP);
  expect(stub.paths).toEqual(["/api/v1/issues/CORE-1/map"]);
});

// The walk that reads past its bound costs the database the whole of it, and reading again finds
// the same answer, so the page reads a 422 once and draws what it says in the map's place.
test("a walk past its bound carries what it found and the bound, and is not asked again", async () => {
  const stub = scriptedFetch([
    () =>
      Response.json(
        {
          code: "MAP_TOO_LARGE",
          error: "the issue tree holds more than 10000 issues",
          found: 10_001,
          limit: 10_000,
        },
        { status: 422 }
      ),
  ]);
  const api = createApiClient(stub.fetch);

  const error: unknown = await api.getIssueMap("CORE-1").catch((refusal: unknown) => refusal);

  expect(error).toBeInstanceOf(ApiError);
  const refusal = error as ApiError;
  expect({
    code: refusal.code,
    found: refusal.found,
    limit: refusal.limit,
    status: refusal.status,
  }).toEqual({ code: "MAP_TOO_LARGE", found: 10_001, limit: 10_000, status: 422 });
  expect(isRetryableQueryError(error)).toBe(false);
});

test("a refusal that names no count carries none", async () => {
  const stub = scriptedFetch([
    () => Response.json({ code: "ISSUE_NOT_FOUND", error: "issue not found" }, { status: 404 }),
  ]);
  const api = createApiClient(stub.fetch);

  const error: unknown = await api.getIssueMap("CORE-1").catch((refusal: unknown) => refusal);

  expect(error).toBeInstanceOf(ApiError);
  const refusal = error as ApiError;
  expect({ found: refusal.found, limit: refusal.limit }).toEqual({
    found: undefined,
    limit: undefined,
  });
});

test("the map is read under the issue's own key and kept fresh by events alone", () => {
  const query = issueMapQuery("CORE-1");

  // The key the refresh rules name (`issueMapTargets` in `api/event-refresh.ts`), read apart from
  // the answer's type, which the query tags its key with.
  expect([...query.queryKey]).toEqual(["issue-map", "CORE-1"]);
  expect(query.staleTime).toBe(Number.POSITIVE_INFINITY);
});
