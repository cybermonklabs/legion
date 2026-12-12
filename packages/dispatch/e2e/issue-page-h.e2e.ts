/** @stack real the seed's approvals, claim, blockers and pins are the server's own, and one row
 *  writes each control's value through Dispatch and reads it back after a reload */
import AxeBuilder from "@axe-core/playwright";
import { LAYOUT_GROUP_MAX } from "../web/src/components/CappedGroup";
import { assigneeControlName } from "../web/src/features/issue/AssigneeControl";
import { dueDateTextControlName } from "../web/src/features/issue/DueDateControl";
import { labelsControlName } from "../web/src/features/issue/IssueLabels";
import { SIDEBAR_GROUPS } from "../web/src/features/issue/IssueSidebar";
import { repoControlName, repoTextControlName } from "../web/src/features/issue/RepoControl";
import {
  blockedByControlName,
  referencedByControlName,
} from "../web/src/features/issue-page/details-names";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  MARGIN_SECTION_ORDER,
  PROPERTY_LABELS,
} from "../web/src/features/issue-page/page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  PHASE_WORDS,
  PROGRESS_NOUNS,
  ROLE_STATE_WORDS,
} from "../web/src/features/issue-page/page-words";
import {
  priorityTriggerName,
  savingPriorityTriggerName,
} from "../web/src/features/priorities/IssuePriorityLine";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createPriority,
  createProject,
  getIssue,
  getIssueLegion,
  getMyState,
  patchIssue,
  putIssueState,
  putProjectDefaultRepository,
} from "./api";
import { listOf, listTrigger } from "./filters";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { issueReferencedBy } from "./issue-details";
import {
  closeDetails,
  filterRow,
  gotoIssue,
  issueRead,
  issueSidebar,
  marginShell,
  openDetails,
  phase,
  showWholeHistory,
  sidebarFold,
  viewportAt,
} from "./issue-page";
import {
  CHANGES_REASON,
  COMPONENT_TITLE,
  detailsRow,
  filesList,
  IMPLEMENTING,
  LEGION_PROJECT,
  legionBlock,
  legionLine,
  liveUpdateTakesTheParentLink,
  marginSection,
  ONE_PAST_PAGE,
  OTHER_LINK,
  PINNED_FIRST_LINE,
  PLANNER,
  PLANNER_TITLE,
  PRIORITY_TITLE,
  PROJECT,
  PULL_NUMBER,
  pinsList,
  QUESTION,
  REPOSITORY,
  RUN_AGENT,
  routeLiveLegion,
  seedDetailsIssue,
  seedLegionBlock,
  TWENTY_LABELS,
  UNPINNED_COMMENT,
} from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { type LegionStateSeed, seedLegionState } from "./legion-state-seed";
import { routeSocketRoundTrips, spendPageClock } from "./round-trips";
import { safariPress } from "./safari-press";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { assertWhole } from "./unclipped";
import { asUser } from "./users";

/**
 * Details' properties and pins: the rows of the three sections and their controls, the one Add
 * control, the key `l`, the reader's pins, and no comment, question or message of the issue.
 * Every row reads `seedDetailsIssue` as alice with the new page on (`phase`), and writes through
 * Dispatch.
 */

/** The sidebar's rows, in the order its groups draw them (the design's Part 2, 11.2: People,
 *  Labels, Where it sits, Review, Code, About). The status and the priority are no rows of it:
 *  11.1 keeps them in the header, and 11.7 moves the assignee, the labels and the children's
 *  progress out of the header's properties line into these groups. */
const ONE_SIDEBAR_ROWS = [
  PROPERTY_LABELS.assignee,
  PROPERTY_LABELS.claim,
  PROPERTY_LABELS.route,
  PROPERTY_LABELS.collaborators,
  PROPERTY_LABELS.advances,
  PROPERTY_LABELS.parent,
  "Children",
  "All under it",
  PROPERTY_LABELS.due_date,
  PROPERTY_LABELS.tasks,
  PROPERTY_LABELS.blocked_by,
  PROPERTY_LABELS.blocks,
  "Pull requests",
  PROPERTY_LABELS.external_links,
  PROPERTY_LABELS.repository,
  PROPERTY_LABELS.components,
  PROPERTY_LABELS.files,
  PROPERTY_LABELS.opened_by,
  "Updated",
];

/** The due date the row of every property gives ONE. */
const ONE_DUE_DATE = "2026-12-03";

/** The tags `e2e/accessibility.e2e.ts` holds the dashboard to. */
const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

/** The page's words the labels control and the Repository and Due date rows' text controls are
 *  named from inside `NoTooltips` (`labelsControlName`, `repoTextControlName`,
 *  `dueDateTextControlName`). */
const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

/** The page's ink and the grey a link of its prose is underlined in, as the prototype's `.lnk`
 *  draws them. */
const INK = "rgb(28, 25, 23)";
const UNDERLINE = "rgb(168, 162, 158)";

/** The blue the page draws a link in (`linkText`): "Blue only for links, focus, the selected
 *  item and the unread dot" (Part 5, 21.2 rule 7). */
const LINK = "oklch(0.5 0.134 242.749)";

/** The secondary ink the page draws a quiet control in (`textSecondaryHoverToPrimary`), which
 *  "Referenced by (N)" at the foot of the page takes (the design's 11.3). */
const CONTROL_INK = "oklch(0.372 0.044 257.287)";

/** The ink the sidebar draws a value in (`textPrimaryOnSurface`), where the page's prose takes
 *  `INK`. */
const SIDEBAR_INK = "oklch(0.208 0.042 265.755)";

/** The muted ink the sidebar draws a field's label in (`textMutedOnSurface`), which the design
 *  gives the 12 px label of a field (11.2). Details' rows drew their names in the page's own
 *  quiet grey. */
const SIDEBAR_QUIET = "oklch(0.554 0.046 257.417)";

/** The page's reads of Dispatch from now on: every URL it asked for, decoded, and whether none
 *  is still out. Only `fetch` and `xhr` count, so the live socket never holds a read open. */
function watchRequests(page: Page): { readonly settled: () => boolean; readonly urls: string[] } {
  const urls: string[] = [];
  let out = 0;
  const counted = (request: Request) => ["fetch", "xhr"].includes(request.resourceType());
  const ended = (request: Request) => {
    if (counted(request)) out -= 1;
  };
  page.on("request", (request) => {
    if (!counted(request)) return;
    urls.push(decodeURIComponent(request.url()));
    out += 1;
  });
  page.on("requestfailed", ended);
  page.on("requestfinished", ended);
  return { settled: () => out === 0, urls };
}

/** Whether `locator`'s box lies inside the viewport sideways, so it is read with no sideways
 *  scroll. */
async function expectInsideSideways(page: Page, locator: Locator, what: string): Promise<void> {
  const box = await locator.boundingBox();
  const width = page.viewportSize()?.width ?? 0;
  expect(box, `${what} has no box`).not.toBeNull();
  expect(box?.x ?? -1, `${what} starts left of the viewport`).toBeGreaterThanOrEqual(0);
  expect(
    (box?.x ?? 0) + (box?.width ?? 0),
    `${what} ends right of the viewport`
  ).toBeLessThanOrEqual(width + 1);
}

/** The link inside `scope` to the issue `key`. An issue's link is named by its status word, its
 *  key, its status word and its title, with no space between them, so the key is matched where
 *  it stands and no longer key begins with it (`DET-4` is not `DET-40`). */
function issueLink(scope: Locator, key: string): Locator {
  return scope.getByRole("link", { name: new RegExp(`${key}(?!\\d)`, "u") });
}

// The glyph column each row of the Details panel drew, the fonts it was read in and the
// status's mark in its pill were read here. They go with the panel: the design's 11.2 draws a
// field as "its 12 px label, then its value as plain 14 px text beside it", and the design
// language's 15.2 gives every field that one form, so no row of the sidebar draws a glyph of
// its own for a column to hold.

/**
 * `assertWhole` on each of `locators` in Details, with the window made tall enough at its width
 * for every surface that scrolls between them and the document to hold its content whole, as
 * `approval.e2e.ts` holds a card: Details scrolls as it is meant to wherever it is taller than
 * the window, so what is left to flag is a clip. The window's own height is put back after.
 */
async function assertWholeInDetails(page: Page, locators: readonly Locator[]): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport");
  const hiddenAround = async (): Promise<number> => {
    let taller = 0;
    for (const locator of locators) {
      const hidden = await locator.evaluate((element) => {
        let most = 0;
        for (let node = element.parentElement; node !== null; node = node.parentElement) {
          if (getComputedStyle(node).overflowY !== "visible") {
            most = Math.max(most, node.scrollHeight - node.clientHeight);
          }
        }
        return most;
      });
      taller = Math.max(taller, hidden);
    }
    return taller;
  };
  // Where a box around a locator scrolls - the sidebar's own from 1280 px - it is measured once
  // the sidebar's Review group has landed: until what stands above it has landed, the group holds
  // its place with a loading line one control tall, and its chip and steps then take more lines
  // (`useSettledAboveIt` in `IssueSidebarGroups.tsx`), which that box would hide. Measured at
  // 1280 px: the group grew from 69 to 105 px after the window had been made tall enough.
  if ((await hiddenAround()) > 0) {
    await expect(
      issueSidebar(page).locator('[data-testid="issue-review"] [data-approval-loading]'),
      `the sidebar's Review group has not landed at ${viewport.width} px`
    ).toHaveCount(0);
  }
  const taller = await hiddenAround();
  await page.setViewportSize({ height: viewport.height + taller + 16, width: viewport.width });
  try {
    for (const locator of locators) await assertWhole(locator);
  } finally {
    await page.setViewportSize(viewport);
  }
}

