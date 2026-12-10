/** Dispatch's report-only Content-Security-Policy over its own pages.
 *
 *  One row for each reviewed route of `e2e/review-routes.ts` opens the page over the review
 *  corpus and records each `securitypolicyviolation` the page raises: a thing the policy would
 *  refuse once it is enforced. The row fails on a report that no entry of
 *  `e2e/csp-known-reports.ts` covers, naming the route, the directive and the blocked origin, and
 *  the run fails on an entry that matched nothing on a route a worker visited. Each row logs one
 *  `CSP route=<name> reports=<n>` line, so a run's log gives the count of reports by route.
 *
 *  One more row proves the path a report takes: a script from an origin the policy does not allow
 *  makes the browser send a report to the policy's `report-uri`, and the server counts it on
 *  `/metrics` as `envoy_dispatch_csp_reports_total` (packages/envoy/cmd/dispatch/README.md). It is
 *  also what shows the route rows can fail: such a script on a reviewed page would be a report no
 *  entry covers.
 *
 *  No row carries `@pr`, so the rows run on the full lane (the merge queue's run and the nightly)
 *  and not on the pull-request lane: that lane is at its budget of 150 real-stack rows, which
 *  `e2e/__tests__/pull-request-lane.test.ts` holds it to.
 *
 *  @stack real the server sends each page its report-only policy, built from the page it serves,
 *  and counts on `/metrics` each report the browser sends to the policy's `report-uri`.
 */

import { baseUrl } from "./api";
import { type KnownReport, knownReports } from "./csp-known-reports";
import { expectTimeout } from "./expect-timeout";
import { listedRequests, reviewedRoutes, waitForRouteSettled } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { reviewWrites } from "./review-state-open";
import { expect, test } from "./test";
import { withAlice } from "./users";

/** The report route every page's policy names in its `report-uri`. */
const REPORT_ROUTE = "/api/csp-reports";

/** The directives a browser reports a script element's source under: `script-src-elem`, which an
 *  engine that has it checks a script element against, and `script-src`, which an engine without
 *  it names instead. */
const SCRIPT_DIRECTIVES = new Set(["script-src-elem", "script-src"]);

/** A script origin the policy does not allow. It is on loopback, so no name is looked up and no
 *  request leaves the machine, and nothing listens on port 9, so no script loads. */
const PROBE_ORIGIN = "http://127.0.0.2:9";

/** A hash source, the form the policy gives each inline script of the page. */
const HASH_SOURCE = /^'sha256-[A-Za-z0-9+/]+={0,2}'$/;

/** What a browser writes in a report's blocked address for what is no address, kept as written,
 *  as Dispatch's report route keeps it (`cspBlockedKeywords`, routes/csp_reports.go). */
const BLOCKED_KEYWORDS = new Set([
  "inline",
  "eval",
  "wasm-eval",
  "trusted-types-policy",
  "trusted-types-sink",
  "data",
  "blob",
  "filesystem",
]);

/** The origin of `blocked`, an event's `blockedURI`, as Dispatch's report route logs it and as an
 *  entry of `e2e/csp-known-reports.ts` names it: a keyword as it is; nothing as `none`; an http,
 *  https, ws or wss address as its scheme, host and port; any other address as its scheme alone;
 *  anything else as `other`. */
function blockedOrigin(blocked: string): string {
  if (blocked === "") return "none";
  if (BLOCKED_KEYWORDS.has(blocked)) return blocked;
  try {
    const url = new URL(blocked);
    const scheme = url.protocol.replace(/:$/, "");
    if (["http", "https", "ws", "wss"].includes(scheme) && url.host !== "") {
      return `${scheme}://${url.host}`.toLowerCase();
    }
    return scheme;
  } catch {
    return "other";
  }
}

/** One violation a page raised, as the init script below keeps it. */
interface Violation {
  readonly directive: string;
  readonly blocked: string;
  readonly disposition: string;
}

declare global {
  interface Window {
    /** The violations the page raised since it loaded (`recordViolations`). */
    __cspViolations?: Violation[];
  }
}

/** Keeps each `securitypolicyviolation` of every document the page loads in
 *  `window.__cspViolations`, from before the page's own first script runs. It listens on the
 *  document in the capture phase, where an element's violation, which bubbles from that element,
 *  and the document's own (an `eval`) both arrive. Playwright adds the script through its own
 *  protocol, which no page policy governs. */
function recordViolations(): void {
  const seen: Violation[] = [];
  window.__cspViolations = seen;
  document.addEventListener(
    "securitypolicyviolation",
    (event) => {
      seen.push({
        blocked: event.blockedURI,
        directive: event.effectiveDirective,
        disposition: event.disposition,
      });
    },
    true
  );
}

/** The key a report and an entry meet on: the route, the directive and the blocked origin. */
function keyOf(route: string, directive: string, blocked: string): string {
  return `${route} ${directive} ${blocked}`;
}

function knownKey(report: KnownReport): string {
  return keyOf(report.route, report.directive, report.blocked);
}

const knownKeys = new Set(knownReports.map(knownKey));

/** What this worker process visited, and which entries its visits matched: `test.afterAll` reads
 *  both, as `e2e/accessibility.e2e.ts` reads its own, for the reason given there. */
