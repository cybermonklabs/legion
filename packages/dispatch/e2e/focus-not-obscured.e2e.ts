/** The focus-not-obscured and focus-visible layer: every route state of `e2e/review-routes.ts`'s
 *  `scannedRouteStates` - each scanned entry's settled page and each of its review states - walked
 *  with Tab to verify WCAG 2.2 SC 2.4.11 (Focus Not Obscured) and SC 2.4.7 (Focus Visible).
 *  The rows are untagged, so they run in the full browser lane only (`chromium` project,
 *  `e2e/playwright.config.ts`) and never in the pull-request lane.
 *
 *  Each row prints one `FOCUS …` line to stdout and fails where `focused` is 0, where any element
 *  is persistently wholly covered by fixed or sticky parts painted above it, where any focused
 *  element has no visible box (`unseen`), where a press dropped the focus partway (`dropped`:
 *  it left the focus on no element, and the next press went on down the page or the element
 *  before it had left the document), or where the walk reaches `FOCUS_BOUND`.
 *
 *  @stack real three of its scanned routes wait on the live document's connected status, which the
 *  Yjs socket alone gives, and its review states open live writes and server-computed state
 *  through `openRouteState` */
import { SETTLED } from "./accessibility-gate";
import { expectTimeout } from "./expect-timeout";
import { COVER_RECHECK_MS, FOCUS_BOUND, formatFocusElement, walkFocus } from "./focus-obscured";
import { scannedRouteStates } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { openRouteState } from "./review-state-open";
import { expect, test } from "./test";
import { withAlice } from "./users";

/** Per-row timeout: a cover recheck (`COVER_RECHECK_MS`) at every press of `FOCUS_BOUND`, plus
 *  120 s for the database reset, review corpus seed, `openRouteState`, and the walk's settled
 *  reads, so a row with covers at every press still reports each one instead of ending at the
 *  project's 60 s default (`e2e/playwright.config.ts`). */
const FOCUS_ROW_TIMEOUT_MS = FOCUS_BOUND * COVER_RECHECK_MS + 120_000;

for (const item of scannedRouteStates) {
  const { key, route, state } = item;
  const stateName = state?.name ?? SETTLED;
  const title =
    state === undefined
      ? `${route.name} hides no focused element under a fixed or sticky part`
      : `${route.name} in state ${state.name} hides no focused element under a fixed or sticky part`;

  // SLOW(>=2s): a database reset, the review corpus, a sign-in, opening the route state, and a
  // full Tab walk with settled frame reads and cover rechecks across the drawn page.
  test(title, async ({ browser }, testInfo) => {
    test.setTimeout(FOCUS_ROW_TIMEOUT_MS);
    // The seed's waits give up at the bound this row's own assertions use, inside the row's clock.
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    await withAlice(browser, async (page) => {
      await openRouteState(page, item, seed);
      const witness = state?.opened(page);
      const result = await walkFocus(page, {
        bound: FOCUS_BOUND,
        witness,
        route: route.name,
        state: stateName,
      });

      console.log(
        `FOCUS route=${route.name} state=${stateName} presses=${result.presses} ` +
          `focused=${result.focused} stop=${result.stop} covered=${result.covered.length} ` +
          `unseen=${result.unseen.length} dropped=${result.dropped.length}`
      );
      await testInfo.attach(`focus ${key}.json`, {
        body: JSON.stringify(result, null, 2),
        contentType: "application/json",
      });

      expect
        .soft(
          result.focused,
          `${key}: focus walk focused at least one element (stop=${result.stop})`
        )
        .toBeGreaterThan(0);
      expect
        .soft(
          result.stop,
          `${key}: focus walk reached bound (${FOCUS_BOUND} presses) without completing`
        )
        .not.toBe("bound");
      expect
        .soft(
          result.covered.map(
            (entry) =>
              `${formatFocusElement(entry.element)} covered by ${entry.parts
                .map((part) => `${part.position} ${formatFocusElement(part.description)}`)
                .join(", ")}`
          ),
          `${key}: focused elements wholly covered by fixed or sticky parts`
        )
        .toEqual([]);
      expect
        .soft(
          result.unseen.map((entry) => formatFocusElement(entry.element)),
          `${key}: focused elements with no visible box`
        )
        .toEqual([]);
      const drops = result.dropped.map((element) => formatFocusElement(element));
      expect
        .soft(drops, `${key}: the focus was dropped partway, after ${drops.join("; ")}`)
        .toEqual([]);
    });
  });
}
