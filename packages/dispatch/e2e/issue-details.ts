import { expect, type Locator, type Page } from "@playwright/test";

import { type ClickBounds, clickBounds, setExpanded, waitBeforeClick } from "./settled";

/** The issue sidebar's DOM host, also used by first-paint observers. */
export const ISSUE_SIDEBAR_SELECTOR = "[data-issue-sidebar]";

/**
 * Today's issue sidebar (`web/src/features/issue/IssueSidebar.tsx`): every property Details held,
 * in its groups. Beside the body from 1280 px, folded under the header from 761 to 1279 px, after
 * the body at 760 px and below.
 */
export function issueSidebar(page: Page): Locator {
  return page.locator(ISSUE_SIDEBAR_SELECTOR);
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
  assignee: "Assignee",
  claim: "Claimed by",
  components: "Components",
  "due-date": "Due date",
  links: "Links",
  "opened-by": "Opened by",
  parent: "Parent",
  "pull-requests": "Pull requests",
  repository: "Repository",
  route: "Messages go to",
};

/** One row of the sidebar, by its id: `advances`, `opened-by`, `route`, `parent`, `due-date`,
 *  `repository`, `components`, `pull-requests`, `links`. Referenced by stands under the body
 *  (`issueReferencedBy`), and the agents following in the header's "⋯" menu
 *  (`openAgentsFollowing`). */
export function issueDetailsRow(page: Page, id: string): Locator {
  const label = ROW_LABELS[id];
  if (label === undefined) throw new Error(`the sidebar has no row for ${id}`);
  return issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);
}

/** The header's "⋯" menu's Agents following, once the page has read who follows the issue: its
 *  words are "Agents following" and the count (the design's Part 2, 11.1 row 9). */
export function agentsFollowing(page: Page, count?: number): Locator {
  return page.locator("[data-issue-more-menu]").getByRole("button", {
    name: count === undefined ? /^Agents following/ : `Agents following ${count}`,
  });
}

/** Opens the header's "⋯" menu and presses Agents following, which draws the list of the agent
 *  sessions subscribed to the issue under the header's first line; answers that list. */
export async function openAgentsFollowing(page: Page, count?: number): Promise<Locator> {
  await page.getByTestId("issue-header").getByRole("button", { exact: true, name: "More" }).click();
  await agentsFollowing(page, count).click();
  return page.getByRole("region", { name: "Subscribed agents" });
}

/** What references the issue, at the page's foot under the body: its control names the count,
 *  "Referenced by (N)" (the design's Part 2, 11.3), and the list it opens is the region named
 *  "Referenced by". */
export function issueReferencedBy(page: Page): Locator {
  return page.locator("[data-issue-references]");
}
