import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { PLAIN_ISSUE_TABS } from "@legion/contracts/dispatch-issue-tabs";

import { ISSUE_TABS } from "../../web/src/features/refs/page-routes";
import {
  newIssuePageOtherViews,
  newIssuePageViews,
  type PageEntry,
  storedTextRoutes,
  storedTextSurfaces,
  todayIssuePageOtherViews,
  todayIssuePageViews,
} from "../stored-text-pages";
import { walkRoutes } from "../two-builds-routes";

// The parse counter (`e2e/parse-count.e2e.ts`) says "no page that draws stored text parses" over
// the surfaces it walks, so a page or view the dashboard adds without a surface is one the claim
// silently leaves out. `e2e/stored-text-pages.ts` names a surface for every route the router
// holds (through `walkRoutes`, which `two-builds-routes.test.ts` holds to `app.tsx`) and every
// view of either issue page, or why none walks it; these rows hold it to those lists both ways.

// `ROUTE_PRESETS` is the issue address module's own constant, so its views are read from its
// source, as `two-builds-routes.test.ts` reads the router's.
const issueAddress = readFileSync(
  fileURLToPath(new URL("../../web/src/features/issue-page/issue-address.ts", import.meta.url)),
  "utf8"
);
const routePresets = [
  ...(/^const ROUTE_PRESETS\b[^=]*= \{\n([\s\S]*?)\n\};$/m.exec(issueAddress)?.[1] ?? "").matchAll(
    /^\s*"?([\w-]+)"?:/gm
  ),
].map((match) => match[1]);

/** Every entry of the inventory, each under the name its failure names it by. */
const entries: readonly { readonly name: string; readonly entry: PageEntry }[] = [
  ...Object.entries(storedTextRoutes).map(([path, entry]) => ({ entry, name: `route ${path}` })),
  ...Object.entries(todayIssuePageViews).map(([view, entry]) => ({
    entry,
    name: `today's issue page: ${view}`,
  })),
  ...Object.entries(newIssuePageViews).map(([view, entry]) => ({
    entry,
    name: `the new issue page: ${view}`,
  })),
];

/** What a list holds that the inventory lacks, and what the inventory holds that no list does. */
function compared(listed: readonly string[], inventoried: readonly string[]) {
  return {
    inventoryLacks: listed.filter((name) => !inventoried.includes(name)),
    noListHolds: inventoried.filter((name) => !listed.includes(name)),
  };
}

describe("the inventory of pages that draw stored text", () => {
  test("issue-address.ts declares ROUTE_PRESETS this test can read", () => {
    expect(routePresets.length).toBeGreaterThan(0);
  });

  test("holds every route of walkRoutes, and no route it does not hold", () => {
    expect(
      compared(
        walkRoutes.map((route) => route.path),
        Object.keys(storedTextRoutes)
      )
    ).toEqual({ inventoryLacks: [], noListHolds: [] });
  });

  test("holds every view of today's issue page, PLAIN_ISSUE_TABS and ISSUE_TABS among them, and no view they do not hold", () => {
    expect(
      compared(
        [...new Set([...PLAIN_ISSUE_TABS, ...ISSUE_TABS, ...todayIssuePageOtherViews])],
        Object.keys(todayIssuePageViews)
      )
    ).toEqual({ inventoryLacks: [], noListHolds: [] });
  });

  test("holds every view of the new issue page, ROUTE_PRESETS among them, and no view they do not hold", () => {
    expect(
      compared([...routePresets, ...newIssuePageOtherViews], Object.keys(newIssuePageViews))
    ).toEqual({ inventoryLacks: [], noListHolds: [] });
  });

  test("gives no two surfaces one name", () => {
    expect(
      storedTextSurfaces.filter((name, index) => storedTextSurfaces.indexOf(name) !== index)
    ).toEqual([]);
  });

  test("names, for every entry, the surfaces that walk it or why none does", () => {
    const walked = new Set<string>(storedTextSurfaces);
    expect(
      entries.flatMap(({ entry, name }) => [
        ...entry.surfaces
          .filter((surface) => !walked.has(surface))
          .map((surface) => `${name} names ${surface}, which is no surface of the walk`),
        ...(entry.surfaces.length === 0 && (entry.excluded ?? "").trim() === ""
          ? [`${name} names no surface and no reason`]
          : []),
        ...(entry.excluded !== undefined && entry.excluded.trim() === ""
          ? [`${name} is excluded with no reason`]
          : []),
        ...(entry.drawsNoStoredText === true && entry.surfaces.length === 0
          ? [`${name} draws no stored text and no surface walks it`]
          : []),
      ])
    ).toEqual([]);
  });

  test("walks every surface through a route or view it holds", () => {
    const named = new Set(entries.flatMap(({ entry }) => entry.surfaces));
    expect(storedTextSurfaces.filter((surface) => !named.has(surface))).toEqual([]);
  });

  test("prints each exclusion with its reason, and maps at least one entry to a surface", () => {
    for (const { entry, name } of entries) {
      if (entry.excluded !== undefined) console.log(`excluded: ${name}: ${entry.excluded}`);
    }
    const mapped = entries.filter(({ entry }) => entry.surfaces.length > 0).length;
    if (mapped === 0) {
      throw new Error("UNKNOWN: the inventory maps no route or view to a surface of the walk");
    }
    console.log(`${mapped} of ${entries.length} entries are walked by a surface`);
  });
});