test("the sidebar draws the properties and holds no conversation @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three } = seeded.keys;
    const desktopProject = test.info().project.name !== "iphone";
    if (desktopProject) {
      // (1) The sidebar holds every property and is always drawn (the design's 11.2), so what
      // the panel read when it opened is drawn as the groups are. What the issue blocks comes
      // with the issue's own read (`issue.blocks`), so the group sends no read for it; each
      // issue a row names is drawn by its own read - "each issue by its status, key, status
      // word and title" - in place of the panel's one read of their titles; and the links on
      // GitHub are read as they were.
      await page.setViewportSize(viewportAt(1440));
      const traffic = watchRequests(page);
      await gotoIssue(page, `/issues/${one}/conversation`);
      await expect(issueSidebar(page)).toHaveCount(1);
      await expect
        .poll(() => traffic.settled(), { message: "the load's reads never ended" })
        .toBe(true);
      const urls = traffic.urls;
      const issueRead = (url: string) => new URL(url).pathname === `/api/v1/issues/${three}`;
      // A link on GitHub is read through Dispatch's proxy (`web/src/api/client.ts`'s
      // `githubRest`), which reaches the fake GitHub the seed fills.
      const githubRead = (url: string) => new URL(url).pathname.startsWith("/api/github/rest/");
      await openDetails(page);
      await expect(
        detailsRow(page, PROPERTY_LABELS.blocked_by).locator(`[data-sidebar-issue="${three}"]`),
        "the sidebar draws nothing of what the issue waits on"
      ).toBeVisible();
      await expect
        .poll(() => urls.some(issueRead), {
          message: "the sidebar read no issue a row of it names",
        })
        .toBe(true);
      await expect
        .poll(() => urls.some(githubRead), {
          message: "the sidebar read none of ONE's links on GitHub",
        })
        .toBe(true);

      // (2) Every group of the design's 11.2 drawn once, through a fold and an opening, and
      // nothing of the conversation. People is the first group ("People, Labels, Where it sits,
      // Review, Code, About, History"). The page folds the groups only from 761 to 1279 px
      // (11.2), so they are folded and opened at 1024 px, and the row reads on at 1440 px.
      await expect(
        issueSidebar(page).locator("[data-sidebar-group]").first(),
        "the sidebar does not open on People"
      ).toHaveAttribute("data-sidebar-group", "People");
      await page.setViewportSize(viewportAt(1024));
      await expect(sidebarFold(page), "the page draws no fold at 1024 px").toBeVisible();
      await openDetails(page);
      for (let round = 0; round < 2; round += 1) {
        for (const group of SIDEBAR_GROUPS) {
          await expect(
            page.locator(`[data-sidebar-group="${group}"]`),
            `the page draws ${group} other than once`
          ).toHaveCount(1);
        }
        await closeDetails(page);
        await openDetails(page);
      }
      await page.setViewportSize(viewportAt(1440));
      await expect(
        issueSidebar(page).getByRole("tab", { name: /^(Comments|Pinned)\b/ })
      ).toHaveCount(0);
      await expect(
        issueSidebar(page).getByText(UNPINNED_COMMENT, { exact: false }),
        "the sidebar draws a comment of the issue"
      ).toHaveCount(0);
      await expect(
        issueSidebar(page).getByText(QUESTION, { exact: false }),
        "the sidebar draws a question of the issue"
      ).toHaveCount(0);
      expect(
        await issueSidebar(page)
          .locator("[title]")
          .evaluateAll((held) =>
            held.map((element) => {
              const row = element.closest("[data-sidebar-row]")?.getAttribute("data-sidebar-row");
              return `${row ?? "the sidebar"}: ${element.tagName.toLowerCase()} "${element.getAttribute("title") ?? ""}"`;
            })
          ),
        "an element of the sidebar carries a title"
      ).toEqual([]);
      const editLabels = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(one, {
          labels: TWENTY_LABELS,
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      });
      await editLabels.click();
      await expect(page.getByRole("combobox", { name: "Search or create label" })).toBeVisible();
      // The popover is drawn over the page, outside the drawer (`AnchoredPanel.tsx`), with no
      // role of its own: it is read as the box that holds the labels' listbox.
      const labelsPopover = page
        .getByRole("listbox", { name: "Labels options" })
        .locator("xpath=..");
      await expect(labelsPopover.getByRole("option").first()).toBeVisible();
      await expect(
        marginShell(page).locator("[title]").or(labelsPopover.locator("[title]")),
        "an element of Details or of its labels' popover carries a title"
      ).toHaveCount(0);
      await page.keyboard.press("Escape");

      // (3) The two pins, each a link to its own address with its Unpin, the comment's by the
      // words of its first line and none of the marks its body writes them with.
      const commentPin = pinsList(page).getByRole("link", { exact: true, name: PINNED_FIRST_LINE });
      await expect(commentPin).toHaveAttribute(
        "href",
        buildIssuePath({ id: seeded.pinnedCommentId, key: one, kind: "comment" })
      );
      await expect(commentPin).toHaveText(PINNED_FIRST_LINE);
      await expect(commentPin, "the comment's pin draws its body's marks").not.toContainText("*");
      const historyPin = pinsList(page).getByRole("link", {
        exact: true,
        name: CONTROL_LABELS.history,
      });
      await expect(historyPin).toHaveAttribute(
        "href",
        buildIssuePath({ key: one, kind: "activity" })
      );
      await expect(pinsList(page).getByRole("button", { name: CONTROL_LABELS.unpin })).toHaveCount(
        2
      );
      await closeDetails(page);
    }

    // (4) On a phone: Escape in a box, the three sections inside Details' width, and a pin's
    // and a document's link that close it.
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    // Escape in the blocked-by box leaves the box's editor and goes no further: the sheet stays.
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await blockedBy.getByRole("button", { name: blockedByControlName(one, 1) }).click();
    const blockersBox = blockedBy.getByLabel(`Issues ${one} waits on`, { exact: true });
    await expect(blockersBox).toBeFocused();
    await blockersBox.press("Escape");
    await nextFrames(page);
    await expect(
      issueSidebar(page),
      "Escape in the blocked-by box took the sidebar away"
    ).toBeVisible();
    await expect(blockersBox, "Escape in the blocked-by box left its editor open").toHaveCount(0);
    for (const group of SIDEBAR_GROUPS) {
      await expect(marginSection(page, group)).toBeVisible();
    }
    // Nothing in the sidebar runs past its box at 390 px. Where something does, the message
    // names it: the elements that stick out and hold nothing else that does, each with the row
    // it stands in and how far past the box it runs.
    expect(
      await issueSidebar(page).evaluate((groups) => {
        if (groups.scrollWidth <= groups.clientWidth) return [];
        const room = groups.getBoundingClientRect();
        const over = [...groups.querySelectorAll("*")].filter(
          (element) => element.getBoundingClientRect().right > room.right + 1
        );
        return over
          .filter((element) => !over.some((other) => other !== element && element.contains(other)))
          .map((element) => {
            const row = element.closest("[data-sidebar-row]")?.getAttribute("data-sidebar-row");
            const past = Math.round(element.getBoundingClientRect().right - room.right);
            const words = (element.textContent ?? "").slice(0, 40);
            return `${row ?? "the sidebar"}: ${element.tagName.toLowerCase()} runs ${past} px past it (${words})`;
          });
      }),
      "the sidebar scrolls sideways at 390 px"
    ).toEqual([]);
    const phonePin = pinsList(page).getByRole("link", { exact: true, name: PINNED_FIRST_LINE });
    await assertWholeInDetails(page, [phonePin]);
    await phonePin.click();
    await expect(marginShell(page), "a pin's link left Details open on a phone").toBeHidden();
    await expect(page).toHaveURL(
      buildIssuePath({ id: seeded.pinnedCommentId, key: one, kind: "comment" })
    );
    // A document's link closes it too, as every link followed in Details does on a phone.
    await openDetails(page);
    const firstDocument = (await getIssue(one)).artifacts?.[0];
    expect(firstDocument, `${one} holds no document`).toBeDefined();
    const documentPath = buildIssuePath({
      key: one,
      kind: "artifact",
      slug: firstDocument?.slug ?? "",
    });
    // The row draws the count as the control that opens its list (the design's 11.2, Code), so
    // the document's link stands one press from it.
    await filesList(page).locator("[data-sidebar-files-count]").click();
    const phoneDocument = filesList(page).locator(`a[href="${documentPath}"]`);
    await assertWholeInDetails(page, [phoneDocument]);
    await phoneDocument.click();
    await expect(marginShell(page), "a document's link left Details open on a phone").toBeHidden();
    await expect(page).toHaveURL(documentPath);
    await openDetails(page);
    for (let left = 2; left > 0; left -= 1) {
      const unpin = pinsList(page).getByRole("button", { name: CONTROL_LABELS.unpin });
      await expect(unpin).toHaveCount(left);
      await unpin.first().click();
    }
    await expect(pinsList(page)).toContainText(CONTROL_LABELS.none);
  });
});

