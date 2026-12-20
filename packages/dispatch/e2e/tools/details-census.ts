/**
 * The census of today's issue page's Details at the merge base of INFRA-6758 t-header-sidebar
 * (`5fd36169`): each row Details drew - its id (`data-testid="issue-details-<id>"`), its label
 * (`dt`) - and the accessible names of the controls and links in its value (`dd`), with the
 * issue's own key written `{key}`, so the fixture reads the same for any seeded key. The plan's
 * row 5, "every property Details showed is reachable" (`e2e/issue-header-sidebar.stub.e2e.ts`),
 * reaches each in the sidebar or in the place the design moved it to.
 *
 * It was run once, from a spec on a branch at `5fd36169` that seeds the row's own page, opens
 * Details and writes `censusOfDetails(page, key)` to `e2e/fixtures/header-details-census.json`;
 * the fixture is committed, and nothing reads Details now.
 */
import type { Page } from "@playwright/test";

/** One row of Details: its id, its label, and the names of what a reader could press in it. */
export interface CensusRow {
  readonly controls: readonly string[];
  readonly id: string;
  readonly label: string;
}

/** Reads every row of the open Details panel on `page`, in the order Details drew them. */
export async function censusOfDetails(page: Page, key: string): Promise<readonly CensusRow[]> {
  return page.locator('[data-testid="issue-details"] [data-testid^="issue-details-"]').evaluateAll(
    (rows, issueKey) =>
      rows
        .filter((row) => row.querySelector("dt") !== null)
        .map((row) => {
          const named = (element: Element) =>
            (element.getAttribute("aria-label") ?? element.textContent ?? "")
              .replace(/\s+/gu, " ")
              .trim()
              .replaceAll(issueKey, "{key}");
          const value = row.querySelector("dd");
          return {
            controls: [
              ...(value?.querySelectorAll("a[href], button, input, select, textarea") ?? []),
            ]
              .map(named)
              .filter((name) => name !== ""),
            id: (row.getAttribute("data-testid") ?? "").replace(/^issue-details-/u, ""),
            label: (row.querySelector("dt")?.textContent ?? "").trim(),
          };
        }),
    key
  );
}
