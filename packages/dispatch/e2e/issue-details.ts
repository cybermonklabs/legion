import { expect, type Locator, type Page } from "@playwright/test";

import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { issueSidebar, sidebarFold } from "./issue-page";
import { settledState } from "./settled";

/**
 * The properties of an issue a reader does not act on in the header stand in the page's own
 * sidebar (the design's Part 2, 11.2: People, Labels, Where it sits, Review, Code, About,
 * History), each property a row named by its label, and each field's editor is the field itself
 * (11.3). The design's 11.4 names the Details panel among what goes: "The Details panel, closed
 * by default - every field it held has a place above: the sidebar's groups (History among them),
 * the '⋯' menu, or the foot of the page. Shift+M, which opened it, opens and closes the sidebar
 * below 1280 px." These helpers read a property where the sidebar draws it.
 */

/** Opens the sidebar as a reader does, unless its groups are drawn already: by the fold's own
 *  control where the width folds them away. Answers the box the groups stand in. */
export async function openIssueDetails(page: Page): Promise<Locator> {
  const sidebar = issueSidebar(page);
  const fold = sidebarFold(page);
  // Which of the two shapes the page draws is read once it has drawn one of them
  // (`settledState`): the page draws the groups themselves at every width but the fold's band,
  // 761 to 1279 px, where it draws the line and hides them behind it (`IssuePage`,
  // `SidebarFold`). A read taken in the frame a load or a resize lands in finds neither - the
  // page is still drawing - and a helper that acted on that answer would press nothing and
  // leave the row waiting out its whole timeout on groups nobody opened
  // (`table-controls.e2e.ts`'s R8 rows, which call this straight after a `page.goto`).
  const shape = await settledState("the issue page's sidebar", [
    ["its groups", sidebar],
    ["the fold over them", fold],
  ]);
  if (shape === "the fold over them") {
    // The fold draws its own state with the page, and no read of this helper's changes it, so
    // one answer says whether the groups already stand open behind the line. A probe of
    // 2026-12-05 read the fold at 1024x768 `aria-expanded="false"` with its slot hidden, after
    // a resize from 1440 px and after a load at that width alike, and the groups drawn with
    // `"true"` once it was pressed.
    const expanded = await fold.getAttribute("aria-expanded");
    if (expanded !== "true") await fold.click();
  }
  await expect(sidebar, "the sidebar's groups did not open").toBeVisible();
  return sidebar;
}

/** Who follows the issue, which the Details panel drew as "Subscribers: N": the header's "⋯"
 *  menu holds it as "Agents following (N)" (the design's 11.1 row 9 and 11.3, and 11.4's "The
 *  Subscribers field"). Opens the menu and answers that control, which draws the same
 *  Subscribed agents panel when it is pressed. */
export async function agentsFollowing(page: Page, count: number): Promise<Locator> {
  await page.getByTestId("issue-header").getByRole("button", { exact: true, name: "More" }).click();
  return page.getByRole("button", { name: `Agents following (${count})` });
}

/** The sidebar row each row of the Details panel became, by the id that panel gave it. The
 *  sidebar names a row by its label (`SidebarRow`), the design's own word for the property
 *  (`issue-page/page-structure.ts`'s `PROPERTY_LABELS`). The header owns the primary pull request;
 *  Code's plural Pull requests row holds only the others, and is absent when the primary is
 *  the only pull request. */
const SIDEBAR_LABEL_OF: Readonly<Record<string, string>> = {
  advances: PROPERTY_LABELS.advances,
  collaborators: PROPERTY_LABELS.collaborators,
  components: PROPERTY_LABELS.components,
  links: PROPERTY_LABELS.external_links,
  "opened-by": PROPERTY_LABELS.opened_by,
  parent: PROPERTY_LABELS.parent,
  "pull-requests": "Pull requests",
  repository: PROPERTY_LABELS.repository,
  route: PROPERTY_LABELS.route,
};

/** One property of the issue, where the sidebar draws it, by the id the Details panel gave its
 *  row: `advances`, `opened-by`, `route`, `parent`, `repository`, `components`,
 *  `pull-requests`, `links` or `collaborators`. What references the issue is no row of the
 *  sidebar: the design's 11.2 puts "Referenced by (N)" at the foot of the page. */
export function issueDetailsRow(page: Page, id: string): Locator {
  const label = SIDEBAR_LABEL_OF[id];
  if (label === undefined) throw new Error(`the sidebar draws no row for ${id}`);
  return issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);
}

/** What references the issue, where both pages now draw it: under the body, at the foot of the
 *  page (`issue/IssueReferencedBy.tsx`). The design's 11.3 puts "'Referenced by (N)' at the
 *  foot of the page" and 11.4 takes it out of the header and of Details, so a row that read it
 *  in the header reads it here. The control carries its count once its list has been read, and
 *  opens the list, which is the region named "Referenced by". */
export function issueReferencedBy(page: Page): Locator {
  return page.locator("[data-issue-references]");
}
