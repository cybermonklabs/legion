/** The accessibility layer: every route state of `e2e/review-routes.ts`'s `scannedRouteStates` -
 *  each scanned entry's settled page and each of its review states - in light and in dark, read
 *  by axe at WCAG 2.0, 2.1 and 2.2 level A and AA (R1 and R2 of dispatch://INFRA-7681/spec).
 *  The rows are untagged, so they run in the full browser lane only (`chromium` project,
 *  `e2e/playwright.config.ts`) and never in the pull-request lane.
 *
 *  A row fails on any axe violation of any impact (and on a node to which axe gives no impact)
 *  that `e2e/accessibility-exclusions.ts` does not cover, on any visible opener or picker field
 *  in either scheme that no selector of `routeStateCovers` matches, and - on a settled page -
 *  where the page's own fixed or sticky parts disagree with the entry's `ownFixedParts`. Each
 *  `(route state, scheme)` prints one `A11Y …` line to stdout and attaches the whole axe result,
 *  and `test.afterAll` fails on any exclusion whose exact route state this worker scanned and
 *  which matched nothing there.
 *
 *  @stack real three of its scanned routes wait on the live document's connected status, which the
 *  Yjs socket alone gives, and its review states open live writes and server-computed state
 *  through `openRouteState` */
import { gzipSync } from "node:zlib";

import AxeBuilder from "@axe-core/playwright";

import { accessibilityExclusions } from "./accessibility-exclusions";
import { exclusionKey, judgeAxe, SETTLED, staleExclusions } from "./accessibility-gate";
import { evaluateWithBoxClip } from "./box-clip";
import { expectTimeout } from "./expect-timeout";
import { routeStateCovers, scannedRouteStates } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { holdRouteState, openRouteState } from "./review-state-open";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

/** WCAG 2.0, 2.1 and 2.2, levels A and AA (R1 of dispatch://INFRA-7681/spec#b-tags-impacts).
 *  Axe's best-practice rules stay out of the gate, since a best practice is not a conformance
 *  failure and this gate refuses a pull request. */
const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

/** Both schemes are read inside one row rather than in a row each. Measured on three routes of
 *  differing weight, one row per route costs 15.0 s against 19.2 s for one row per route and
 *  scheme - a reset, a seed and a sign-in paid once instead of twice - and nothing is lost,
 *  since every report line and every failure names its scheme. */
const SCHEMES = ["light", "dark"] as const;

/** What this worker process scanned, and which exclusions its scans matched. `test.afterAll`
 *  passes both to `staleExclusions`: an entry whose exact route state this process scanned, and
 *  which nothing matched, is stale, and a stale entry would hide the regression it once accepted.
 *
 *  The check is a hook and not a final row because no row can see the run. The shard job
 *  (.github/workflows/dispatch-browser.yaml) places this file's rows one by one, as it places
 *  every row of a fully parallel project (e2e/shard-split.ts), so they may land on any of its
 *  machines, and each machine's workers split its rows again: a final row would sit in one
 *  process and judge entries whose route states another process ran. `afterAll` runs once in each
 *  worker, after the rows that worker ran, which is exactly the set it can judge - and judging
 *  only the exact route states this process scanned is what keeps a worker that ran another state
 *  or another shard from failing for it. */
const scannedHere = new Set<string>();
const matchedHere = new Set<string>();

/** Whether the page draws a fixed or sticky part of its own: inside `#main-content` or inside
 *  its margin column (`#review-margin`), with a non-empty border box once its own and its
 *  ancestors' `clip-path` and `clip` cut it (`clipByInsets`, `e2e/box-clip.ts`), wherever it
 *  lies (a sticky table header below the fold counts, so nothing cuts it to the viewport). A box
 *  clipped to nothing draws no part: dnd-kit's live region (`DndLiveRegion-<n>`), a fixed 1 px box
 *  under `clip: rect(0 0 0 0)` that a drag context such as the Inbox's or the agent workspace's
 *  mounts, speaks to a screen reader alone. The shell's own parts outside those two - the rail's
 *  sticky container, the fixed status corner - are not the page's. */