test("every property with a value is visible in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, parent, three } = seeded.keys;
    // The project's default repository is the one suggestion the repository's box offers, so
    // the box below is measured with a list that holds an option. ONE names it as its own, and
    // this row reads no other issue's repository.
    await putProjectDefaultRepository(PROJECT, REPOSITORY);
    // ONE's due date, the one property of ONE the shared seed leaves without a value, so the
    // Due date row draws a day and Add has nothing of ONE to list.
    await patchIssue(one, { due_date: ONE_DUE_DATE });
    const desktopProject = test.info().project.name !== "iphone";
    // ONE as Dispatch reads it, which the readings below take who opened it from.
    const oneRead = await getIssue(one);
    expect(oneRead.due_date, `${one} holds no due date`).toBe(ONE_DUE_DATE);
    const opener = oneRead.created_by?.id;
    expect(opener, `${one} names no one who opened it`).toBeDefined();

    // (5) Every width: the rows' order, the twenty labels whole, and each value in its row.
    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      // The labels of the sidebar's rows, in the order its groups draw them (`SidebarRow`).
      // The glyph column each row of the Details panel drew before it is gone with the panel:
      // the design's 11.2 draws a field as "its 12 px label, then its value", and the design
      // language's 15.2 gives every field that one form, so there is no glyph of a row to
      // measure against a column of its own, and no mark of a row to read a font for. The marks
      // the page still draws - the status's icon, a file's kind - are read by the rows that draw
      // them.
      await page.evaluate(() => document.fonts.ready.then(() => undefined));
      expect(
        await issueSidebar(page)
          .locator("[data-sidebar-row]")
          .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-sidebar-row") ?? "")),
        `the sidebar's rows are out of order at ${width} px`
      ).toEqual(ONE_SIDEBAR_ROWS);
      // The labels stand in a group of their own, 10 of the twenty and then "+N", and 3 and
      // "+N" on a phone (the design's 11.2: "Up to 10, then '+N'"; "On a phone each list in it
      // shows 3 entries, then '+N'"), so what the group draws is the first of them, whole, and
      // the count names the rest.
      const shown = TWENTY_LABELS.slice(0, width < 768 ? 3 : LAYOUT_GROUP_MAX);
      const labels = detailsRow(page, PROPERTY_LABELS.labels).locator("[data-author-text]");
      await expect
        .poll(async () =>
          (await labels.allTextContents()).filter((label) => TWENTY_LABELS.includes(label))
        )
        .toEqual(shown);
      await expect(
        detailsRow(page, PROPERTY_LABELS.labels).locator("[data-layout-more]"),
        `the labels end on no "+N" at ${width} px`
      ).toHaveCount(1);
      await assertWholeInDetails(
        page,
        shown.map((label) =>
          detailsRow(page, PROPERTY_LABELS.labels).getByText(label, { exact: true })
        )
      );
      // The checklist of ONE's spec: one of its two items checked. The sidebar's row says it in
      // words ("1 of 2 tasks"), where Details drew the progress chip (the design's 11.2: a field
      // is "its 12 px label, then its value").
      await expect(
        detailsRow(page, PROPERTY_LABELS.tasks).locator("[data-sidebar-tasks]"),
        `the ${PROPERTY_LABELS.tasks} row does not count the spec's items at ${width} px`
      ).toHaveText(`1 of 2 ${PROGRESS_NOUNS.tasks}`);
      // The status and the priority stay the header's (the design's 11.1 row 5), so the sidebar
      // draws no row for either. The assignee moved out of the header's properties line into the
      // People group (11.7: "R13's properties line holds the assignee and the children's
      // progress. Here they are in the sidebar's People and Where it sits groups"), where it is
      // the field's own control, as 11.3 gives every field its editor "at the field itself".
      for (const label of [PROPERTY_LABELS.status, PROPERTY_LABELS.priority]) {
        await expect(
          detailsRow(page, label),
          `the sidebar draws a ${label} row at ${width} px`
        ).toHaveCount(0);
      }
      await expect(
        // The assignee is the shared list's single pick (`MultiSelect`), whose trigger is named
        // for the list and then the person it shows.
        listTrigger(detailsRow(page, PROPERTY_LABELS.assignee), assigneeControlName(one)),
        `the ${PROPERTY_LABELS.assignee} row holds no control of its own at ${width} px`
      ).toHaveCount(1);
      // The rows a control elsewhere on the page opens the sidebar at (`sidebar-reach.ts`),
      // each by the name it stands under: a row of a group (`SidebarRow`), and for the labels a
      // group of their own (the design's 11.2).
      await expect(detailsRow(page, PROPERTY_LABELS.labels)).toHaveAttribute(
        "data-sidebar-group",
        PROPERTY_LABELS.labels
      );
      for (const label of [PROPERTY_LABELS.parent, PROPERTY_LABELS.route]) {
        await expect(detailsRow(page, label)).toHaveAttribute("data-sidebar-row", label);
      }
      // The Code group lists the issue's pull requests, 10 and then "+N" (the design's 11.2),
      // where Details drew one "Pull request" row.
      const pullRequest = detailsRow(page, "Pull requests").getByRole("link", {
        name: new RegExp(`#${PULL_NUMBER}\\b`),
      });
      // Read the full wrapping repository value, not the Edit control under it. The box's
      // description names the repository too, after the value.
      const repository = detailsRow(page, PROPERTY_LABELS.repository)
        .getByText(REPOSITORY, { exact: true })
        .first();
      // The row draws the due date as text too: a button whose press opens the date box, named by
      // the day it shows and what it sets.
      const dueDate = detailsRow(page, PROPERTY_LABELS.due_date).getByRole("button", {
        exact: true,
        name: dueDateTextControlName(one, { dueDate: ONE_DUE_DATE, words: CONTROL_NAME_WORDS }),
      });
      const values: readonly (readonly [string, Locator])[] = [
        ["the repository", repository],
        ["the due date", dueDate],
        ["the pull request", pullRequest],
        [
          "the other link",
          detailsRow(page, PROPERTY_LABELS.external_links).locator(`a[href="${OTHER_LINK}"]`),
        ],
        ["the component", detailsRow(page, PROPERTY_LABELS.components).getByText(COMPONENT_TITLE)],
        [
          "the claim's holder",
          detailsRow(page, PROPERTY_LABELS.claim).getByRole("link", {
            exact: true,
            name: PLANNER_TITLE,
          }),
        ],
        [
          "the release",
          detailsRow(page, PROPERTY_LABELS.claim).getByRole("button", {
            name: `Release the claim on ${one}`,
          }),
        ],
        [
          "the route's control",
          detailsRow(page, PROPERTY_LABELS.route).getByRole("button", {
            name: "Messages default to role:architect",
          }),
        ],
        [
          "the priority's link",
          detailsRow(page, PROPERTY_LABELS.advances).getByRole("link").first(),
        ],
        [
          "who opened it",
          detailsRow(page, PROPERTY_LABELS.opened_by).getByText(opener ?? "", { exact: true }),
        ],
        [
          // The chip of ONE's spec approval request: the Review group draws the primary
          // document's chip on every issue that is no gated root, and the gated root's steps
          // beside it (the design's 11.2, Review; `IssueSidebarGroups`).
          "the spec's approval request",
          marginSection(page, "Review").locator("[data-approval-artifact]"),
        ],
        [
          "Referenced by's control",
          issueReferencedBy(page).getByRole("button", {
            exact: true,
            name: referencedByControlName(undefined),
          }),
        ],
        [
          "a document's link",
          marginSection(page, "Code").getByRole("link", { name: /notes-01\.md/ }),
        ],
      ];
      // Files and documents draws its count as the control that opens them (the design's 11.2,
      // Code; step 9's review, fix 29), so the list is opened before the row reads a link in it.
      await filesList(page).locator("[data-sidebar-files-count]").click();
      for (const [what, at] of values) {
        await expect(at, `${what} is not drawn in Details at ${width} px`).toBeVisible();
        await expectInsideSideways(page, at, `${what} at ${width} px`);
      }
      await expect(
        repository,
        `the Repository row does not draw ${REPOSITORY} at ${width} px`
      ).toHaveText(REPOSITORY);
      await expect(
        dueDate,
        `the Due date row does not draw ${ONE_DUE_DATE} at ${width} px`
      ).toHaveText(ONE_DUE_DATE);
      // Enter on Edit, under the repository's text, opens the box in the row's value, with the
      // focus and the repository in it; Escape draws the text again with the focus back on Edit,
      // so the next width starts from the same row.
      const repositoryEdit = detailsRow(page, PROPERTY_LABELS.repository).getByRole("button", {
        exact: true,
        name: repoTextControlName(one, { resolvedRepo: REPOSITORY, words: CONTROL_NAME_WORDS }),
      });
      await repositoryEdit.focus();
      await page.keyboard.press("Enter");
      const repositoryBox = detailsRow(page, PROPERTY_LABELS.repository).getByRole("combobox", {
        exact: true,
        name: repoControlName(one),
      });
      await expect(
        repositoryBox,
        `Enter on the repository's text opened no box at ${width} px`
      ).toBeVisible();
      await expect(
        repositoryBox,
        `the repository's box did not take the focus at ${width} px`
      ).toBeFocused();
      await expect(
        repositoryBox,
        `the repository's box does not hold ${REPOSITORY} at ${width} px`
      ).toHaveValue(REPOSITORY);
      // The open box is the row's value: as wide as the row's value column, the second of the
      // row's two columns (`details-leaves.tsx`'s `Row`), and wide enough to show the repository
      // whole. The box suggests the project's default repository, set at this row's start, and
      // Chromium draws the list's arrow inside the box once the list holds an option, so both are
      // measured once the list holds the repository, as the reader sees the box.
      // Both are soft, so that a width the box fails at does not stop the widths after it.
      await expect(
        detailsRow(page, PROPERTY_LABELS.repository).locator(
          `datalist > option[value="${REPOSITORY}"]`
        ),
        `the repository's box does not suggest ${REPOSITORY} at ${width} px`
      ).toHaveCount(1);
      const valueColumn = detailsRow(page, PROPERTY_LABELS.repository).locator(
        ":scope > div:last-child"
      );
      const [fieldBox, columnBox] = [
        await repositoryBox.boundingBox(),
        await valueColumn.boundingBox(),
      ];
      expect(fieldBox, `the repository's box has no box at ${width} px`).not.toBeNull();
      expect(columnBox, `the Repository row's value has no box at ${width} px`).not.toBeNull();
      const [fieldWidth, columnWidth] = [fieldBox?.width ?? 0, columnBox?.width ?? 0];
      expect
        .soft(
          Math.abs(fieldWidth - columnWidth),
          `the repository's box is ${fieldWidth} px wide in a value column of ${columnWidth} px at ${width} px`
        )
        .toBeLessThanOrEqual(1);
      // The box filled Details' own width, which held the whole 20-character name. The sidebar's
      // row is the design's two columns - a field is "its 12 px label, then its value" (11.2) -
      // in a column of 22 rem, so the name is longer than the box, and a text box scrolls its
      // own text rather than wrapping it. What the reader reads is the row's text, which wraps
      // and is never cut: "a repository of a long name is whole in Details at every width"
      // holds that at every width, and the box is held to its value's width above.
      await page.keyboard.press("Escape");
      await expect(
        repositoryEdit,
        `Escape in the repository's box did not give the focus back to Edit at ${width} px`
      ).toBeFocused();
      await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(three);
      await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(seeded.titles.three);
      for (const label of ONE_SIDEBAR_ROWS) {
        await expect(
          detailsRow(page, label).getByText(label, { exact: true }),
          `the ${label} row draws its name other than once at ${width} px`
        ).toHaveCount(1);
      }
      if (width === 390) {
        // On a phone the claim's words and the pull request's link wrap, and nothing cuts them.
        await assertWholeInDetails(page, [
          detailsRow(page, PROPERTY_LABELS.claim).getByTestId("issue-claim"),
          pullRequest,
        ]);
      }
      // `main`'s Details held one Add control, which listed the properties with no value yet.
      // The sidebar draws every group "even when a value is empty" (the design's 11.2), so each
      // property stands in its own row with its own control and there is no Add (rule 3).
      await closeDetails(page);
    }

    // (6) Blocks draws the entries the design's cap leaves - 3 on a phone, 10 elsewhere - and
    // then one "+N" control that shows the rest in place (11.2: "Up to 10, then '+N'"; "On a
    // phone each list in it shows 3 entries, then '+N'"). Details drew the first 20 and a Show
    // more under them. Files and documents keeps no list of its own: the design draws its count
    // as the control that opens them (11.2, Code; step 9's review, fix 29), so every document
    // stands one press from that count and none before it.
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const onPhone = 3;
    const blocking = detailsRow(page, PROPERTY_LABELS.blocks).getByRole("link");
    await expect(blocking).toHaveCount(onPhone);
    // The "+N" control, which shows the rest in place (`CappedGroup`): it carries
    // `data-layout-more` on itself in a list of no `ul`, so it is found by its own name.
    await detailsRow(page, PROPERTY_LABELS.blocks)
      .getByRole("button", { name: /^\+\d+, show all /u })
      .click();
    await expect(blocking).toHaveCount(seeded.keys.blocks.length);
    // The key is bold inside the link, which holds the status word and the title beside it in
    // the words' own weight (the design's 11.2, and 21.2 rule 5: an issue is "its status mark,
    // key and title, as one link"), where Details drew the key as the whole link.
    expect(
      await blocking.evaluateAll((links) =>
        links
          .filter((link) => {
            const key = link.querySelector("span span");
            return key === null || Number(getComputedStyle(key).fontWeight) < 600;
          })
          .map((link) => link.getAttribute("data-sidebar-issue"))
      ),
      "a key of Blocks is not bold"
    ).toEqual([]);
    // Each issue that waits on ONE, by its key as the way to it and its own title after it.
    for (const [index, key] of seeded.keys.blocks.entries()) {
      const link = issueLink(detailsRow(page, PROPERTY_LABELS.blocks), key);
      await expect(link, `Blocks draws no ${key}`).toHaveCount(1);
      await expect(link, `Blocks draws ${key} without its title`).toContainText(
        seeded.titles.blocks[index] ?? ""
      );
    }
    // Files and documents: the count, and every document one press from it, with no cap and no
    // "+N" of its own (the design's 11.2, Code; step 9's review, fix 29).
    const documents = filesList(page).getByRole("link");
    await expect(documents).toHaveCount(0);
    await filesList(page).locator("[data-sidebar-files-count]").click();
    await expect(documents).toHaveCount(ONE_PAST_PAGE);
    const firstDocument = (await getIssue(one)).artifacts?.[0];
    expect(firstDocument, `${one} holds no document`).toBeDefined();
    await expect(documents.first()).toHaveAttribute(
      "href",
      buildIssuePath({ key: one, kind: "artifact", slug: firstDocument?.slug ?? "" })
    );
    // Referenced by's control opens the list of what references ONE.
    const referencedBy = issueReferencedBy(page).getByRole("button", {
      name: /Referenced by/,
    });
    await expect(referencedBy).toHaveAttribute("aria-expanded", "false");
    await referencedBy.click();
    await expect(referencedBy).toHaveAttribute("aria-expanded", "true");
    const referencesPanel = page.locator(
      `[id="${await referencedBy.getAttribute("aria-controls")}"]`
    );
    await expect(referencesPanel.getByRole("listitem").first()).toBeVisible();

    if (!desktopProject) return;
    // (7) At 1440 px, the prototype's sizes and the page's own colours.
    await page.setViewportSize(viewportAt(1440));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    // A field of the sidebar, as the design draws it: "its 12 px label, then its value" (11.2),
    // the label 7 rem wide in the page's muted ink, 12 px between the two columns (Part 3's
    // spacing scale), and the value at 14 px on 20 px. The row draws no rule and no padding of
    // its own: the design splits the sidebar by group, not by row (11.2), where Details drew a
    // 1 px line under every row with 8 px above and below it.
    const row = await detailsRow(page, PROPERTY_LABELS.parent).evaluate((element) => {
      const style = getComputedStyle(element);
      const name = element.firstElementChild;
      const value = element.lastElementChild;
      const typeOf = (part: Element | null) => {
        const parts = part === null ? null : getComputedStyle(part);
        return parts === null ? "" : `${parts.fontSize}/${parts.lineHeight}`;
      };
      return {
        borderBottomWidth: style.borderBottomWidth,
        columnGap: style.columnGap,
        name: Math.round(name?.getBoundingClientRect().width ?? 0),
        nameColour: name === null ? "" : getComputedStyle(name).color,
        nameType: typeOf(name),
        paddingBottom: style.paddingBottom,
        paddingTop: style.paddingTop,
        valueType: typeOf(value),
      };
    });
    expect(row).toEqual({
      borderBottomWidth: "0px",
      columnGap: "12px",
      name: 112,
      nameColour: SIDEBAR_QUIET,
      nameType: "12px/16px",
      paddingBottom: "0px",
      paddingTop: "0px",
      valueType: "14px/20px",
    });
    // A label of the sidebar's Labels group is the page's own pill (`pillClassName("label")`,
    // Part 5, 21.2's units): no rule around it, 12 px on 16 px in 500, 8 px of room each side
    // on the design's spacing scale (Part 3, 15.1), and fully rounded. Details drew a chip of
    // its own, ruled, 12 px on 18 px, with 7 px each side and a 6 px radius.
    const chip = await detailsRow(page, PROPERTY_LABELS.labels)
      .getByText(TWENTY_LABELS[0] ?? "", { exact: true })
      .evaluate((element) => {
        const style = getComputedStyle(element);
        return {
          border: [
            style.borderTopWidth,
            style.borderRightWidth,
            style.borderBottomWidth,
            style.borderLeftWidth,
          ],
          fontSize: style.fontSize,
          fontWeight: style.fontWeight,
          lineHeight: style.lineHeight,
          paddingLeft: style.paddingLeft,
          paddingRight: style.paddingRight,
          rounded: Number.parseFloat(style.borderTopLeftRadius) >= element.clientHeight / 2,
        };
      });
    expect(chip).toEqual({
      border: ["0px", "0px", "0px", "0px"],
      fontSize: "12px",
      fontWeight: "500",
      lineHeight: "16px",
      paddingLeft: "8px",
      paddingRight: "8px",
      rounded: true,
    });
    // Each part with the ink its place gives it. A value of a sidebar group is a link of the
    // page's own blue, underlined in it ("Blue only for links, focus, the selected item and the
    // unread dot", Part 5, 21.2 rule 7); a pin stands in the page's prose, where a link is the
    // ink underlined in the grey 3 px under the words, as the prototype's `.lnk` draws it; and
    // "Referenced by (N)" at the foot of the page is no link but one of the page's quiet
    // controls, in its secondary ink (`IssueReferencedBy`, the design's 11.3).
    const inTheSidebar = { colour: LINK, offset: "auto", underline: LINK };
    const onThePage = { colour: INK, offset: "3px", underline: UNDERLINE };
    const quietControl = { colour: CONTROL_INK, offset: "auto", underline: CONTROL_INK };
    const links: readonly (readonly [string, Locator, typeof inTheSidebar])[] = [
      [
        // The parent is one link too - status mark, key, status word and title (11.2) - so it
        // is named by the key it holds, as a blocker's is below.
        "the parent",
        issueLink(detailsRow(page, PROPERTY_LABELS.parent), parent),
        inTheSidebar,
      ],
      [
        // The blocker is one link - status mark, key, status word and title (11.2) - so it is
        // named by the key it holds.
        "a blocker's key",
        issueLink(detailsRow(page, PROPERTY_LABELS.blocked_by), three),
        inTheSidebar,
      ],
      ["a key of Blocks", blocking.first(), inTheSidebar],
      ["a pin", pinsList(page).getByRole("link").first(), onThePage],
      ["Referenced by's control", referencedBy, quietControl],
    ];
    for (const [what, link, drawn] of links) {
      const colours = await link.evaluate((element) => {
        const style = getComputedStyle(element);
        return {
          colour: style.color,
          offset: style.textUnderlineOffset,
          underline: style.textDecorationColor,
        };
      });
      expect(colours, `${what} is not drawn and underlined in its place's ink`).toEqual(drawn);
    }
    // Who opened the issue and who holds its claim. The opener is words of the sidebar's own
    // value ink; the claim's holder is a session's link, which `AgentName` draws in the page's
    // ink inside `NoTooltips` (its underline is `AgentName`'s own, which this row does not
    // read).
    for (const [what, name, ink] of [
      [
        "the opener",
        detailsRow(page, PROPERTY_LABELS.opened_by).getByText("alice", { exact: true }),
        SIDEBAR_INK,
      ],
      [
        "the claim's holder",
        detailsRow(page, PROPERTY_LABELS.claim).getByRole("link", {
          exact: true,
          name: PLANNER_TITLE,
        }),
        INK,
      ],
    ] as const) {
      expect(
        await name.evaluate((element) => getComputedStyle(element).color),
        `${what} is not drawn in the ink its place gives it`
      ).toBe(ink);
    }
    // A document of the Code group is a link, so it is drawn in the page's link blue (21.2
    // rule 7) and carries no underline until the pointer rests on it, where Details drew its
    // entries in the ink. The row draws its count as the control that opens them (the design's
    // 11.2, Code; step 9's review, fix 29), so they are opened first and every one is drawn:
    // the list the count opens keeps no cap and no "+N" of its own.
    await filesList(page).locator("[data-sidebar-files-count]").click();
    await expect(documents.first()).toBeVisible();
    expect(
      await documents.first().evaluate((element) => getComputedStyle(element).color),
      "a document of the Code group is not drawn in the link's blue"
    ).toBe(LINK);
    const drawnDocuments = await documents.count();
    expect(
      await documents.evaluateAll((entries) =>
        entries.map((entry) => getComputedStyle(entry).textDecorationLine)
      ),
      "a document of the Code group is underlined at rest"
    ).toEqual(Array.from({ length: drawnDocuments }, () => "none"));
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    // In the sidebar Approve is a ghost control, not a second filled primary standing in one
    // window with the card's own (the design's Part 5, 22.5 fault 5 and 21.2 rule 3): no fill,
    // and the page's muted ink (`--color-page-muted`).
    expect(
      await approve.evaluate((element) => {
        const style = getComputedStyle(element);
        return { background: style.backgroundColor, colour: style.color };
      })
    ).toEqual({ background: "rgba(0, 0, 0, 0)", colour: "rgb(87, 83, 78)" });
    const axe = await new AxeBuilder({ page })
      .withTags(AXE_TAGS)
      .include("aside[data-details]")
      .analyze();
    expect(axe.violations.map((violation) => violation.id)).toEqual([]);
  });
});

