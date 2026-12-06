/** @stack real every page reads what the server holds for the review corpus, and which of its reads
 *  a page sends on a load is what this inventory counts */
import { expectTimeout } from "./expect-timeout";
import { drawer, seedAsk } from "./inbox-drawer";
import { openInboxDrawer } from "./pick-writes";
import {
  listedRequests,
  type ReviewedRoute,
  reviewRoutes,
  waitForRouteSettled,
} from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { expect, test } from "./test";
import { asUser } from "./users";
import { describeReads, recordWireReads } from "./wire-reads";

// The inventory of R2's first clause (dispatch://INFRA-8052, the spec): only the Inbox page and the
// Inbox drawer read `GET /api/v1/inbox`. The rows by route group open every reviewed route of
// `e2e/review-routes.ts` against the review corpus (`e2e/review-seed.ts`), as `foot-sweep.e2e.ts`
// walks them, the project page's two tabs among them, each in a load of its own read until it has
// settled (`waitForRouteSettled`), and record each request to that pathname: none on any route but
// the Inbox page, and at least one there, which shows the recording hears the read. A page the
// router adds is a route of that list, reviewed or excluded with a reason
// (`e2e/__tests__/review-routes.test.ts`), so a new page joins this inventory without an edit
// here. One more row opens the Inbox drawer over an issue page and requires the read there.
//
// At the base every page reads the Inbox through the sidebar, which drew its one number from it
// (`useQuery(inboxQuery())` in `features/sidebar/Sidebar.tsx`), so each route but the Inbox page
// fails. Each route's finding is soft, so a run names every route that reads it.

const INBOX = "/api/v1/inbox";
/** The router path of the one page that lists the Inbox (`<InboxPage />` at `/`, `app.tsx`). The
 *  router's `/credentials/*` draws it too, which `reviewRoutes` excludes for that reason. */
const INBOX_PAGE = "/";
/** The most routes one row opens, so each row stays well inside the per-row budget (`testTimeout`,
 *  e2e/playwright.config.ts) after the corpus it seeds: a route costs one load and its settled
 *  page. */
const ROUTES_PER_ROW = 6;

/** The route group of `route`: the first segment of the router path it stands for, so the pages of
 *  one part of the dashboard share a row; the catch-all route `*` is a group of its own. */
function routeGroup(route: ReviewedRoute): string {
  return route.pattern.split("/")[1] ?? route.pattern;
}

/** Every reviewed route of `reviewRoutes`, in rows of at most `ROUTES_PER_ROW`, in the list's
 *  order: a group's routes share a row, consecutive groups share one while they fit, and a group
 *  larger than a row is split into rows of its own, whose last part may share the next group's
 *  row. No route is left out. */
function routeRows(): ReviewedRoute[][] {
  const groups = new Map<string, ReviewedRoute[]>();
  for (const route of reviewRoutes) {
    if (route.kind !== "reviewed") continue;
    groups.set(routeGroup(route), [...(groups.get(routeGroup(route)) ?? []), route]);
  }
  const rows: ReviewedRoute[][] = [];
  for (const group of groups.values()) {
    for (let start = 0; start < group.length; start += ROUTES_PER_ROW) {
      const part = group.slice(start, start + ROUTES_PER_ROW);
      const last = rows.at(-1);
      if (last !== undefined && last.length + part.length <= ROUTES_PER_ROW) last.push(...part);
      else rows.push(part);
    }
  }
  return rows;
}

for (const routes of routeRows()) {
  const names = routes.map((route) => route.name).join(", ");
  // SLOW(>=2s): the review corpus, then a load of each route read until its page has settled.
  test(`only the Inbox page reads the Inbox: ${names}`, async ({ browser }) => {
    // The seed's waits give up at the bound this row's own assertions use, inside the row's clock.
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 800, width: 1280 });
      const reads = await recordWireReads(page);
      for (const route of routes) {
        const opened = reads.mark();
        const path = route.path(seed);
        await page.goto(path);
        await waitForRouteSettled(page, route, listedRequests(page));
        await reads.settle([INBOX]);
        const sent = reads.sent(INBOX, opened);
        console.log(`INBOX-READS ${route.name} ${path}: ${sent.length}\n${describeReads(sent)}`);
        if (route.pattern === INBOX_PAGE) {
          expect
            .soft(sent.length, `UNKNOWN: ${route.name} (${path}): no request to ${INBOX}`)
            .toBeGreaterThan(0);
        } else {
          expect
            .soft(describeReads(sent), `${route.name} (${path}): requests to ${INBOX}`)
            .toBe("none");
        }
      }
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the issue's Conversation loaded, and the Inbox drawer opened over it and its rows
// drawn.
test("the Inbox drawer opened over an issue page reads the Inbox", async ({ browser }) => {
  const { askId, issueKey } = await seedAsk("Does the drawer list this question?");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${issueKey}/conversation`);
    await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
    const opened = reads.mark();
    await openInboxDrawer(page);
    await expect(drawer(page).getByTestId(`ask-${askId}`)).toBeVisible();
    const read = await reads.waitForAnswers(INBOX, 1, opened, "the Inbox drawer's read");
    console.log(`INBOX-READS the Inbox drawer\n${describeReads(read)}`);
  } finally {
    await alice.close();
  }
});
