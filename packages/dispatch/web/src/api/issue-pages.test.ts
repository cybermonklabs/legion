import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { ISSUE_PAGE_ROWS } from "./issue-pages";
import { advancesIssuePage } from "./queries";

const REPO_ROOT = join(import.meta.dir, "..", "..", "..", "..", "..");

const PAGE_REQUEST = "packages/dispatch/e2e/acceptance/priority-page-request.json";

interface PageRequest {
  readonly rows: unknown;
  readonly path: string;
  readonly headers: readonly string[];
}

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