// The sidebar's Assignee control where it draws Unassigned: the row above reads it on ONE, which
// alice holds, and TWO is created with no assignee. A press opens the shared list with the focus
// in its search box and the people who have signed in offered; a pick writes at once, and Escape
// closes a list opened again with nothing picked.
test("the sidebar's Assignee control on an issue with no assignee opens its list, saves bob and closes on Escape @phone", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    expect((await getIssue(two)).assignee, `${two} has an assignee`).toBeNull();
    await page.setViewportSize(viewportAt(test.info().project.name === "iphone" ? 390 : 1440));
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const assignee = listTrigger(
      detailsRow(page, PROPERTY_LABELS.assignee),
      assigneeControlName(two)
    );
    await expect(assignee).toHaveAccessibleName(
      `${assigneeControlName(two)} ${CONTROL_LABELS.unassigned}`
    );
    await assignee.click();
    const people = listOf(assignee);
    await expect(people, "a press on the Assignee control opened no list").toBeVisible();
    await expect(
      people.getByRole("combobox", { exact: true, name: "Search people" }),
      "the opened list did not take the focus into Search people"
    ).toBeFocused();
    const bob = people.getByRole("option", { exact: true, name: "bob" });
    await expect(bob, "the list does not offer bob").toBeVisible();
    await bob.click();
    await expect(people, "the pick left the list open").toHaveCount(0);
    await expect.poll(async () => (await getIssue(two)).assignee).toBe("bob");
    // Read back: a fresh load of TWO draws bob on the control.
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    await expect(assignee).toHaveAccessibleName(`${assigneeControlName(two)} bob`);
    await assignee.click();
    await expect(people, "a press on the Assignee control opened no list").toBeVisible();
    await page.keyboard.press("Escape");
    await expect(people, "Escape left the reopened list open").toHaveCount(0);
    expect((await getIssue(two)).assignee, "Escape changed the assignee").toBe("bob");
  });
});

/** A label of the most characters Dispatch takes (`IssueLabels.tsx`'s `maxLabelLength`, and the
 *  server's `LABELS_INPUT` refusal "each label must be 1 to 40 characters"), with no space to
 *  break it at. */
const LONGEST_LABEL = "a-label-of-forty-characters-and-no-space";

// Step (5) above, for the longest label: the Labels row lists every label, none cut. A
// 40-character label with no space ran 39 px past Details' edge at 1440 px and was cut, at 390 px
// as well.
test("a label of the most characters Dispatch takes is whole in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    expect(LONGEST_LABEL).toHaveLength(40);
    await patchIssue(two, { labels: [LONGEST_LABEL] });
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.labels);
      const label = row.getByText(LONGEST_LABEL, { exact: true });
      await expect(label).toBeVisible();
      const [labelBox, rowBox] = [await label.boundingBox(), await row.boundingBox()];
      expect(labelBox, `the label has no box at ${width} px`).not.toBeNull();
      expect(rowBox, `the Labels row has no box at ${width} px`).not.toBeNull();
      expect(
        (labelBox?.x ?? 0) + (labelBox?.width ?? 0),
        `a label of 40 characters runs past the Labels row at ${width} px`
      ).toBeLessThanOrEqual((rowBox?.x ?? 0) + (rowBox?.width ?? 0) + 1);
      await assertWholeInDetails(page, [label]);
    }
  });
});

/** A repository whose name runs to 45 characters, which GitHub allows (a name of up to 100), with
 *  no space to break it at. A name of 32 characters, which a repository of this deployment has,
 *  already runs 14 px past the row at 1440 px. */
const LONG_REPOSITORY = "acme/a-repository-name-of-exactly-forty-chars";

// Step (5) above, for a long repository: the repository is visible in its row, whole. A
// repository of 44 characters ran 101 px past Details' Repository row at 1440 px and was cut at
// Details' edge, at 390 px as well.
test("a repository of a long name is whole in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await patchIssue(two, { repo: LONG_REPOSITORY });
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.repository);
      const repository = row.getByText(LONG_REPOSITORY, { exact: true }).first();
      await expect(repository).toBeVisible();
      const [repositoryBox, rowBox] = [await repository.boundingBox(), await row.boundingBox()];
      expect(repositoryBox, `the repository has no box at ${width} px`).not.toBeNull();
      expect(rowBox, `the Repository row has no box at ${width} px`).not.toBeNull();
      expect(
        (repositoryBox?.x ?? 0) + (repositoryBox?.width ?? 0),
        `a repository of ${LONG_REPOSITORY.length} characters runs past the Repository row at ${width} px`
      ).toBeLessThanOrEqual((rowBox?.x ?? 0) + (rowBox?.width ?? 0) + 1);
      await assertWholeInDetails(page, [repository]);
    }
  });
});

// Add opened the control of the property it listed, bringing it into view first so that its
// popover did not open over the head of the Details panel. The sidebar draws every group "even
// when a value is empty" (the design's 11.2), so no control lists the properties with no value,
// and there is no panel head for a popover to open over: 11.4, "The Details panel, closed by
// default. Every field it held has a place above". The row goes with them (rule 3); that each
// row's own control opens its editor is read in "each control in Details saves and reads back".

// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, and a load to read back each write.
test("each control in Details saves and reads back", async ({ browser }) => {
  test.setTimeout(300_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three, two } = seeded.keys;
    const reopen = async (key: string) => {
      await gotoIssue(page, `/issues/${key}/conversation`);
      await openDetails(page);
    };

    // (8) The labels: one removed and one added, then `l` from a closed Details.
    await reopen(one);
    const editLabels = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
      name: labelsControlName(one, {
        labels: TWENTY_LABELS,
        saving: false,
        words: CONTROL_NAME_WORDS,
      }),
    });
    await expect(editLabels, "Details draws no Edit labels").toBeVisible();
    await editLabels.click();
    await page.getByRole("option", { exact: true, name: "label-20" }).click();
    const search = page.getByRole("combobox", { name: "Search or create label" });
    await search.fill("label-new");
    await expect(page.getByRole("option", { name: 'Create "label-new"' })).toBeVisible();
    await search.press("Enter");
    await editLabels.click();
    const relabelled = [...TWENTY_LABELS.slice(0, 19), "label-new"];
    await expect
      .poll(async () => [...((await getIssue(one)).labels ?? [])].sort())
      .toEqual([...relabelled].sort());
    await reopen(one);
    await expect
      .poll(async () =>
        (
          await detailsRow(page, PROPERTY_LABELS.labels)
            .locator("[data-author-text]")
            .allTextContents()
        ).filter((label) => label.startsWith("label-"))
      )
      // The group draws 10 of them and then "+N" (the design's 11.2), and the issue's own read
      // above holds all twenty.
      .toEqual(relabelled.slice(0, LAYOUT_GROUP_MAX));
    await closeDetails(page);
    await page.keyboard.press("l");
    // The labels' control is in the DOM while the sidebar's groups are shut, so whether `l`
    // pressed it is read first, and only then whether the sidebar draws it.
    await expect(
      detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(one, {
          labels: relabelled,
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      }),
      "l did not open Details at Edit labels"
    ).toHaveAttribute("aria-expanded", "true");
    // No drawer opens over the page: the key reaches the Labels group in the sidebar, where
    // every field stands (the design's 11.4, "Nothing is in a Details panel").
    await expect(issueSidebar(page), "l did not reach the sidebar's Labels group").toBeVisible();
    await page.keyboard.press("Escape");
    // The list of keys Keys opens names `l` by what it does.
    await closeDetails(page);
    await filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }).click();
    const keyList = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keyList).toBeVisible();
    await expect(
      keyList.getByRole("listitem").filter({ hasText: "Edit labels" }).locator("kbd"),
      "the list of keys does not name l Edit labels"
    ).toHaveText(["l"]);
    await page.keyboard.press("Escape");
    await expect(keyList).toBeHidden();

    // (9) TWO's parent, from the Parent row's own control, then the priority it inherits.
    await reopen(two);
    // The row's one control draws the value and names what it sets (the design's 11.2: a field
    // is "its 12 px label, then its value"), where Details' row drew "Set parent issue" on it.
    const setParent = detailsRow(page, PROPERTY_LABELS.parent).getByRole("button").first();
    await expect(setParent).toHaveText(CONTROL_LABELS.none);
    await expect(setParent, "the Parent row's control does not say what it sets").toHaveAttribute(
      "aria-label",
      new RegExp(CONTROL_LABELS.set_parent.toLowerCase())
    );
    // TWO resolves to no repository, so its Repository row reads None, as an empty row does:
    // a button whose press draws the repository's box.
    await expect(
      detailsRow(page, PROPERTY_LABELS.repository).getByRole("button", {
        exact: true,
        name: repoTextControlName(two, { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      }),
      "TWO resolves to no repository, but its Repository row does not read None"
    ).toHaveText(CONTROL_LABELS.none);
    // `main`'s Details opened each empty field from its one Add control; the sidebar draws every
    // group "even when a value is empty" (the design's 11.2) and gives every field its editor
    // "at the field itself" (11.3), so the parent's editor is opened from the Parent row.
    await setParent.click();
    // The editor and what it holds outlive a close and an open of Details.
    const parentBox = detailsRow(page, PROPERTY_LABELS.parent).getByLabel(PROPERTY_LABELS.parent, {
      exact: true,
    });
    await parentBox.fill(one);
    await closeDetails(page);
    await openDetails(page);
    await expect(parentBox, "closing Details threw the parent's draft away").toHaveValue(one);
    await detailsRow(page, PROPERTY_LABELS.parent)
      .getByRole("button", { name: CONTROL_LABELS.save_parent })
      .click();
    await expect.poll(async () => (await getIssue(two)).parent).toBe(one);
    await reopen(two);
    const parentRow = detailsRow(page, PROPERTY_LABELS.parent);
    // The row's one control draws the value's own word and names what it edits.
    await expect(parentRow.getByRole("button").first()).toHaveText(CONTROL_LABELS.edit);
    await expect(
      parentRow.getByRole("button").first(),
      "the Parent row's control does not say what it edits"
    ).toHaveAttribute("aria-label", CONTROL_LABELS.edit_parent);
    // One link for the parent: its status mark, key, status word and title (11.2), so the key
    // it holds names it.
    await expect(issueLink(parentRow, one)).toBeVisible();
    const advancesRow = detailsRow(page, PROPERTY_LABELS.advances);
    await expect(advancesRow).toContainText(PRIORITY_TITLE);
    await expect(advancesRow).toContainText(CONTROL_LABELS.advances_inherited);
    // TWO's picker offers no row for the priority it inherits from ONE, once it has read the
    // priorities: that relation is ONE's to take off.
    await advancesRow.getByRole("button", { name: priorityTriggerName(two, false) }).click();
    await expect(priorityPicker(page)).toBeVisible();
    await expect(priorityPicker(page)).not.toContainText(ANSWER_LINES.loading_priorities);
    await expect(
      priorityPicker(page).getByRole("option", { name: PRIORITY_TITLE }),
      "TWO can remove the priority it inherits from ONE"
    ).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(priorityPicker(page)).toHaveCount(0);
    // An editor open on TWO is not carried to the issue a link moves the page to.
    const routeRow = detailsRow(page, PROPERTY_LABELS.route);
    const routeBox = routeRow.getByLabel(PROPERTY_LABELS.route, { exact: true });
    await routeRow.getByRole("button", { name: "Messages default to no route" }).click();
    await expect(routeBox).toBeVisible();
    await page.evaluate(() => {
      (window as Window & { detailsStayed?: boolean }).detailsStayed = true;
    });
    await issueLink(parentRow, one).click();
    await expect(page).toHaveURL(buildIssuePath({ key: one, kind: "issue" }));
    await issueRead(page);
    expect(
      await page.evaluate(() => (window as Window & { detailsStayed?: boolean }).detailsStayed),
      "the parent's link loaded the page rather than moving it"
    ).toBe(true);
    await openDetails(page);
    await expect(
      routeRow.getByRole("button", { name: "Messages default to role:architect" })
    ).toBeVisible();
    await expect(routeBox, `${one} opened with TWO's route editor`).toHaveCount(0);
    await reopen(two);

    // (10) TWO's route, and whether it reaches anyone.
    const noRoute = routeRow.getByRole("button", { name: "Messages default to no route" });
    // The row says what it has: "No route", the page's own word for a route nobody holds, where
    // a row with no value of its own says "None" (`IssueHeaderForms`).
    await expect(noRoute).toHaveText("No route");
    await noRoute.click();
    await routeBox.fill("role:implementer");
    await routeRow.getByRole("button", { name: CONTROL_LABELS.save_route }).click();
    await expect.poll(async () => (await getIssue(two)).route).toBe("role:implementer");
    await reopen(two);
    await expect(
      routeRow.getByRole("button", {
        name: "Messages default to role:implementer",
      })
    ).toBeVisible();
    expect((await getIssue(two)).route_status, "a live session holds role:implementer").toBe(
      "no_holder"
    );
    // The page draws one marker for a route that reaches nobody, in the header's state line
    // (`IssuePropertiesRow`, the design's 11.1 row 7), where Details drew its own.
    await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(1);
    // And a route that reaches someone draws no such marker: a live session takes the role.
    await setLiveSessions([{ roles: ["implementer"], session_id: PLANNER, title: PLANNER_TITLE }]);
    await expect
      .poll(async () => (await getIssue(two)).route_status, {
        message: "role:implementer does not reach the live session that holds it",
      })
      .toBe("live");
    await reopen(two);
    await expect(
      routeRow.getByRole("button", { name: "Messages default to role:implementer" })
    ).toBeVisible();
    await expect(
      page.getByTestId("issue-route-unreachable"),
      "the header says a route that reaches a live session reaches nobody"
    ).toHaveCount(0);

    // (11) TWO's blockers: a refused key keeps the editor open, then THREE.
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await blockedBy.getByRole("button", { name: blockedByControlName(two, 0) }).click();
    const keys = blockedBy.getByLabel(`Issues ${two} waits on`, { exact: true });
    await keys.fill(`${PROJECT}-9999`);
    await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
    await expect(blockedBy.getByRole("alert")).toHaveText(`There is no issue ${PROJECT}-9999.`);
    await expect(keys, "the refused list closed the editor").toBeVisible();
    await keys.fill(three);
    await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
    await expect.poll(async () => (await getIssue(two)).blocked_by).toEqual([three]);
    await reopen(two);
    // Each issue of the row is one link: its status mark, key, status word and title (the
    // design's 11.2), so it is named by the key it holds and its key is what is bold in it.
    const blocker = issueLink(detailsRow(page, PROPERTY_LABELS.blocked_by), three);
    await expect(blocker).toBeVisible();
    expect(
      Number(
        await blocker.evaluate((element) =>
          Number(getComputedStyle(element.querySelector("span span") ?? element).fontWeight)
        )
      )
    ).toBeGreaterThanOrEqual(600);

    // (12) THREE's priority, added and removed through the priorities' picker.
    await reopen(three);
    // The row stands whether the issue advances a priority or none ("every group shows even
    // when a value is empty", the design's 11.2): with none it draws no priority and its
    // control is Add a priority, where Details drew no row at all.
    await expect(detailsRow(page, PROPERTY_LABELS.advances).getByRole("link")).toHaveCount(0);
    await togglePriority(
      page,
      issueSidebar(page).getByRole("button", { name: priorityTriggerName(three, true) }),
      PRIORITY_TITLE,
      true
    );
    await expect.poll(async () => (await getIssue(three)).advances?.length ?? 0).toBe(1);
    await reopen(three);
    const added = detailsRow(page, PROPERTY_LABELS.advances).getByRole("link");
    await expect(added).toHaveCount(1);
    await added.click();
    await expect(page).toHaveURL(`/priorities/${seeded.priorityId}`);
    await reopen(three);
    await togglePriority(
      page,
      detailsRow(page, PROPERTY_LABELS.advances).getByRole("button", {
        name: priorityTriggerName(three, false),
      }),
      PRIORITY_TITLE,
      false
    );
    await expect.poll(async () => (await getIssue(three)).advances?.length ?? 0).toBe(0);
    await reopen(three);
    await expect(detailsRow(page, PROPERTY_LABELS.advances).getByRole("link")).toHaveCount(0);

    // (13) Approval: its two controls where no request waits on alice, and bob's reason.
    // The approval stands in the sidebar's Review group (the design's 11.2), and the reviewer's
    // reason is one press away: the chip opens the document's reviews, where the reason stands
    // (11.3, "Each field's editor: the field itself"; `doc/ApprovalChip.tsx`). Details drew the
    // reason in its Approval row.
    await marginSection(page, "Review").locator("[data-approval-artifact]").click();
    const reviews = page.getByRole("dialog", { name: "Reviews" });
    await expect(reviews).toContainText(CHANGES_REASON);
    await reviews.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(reviews).toHaveCount(0);
    await reopen(one);
    const approval = marginSection(page, "Review");
    await expect(approval.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await approval.getByRole("button", { exact: true, name: "Request changes" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await reopen(two);
    // Every approval that is no draft draws both controls, whoever its request waits on
    // (Verification v62 row 34; root R13, "Every control the page offers today it keeps"):
    // TWO's spec has a request of the planner's, so the group draws them for it too, where
    // Details drew them only while a request waited on the reader.
    await expect(
      marginSection(page, "Review").getByRole("button", {
        name: /^(Approve|Request changes)$/,
      })
    ).toHaveCount(2);

    // (14) The claim, released.
    await reopen(one);
    await detailsRow(page, PROPERTY_LABELS.claim)
      .getByRole("button", { name: `Release the claim on ${one}` })
      .click();
    await expect.poll(async () => (await getIssue(one)).claim).toBeNull();
    await reopen(one);
    // The row says "No one" where no agent holds the issue, its own word for an empty claim,
    // where a row with no value of its own says "None" (`IssueSidebarGroups`).
    await expect(detailsRow(page, PROPERTY_LABELS.claim)).toContainText("No one");

    // Last, a closed issue: `l` leaves Details shut, and Details offers nothing to write.
    await patchIssue(two, { status: "done" });
    await reopen(two);
    await closeDetails(page);
    await page.keyboard.press("l");
    await nextFrames(page);
    await expect(marginShell(page), "l opened Details on a closed issue").toBeHidden();
    await openDetails(page);
    // TWO has no label, so its control is named for adding one.
    await expect(
      detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(two, { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
      }),
      "a closed issue's labels can be edited"
    ).toBeDisabled();
  });
});

/** The priority's line in the sidebar: the Advances row, which holds the issue's priorities and
 *  the control that adds one (the design's Part 2, 11.2, About). The line carried a test id of
 *  its own while Details drew it; in a row of the sidebar the row's own name finds it
 *  (`IssuePriorityLine.tsx`'s `inRow`). */
function priorityLine(page: Page): Locator {
  return detailsRow(page, PROPERTY_LABELS.advances);
}

/** The list of the line's priorities' picker while it is open: portalled to the page's body, out
 *  of the line, and found there by its name, which no other control of the page carries. */
function priorityPicker(page: Page): Locator {
  return page.getByRole("listbox", { name: "Priorities options" });
}

/** The line's picker trigger in `scope` while a write of the line and the reads after it hold it:
 *  it then says "Saving priorities…" in place of its words, and is named by them, in either place
 *  the line stands (`savingPriorityTriggerName`). */
function heldPriorityTrigger(scope: Locator, key: string): Locator {
  return scope.getByRole("button", { name: savingPriorityTriggerName(key, CONTROL_NAME_WORDS) });
}

/**
 * Ticks the priority `title` in the priorities' picker whose trigger is `trigger`, or unticks it,
 * by the keyboard, and leaves it so where `ticks` says: Enter on the trigger opens the picker with
 * the focus in its search box, the title typed there leaves that priority's row alone in the list,
 * Enter toggles it, and Escape closes the picker, which gives the focus back to the trigger and
 * sends the line's one write (`IssuePriorityLine`).
 */
async function togglePriority(
  page: Page,
  trigger: Locator,
  title: string,
  ticks: boolean
): Promise<void> {
  await trigger.focus();
  await expect(trigger).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("combobox", { name: CONTROL_LABELS.priority_to_advance }),
    "the trigger's Enter opened no picker"
  ).toBeFocused();
  await page.keyboard.type(title);
  const option = priorityPicker(page).getByRole("option", { name: title });
  await expect(priorityPicker(page).getByRole("option")).toHaveCount(1);
  await expect(option).toHaveAttribute("aria-selected", String(!ticks));
  await page.keyboard.press("Enter");
  await expect(option).toHaveAttribute("aria-selected", String(ticks));
  await page.keyboard.press("Escape");
  await expect(priorityPicker(page), "Escape left the picker open").toHaveCount(0);
}

/** A priority the rows below create for themselves, beside the seed's own: the second one an
 *  issue advances, or the one its parent advances and it inherits. */
const SECOND_PRIORITY_TITLE = "Details hold a second priority";

/** What a row holds of the page's writes of one issue and of its reads of that issue after. */
interface HeldIssue {
  /** Resolves once the first write's answer has been handed to the page. */
  readonly landed: Promise<void>;
  /** How many reads of the issue are held. */
  readonly readsHeld: () => number;
  /** Lets every held read go, and resolves once one of them has answered the page. */
  readonly releaseReads: () => Promise<void>;
  /** Lets the held write go. */
  readonly releaseWrite: () => void;
  /** Resolves once the first write has left the page. */
  readonly writeOut: Promise<void>;
  /** How many writes of the issue the page has sent: one for each key a write goes under, so a
   *  write the page sends again under its own key, as it does after a long silence, is one. */
  readonly writes: () => number;
}

/**
 * Counts every write of the issue `key` the page sends (`PATCH /api/v1/issues/<key>`), holds
 * the first until `releaseWrite` where `holdWrite` is set, and holds every read of the issue the
 * page asks for once a write has gone on to Dispatch, until `releaseReads`: so a row sees the page
 * while the write is out, and between the write landing and the new read being drawn.
 */
async function holdIssue(page: Page, key: string, holdWrite: boolean): Promise<HeldIssue> {
  const path = `/api/v1/issues/${key}`;
  const writeKeys = new Set<string>();
  let readsHeld = 0;
  let holdingReads = false;
  const writeOut = Promise.withResolvers<void>();
  const writeGoes = Promise.withResolvers<void>();
  const landed = Promise.withResolvers<void>();
  const readsGo = Promise.withResolvers<void>();
  if (!holdWrite) writeGoes.resolve();
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      const request = route.request();
      if (request.method() === "PATCH") {
        writeKeys.add(request.headers()["idempotency-key"] ?? `unkeyed ${writeKeys.size}`);
        writeOut.resolve();
        await writeGoes.promise;
        // Held from before Dispatch takes the write: the issue's own event may ask for the read
        // before the write's answer reaches the page.
        holdingReads = true;
        await route.fulfill({ response: await route.fetch() });
        landed.resolve();
        return;
      }
      if (request.method() !== "GET" || !holdingReads) return route.fallback();
      readsHeld += 1;
      await readsGo.promise;
      // A read the page dropped meanwhile, as a later refresh of the same issue drops the one
      // before it, has nothing left to answer.
      await route.fallback().catch(() => undefined);
    }
  );
  return {
    landed: landed.promise,
    readsHeld: () => readsHeld,
    releaseReads: async () => {
      const answered = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === path
      );
      readsGo.resolve();
      await answered;
    },
    releaseWrite: () => writeGoes.resolve(),
    writeOut: writeOut.promise,
    writes: () => writeKeys.size,
  };
}

/** Waits until the page has asked for a read of the issue after its write, and that read is
 *  held, then for the frames in which the page draws what it holds by then. */
async function readHeld(page: Page, issue: HeldIssue): Promise<void> {
  await expect
    .poll(() => issue.readsHeld(), { message: "the page read the issue no more after its write" })
    .toBeGreaterThan(0);
  await nextFrames(page);
}

/** The rule every row below holds at `moment`: one write of the issue sent, and the focus on
 *  the control or inside `region`, never on the page's body. */
async function expectFocusKept(
  page: Page,
  region: Locator,
  issue: HeldIssue,
  moment: string
): Promise<void> {
  await nextFrames(page);
  const focus = await region.evaluateAll((elements) => {
    const active = document.activeElement;
    if (active === null || active === document.body) return "the page's body";
    return elements.some((element) => element.contains(active))
      ? "kept"
      : active.outerHTML.slice(0, 160);
  });
  expect(
    { focus, writes: issue.writes() },
    `${moment}: the focus left the control's place, or other than one write went out`
  ).toEqual({ focus: "kept", writes: 1 });
}

