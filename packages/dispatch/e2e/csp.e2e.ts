/** @stack real the server sends each page its report-only policy, built from the page it serves,
 *  and counts on `/metrics` each report the browser sends to the policy's `report-uri`.
 */

import { baseUrl } from "./api";
import { type KnownReport, knownReports } from "./csp-known-reports";
import { expectTimeout } from "./expect-timeout";
import { listedRequests, reviewedRoutes, waitForRouteSettled } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { expect, test } from "./test";
import { withAlice } from "./users";

const REPORT_ROUTE = "/api/csp-reports";

const SCRIPT_DIRECTIVES = new Set(["script-src-elem", "script-src"]);

const PROBE_ORIGIN = "http://127.0.0.2:9";

const HASH_SOURCE = /^'sha256-[A-Za-z0-9+/]+={0,2}'$/;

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

interface Violation {
  readonly directive: string;
  readonly blocked: string;
  readonly disposition: string;
}

declare global {
  interface Window {
    __cspViolations?: Violation[];
  }
}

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

function keyOf(route: string, directive: string, blocked: string): string {
  return `${route} ${directive} ${blocked}`;
}

function knownKey(report: KnownReport): string {
  return keyOf(report.route, report.directive, report.blocked);
}

const knownKeys = new Set(knownReports.map(knownKey));

const visitedHere = new Set<string>();
const matchedHere = new Set<string>();

for (const route of reviewedRoutes) {
  // SLOW(>=2s): a database reset, the review corpus, a sign-in and a drawn page.
  test(`${route.name} raises no CSP violation the known reports do not name`, async ({
    browser,
  }) => {
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    await withAlice(browser, async (page) => {
      await page.addInitScript(recordViolations);
      await page.goto(route.path(seed));
      await waitForRouteSettled(page, route, listedRequests(page));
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

for (const route of reviewedRoutes.filter((entry) => entry.name.startsWith("issue-file-"))) {
  // SLOW(>=2s): seeds the review corpus and waits for the actual view to draw.
  test(`the file views hold under the enforced page policy: ${route.name}`, async ({ browser }) => {
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    await withAlice(browser, async (page) => {
      await page.addInitScript(recordViolations);
      const path = route.path(seed);
      let enforced = false;
      await page.route("**/*", async (intercept) => {
        const request = intercept.request();
        if (request.resourceType() !== "document" || new URL(request.url()).pathname !== path) {
          await intercept.fallback();
          return;
        }
        const response = await intercept.fetch();
        const headers = response.headers();
        const policy = headers["content-security-policy-report-only"];
        if (policy === undefined) throw new Error(`${route.name}: no report-only policy`);
        const existing = headers["content-security-policy"];
        headers["content-security-policy"] =
          existing === undefined ? policy : `${existing}, ${policy}`;
        delete headers["content-security-policy-report-only"];
        enforced = true;
        await intercept.fulfill({ response, headers });
      });
      await page.goto(path);
      await waitForRouteSettled(page, route, listedRequests(page));
      expect(enforced, "the test must enforce the page policy").toBe(true);
      const violations = await page.evaluate(() => window.__cspViolations);
      expect(Array.isArray(violations)).toBe(true);
      expect(violations).toEqual([]);
    });
  });
}

// SLOW(>=2s): seeds the review corpus and waits for the video decoder.
test("the video view holds under the enforced page policy", async ({ browser }) => {
  const route = reviewedRoutes.find((entry) => entry.name === "issue-file-video");
  if (route === undefined) throw new Error("the reviewed video route is missing");
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    await page.addInitScript(recordViolations);
    await page.route("**/*", async (request) => {
      if (request.request().resourceType() !== "document") return request.continue();
      const response = await request.fetch();
      const headers = response.headers();
      const policy = headers["content-security-policy-report-only"];
      if (policy === undefined) throw new Error("the page has no report-only policy to enforce");
      const media = policy
        .split(";")
        .map((directive) => directive.trim())
        .filter((directive) => directive.startsWith("media-src "));
      expect(media).toEqual(["media-src 'self' blob:"]);
      headers["content-security-policy"] = policy;
      await request.fulfill({ response, headers });
    });
    const response = await page.goto(route.path(seed));
    const headers = response?.headers();
    expect(headers?.["content-security-policy-report-only"]).toBeDefined();
    expect(headers?.["content-security-policy"]).toBe(
      headers?.["content-security-policy-report-only"]
    );
    await waitForRouteSettled(page, route, listedRequests(page));
    await page.locator("video").evaluate(async (video: HTMLVideoElement) => {
      video.muted = true;
      await video.play();
    });
    await expect
      .poll(() => page.locator("video").evaluate((video: HTMLVideoElement) => video.currentTime))
      .toBeGreaterThan(0.1);
    const violations = await page.evaluate(() => window.__cspViolations);
    expect(Array.isArray(violations)).toBe(true);
    expect(violations).toEqual([]);
  });
});

test.afterAll(() => {
  const stale = knownReports
    .filter((report) => visitedHere.has(report.route) && !matchedHere.has(knownKey(report)))
    .map(knownKey);
  expect(
    stale,
    "entries of e2e/csp-known-reports.ts whose route was visited and which matched nothing"
  ).toEqual([]);
});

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

function directivesOf(policy: string): Map<string, string[]> {
  return new Map(
    policy.split(";").map((directive): [string, string[]] => {
      const [name = "", ...sources] = directive.trim().split(/\s+/);
      return [name.toLowerCase(), sources];
    })
  );
}

test("a script from an origin the page's policy does not allow is reported and counted @firefox @webkit", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    const response = await page.goto("/");
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();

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
