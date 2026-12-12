/** The production probe of the priority page's first rows, `priority-page-production.sh` in
 *  `packages/dispatch/e2e/acceptance`, sends the request that a fixture beside it holds: that
 *  directory imports nothing of this package, so it holds the page's request as data. This test
 *  holds the fixture equal to the page's own first-page request, so that a change of either without
 *  the other fails here: its rows per page are `ISSUE_PAGE_ROWS`, and its path, query and headers
 *  are those `advancesIssuePage` sends. It reads the fixture as a data file, by its path from the
 *  repository root. The fixture leaves out the four headers that label the page's request with its
 *  build, browser, tab and read (`Dispatch-Web-*`): they change none of the server's work, and the
 *  probe must not pose as a browser tab. */
import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { runningPage } from "../__tests__/running-page";
import { api } from "../__tests__/shared-api";
import { ISSUE_PAGE_ROWS } from "./issue-pages";
import { advancesIssuePage } from "./queries";

/** The repository root, from this file: `api` -> `src` -> `web` -> `dispatch` -> `packages` -> the
 *  root. */
const REPO_ROOT = join(import.meta.dir, "..", "..", "..", "..", "..");

/** The probe's fixture of the page's first-page request, from the repository root. */
const PAGE_REQUEST = "packages/dispatch/e2e/acceptance/priority-page-request.json";

/** The headers that label each request of the page with its build, its browser, its tab and what
 *  its read is for (`webRequestHeaders` in `request-context.ts`), named in lower case. A request's
 *  header names are compared with them in lower case, since `Headers` may list a name in the case
 *  it was set. The fixture leaves them out, and the comparison takes them off the page's request. */
const ATTRIBUTION: readonly string[] = [
  "dispatch-web-build",
  "dispatch-web-browser",
  "dispatch-web-tab",
  "dispatch-web-read",
];

/** The fixture as the probe reads it: the rows per page, the path and query with `{priority}` and
 *  `{rows}` where the priority's id and the rows go, and the headers sent with it, `Name: value`
 *  each. */
interface PageRequest {
  readonly rows: unknown;
  readonly path: string;
  readonly headers: readonly string[];
}

/** A request as this test compares it: its path and query, and its headers as `Headers` lists
 *  them, in order, a name in the case it was set. */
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
  // The page names its build by the entry chunk its `index.html` loads, which bun's test runner
  // loads none of, so the row stands one in and the request carries all four labels.
  const entry = runningPage("/assets/index-current.js");
  try {
    // The page's first request for its table's rows, as its load sends it (`initial`).
    await advancesIssuePage({ advances: "priority-01" }, true, api.reading({ purpose: "initial" }));
  } finally {
    entry.remove();
    fetched.mockRestore();
  }
  expect(
    sent.map(({ headers }) =>
      Object.fromEntries(
        headers
          .filter(([name]) => ATTRIBUTION.includes(name.toLowerCase()))
          .map(([name, value]) => [name.toLowerCase(), value])
      )
    )
  ).toEqual([
    {
      "dispatch-web-build": expect.stringMatching(/./),
      "dispatch-web-browser": expect.stringMatching(/./),
      "dispatch-web-tab": expect.stringMatching(/./),
      "dispatch-web-read": "initial",
    },
  ]);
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
    requests: sent.map(({ path, headers }) => ({
      path,
      headers: headers.filter(([name]) => !ATTRIBUTION.includes(name.toLowerCase())),
    })),
  });
});