/** The rule each priority's row holds after an Enter on `pressed` between the write landing and
 *  the new read being drawn: the press was refused, so `pressed` says it takes no press
 *  (`aria-disabled`) and the priorities' picker did not open. A trigger that took that Enter and
 *  opened its picker would send no write, so the writes alone cannot tell it from one that
 *  refused the press. */
async function expectPressRefused(page: Page, pressed: Locator, moment: string): Promise<void> {
  await nextFrames(page);
  await expect(
    priorityPicker(page),
    `${moment}: the press opened the priorities' picker`
  ).toHaveCount(0);
  await expect(pressed, `${moment}: the control pressed takes a press`).toHaveAttribute(
    "aria-disabled",
    "true"
  );
}

// A control of Details shared with the rest of the page keeps the focus where the reader pressed
// it while its write is out and until the new read is drawn, and a second press meanwhile sends
// nothing. Each row presses its control by keyboard and holds the write, presses Enter again
// while it is out, lets it land and holds the issue's read that follows, presses Enter again
// while that read is held, and lets it go: at each of the three it reads where the focus is and
// how many writes went out. The priority's rows act on ONE's Advances row, which stays drawn
// through the write, so what they read is the shared line's alone.
test.describe("the shared controls of Details keep the focus while their write lands", () => {
  test("Details' priority picker keeps the focus in the priority's line while a removal lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { one, parent } = seeded.keys;
      // ONE's parent advances a second priority, which ONE inherits, so the Advances row is
      // still drawn once ONE's own priority is removed.
      const inherited = await createPriority({ owner: "alice", title: SECOND_PRIORITY_TITLE });
      await patchIssue(parent, { advances: [inherited.id] });
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      const advances = detailsRow(page, PROPERTY_LABELS.advances);
      await expect(advances).toContainText(SECOND_PRIORITY_TITLE);
      await expect(advances.getByRole("link", { name: PRIORITY_TITLE })).toHaveCount(1);
      const trigger = advances.getByRole("button", { name: priorityTriggerName(one, false) });
      const issue = await holdIssue(page, one, true);
      await togglePriority(page, trigger, PRIORITY_TITLE, false);
      await issue.writeOut;
      await nextFrames(page);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter while it is out"
      );
      issue.releaseWrite();
      await issue.landed;
      await readHeld(page, issue);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter between the removal landing and the new read"
      );
      await issue.releaseReads();
      await expect(advances.getByRole("link", { name: PRIORITY_TITLE })).toHaveCount(0);
      await expect(advances).toContainText(SECOND_PRIORITY_TITLE);
      await expectFocusKept(page, priorityLine(page), issue, "once the new read is drawn");
    });
  });

  test("Details' priority picker keeps the focus in the priority's line while an added priority lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { one } = seeded.keys;
      await createPriority({ owner: "alice", title: SECOND_PRIORITY_TITLE });
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      const advances = detailsRow(page, PROPERTY_LABELS.advances);
      const trigger = advances.getByRole("button", { name: priorityTriggerName(one, false) });
      const issue = await holdIssue(page, one, true);
      // The one priority ONE does not advance yet.
      await togglePriority(page, trigger, SECOND_PRIORITY_TITLE, true);
      await issue.writeOut;
      await nextFrames(page);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter while it is out"
      );
      issue.releaseWrite();
      await issue.landed;
      await readHeld(page, issue);
      await expect(
        heldPriorityTrigger(advances, one),
        "the picker's trigger lost the focus as its write landed"
      ).toBeFocused();
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter between the added priority landing and the new read"
      );
      await expectPressRefused(
        page,
        heldPriorityTrigger(advances, one),
        "after a second Enter between the added priority landing and the new read"
      );
      await issue.releaseReads();
      await expect(advances.getByRole("link")).toHaveCount(2);
      await expectFocusKept(page, priorityLine(page), issue, "once the new read is drawn");
      await expect(
        trigger,
        "once the new read is drawn, the focus is not on the picker's trigger"
      ).toBeFocused();
    });
  });

  test("Details' Blocked by Save keeps the focus in its row while the save is out and lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { three, two } = seeded.keys;
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const open = row.getByRole("button", { name: blockedByControlName(two, 0) });
      await open.focus();
      await page.keyboard.press("Enter");
      await expect(row.getByLabel(`Issues ${two} waits on`, { exact: true })).toBeFocused();
      await page.keyboard.type(three);
      const issue = await holdIssue(page, two, true);
      const save = row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by });
      await save.focus();
      await expect(save).toBeFocused();
      await page.keyboard.press("Enter");
      await issue.writeOut;
      await nextFrames(page);
      await page.keyboard.press("Enter");
      await expectFocusKept(page, row, issue, "after a second Enter while the save is out");
      issue.releaseWrite();
      await issue.landed;
      // The save's answer is drawn as it lands: TWO waits on THREE.
      await expect(row.getByRole("link", { exact: true, name: three })).toBeVisible();
      await readHeld(page, issue);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        row,
        issue,
        "after a second Enter between the save landing and the new read"
      );
      await issue.releaseReads();
      await expectFocusKept(page, row, issue, "once the new read is drawn");
    });
  });

  test("Details' Blocked by Cancel keeps the focus in its row while the save is out, and the save sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { three, two } = seeded.keys;
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const open = row.getByRole("button", { name: blockedByControlName(two, 0) });
      await open.focus();
      await page.keyboard.press("Enter");
      await expect(row.getByLabel(`Issues ${two} waits on`, { exact: true })).toBeFocused();
      await page.keyboard.type(three);
      const issue = await holdIssue(page, two, true);
      // The box's Enter sends the list, so Save never held the focus as the save went out.
      await page.keyboard.press("Enter");
      await issue.writeOut;
      await nextFrames(page);
      const cancel = row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel });
      await cancel.focus();
      await expect(cancel, "Cancel does not take the focus while the save is out").toBeFocused();
      await page.keyboard.press("Enter");
      await expectFocusKept(page, row, issue, "after Cancel's Enter while the save is out");
      issue.releaseWrite();
      await issue.landed;
      // The save's answer is drawn as it lands: TWO waits on THREE.
      await expect(row.getByRole("link", { exact: true, name: three })).toBeVisible();
      await readHeld(page, issue);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        row,
        issue,
        "after a second Enter between the save landing and the new read"
      );
      await issue.releaseReads();
      await expectFocusKept(page, row, issue, "once the new read is drawn");
    });
  });
});

// The blocked-by editor's Save and Cancel are held while its save is out, never disabled, so the
// save keeps the focus in the editor until it lands, and the editor hands that focus back to the
// row's control as it closes (the two rows above). A focus on the page's body as it lands says
// only that a control went, not who took it. Here the reader moves to ONE's parent's link while
// the save is out, and the parent is then cleared in Dispatch: the page reads ONE again through
// its live feed, the link goes, and the focus falls to the body, where the save landing leaves
// it, scrolling nothing. An editor that took any focus on the body as it closed for the save's
// own would move it to the row's Edit. The body is read again two frames later, so a late move
// fails the row too. `@webkit` for Safari's press, which the `webkit` project lists, as the row
// below: the editor takes the focus that press walks to for the press's own, and this row shows,
// in WebKit too, that it takes none a live update left on the body.
// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, one load of ONE, and a save held open
// across a write made in Dispatch, which the page reads through its live feed.
test("a blocked-by save that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, parent, three, two } = seeded.keys;
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await row.getByRole("button", { name: blockedByControlName(one, 1) }).focus();
    await page.keyboard.press("Enter");
    const box = row.getByLabel(`Issues ${one} waits on`, { exact: true });
    await expect(box).toBeFocused();
    await expect(box).toHaveValue(three);
    await page.keyboard.press("End");
    await page.keyboard.type(` ${two}`);
    const issue = await holdIssue(page, one, true);
    // The box's Enter sends the list, and the focus stays in the box as the save goes out.
    await page.keyboard.press("Enter");
    await issue.writeOut;

    // While the save is out the reader moves to the parent's link, and the parent is cleared.
    await liveUpdateTakesTheParentLink(page, one, parent);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    issue.releaseWrite();
    await issue.landed;
    // The save's answer is drawn as it lands: the editor closes, and ONE waits on TWO too. The
    // row's link to TWO is found by the key and the destination it carries, as the Parent row's
    // is (`parentIssueLink`): its name holds TWO's status word and title once its read answers.
    await expect(box, "the save landed and its editor is still open").toHaveCount(0);
    const savedBlocker = row
      .getByRole("link")
      .and(page.locator(`[data-sidebar-issue="${two}"][href="/issues/${two}"]`));
    await expect(savedBlocker, "Blocked by draws no one link to the saved blocker").toHaveCount(1);
    await expect(savedBlocker).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the save landed");
  });
});

/** Where Safari's press of `button` puts the focus (`safariPress`): on the closest element above
 *  the button with a `tabindex`, or on the page's `body` where no element above the button has
 *  one. Answers that element's tag, and whether it stands outside `editor`, the form the button
 *  closes: neither the form itself nor anything inside it, its box included. */
async function safariPressFocus(
  button: Locator,
  editor: Locator
): Promise<{ readonly landing: string; readonly outsideEditor: boolean }> {
  const editorForm = await editor.elementHandle();
  return button.evaluate((element, form) => {
    const landing = element.parentElement?.closest("[tabindex]") ?? document.body;
    return { landing: landing.tagName.toLowerCase(), outsideEditor: !form.contains(landing) };
  }, editorForm);
}

// Safari focuses no button a pointer press lands on: the press takes the focus out of the
// editor's box to the first element above the button that takes a mouse focus, and to the page's
// body where there is none. The property sidebar stands inside the page's `<main>`, which takes a
// mouse focus (`tabindex="-1"`, as the skip link's target), so the press puts the focus on `main`,
// or on an element between `main` and the editor that takes one. The row reads that element from
// the page at each width (`safariPressFocus`) rather than naming it, and before each press of
// Cancel or Save asserts that it stands outside the editor's form, so the focus is outside the
// editor as it closes under a press of Cancel, or of Save whose save then lands. Either press is
// still the reader's own act, and the editor hands the focus back to the row's control as it
// closes, as it does for a keyboard press, in every engine. Playwright's WebKit on Linux focuses
// the button pressed, so each press is made as Safari makes it (`safariPress`), which checks that
// the focus was on that element as its click began. `@webkit` for Safari's press, which the
// `webkit` project lists: the press is the row's own, so the row fails at both widths in every
// engine where the editor hands on only a focus inside it.
// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, and at each of two widths a load of TWO
// and two pressed rounds of the editor, one of them a save written and read back.
test("a pointer press of the blocked-by editor's Cancel, then of its Save, as Safari makes it, hands the focus back to the row's control at 1440 px and at 390 px @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three, two } = seeded.keys;
    // Each width's Save adds one issue to the list TWO waits on: THREE at 1440 px, where TWO
    // waits on none yet, and then ONE after it.
    const rounds = [
      { added: three, typed: three, waitsOn: 0, width: 1440 },
      { added: one, typed: ` ${one}`, waitsOn: 1, width: 390 },
    ];
    for (const { added, typed, waitsOn, width } of rounds) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      // The sidebar stands open at both widths, so this finds it drawn and presses nothing.
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const box = row.getByLabel(`Issues ${two} waits on`, { exact: true });
      // The editor: the form that holds the box, its Save and its Cancel.
      const editor = row.locator("form");
      const control = row.getByRole("button", { name: blockedByControlName(two, waitsOn) });

      // Cancel, pressed with the pointer.
      await safariPress(control);
      await expect(box).toBeFocused();
      const cancel = row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel });
      const cancelLands = await safariPressFocus(cancel, editor);
      expect(
        cancelLands.outsideEditor,
        `at ${width} px Safari's press of Cancel puts the focus on ${cancelLands.landing}, inside the editor`
      ).toBe(true);
      await safariPress(cancel);
      await expect(
        box,
        `at ${width} px Cancel was pressed and the editor is still open`
      ).toHaveCount(0);
      await expect(
        control,
        `at ${width} px a pointer press of Cancel closed the editor and the focus did not go back to the row's control`
      ).toBeFocused();

      // Save, pressed with the pointer, whose save lands: TWO then waits on one issue more, and
      // the row's control is named for that many.
      await safariPress(control);
      await expect(box).toBeFocused();
      await page.keyboard.press("End");
      await page.keyboard.type(typed);
      const save = row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by });
      const saveLands = await safariPressFocus(save, editor);
      expect(
        saveLands.outsideEditor,
        `at ${width} px Safari's press of Save puts the focus on ${saveLands.landing}, inside the editor`
      ).toBe(true);
      await safariPress(save);
      await expect(box, `at ${width} px the save landed and its editor is still open`).toHaveCount(
        0
      );
      // The saved blocker's link is found by the key and the destination it carries, as the
      // Parent row's is (`parentIssueLink`): its name holds the issue's status word and title.
      const savedBlocker = row
        .getByRole("link")
        .and(page.locator(`[data-sidebar-issue="${added}"][href="/issues/${added}"]`));
      await expect(savedBlocker).toBeVisible();
      await expect(
        row.getByRole("button", { name: blockedByControlName(two, waitsOn + 1) }),
        `at ${width} px a pointer press of Save closed the editor as its save landed and the focus did not go back to the row's control`
      ).toBeFocused();
    }
  });
});

