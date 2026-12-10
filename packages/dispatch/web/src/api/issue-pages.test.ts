/** The production probe of the priority page's first rows, `priority-page-production.sh` in
 *  `packages/envoy/scripts/dispatch-acceptance`, sends the request that a fixture beside it holds: that
 *  directory imports nothing of this package, so it holds the page's request as data. This test
 *  holds the fixture equal to the page's own first-page request, so that a change of either without
 *  the other fails here: its rows per page are `ISSUE_PAGE_ROWS`, and its path, query and headers
 *  are those `advancesIssuePage` sends. It reads the fixture as a data file, by its path from the
 *  repository root. */
import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { ISSUE_PAGE_ROWS } from "./issue-pages";
import { advancesIssuePage } from "./queries";

/** The repository root, from this file: `api` -> `src` -> `web` -> `dispatch` -> `packages` -> the
 *  root. */
const REPO_ROOT = join(import.meta.dir, "..", "..", "..", "..", "..");

/** The probe's fixture of the page's first-page request, from the repository root. */
const PAGE_REQUEST = "packages/envoy/scripts/dispatch-acceptance/priority-page-request.json";

/** The fixture as the probe reads it: the rows per page, the path and query with `{priority}` and
 *  `{rows}` where the priority's id and the rows go, and the headers sent with it, `Name: value`
 *  each. */
interface PageRequest {
  readonly rows: unknown;
  readonly path: string;
  readonly headers: readonly string[];
}

/** A request as this test compares it: its path and query, and its headers as `Headers` lists
 *  them, names in lower case and in order. */
interface Sent {
  readonly path: string;
  readonly headers: [string, string][];
}

test("the production probe's fixture holds the page's rows per page and the first-page request advancesIssuePage sends", async () => {
  const fixture = JSON.parse(readFileSync(join(REPO_ROOT, PAGE_REQUEST), "utf8")) as PageRequest;
  const sent: Sent[] = [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    sent.push({ path: String(input), headers: [...new Headers(init?.headers)] });
    return Response.json({ issues: [], total: 0, limit: ISSUE_PAGE_ROWS, offset: 0 });
  }) as typeof fetch);
  try {
    await advancesIssuePage({ advances: "priority-01" }, true);
  } finally {
    fetched.mockRestore();
  }
  const probe: Sent = {
    path: fixture.path.replace("{priority}", "priority-01").replace("{rows}", String(fixture.rows)),
    headers: [
      ...new Headers(
        fixture.headers.map((header): [string, string] => {
          const colon = header.indexOf(": ");
          return [header.slice(0, colon), header.slice(colon + 2)];
        })
      ),
    ],
  };
  expect({ rows: fixture.rows, requests: [probe] }).toEqual({
    rows: ISSUE_PAGE_ROWS,
    requests: sent,
  });
});
