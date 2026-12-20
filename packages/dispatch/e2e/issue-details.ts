import { expect, type Locator, type Page } from "@playwright/test";

import { type ClickBounds, clickBounds, setExpanded, waitBeforeClick } from "./settled";

/**
 * Today's issue sidebar (`web/src/features/issue/IssueSidebar.tsx`): every property Details held,
 * in its groups. Beside the body from 1280 px, folded under the header from 761 to 1279 px, after
 * the body at 760 px and below.
 */
export function issueSidebar(page: Page): Locator {
  return page.locator("[data-issue-sidebar]");
}

/** The disclosure that opens the folded sidebar (761 to 1279 px). */
export function issueSidebarFold(page: Page): Locator {
  // The fold's own disclosure, its first child: the box it opens stands inside the same element
  // and holds controls of its own with `aria-controls` (the collaborators' count, a list's "+N").
  return page.locator("[data-sidebar-fold] > button[aria-controls]");
}

/** Answers the sidebar once it is drawn, opening its fold first where the page folds it. `bounds`
 *  are the click helpers' (`e2e/settled.ts`). The reads before the fold's click - the sidebar
 *  drawn, and whether the page folds it - are made under the click helpers' renderer probe, so a
 *  renderer that stops answering is named here rather than at the end of a read's own timeout. */
export async function openIssueDetails(
  page: Page,
  bounds: ClickBounds = clickBounds
): Promise<Locator> {
  const what = "the issue sidebar's fold";
  const sidebar = issueSidebar(page);
  const fold = issueSidebarFold(page);
  const folds = await waitBeforeClick(
    what,
    page,
    expect(sidebar)
      .toBeAttached()
      .then(() => fold.count()),
    bounds
  );
  if (folds > 0) {
    await setExpanded(what, fold, "open", fold, bounds);
  }
  await expect(sidebar).toBeVisible();
  return sidebar;
}

/** The sidebar's label of each row a test names by Details' old id. */
const ROW_LABELS: Readonly<Record<string, string>> = {
  advances: "Advances",
  components: "Components",
  links: "Links",
  "opened-by": "Opened by",
  parent: "Parent",
  "pull-requests": "Pull requests",
  repository: "Repository",
  route: "Messages go to",
};

/** One row of the sidebar, by its id: `advances`, `opened-by`, `route`, `parent`, `repository`,
 *  `components`, `pull-requests`, `links`. Referenced by stands under the body, and the agents
 *  following in the header's "⋯" menu. */
export function issueDetailsRow(page: Page, id: string): Locator {
  const label = ROW_LABELS[id];
  if (label === undefined) throw new Error(`the sidebar has no row for ${id}`);
  return issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);
}