// The approved sidebar keeps Advances in one row. A replacement priority trigger retains
// the reader's focused place after the write and its read, with one write per press.
test("Details' Add a priority on an issue that advances none keeps the focus in Details' priority place once the line moves into the Advances row, and sends one write", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { three } = seeded.keys;
    await gotoIssue(page, `/issues/${three}/conversation`);
    await openDetails(page);
    const addPriority = priorityLine(page).getByRole("button", {
      name: priorityTriggerName(three, true),
    });
    const issue = await holdIssue(page, three, false);
    await togglePriority(page, addPriority, PRIORITY_TITLE, true);
    await issue.landed;
    await readHeld(page, issue);
    await expect(
      heldPriorityTrigger(priorityLine(page), three),
      "the add control lost the focus as its write landed"
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await expectPressRefused(
      page,
      heldPriorityTrigger(priorityLine(page), three),
      "after a second Enter between the added priority landing and the new read"
    );
    await issue.releaseReads();
    // THREE advances the priority now, so its line is the Advances row.
    await expect(detailsRow(page, PROPERTY_LABELS.advances).getByRole("link")).toHaveCount(1);
    await expectFocusKept(
      page,
      priorityLine(page),
      issue,
      "once the new read moved the line into the Advances row"
    );
    await expect(
      detailsRow(page, PROPERTY_LABELS.advances).getByRole("button", {
        name: priorityTriggerName(three, false),
      }),
      "once the new read moved the line into the Advances row, the focus is not on its picker trigger"
    ).toBeFocused();
  });
});

test("the priority picker's removal of an issue's last priority keeps the focus in the sidebar's Advances row once its control becomes Add a priority, and sends one write", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one } = seeded.keys;
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const trigger = detailsRow(page, PROPERTY_LABELS.advances).getByRole("button", {
      name: priorityTriggerName(one, false),
    });
    await expect(trigger).toHaveCount(1);
    const issue = await holdIssue(page, one, false);
    await togglePriority(page, trigger, PRIORITY_TITLE, false);
    await issue.landed;
    await readHeld(page, issue);
    await expect(
      heldPriorityTrigger(priorityLine(page), one),
      "the picker's trigger lost the focus as its write landed"
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await expectPressRefused(
      page,
      heldPriorityTrigger(priorityLine(page), one),
      "after a second Enter between the removal landing and the new read"
    );
    await issue.releaseReads();
    // ONE advances nothing now. The row stays drawn, with no priority in it and its control
    // become Add a priority (the design's 11.2).
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(1);
    await expect(
      detailsRow(page, PROPERTY_LABELS.advances).getByRole("link"),
      "the Advances row still names a priority"
    ).toHaveCount(0);
    const addPriority = priorityLine(page).getByRole("button", {
      name: priorityTriggerName(one, true),
    });
    await expect(addPriority).toBeVisible();
    await expectFocusKept(
      page,
      priorityLine(page),
      issue,
      "once the new read made the row's control Add a priority"
    );
    await expect(
      addPriority,
      "once the new read made the row's control Add a priority, the focus is not on it"
    ).toBeFocused();
  });
});

// The Legion block of Details (dispatch://INFRA-4870/spec#b-r-block): its words, its place and
// its read, each state stored as the sampler stores it (`e2e/legion-state-seed.ts`).

/** The Legion block's words (`page-words.ts`). */
const LEGION = CONTROL_LABELS.legion;
/** The page's word for each Legion role. */
const ROLE = CONTROL_LABELS.collaborator_roles;

/** `text` as a regular expression that matches it as written. */
function literally(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

/** A line of the block that reads `words`, then a time the page did not write. */
function thenATime(words: string): RegExp {
  return new RegExp(`^${literally(words)} \\S`, "u");
}

/** A role's line of the block: the role's word, then its claim's word. */
function roleLine(role: keyof typeof ROLE, state: keyof typeof ROLE_STATE_WORDS): string {
  return `${ROLE[role]} ${ROLE_STATE_WORDS[state]}`;
}

// b-c-block. With the new page on and Details open, the block of its own above the history names
// ONE's phase and since when, each role with a claim with its word, "At work" and the time of the
// read, and holds no list of runs or handoffs, while the page's header holds no Legion words. A
// stored change moves its words with no reload, and TWO, which the daemon records nothing of,
// draws no block until the row stores one observation of it.
test("the Details panel holds the Legion block with the phase, every role and the place @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one, two } = seeded.keys;
    await page.setViewportSize(viewportAt(test.info().project.name === "iphone" ? 390 : 1440));
    const live = await routeLiveLegion(page);
    await gotoIssue(page, `/issues/${one}`);
    // The Legion block stands with the whole history, which "Show the history" opens in the
    // sidebar's History group (the design's 11.2); the group draws its three newest events
    // until then.
    await showWholeHistory(page);
    const block = legionBlock(page);
    await expect(block, `Details holds no block named ${LEGION.heading}`).toBeVisible();
    const read = await getIssueLegion(one);
    if (read.state === null || read.read === null) throw new Error(`${one} read no Legion state`);

    // The phase and since when, every role with its word, the place and the read's time.
    const phaseLine = legionLine(page, "phase");
    await expect(phaseLine).toHaveText(
      thenATime(`${PHASE_WORDS.steps.implementing} ${LEGION.since}`)
    );
    await expect(phaseLine.locator("time")).toHaveAttribute("datetime", read.state.phase_since);
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "in_turn"),
      roleLine("planner", "paused"),
      roleLine("implementer", "in_turn"),
      roleLine("tester", "idle"),
    ]);
    await expect(legionLine(page, "place")).toHaveText(LEGION.at_work);
    const readLine = legionLine(page, "read");
    await expect(readLine).toHaveText(thenATime(LEGION.read_at));
    await expect(readLine.locator("time")).toHaveAttribute("datetime", read.read.at);
    await assertWholeInDetails(page, [block]);

    // No list of runs or handoffs: its one list is the roles', and the run Details lists is not
    // in it.
    await expect(issueSidebar(page), `Details lists no run of ${one}`).toContainText(RUN_AGENT);
    await expect(block.getByRole("list")).toHaveCount(1);
    await expect(block, "the block draws a run").not.toContainText(RUN_AGENT);
    await expect(
      block.locator("[data-step-run], [data-history-item], [data-event-seq]")
    ).toHaveCount(0);

    // A block of its own, beside the history: in none of the three sections, directly above the
    // history, and with no control that folds it.
    await expect(
      issueSidebar(page).locator('[data-margin-section] [data-testid="legion-block"]')
    ).toHaveCount(0);
    await expect(block.getByRole("button"), "the block holds a control").toHaveCount(0);
    expect(
      await block.evaluate((element) => element.nextElementSibling?.getAttribute("data-testid")),
      "the block does not stand directly above the history"
    ).toBe("issue-history");

    // The page's header holds no Legion words.
    const header = page.locator("[data-issue-header]");
    await expect(header).toHaveCount(1);
    for (const word of [
      LEGION.heading,
      PHASE_WORDS.steps.implementing,
      LEGION.at_work,
      ROLE_STATE_WORDS.in_turn,
      ROLE_STATE_WORDS.paused,
      LEGION.read_at,
    ]) {
      await expect(header, `the header says "${word}"`).not.toContainText(word);
    }

    // The implementer goes idle and ONE moves to testing: the words follow with no reload.
    await seedLegionState(one, {
      ...IMPLEMENTING,
      claims: { ...IMPLEMENTING.claims, implementer: "idle" },
      phase: "testing",
    });
    await expect(phaseLine).toHaveText(thenATime(`${PHASE_WORDS.steps.testing} ${LEGION.since}`), {
      timeout: 5_000,
    });
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "in_turn"),
      roleLine("planner", "paused"),
      roleLine("implementer", "idle"),
      roleLine("tester", "idle"),
    ]);
    await expect(block).not.toContainText(PHASE_WORDS.steps.implementing);

    // TWO, of which the daemon records nothing, draws no block once its read has answered, and
    // draws one as soon as one observation of it is stored. The block stands with the whole
    // history, which "Show the history" opens in the sidebar's History group (the design's
    // 11.2), so TWO's page opens it too.
    await gotoIssue(page, `/issues/${two}`);
    await showWholeHistory(page);
    await expect
      .poll(() => live.answered.includes(two), { message: `${two}'s Legion read never answered` })
      .toBe(true);
    await expect(legionBlock(page), `${two}, which no daemon records, draws a block`).toHaveCount(
      0
    );
    await seedLegionState(two, { phase: "planning" });
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since_before}`),
      { timeout: 5_000 }
    );
  });
});

/** One state of the parent's "Words for the state" that the row of `b-c-states` stores on ONE,
 *  and what the block then draws: its phase's word, its place and wait line (none for null), and
 *  the address the wait links to, where it links. */
interface DrawnState {
  readonly what: string;
  readonly state: LegionStateSeed;
  readonly phase: string;
  readonly place: string | null;
  readonly link?: string;
}

/** A `waiting_on` member that holds markup: an image whose load fails runs its handler, which
 *  marks the window, and a bold `kind`. Drawn as markup, either is an element the row finds. */
const ASK_MARKUP = '<img data-wait-markup="ask" src="x" onerror="window.__legionWaitMarkup = 1">';
const KIND_MARKUP = '<b data-wait-markup="kind">ask</b>';

// b-c-states. Each state of the parent's "Words for the state" is stored on ONE in turn, and the
// block's place and wait line reads exactly its words, so the words of the state before are gone:
// the place in line, at work and in line at once, "Waits for", each wait on a person with the link
// it may draw and the members it draws as text, "Past review", "Not started", "Held" with no place
// word with and without a slot, an answered wait's place in line, a phase with none of these, no
// role in a turn, a failed read, "since before", the page's own read failing with its Retry, and
// no block for a `done` issue and for a project that names no daemon. The row reads Details on
// Conversation: Dashboard, the issue's first tab, holds a subscription of the issue's Legion state
// of its own (`DashboardTab.tsx`), so there Details shut still holds one, and the page's own read
// failing would never reach the block that opens again.
test("the Legion block names the place, the wait and a failed read in each state", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one, quiet, two } = seeded.keys;
    const { askId, document } = seeded;
    const live = await routeLiveLegion(page);
    await gotoIssue(page, `/issues/${one}/conversation`);
    await showWholeHistory(page);
    const block = legionBlock(page);
    const place = legionLine(page, "place");
    await expect(place).toHaveText(LEGION.at_work);

    /** The waiting line of `length` issues, ONE the `at`th of them. */
    const lineOf = (length: number, at: number) =>
      Array.from({ length }, (_, index) =>
        index === at - 1 ? one : `${LEGION_PROJECT}-${90 + index}`
      );
    const blockers = [`${LEGION_PROJECT}-71`, `${LEGION_PROJECT}-72`];
    const unlisted = "0193a6f2-2222-7000-8000-000000000009";
    const waits = (members: readonly (string | number)[]) =>
      `${LEGION.waits_on_person} ${members.join(" · ")}`;
    const states: readonly DrawnState[] = [
      {
        phase: PHASE_WORDS.steps.admitted,
        place: `3rd ${LEGION.place_of} 5 ${LEGION.in_line}`,
        state: { admission: { waiting: lineOf(5, 3) }, phase: "admitted" },
        what: "third of five in line",
      },
      {
        phase: PHASE_WORDS.steps.implementing,
        place: `${LEGION.at_work} · 2nd ${LEGION.place_of} 4 ${LEGION.in_line}`,
        state: { admission: { waiting: lineOf(4, 2) }, phase: "implementing", slot: 1 },
        what: "at work and in line at once",
      },
      {
        phase: PHASE_WORDS.steps.implementing,
        place: `${LEGION.waits_for} ${blockers.join(", ")}`,
        state: {
          admission: { blocked: [{ blockedBy: blockers, issue: one }] },
          phase: "implementing",
        },
        what: "waits for two blockers",
      },
      {
        link: buildIssuePath({ id: askId, key: one, kind: "ask" }),
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["ask", askId]),
        state: { phase: "awaiting_person", waitingOn: { ask: askId, kind: "ask" } },
        what: "a wait on an ask",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits([KIND_MARKUP, ASK_MARKUP]),
        state: { phase: "awaiting_person", waitingOn: { ask: ASK_MARKUP, kind: KIND_MARKUP } },
        what: "a wait whose ask and kind hold markup",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["ask", "../../settings"]),
        state: { phase: "awaiting_person", waitingOn: { ask: "../../settings", kind: "ask" } },
        what: "an ask that is no UUID",
      },
      {
        link: buildIssuePath({ key: one, kind: "artifact", slug: document.slug, version: 1 }),
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["gate", document.id, 1]),
        state: {
          phase: "awaiting_person",
          waitingOn: { artifactId: document.id, gateVersion: 1, kind: "gate" },
        },
        what: "a design gate's wait",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["gate", document.id, -1]),
        state: {
          phase: "awaiting_person",
          waitingOn: { artifactId: document.id, gateVersion: -1, kind: "gate" },
        },
        what: "a gate_version of -1",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["gate", unlisted, 1]),
        state: {
          phase: "awaiting_person",
          waitingOn: { artifactId: unlisted, gateVersion: 1, kind: "gate" },
        },
        what: "a gate on a document the issue's list does not hold",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["review", askId]),
        state: { phase: "awaiting_person", waitingOn: { ask: askId, kind: "review" } },
        what: "a wait on neither an ask nor a gate",
      },
      {
        phase: PHASE_WORDS.steps.accepting,
        place: LEGION.past_review,
        state: { phase: "accepting" },
        what: "accepting",
      },
      {
        phase: PHASE_WORDS.steps.admitted,
        place: LEGION.not_started,
        state: { phase: "admitted" },
        what: "admitted with nothing else",
      },
      { phase: PHASE_WORDS.held, place: null, state: { phase: "held" }, what: "held" },
      {
        phase: PHASE_WORDS.held,
        place: null,
        state: { admission: { waiting: lineOf(3, 2) }, phase: "held", slot: 2 },
        what: "held, keeping its slot",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: `4th ${LEGION.place_of} 6 ${LEGION.in_line}`,
        state: {
          admission: { waiting: lineOf(6, 4) },
          phase: "awaiting_person",
          slot: 0,
          waitingOn: {
            answeredAt: new Date().toISOString(),
            answeredBy: "ask",
            ask: askId,
            kind: "ask",
          },
        },
        what: "an answered wait",
      },
      {
        phase: PHASE_WORDS.steps.planning,
        place: null,
        state: { claims: { architect: "idle", planner: "idle" }, phase: "planning" },
        what: "a phase with none of these, and no role in a turn",
      },
    ];
    for (const { link, phase: phaseWord, place: words, state, what } of states) {
      await seedLegionState(one, state);
      await expect(legionLine(page, "phase"), what).toHaveText(
        thenATime(`${phaseWord} ${LEGION.since}`),
        { timeout: 5_000 }
      );
      if (words === null) {
        await expect(place, `${what} draws a place word`).toHaveCount(0, { timeout: 5_000 });
      } else {
        await expect(place, what).toHaveText(words, { timeout: 5_000 });
      }
      // A member of the wait is drawn as text: none became an element, and no handler ran.
      await expect(block.locator("[data-wait-markup]"), `${what} drew markup`).toHaveCount(0);
      expect(
        await page.evaluate(() => "__legionWaitMarkup" in window),
        `${what} ran a handler a member of the wait holds`
      ).toBe(false);
      if (link === undefined) {
        await expect(block.getByRole("link"), `${what} links`).toHaveCount(0);
      } else {
        await expect(place.getByRole("link")).toHaveAttribute("href", link);
        await place.getByRole("link").click();
        await expect(page, `${what}'s link`).toHaveURL(
          (url) => `${url.pathname}${url.search}` === link
        );
        await gotoIssue(page, `/issues/${one}/conversation`);
        await showWholeHistory(page);
      }
    }
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "idle"),
      roleLine("planner", "idle"),
    ]);

    // The newest read failed: its time and "failed", the error text nowhere, the state stays.
    await seedLegionState(one, {
      claims: { architect: "idle", planner: "idle" },
      phase: "planning",
      read: { error: "dial tcp 127.0.0.1:9: connect: connection refused", ok: false },
    });
    const readLine = legionLine(page, "read");
    await expect(readLine).toHaveText(
      new RegExp(
        `^${literally(LEGION.read_failed.before)} \\S.* ${LEGION.read_failed.after}$`,
        "u"
      ),
      { timeout: 5_000 }
    );
    const failed = await getIssueLegion(one);
    await expect(readLine.locator("time")).toHaveAttribute("datetime", failed.read?.at ?? "");
    await expect(block, "the block draws the read's error text").not.toContainText("refused");
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since}`)
    );

    // The page's own read fails: the panel's error line with Retry, and Retry reads again. The
    // block reads as it is drawn, and the whole history, once opened, has no control that shuts
    // it again (the design's 11.2), so the read is made anew on a page of its own.
    live.refuse = true;
    await gotoIssue(page, `/issues/${one}/conversation`);
    await showWholeHistory(page);
    await expect(block.getByRole("alert")).toHaveText(ANSWER_LINES.legion_unreadable);
    live.refuse = false;
    await block.getByRole("button", { exact: true, name: CONTROL_LABELS.retry }).click();
    await expect(block.getByRole("alert")).toHaveCount(0);
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since}`)
    );

    // A `done` issue draws no block.
    await seedLegionState(one, { phase: "done" });
    await expect(block, "a done issue draws a block").toHaveCount(0, { timeout: 5_000 });

    // Dispatch did not see TWO's first phase start: "since before".
    await seedLegionState(two, { phase: "planning" });
    await gotoIssue(page, `/issues/${two}/conversation`);
    await showWholeHistory(page);
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since_before}`)
    );

    // A project that names no daemon: its read answers, and no block is drawn.
    await gotoIssue(page, `/issues/${quiet}/conversation`);
    await showWholeHistory(page);
    await expect
      .poll(() => live.answered.includes(quiet), {
        message: `${quiet}'s Legion read never answered`,
      })
      .toBe(true);
    await expect(legionBlock(page), "a project that names no daemon draws a block").toHaveCount(0);
  });
});