function hasOwnFixedParts(page: Page): Promise<boolean> {
  return evaluateWithBoxClip(page, () => {
    const boxClip = window.__dispatchBoxClip;
    if (boxClip === undefined) {
      throw new Error(
        "the clip walk is not installed: evaluate this read through evaluateWithBoxClip"
      );
    }
    const roots = [
      document.getElementById("main-content"),
      document.getElementById("review-margin"),
    ].filter((root): root is HTMLElement => root !== null);
    for (const root of roots) {
      for (const element of [root, ...root.querySelectorAll("*")]) {
        const style = getComputedStyle(element);
        if (style.position !== "fixed" && style.position !== "sticky") continue;
        if (style.display === "none" || style.visibility === "hidden") continue;
        const drawn = boxClip.clipByInsets(element.getBoundingClientRect(), element, null);
        if (drawn.right > drawn.left && drawn.bottom > drawn.top) return true;
      }
    }
    return false;
  });
}

/** The visible openers and picker fields drawn in `page` that no selector of `covers` matches.
 *  An opener is any visible element (not a native `<select>`) with `aria-haspopup` other than
 *  `false`, with `aria-expanded`, or a `<summary>`; a picker field is any visible element with
 *  `data-picker-field`, read once per picker token its value lists, covered only by a selector
 *  naming `data-picker-field` and that token. Every selector of `covers` is parsed first through
 *  `Element.matches`, so a malformed selector throws and fails the row. */
function uncoveredOpeners(page: Page, covers: readonly string[]): Promise<readonly string[]> {
  return page.evaluate((selectors) => {
    for (const selector of selectors) {
      document.documentElement.matches(selector);
    }

    const visible = (element: Element): boolean => {
      if (!element.checkVisibility({ checkVisibilityCSS: true })) return false;
      const rect = element.getBoundingClientRect();
      return rect.width > 0 && rect.height > 0;
    };

    const roleOf = (element: Element): string => {
      const explicit = element.getAttribute("role");
      if (explicit !== null && explicit.trim() !== "") return explicit.trim();
      const tag = element.tagName.toLowerCase();
      if (tag === "button" || tag === "summary") return tag;
      if (tag === "a" && element.hasAttribute("href")) return "link";
      if (tag === "textarea") return "textbox";
      if (tag === "input") return element.getAttribute("type") ?? "textbox";
      if (element.getAttribute("contenteditable") === "true") return "textbox";
      return tag;
    };

    const nameOf = (element: Element): string => {
      const label = element.getAttribute("aria-label");
      if (label !== null && label.trim() !== "") return label.trim();
      const labelledBy = element.getAttribute("aria-labelledby");
      if (labelledBy !== null && labelledBy.trim() !== "") {
        const joined = labelledBy
          .trim()
          .split(/\s+/u)
          .map((id) => document.getElementById(id)?.textContent?.trim() ?? "")
          .filter((text) => text !== "")
          .join(" ");
        if (joined !== "") return joined;
      }
      if (element instanceof HTMLTextAreaElement || element instanceof HTMLInputElement) {
        const fromLabels = [...(element.labels ?? [])]
          .map((item) => item.textContent?.trim() ?? "")
          .filter((text) => text !== "")
          .join(" ");
        if (fromLabels !== "") return fromLabels;
      }
      const text = (
        element instanceof HTMLElement ? element.innerText : (element.textContent ?? "")
      )
        .replace(/\s+/gu, " ")
        .trim();
      if (text !== "") return text.slice(0, 80);
      return element.getAttribute("title")?.trim() ?? "";
    };

    const selectorOf = (element: Element): string => {
      const parts: string[] = [];
      let current: Element | null = element;
      for (let depth = 0; current !== null && depth < 4; depth += 1) {
        const tag = current.tagName.toLowerCase();
        if (current.id !== "") {
          parts.unshift(`${tag}#${CSS.escape(current.id)}`);
          break;
        }
        const testId = current.getAttribute("data-testid");
        if (testId !== null) {
          parts.unshift(`${tag}[data-testid="${CSS.escape(testId)}"]`);
          break;
        }
        let step = tag;
        if (depth === 0) {
          const ariaLabel = current.getAttribute("aria-label");
          const haspopup = current.getAttribute("aria-haspopup");
          const picker = current.getAttribute("data-picker-field");
          if (ariaLabel !== null) step += `[aria-label="${CSS.escape(ariaLabel)}"]`;
          else if (haspopup !== null) step += `[aria-haspopup="${CSS.escape(haspopup)}"]`;
          if (picker !== null) step += `[data-picker-field="${CSS.escape(picker)}"]`;
        }
        const parentEl: Element | null = current.parentElement;
        if (parentEl !== null) {
          const sameTag = [...parentEl.children].filter(
            (child) => child.tagName === current?.tagName
          );
          if (sameTag.length > 1) {
            step += `:nth-of-type(${sameTag.indexOf(current) + 1})`;
          }
        }
        parts.unshift(step);
        current = parentEl;
      }
      return parts.join(" > ");
    };

    const missing: string[] = [];

    for (const element of document.querySelectorAll(
      '[aria-haspopup]:not([aria-haspopup="false"]), [aria-expanded], summary'
    )) {
      if (element.tagName === "SELECT" || !visible(element)) continue;
      if (selectors.some((selector) => element.matches(selector))) continue;
      const role = roleOf(element);
      const name = nameOf(element);
      const selector = selectorOf(element);
      missing.push(`opener ${role} ${JSON.stringify(name)} at ${selector}`);
    }

    for (const element of document.querySelectorAll("[data-picker-field]")) {
      if (!visible(element)) continue;
      const pickers = (element.getAttribute("data-picker-field") ?? "")
        .trim()
        .split(/\s+/u)
        .filter((token) => token !== "");
      for (const picker of pickers) {
        const covered = selectors.some(
          (selector) =>
            selector.includes("data-picker-field") &&
            selector.includes(picker) &&
            element.matches(selector)
        );
        if (covered) continue;
        const role = roleOf(element);
        const name = nameOf(element);
        const selector = selectorOf(element);
        missing.push(`picker field (${picker}) ${role} ${JSON.stringify(name)} at ${selector}`);
      }
    }

    return missing;
  }, covers);
}