const visitedHere = new Set<string>();
const matchedHere = new Set<string>();

for (const route of reviewedRoutes) {
  // SLOW(>=2s): a database reset, the review corpus, a sign-in and a drawn page.
  test(`${route.name} raises no CSP violation the known reports do not name`, async ({
    browser,
  }) => {
    // The seed's waits give up at the bound this row's own assertions use, inside the row's clock.
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    // An entry whose page needs data the corpus does not hold writes it first, as the scan's
    // opener does (`openRouteState`, `e2e/review-state-open.ts`), so its page settles here too.
    await route.prepare?.(reviewWrites, seed);
    await withAlice(browser, async (page) => {
      await page.addInitScript(recordViolations);
      await page.goto(route.path(seed));
      // The page a reader reads, never a loading skeleton, which would raise nothing yet.
      await waitForRouteSettled(page, route, listedRequests(page));
      // The init script kept each violation as it was raised, and the drawn page has loaded every
      // script and style it draws with, so this one read holds every report the page made.
      const violations = await page.evaluate(() => window.__cspViolations ?? []);
      const unknown = new Set<string>();
      for (const violation of violations) {
        const blocked = blockedOrigin(violation.blocked);
        const key = keyOf(route.name, violation.directive, blocked);
        if (knownKeys.has(key)) {
          matchedHere.add(key);
        } else {
          unknown.add(
            `${violation.directive} refused ${blocked} on ${route.name} (${violation.disposition})`
          );
        }
      }
      console.log(`CSP route=${route.name} reports=${violations.length}`);
      visitedHere.add(route.name);
      expect(
        [...unknown],
        "CSP violations that no entry of e2e/csp-known-reports.ts names"
      ).toEqual([]);
    });
  });
}

test.afterAll(() => {
  const stale = knownReports
    .filter((report) => visitedHere.has(report.route) && !matchedHere.has(knownKey(report)))
    .map(knownKey);
  expect(
    stale,
    "entries of e2e/csp-known-reports.ts whose route was visited and which matched nothing"
  ).toEqual([]);
});

/** The sum of the report counter's series under the script directives, any format, on the
 *  server's `/metrics`, read in the test runner: a series the server has counted no report under
 *  adds 0, since a counter writes no line for it. */
async function scriptElementReports(): Promise<number> {
  const response = await fetch(new URL("/metrics", baseUrl));
  const text = await response.text();
  if (!response.ok) throw new Error(`GET /metrics answered ${response.status}: ${text}`);
  let sum = 0;
  for (const line of text.split("\n")) {
    const series = /^envoy_dispatch_csp_reports_total\{([^}]*)\} (\d+)$/.exec(line);
    const directive = series && /(?:^|,)directive="([^"]*)"/.exec(series[1] ?? "");
    if (series && directive && SCRIPT_DIRECTIVES.has(directive[1] ?? "")) {
      sum += Number(series[2]);
    }
  }
  return sum;
}

/** The directives of `policy`, each name lowercased with its sources. */
function directivesOf(policy: string): Map<string, string[]> {
  return new Map(
    policy.split(";").map((directive): [string, string[]] => {
      const [name = "", ...sources] = directive.trim().split(/\s+/);
      return [name.toLowerCase(), sources];
    })
  );
}

// `@firefox` and `@webkit`: each engine sends its own CSP report, to the `report-uri` of a
// report-only policy as an `application/csp-report` body, for a script element whose source the
// policy does not allow, so the row is kept in each engine (its clause in the paragraphs of
// `webkit` and `firefox` in `e2e/README.md`, "The Playwright configuration").
test("a script from an origin the page's policy does not allow is reported and counted @firefox @webkit", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    const response = await page.goto("/");
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();

    // The scope. The page carries the report-only policy, and it reports to the route that
    // counts. The sources a script element is checked against are the page's own origin and the
    // hashes of its inline scripts, so the probe's origin is not allowed. Without the server's
    // policy the first assertion fails, and no report would come; with a policy that reported
    // elsewhere the second does.
    const policy = response?.headers()["content-security-policy-report-only"];
    expect(policy, "the page carries no report-only policy").toBeDefined();
    const directives = directivesOf(policy ?? "");
    expect(directives.get("report-uri"), `the policy reports elsewhere: ${policy}`).toEqual([
      REPORT_ROUTE,
    ]);
    const scriptSources =
      directives.get("script-src-elem") ??
      directives.get("script-src") ??
      directives.get("default-src");
    expect(
      scriptSources?.filter((source) => source !== "'self'" && !HASH_SOURCE.test(source)),
      `the policy allows scripts from more than the page's own origin and inline scripts: ${policy}`
    ).toEqual([]);

    const before = await scriptElementReports();
    await page.evaluate((src) => {
      const script = document.createElement("script");
      script.src = src;
      document.head.append(script);
    }, `${PROBE_ORIGIN}/csp-probe.js`);
    await expect
      .poll(scriptElementReports, {
        message: `the server counted no script-src-elem or script-src report after a script from ${PROBE_ORIGIN}`,
      })
      .toBeGreaterThan(before);
  });
});