// b-c-shut. With the whole history unopened, on a tab of the issue that is no Dashboard, the
// page subscribes no live view of ONE's Legion state and reads no `/legion`; "Show the history",
// which draws the whole list in the sidebar's History group (the design's 11.2) with the Legion
// block in it, subscribes it once through `legionIssueQuery`, whose snapshot comes over
// `/ws/live`, and reads no `/legion` either. The Details panel that was shut and opened here is
// gone (11.4), and the sidebar's groups are drawn without a press at every width but the folded
// one, so nothing closes the view again.
test("the Legion block reads nothing until the whole history is opened", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one } = seeded.keys;
    const live = await routeLiveLegion(page);
    /** The round trip over the page's routed sockets that ends each absence window, routed before
     *  the page opens, as `live` is. */
    const socketRoundTrip = await routeSocketRoundTrips(page);
    const legionReads: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === `/api/v1/issues/${one}/legion`) {
        legionReads.push(request.url());
      }
    });
    const traffic = watchRequests(page);
    const subscriptions = () => live.subscribed.filter((issue) => issue === one).length;
    /** An absence window (`spendPageClock`), and then the socket round trip, which comes back only
     *  once every frame the page sent before the round-trip socket opened has reached `live`
     *  (`routeSocketRoundTrips`). */
    const spendAbsenceWindow = async (): Promise<void> => {
      await spendPageClock(
        page,
        2_000,
        () => traffic.settled(),
        true,
        "a read the page sent in the window never ended"
      );
      await socketRoundTrip();
    };
    await page.clock.install();
    await gotoIssue(page, `/issues/${one}/spec`);
    await expect
      .poll(() => traffic.settled(), { message: "the load's reads never ended" })
      .toBe(true);
    // An absence window: the claim is that nothing subscribes in it, so it is spent on the page's
    // clock, not polled for a subscription.
    await spendAbsenceWindow();
    expect(subscriptions(), "the unopened history subscribed the issue's Legion state").toBe(0);
    expect(legionReads, "the unopened history read the issue's Legion state").toEqual([]);

    // The block stands with the whole history, which "Show the history" opens in place (the
    // design's 11.2). The press is what opens the live view now; the Details panel that held it
    // is gone (11.4), and with it the close that let the view go, so the row reads the opening
    // alone.
    await showWholeHistory(page);
    await expect
      .poll(subscriptions, {
        message: "the whole history opened no live view of the issue's Legion state",
      })
      .toBe(1);
    await expect
      .poll(() => live.answered.includes(one), {
        message: "no snapshot of the issue's Legion state came over /ws/live",
      })
      .toBe(true);
    await expect(legionBlock(page)).toBeVisible();
    expect(subscriptions(), "the whole history subscribed the issue's Legion state twice").toBe(1);
    expect(legionReads, "the whole history read the issue's Legion state by its route").toEqual([]);
  });
});

// WebKit and Firefox: "A focused control taken away, itself or with a parent" in e2e/README.md; see the module doc of `components/focus-place.ts`.
// SLOW(>=2s): Seeds 21 pins and waits for another device's unpin to replace the focused row with the held-back pin; see the module doc of `components/focus-place.ts`.
test("an Unpin in Details' Pinned that another device takes away, with no press of the reader's, gives the focus to no other pin's Unpin @firefox @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "PINS", name: "Pins" });
      const issue = await createIssue({ project: "PINS", title: "Twenty-one pins" });
      const markers: string[] = [];
      for (let n = 1; n <= 21; n += 1) {
        const made = await createComment(issue.key, { body: `Pinned comment ${n}.` });
        markers.push(`pinned_items:comment:${made.id}`);
      }
      const state = (await getMyState("alice"))[issue.key];
      await putIssueState(
        issue.key,
        { dismissed: [...(state?.dismissed ?? []), ...markers], seq: (state?.seq ?? 0) + 1 },
        { login: "alice" }
      );
      return { key: issue.key, markers };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      await openDetails(page);
      const pins = pinsList(page);
      const rows = pins.locator("li[data-pin]");
      await expect(rows).toHaveCount(20);
      const drawn = await rows.evaluateAll((items) =>
        items.map((item) => item.getAttribute("data-pin") ?? "")
      );
      const held = seeded.markers
        .map((marker) => marker.slice("pinned_items:".length))
        .filter((pin) => !drawn.includes(pin));
      expect(held, "the first page did not hold back exactly one pin").toHaveLength(1);
      const reader = drawn[1] ?? "";
      const next = held[0] ?? "";
      const readerRow = pins.locator(`li[data-pin="${reader}"]`);
      const unpin = readerRow.getByRole("button", { exact: true, name: CONTROL_LABELS.unpin });
      await unpin.focus();
      await expect(unpin).toBeFocused();
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      const now = (await getMyState("alice"))[seeded.key];
      await putIssueState(
        seeded.key,
        {
          dismissed: (now?.dismissed ?? []).filter((marker) => marker !== `pinned_items:${reader}`),
          seq: (now?.seq ?? 0) + 1,
        },
        { login: "alice" }
      );
      await expect(readerRow).toHaveCount(0);
      await expect(pins.locator(`li[data-pin="${next}"]`)).toHaveCount(1);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another device unpinned the pin whose Unpin held the focus"
      );
    }
  );
});

// @webkit: Exercises "Delayed margin disclosures" in README.md's Playwright configuration.
// Holds Details' comments through a Close and a Tab, then reads the closed drawer and focus;
// see the module doc of `components/focus-place.ts`.
// SLOW(>=2s): seeds an anchored comment, holds its read through a reader act, then waits for the load to settle.
test("a marked card that reaches Details after the reader's first act leaves Details closed and preserves the focus @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r1}\nThe list merges routes by last activity.\n:::\n",
    title: "A card that lands late",
  });
  const comment = await createComment(key, {
    anchor: { artifact: "spec", quote: "merges routes by last activity" },
    body: "A card beside the spec's words.",
  });
  const alice = await asUser(browser, "alice");
  const released = Promise.withResolvers<void>();
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const traffic = watchApiRequests(page);
    const commentsRead = `/api/v1/issues/${key}/comments`;
    let held = 0;
    await page.route(
      (url) => url.pathname === commentsRead,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await released.promise;
        }
        await route.continue();
      }
    );
    await gotoIssue(page, `${presetPath(key, "spec")}?mark=${comment.id}`);
    await expect.poll(() => held, { message: "the comments read was not held" }).toBeGreaterThan(0);
    await expect(marginShell(page)).toHaveAttribute("aria-label", CONTROL_LABELS.details);
    await nextFrames(page);
    const initiallyOpen = await settledValue("Details while its comments read is held", () =>
      marginShell(page).isVisible()
    );
    if (initiallyOpen) await closeDetails(page);
    await expect(marginShell(page), "the reader left Details open").toBeHidden();
    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    await skip.focus();
    await expect(skip).toBeFocused();
    await page.keyboard.press("Tab");
    const placed = page.getByRole("link", { exact: true, name: "Dispatch" });
    await expect(placed, "Tab did not reach the rail's Dispatch link").toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const answered = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === commentsRead && response.request().method() === "GET"
    );
    released.resolve();
    const response = await answered;
    expect(response.ok(), `the comments read answered ${response.status()}`).toBe(true);
    const comments: unknown = await response.json();
    if (Array.isArray(comments)) {
      expect(comments).toEqual(
        expect.arrayContaining([expect.objectContaining({ id: comment.id })])
      );
    } else {
      expect(comments).toEqual(
        expect.objectContaining({
          threads: expect.arrayContaining([
            expect.objectContaining({ comment: expect.objectContaining({ id: comment.id }) }),
          ]),
        })
      );
    }
    await expectLoadSettled(traffic);
    await nextFrames(page);
    await expect(placed, "the late card took the reader's focus").toBeFocused();
    await expect(marginShell(page), "the late card reopened Details").toBeHidden();
    await nextFrames(page);
    await expect(placed, "the late card took the focus a frame later").toBeFocused();
    expect(await offsets(), "the late card scrolled the page").toEqual(before);
  } finally {
    released.resolve();
    await alice.close();
  }
});