for (const item of scannedRouteStates) {
  const { key, route, state } = item;
  const stateName = state?.name ?? SETTLED;
  const title =
    state === undefined
      ? `${route.name} has no accessibility violation in light or dark`
      : `${route.name} in state ${state.name} has no accessibility violation in light or dark`;
  const covers = routeStateCovers(route);

  // SLOW(>=2s): a database reset, the review corpus, a sign-in, opening the route state and two
  // axe scans of a drawn page.
  test(title, async ({ browser }, testInfo) => {
    // The seed's waits give up at the bound this row's own assertions use, inside the row's clock.
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    await withAlice(browser, async (page) => {
      // Light is emulated before the page opens, so the open's own settle and witness hold the
      // light scan; each later scheme is switched to and held again before its scan.
      await page.emulateMedia({ colorScheme: "light" });
      await openRouteState(page, item, seed);
      const axeFailures: string[] = [];
      for (const colorScheme of SCHEMES) {
        if (colorScheme !== "light") {
          await page.emulateMedia({ colorScheme });
          await holdRouteState(page, item);
        }
        const results = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze();
        await testInfo.attach(`axe ${key} ${colorScheme}.json.gz`, {
          body: gzipSync(JSON.stringify(results, null, 2)),
          contentType: "application/gzip",
        });

        const judged = judgeAxe(results, key, accessibilityExclusions);
        for (const matched of judged.matchedKeys) matchedHere.add(matched);
        for (const failure of judged.failures) axeFailures.push(`${failure} [${colorScheme}]`);
        console.log(
          `A11Y route=${route.name} state=${stateName} scheme=${colorScheme} ` +
            `critical=${judged.counts.critical} serious=${judged.counts.serious} ` +
            `moderate=${judged.counts.moderate} minor=${judged.counts.minor} ` +
            `accepted=${judged.accepted}`
        );

        const uncovered = await uncoveredOpeners(page, covers);
        expect
          .soft(
            uncovered,
            `openers of ${key} in ${colorScheme} covered by no selector of routeStateCovers(${route.name})`
          )
          .toEqual([]);
      }
      // After both scans, so an entry is judged stale only against a route state this process
      // really read, and a row that failed before it scanned leaves nothing behind to judge.
      scannedHere.add(key);

      if (state === undefined) {
        expect
          .soft(
            await hasOwnFixedParts(page),
            `${route.name}: ownFixedParts in e2e/review-routes.ts matches the page's fixed or sticky parts`
          )
          .toBe(route.ownFixedParts);
      }
      expect
        .soft(axeFailures, "axe violations no entry of e2e/accessibility-exclusions.ts covers")
        .toEqual([]);
    });
  });
}

test.afterAll(() => {
  const stale = staleExclusions(accessibilityExclusions, scannedHere, matchedHere).map(
    exclusionKey
  );
  expect(
    stale,
    "entries of e2e/accessibility-exclusions.ts whose route state was scanned and which matched nothing"
  ).toEqual([]);
});
