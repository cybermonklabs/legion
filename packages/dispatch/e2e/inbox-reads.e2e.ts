/** @stack real every page reads what the server holds for the review corpus, and which of its reads
 *  a page sends on a load is what this inventory counts */
import { expectTimeout } from "./expect-timeout";
import { drawer, seedAsk } from "./inbox-drawer";
import { listFrames } from "./list-views";
import { openInboxDrawer } from "./pick-writes";
import { listedRequests, routeRows, waitForRouteSettled } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { expect, test } from "./test";
import { asUser } from "./users";
import { describeReads, INBOX, recordWireReads } from "./wire-reads";

// Use the reviewed-route inventory so new routes join this check without a second list.
// Keep findings soft so a run reports every route that reads the Inbox.

/** The router path of the one page that lists the Inbox (`<InboxPage />` at `/`, `app.tsx`). The
 *  router's `/credentials/*` draws it too, which `reviewRoutes` excludes for that reason. */
const INBOX_PAGE = "/";
/** The most routes one row opens, so each row stays well inside the per-row budget (`testTimeout`,
 *  e2e/playwright.config.ts) after the corpus it seeds: a route costs one load and its settled
 *  page. */
const ROUTES_PER_ROW = 6;

for (const routes of routeRows(ROUTES_PER_ROW)) {
  const names = routes.map((route) => route.name).join(", ");
  // SLOW(>=2s): the review corpus, then a load of each route read until its page has settled.
  test(`only the Inbox page reads the Inbox: ${names}`, async ({ browser }) => {
    test.setTimeout(120_000);
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    const alice = await asUser(browser, "alice");
    try {
      for (const route of routes) {
        // A page per load keeps the preceding route's last frames out of this route's inventory.
        const page = await alice.newPage();
        try {
          await page.setViewportSize({ height: 800, width: 1280 });
          const reads = await recordWireReads(page);
          const lists = listFrames(page);
          const path = route.path(seed);
          await page.goto(path);
          await waitForRouteSettled(page, route, listedRequests(page));
          await reads.settle([INBOX]);
          const sent = reads.sent(INBOX);
          console.log(`INBOX-READS ${route.name} ${path}: ${sent.length}\n${describeReads(sent)}`);
          expect
            .soft(describeReads(sent), `${route.name} (${path}): HTTP Inbox reads`)
            .toBe("none");
          const subscribed = lists.sockets.sent.some(
            (frame) => frame.type === "subscribe" && frame.view.kind === "inbox"
          );
          expect
            .soft(subscribed, `${route.name} (${path}): Inbox subscription`)
            .toBe(route.pattern === INBOX_PAGE);
          if (route.pattern === INBOX_PAGE) {
            await expect
              .configure({ soft: true })
              .poll(() => lists.of("inbox")[0]?.frame.type, {
                message: `${route.name}: Inbox snapshot`,
              })
              .toBe("snapshot");
          }
        } finally {
          await page.close();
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
  test.setTimeout(60_000);
  const { askId, issueKey } = await seedAsk("Does the drawer list this question?");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const reads = await recordWireReads(page);
    const lists = listFrames(page);
    await page.goto(`/issues/${issueKey}/conversation`);
    await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
    expect(
      lists.sockets.sent.some((frame) => frame.type === "subscribe" && frame.view.kind === "inbox"),
      "the issue page has no Inbox subscription before its drawer opens"
    ).toBe(false);
    const opened = reads.mark();
    await openInboxDrawer(page);
    await expect(drawer(page).getByTestId(`ask-${askId}`)).toBeVisible();
    await expect.poll(() => lists.of("inbox")[0]?.frame.type).toBe("snapshot");
    await reads.settle([INBOX]);
    const read = reads.sent(INBOX, opened);
    console.log(`INBOX-READS the Inbox drawer\n${describeReads(read)}`);
    expect(describeReads(read), "the drawer sends no HTTP Inbox read").toBe("none");
  } finally {
    await alice.close();
  }
});
