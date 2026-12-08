import {
  HEIGHT,
  installLayoutSheet,
  judgeReading,
  type LayoutFailure,
  loadRetryingNetworkChange,
  measureSettledPage,
} from "@legion/design/layout/check";
import { LAYOUT_WIDTHS } from "@legion/design/layout/measure";
import { expect, type Page } from "@playwright/test";
import type { LayoutRoute, LayoutSeed, LayoutState } from "./layout-routes";
import {
  type RouteAnsweredRequests,
  trackDocumentRequests,
  waitForRouteSettled,
} from "./review-routes";

/** Loads `address` fresh and waits until `route` has settled, reading the page's requests from
 *  `requests`. The layout sheet is already in every document the page loads
 *  (`installLayoutSheet`), so a document the page replaces on its own after the load has it too,
 *  and the settle wait follows the page to that document. */
async function loadSettled(
  page: Page,
  route: LayoutRoute,
  address: string,
  requests: RouteAnsweredRequests
): Promise<void> {
  await loadRetryingNetworkChange(
    () => page.goto(address),
    async () =>
      (await page.requests())
        .filter((request) => request.isNavigationRequest() && request.frame() === page.mainFrame())
        .at(-1)
        ?.failure()?.errorText
  );
  await waitForRouteSettled(page, route, requests);
}

/** The groups a reading of `route` must mark: the route's own, and in a state the state's too,
 *  since a state draws on the page its route loads. */
export function requiredGroupsOf(
  route: Pick<LayoutRoute, "requiredGroups">,
  state?: Pick<LayoutState, "requiredGroups">
): string[] {
  return [...(route.requiredGroups ?? []), ...(state?.requiredGroups ?? [])];
}

/** A route row's time budget, which follows `checkLayout`'s readings: one per width as the page
 *  loads, and one per width in each of its states. Six seconds a reading is twice what one cost
 *  on CI (2.9 s on the agents row of D's branch, run 45301444362, whose 20 readings ran out of
 *  Playwright's 60 s); a route of few readings keeps that 60 s. */
export function layoutRowTimeoutMs(route: Pick<LayoutRoute, "states">): number {
  const readings = LAYOUT_WIDTHS.length * (1 + (route.states?.length ?? 0));
  return Math.max(60_000, readings * 6_000);
}

/** Reads `route` at every width of `LAYOUT_WIDTHS`: the page loaded fresh and settled, and then,
 *  for each of its states, loaded fresh again, settled, acted on and settled again. Fails once,
 *  after every reading, with every failure `judgeReading` found. */
export async function checkLayout(page: Page, route: LayoutRoute, seed: LayoutSeed): Promise<void> {
  await route.prepare?.(page.context());
  await installLayoutSheet(page);
  // The page answers from routes, so its settle wait reads requests by the document that sent
  // them (`trackDocumentRequests` says why), from before the first load.
  const requests = await trackDocumentRequests(page);
  // A minute after the seed, held there: a relative time ("just now", "2 minutes ago", "3 weeks
  // ago") widens its column with the gap between the seed and the read, which moves with the
  // run's pace on the stack and with the recording's age in a replay. `setFixedTime` keeps the
  // page's timers running while `Date` reads the one moment for the whole row.
  await page.clock.setFixedTime(new Date(Date.parse(seed.seededAt) + 60_000));
  const address = route.path(seed);
  const minElements = route.minElements?.count;
  const failures: LayoutFailure[] = [];
  for (const width of LAYOUT_WIDTHS) {
    // This reading starts at a new width. Do not resize under the pointer left by the last click.
    await page.mouse.move(0, 0);
    await page.setViewportSize({ height: HEIGHT, width });
    await loadSettled(page, route, address, requests);
    const plain = { route: route.name, width };
    failures.push(
      ...judgeReading(plain, await measureSettledPage(page), {
        groups: requiredGroupsOf(route),
        minElements,
      })
    );
    for (const state of route.states ?? []) {
      await loadSettled(page, route, address, requests);
      await state.act(page, seed);
      await waitForRouteSettled(page, route, requests);
      const acted = { route: route.name, state: state.name, width };
      failures.push(
        ...judgeReading(acted, await measureSettledPage(page), {
          groups: requiredGroupsOf(route, state),
          minElements,
        })
      );
    }
  }
  expect(
    failures.map((failure) => failure.message),
    "layout breaches, missing required groups, and pages that drew too little"
  ).toEqual([]);
}
