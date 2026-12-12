/** @stack real each row writes the header's issue, its questions and its approval requests through
 *  the server and reads back what the header's controls write: the title, the status, the priority,
 *  the pin and an approval */
import { ACTION_WORDS } from "../web/src/features/issue-page/approval-chip-box";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { COPY_FALLBACK_ATTRIBUTE } from "../web/src/lib/clipboard";
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactVersion,
  getAsk,
  getIssue,
  getIssueDecisions,
  patchIssue,
  requestApproval,
  reviewArtifact,
  setGatedSteps,
} from "./api";
import { listOf, listTrigger, pickFromList } from "./filters";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { closeDetails, gotoIssue, issueSidebar, openDetails, phase } from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { detailsRow, liveUpdateTakesTheParentLink, marginSection } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import {
  actionsMenuDrop,
  approvalChip,
  approvalEntry,
  asAgent,
  closeOpenChildren,
  DESKTOP,
  editTitleButton,
  expectHeaderDrawn,
  expectHeaderWithinItsLimit,
  firstControlOfRowOne,
  HEADER_PROJECT,
  headerFamilies,
  headerParts,
  holdClipboard,
  holdFrames,
  holdReviewReads,
  IPHONE_13,
  identityBand,
  issueHeader,
  labelsAgainstTheCount,
  labelsReading,
  lineOrder,
  MEASURED_TITLE,
  makeThePageScroll,
  priorityTrigger,
  propertiesLine,
  scrollThePageTo,
  seedHeader,
  shortControls,
  sidebarBadgeValue,
  stickyReading,
  TWENTY_LABELS,
  TYPEFACE,
  timesDrawn,
  titleOfLines,
  typefaceAddress,
  typefaceStatuses,
  undersizedTargets,
  viewportAt,
  waitingCount,
} from "./issue-page-p";
import { onBody } from "./keyboard-issue";
import { modKey } from "./keyboard-palette";
import { boxesApart } from "./layout";
import { safariPress } from "./safari-press";
import { answeredPost, holdPosts, navigateInApp } from "./sends";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

/**
 * The new issue page's header: the list of what it draws and its limits, the approval control,
 * the typeface's fallback, the count of what waits, the title's editor, the keys, and what stays
 * as the page scrolls. Each row turns the new page on (`phase`), first waits for the header's
 * properties line (`expectHeaderDrawn`), and reads the header alone: no row waits for a row of
 * the outline.
 */

/** The person the server resolves the ask `askId` to (`waiting_on_person`): whoever it was handed
 *  to, else the issue's assignee, else the project's default assignee. `GET /api/v1/asks/{id}`
 *  answers `AskRead`, whose `ask` carries `waiting_on_person`, resolved at read time: the stored
 *  row holds no such field (`packages/contracts/src/dispatch-api-asks.ts`). */
async function waitingOnPersonOf(askId: string): Promise<string | undefined> {
  return (await getAsk(askId)).ask.waiting_on_person;
}

/** The address a press of the count pushes: Dashboard's own (R5 of dispatch://INFRA-3940). */
function dashboardAddress(key: string): RegExp {
  return new RegExp(`/issues/${key}/dashboard$`);
}

/** The test id of the element that holds the focus, which is a Dashboard item's once a press of
 *  the count has put the focus on one (`dashboard-item-<kind>-<id>`). */
function focusedTestId(page: Page): Promise<string> {
  return page.evaluate(() => document.activeElement?.getAttribute("data-testid") ?? "");
}

/** Whether `request` is a write of `key`'s own fields whose body holds `field`. */
function writesField(request: Request, key: string, field: string): boolean {
  if (request.method() !== "PATCH" || new URL(request.url()).pathname !== `/api/v1/issues/${key}`)
    return false;
  const body: unknown = request.postDataJSON();
  return typeof body === "object" && body !== null && field in body;
}

/** The review actions of an approval inside `scope`: Approve (`Approve v2` on a stale approval)
 *  and Request changes. Each is found as the header finds it, by the words it draws
 *  (`ACTION_WORDS`), not by its name: where two documents' requests wait on the reader, each
 *  action's name also says its document ("Approve the spec"). The chip itself (`Approved v1`) is
 *  none of them, and neither is a button inside a dialog, as the Request changes dialog's own
 *  Request changes, which stands inside the header: the header's own list of the two actions
 *  (`CHIP_ACTIONS`) leaves those out too. */
function reviewActions(scope: Locator): Locator {
  const sources = Object.values(ACTION_WORDS).map((pattern) => pattern.source);
  return scope
    .getByRole("button")
    .filter({ hasText: new RegExp(sources.join("|")) })
    .and(scope.locator(':not([role="dialog"] *)'));
}

/** What the Review group draws once a review has landed, which is today's page's rule kept here
 *  (Verification v62, row 34; root R13, "Every control the page offers today it keeps … and
 *  nothing becomes read-only"): both controls stand for every approval that is not a draft, and
 *  the chip draws no Approve once the latest version is approved (`doc/ApprovalChip.tsx`). So an
 *  approved document keeps Request changes alone, and one whose reviewer asked for changes keeps
 *  both. */
async function expectActionsOf(
  scope: Locator,
  state: "approved" | "changes_requested",
  what: string
): Promise<void> {
  await expect(reviewActions(scope), `${what}: what the Review group draws`).toHaveCount(
    state === "approved" ? 1 : 2
  );
  await expect(
    scope.getByRole("button", { name: /^Approve\b/ }),
    `${what}: Approve on a document whose state is ${state}`
  ).toHaveCount(state === "approved" ? 0 : 1);
}

/** A pattern that matches `words` whole and nothing else, each character as itself: a status's
 *  mark or a key holds characters a pattern reads otherwise. */
function exactly(words: string): RegExp {
  return new RegExp(`^${words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`);
}

/** How a row presses a control: the mouse's click, a tap of the phone's touch screen, or Enter
 *  with the focus on it. */
type Press = "click" | "Enter" | "tap";

/** Presses `control` as the row's project and width do it. */
async function press(control: Locator, how: Press): Promise<void> {
  if (how === "click") {
    await control.click();
    return;
  }
  if (how === "tap") {
    await control.tap();
    return;
  }
  await control.press("Enter");
}

/** A real press on `control` straight out of the title's edit, `what` naming it: on `iphone` a
 *  tap, whose mouse events follow its touch events, and on `chromium` the mouse's down and up at
 *  its middle. */
async function pressOutOfTheEdit(
  page: Page,
  control: Locator,
  what: string,
  tap: boolean
): Promise<void> {
  if (tap) {
    await control.tap();
    return;
  }
  // Both callers wait for the header drawn and the title's editor focused first, so the control
  // is drawn here; a null box only throws.
  const box = await control.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn while the title is edited`);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.up();
}

// Row (1): the header draws every property with a value at every width, on the measured title
// and 20 labels.
// On the phone it reads what the 390 px viewport decides, a layout claim "Phone acceptance" in
// `packages/dispatch/AGENTS.md` tags `@phone` for: the header's height limit there, the 24 px
// targets, the page no wider than the window, the navigation's control first on row one and the
// dialog it opens, and, with touch on, the 44 px buttons and 16 px type of the dialog a header
// control opens.
// SLOW(>=2s): 15,176 ms on chromium and 7,070 ms on iphone (one worker, Job e2e-rows-rdf2g at
// 43949bc0): twelve loads of the issue on chromium and five on iphone, and at each of its widths
// every part of the header read whole and Details opened and closed three times.
test("the header holds its list and its limits at every width @phone", async ({ browser }) => {
  test.setTimeout(300_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const desktopProject = test.info().project.name !== "iphone";

    // No approval request waits on the reader: the sidebar's Review group reads Not requested
    // and carries no Approve, and the header holds its limit for that case. The approval stands
    // in the sidebar now (the design's 11.7: "R13 puts the claim, the message route and the
    // approval steps in Details. Here the claim, the route ('Messages go to') and the approval
    // are in the sidebar").
    for (const width of desktopProject ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
      await openDetails(page);
      await expect(marginSection(page, "Review")).toContainText(CONTROL_LABELS.not_requested);
      await expect(
        marginSection(page, "Review").getByRole("button", { name: "Approve" })
      ).toHaveCount(0);
      await expectHeaderWithinItsLimit(page, width, false, TYPEFACE);
    }

    // An approval request that waits on the reader.
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    // The header's list, each part of the header by what it is: nothing else may be drawn there.
    // Its one link is the parent's, named exactly. The status and the priority are each the
    // shared list's single pick, a button named for its list and then the value it draws; the
    // status's shape is an svg with no words, and its own word is drawn for a screen reader
    // alone inside its trigger. The other words it draws outside a control are in this list
    // too: the project, the crumbs' separators and the key. The assignee, the children's
    // progress, the labels and the approval are no part of this list any more: they stand in
    // the sidebar (the design's 11.2, and 11.7, which rewrites R13's properties line).
    const named = [
      // The parent link's name is "KEY Title", whole: the crumb carries no tooltip and says the
      // parent's title in its name (Verification v60, row 33).
      new RegExp(`^a ${seeded.parentKey}\\b`),
      /^button Open navigation$/,
      /^button Copy issue key /,
      /^button Issue actions$/,
      /^h1 /,
      exactly(`button ${CONTROL_LABELS.edit_title}`),
      // The status's name carries its own word, where its tooltip said it (row 33), and its
      // shape is the page's one status icon, which names itself by its testid.
      /^button Status\b/,
      /^status-icon-rings-/,
      new RegExp(`^button Priority of ${seeded.key} P1$`),
      /^issue-header$/,
      // The tree's own row, which carries the navigation control, the crumbs and the header's
      // acts on one line below 768 px (step 9's review, fix 7; `IssueIdentityRow.tsx`).
      /^issue-identity$/,
      /^issue-state-actions$/,
      /^issue-pull-line$/,
      /^issue-whose-turn$/,
      /^issue-route-unreachable$/,
      exactly(`text ${HEADER_PROJECT}`),
      exactly("text ›"),
      exactly(`text ${seeded.key}`),
      // The status's word, which its trigger draws for a screen reader alone (`sr-only`) so
      // that the trigger's name carries it.
      exactly("text In progress"),
      exactly(`button ${CONTROL_LABELS.pin_issue}`),
      exactly(`button ${CONTROL_LABELS.close_issue}`),
    ];

    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
      await page.evaluate(() => window.scrollTo(0, 0));

      // The header's own values, each where it is drawn, with no control opened.
      const header = issueHeader(page);
      const band = identityBand(page);
      const inTheHeader: readonly (readonly [string, Locator, (string | RegExp)?])[] = [
        // The project and the "›" after it stand from 768 px up. Below that the tree begins at
        // the parent, as the design's 18.1 draws it at 390 px, and
        // the navigation this row opens reaches the project's own page (11.1 row 9; step 9's
        // review, fix 7).
        ...(width < 768
          ? []
          : ([
              ["the project", band.getByText(HEADER_PROJECT, { exact: true }), HEADER_PROJECT],
            ] as const)),
        // The link's name is "KEY Title", whole: the breadcrumb carries no tooltip now and says
        // the parent's title in its name instead (Verification v60, row 33; row 28's clause).
        ["the parent", header.getByRole("link", { name: new RegExp(`^${seeded.parentKey}\\b`) })],
        ["the key", band.getByText(seeded.key, { exact: true }), seeded.key],
        // The copy control beside the key is drawn from 768 px up; below it the "⋯" menu's
        // Copy reference is the header's copy (`IssueIdentityRow`'s `max-md:hidden`; the
        // design's 11.3 and the architect's ruling 4).
        ...(width < 768
          ? []
          : ([
              ["the copy control", header.getByRole("button", { name: /^Copy issue key / })],
            ] as const)),
        [
          "the actions menu",
          header.getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }),
        ],
        ["the status", listTrigger(header, PROPERTY_LABELS.status)],
        ["the priority", priorityTrigger(page, seeded.key), "P1"],
        ["the count of what waits", waitingCount(page), /^Waiting on you · \d+$/],
      ];
      if (width < 768) {
        await expect(
          band.getByText(HEADER_PROJECT, { exact: true }),
          `the project is drawn in the header at ${width} px, where the tree begins at the parent`
        ).toBeHidden();
      }
      for (const [name, at, words] of inTheHeader) {
        await expect(at, `${name} is not drawn in the header at ${width} px`).toBeVisible();
        if (words !== undefined) {
          await expect(at, `${name} does not read "${words}" at ${width} px`).toHaveText(words);
        }
        await expect(at, `${name} is outside the ${width} px viewport`).toBeInViewport();
        await assertWhole(at);
      }

      // What the design moved out of the header, each in the group the sidebar draws it in (the
      // design's 11.2): the assignee and the labels, the children's progress and what is done
      // under the issue, and the approval with its two actions. They are not read against the
      // viewport here: at 760 px and below the sidebar stands after the body, so it is no part
      // of the first screen ("At 760 px and below it stands after the body, as on GitHub's phone
      // issue page, so a card on the Dashboard or in the Conversation is the first thing under
      // the header").
      await openDetails(page);
      const inTheSidebar: readonly (readonly [string, Locator, (string | RegExp)?])[] = [
        ["the assignee", detailsRow(page, PROPERTY_LABELS.assignee), /alice/],
        [
          "the children's progress",
          issueSidebar(page).locator("[data-sidebar-children]"),
          // Both rows of "Where it sits" read one form now, the bar and "N of M done" (the
          // design's 11.2 and Part 5's 21.2 rules 4 and 6; step 9's review, fix 12), where this
          // row read "1/3 children" and the row under it the words with no bar.
          "1 of 3 done",
        ],
        [
          "what is done under the issue",
          issueSidebar(page).locator("[data-sidebar-under-it]"),
          "1 of 3 done",
        ],
        ["the labels", marginSection(page, "Labels"), undefined],
        [
          "Approve",
          marginSection(page, "Review").getByRole("button", { exact: true, name: "Approve" }),
        ],
        [
          "Request changes",
          marginSection(page, "Review").getByRole("button", {
            exact: true,
            name: "Request changes",
          }),
        ],
      ];
      for (const [name, at, words] of inTheSidebar) {
        await expect(at, `${name} is not drawn in the sidebar at ${width} px`).toBeVisible();
        if (words !== undefined) {
          await expect(at, `${name} does not read "${words}" at ${width} px`).toHaveText(words);
        }
      }
      // The children's progress carries no tooltip: no element of this page does (root R6,
      // Verification v60's row 33), and the row's own label says what the count counts.
      const childrenProgress = issueSidebar(page).locator("[data-sidebar-children]");
      await expect(
        childrenProgress,
        `the children's progress carries a tooltip at ${width} px`
      ).not.toHaveAttribute("title", /./);
      await expect(
        childrenProgress,
        `the children's progress does not say what is done at ${width} px`
      ).toHaveText("1 of 3 done");
      // The labels stand in their own group, 10 of the twenty and then "+N" on a desktop and 3
      // and "+N" on a phone (the design's 11.2: "Up to 10, then '+N'"; "On a phone each list in
      // it shows 3 entries, then '+N'").
      const labelChips = marginSection(page, "Labels").locator(
        "[data-layout-group] > *:not([data-layout-more])"
      );
      expect(await labelChips.count(), `the sidebar draws every label at ${width} px`).toBeLessThan(
        TWENTY_LABELS.length
      );
      await expect(
        marginSection(page, "Labels").locator("[data-layout-more]"),
        `the labels end on no "+N" at ${width} px`
      ).toHaveCount(1);

      // The status is the shared list's single pick, whose trigger carries the status it shows
      // (`[data-header-status]`) where a select carried its value.
      await expect(
        header.locator("[data-header-status]").first(),
        `the status reads otherwise at ${width} px`
      ).toHaveAttribute("data-header-status", "in_progress");
      // The status draws its shape as one compact icon, an svg that names the status it draws
      // (R2, `StatusGlyph`'s `set`); it stood beside its word before.
      await expect(
        header.locator("[data-header-status] svg[data-status-icon]"),
        `the status draws another shape, or none, at ${width} px`
      ).toHaveAttribute("data-status-icon", "in_progress");
      // In the sidebar Approve is a ghost control, not a second filled primary standing in one
      // window with the card's own (the design's Part 5, 22.5 fault 5 and 21.2 rule 3): no
      // fill, and the page's muted ink (`--color-page-muted`). The filled ink of row 17 is the
      // compact chip's, which the header draws.
      expect(
        await marginSection(page, "Review")
          .getByRole("button", { exact: true, name: "Approve" })
          .evaluate((approve) => [
            getComputedStyle(approve).backgroundColor,
            getComputedStyle(approve).color,
          ]),
        `Approve is not the sidebar's ghost control at ${width} px`
      ).toEqual(["rgba(0, 0, 0, 0)", "rgb(87, 83, 78)"]);

      // The header draws its list and nothing else, in the list's order on its line.
      const parts = await headerParts(page);
      expect(
        parts.filter((part) => !named.some((pattern) => pattern.test(part))),
        `the header draws parts its list does not name at ${width} px`
      ).toEqual([]);
      // The list holds the words the header draws as text, so a property drawn that way is in it.
      // Below 768 px the project is not among them: the tree begins at the parent there.
      expect(
        [...(width < 768 ? [] : [`text ${HEADER_PROJECT}`]), `text ${seeded.key}`].filter(
          (words) => !parts.includes(words)
        ),
        `the header's parts leave out the words it draws as text at ${width} px`
      ).toEqual([]);
      // The status's part carries its own word now (`button Status In progress`, row 33), so
      // the order is read by what each part starts with.
      const order = ["button Status", `button Priority of ${seeded.key}`, "issue-whose-turn"];
      expect(
        parts.filter((part) => order.some((named) => part.startsWith(named))),
        `the state line is out of the list's order at ${width} px`
      ).toEqual(
        order.map((named) => parts.find((part) => part.startsWith(named)) ?? `no ${named}`)
      );

      // The page draws the key and the title one time, the title as its one `h1`.
      await expect(
        page.locator("[data-issue-page] h1"),
        `the issue page does not hold one h1 at ${width} px`
      ).toHaveCount(1);
      expect(
        await timesDrawn(page.locator("[data-issue-page]"), MEASURED_TITLE),
        "the page draws the title more than once"
      ).toBe(1);
      expect(
        await timesDrawn(header, seeded.key),
        `the header does not draw the key once at ${width} px`
      ).toBe(1);

      // Where the shell draws no rail, row one starts with the navigation's control; beside the
      // rail the header draws none.
      if (width === IPHONE_13.width) {
        expect(
          await firstControlOfRowOne(page),
          "the navigation's control is not the first control of row one at 390 px"
        ).toBe("Open navigation");
      }
      if (width === DESKTOP.width) {
        await expect(
          header.getByRole("button", { exact: true, name: "Open navigation" }),
          "the navigation's control is drawn beside the rail at 1440 px"
        ).toHaveCount(0);
      }

      await expectHeaderWithinItsLimit(page, width, true, TYPEFACE);
      expect(
        await undersizedTargets(page),
        `a header control fails WCAG 2.5.8 at ${width} px`
      ).toEqual([]);
      expect(
        await shortControls(page, seeded.key),
        `a control held to 24 px is shorter at ${width} px`
      ).toEqual([]);
      await assertPageFits(page);
      if (width === IPHONE_13.width) {
        // A dialog a control of the page opens keeps the page's floors at 390 px with touch on:
        // 16 px type in its fields, so a phone does not zoom into them, and 44 px buttons
        // (`web/src/styles.css`, which holds both floors to `any-pointer: coarse`). With a mouse
        // its fields and its buttons take the size their own classes give them: the design's
        // 14 px for what a reader types into (its Part 5, 21.2 rule 4; the triage's item 62). So
        // the iphone project reads the 16 px and the 44 px, and the chromium project the 14 px.
        await marginSection(page, "Review")
          .getByRole("button", { exact: true, name: "Request changes" })
          .click();
        const requestChanges = page.getByRole("dialog", { name: "Request changes" });
        await expect(requestChanges, "Request changes opened no dialog at 390 px").toBeVisible();
        expect(
          await requestChanges
            .locator("textarea")
            .evaluate((reason) => getComputedStyle(reason).fontSize),
          desktopProject
            ? "the Request changes dialog's reason box is not the design's 14 px at 390 px with a mouse"
            : "the Request changes dialog's reason box is under 16 px at 390 px with touch on"
        ).toBe(desktopProject ? "14px" : "16px");
        const heights = await requestChanges
          .locator("button")
          .evaluateAll((buttons) => buttons.map((button) => button.getBoundingClientRect().height));
        expect(
          heights.length,
          "the Request changes dialog draws no button at 390 px"
        ).toBeGreaterThan(0);
        if (!desktopProject) {
          expect(
            heights.filter((height) => height < 44),
            "a button of the Request changes dialog is under 44 px at 390 px with touch on"
          ).toEqual([]);
        }
        await page.keyboard.press("Escape");
        await expect(requestChanges, "Escape left the Request changes dialog open").toHaveCount(0);
      }

      // The menu's parent action opens the sidebar's Parent row at its editor, one press away
      // (the design's 11.3: "Each field's editor … the field itself"; "Set the parent … the '⋯'
      // menu").
      const actionsControl = header.getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.issue_actions,
      });
      await actionsControl.click();
      await expect(
        actionsControl,
        `the actions control opened no menu at ${width} px`
      ).toHaveAttribute("aria-expanded", "true");
      // The open menu hangs under its control, so a second press on the control reaches the
      // control, which closes the menu, rather than the menu's first action.
      expect(
        await actionsMenuDrop(page),
        `the actions menu opens over its own control at ${width} px`
      ).toBeGreaterThanOrEqual(-0.5);
      // From 761 px to 1279 px each action of the open menu is 44 px tall by its own classes
      // (`IssueActionsMenu.tsx`'s `min-h-11`, `min-[1280px]:min-h-0`), with a mouse as with
      // touch: the 44 px floor itself holds only where a pointer is coarse.
      if (width === 1024) {
        const actionHeights = await header
          .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions })
          .evaluate((control) => {
            const menu = document.getElementById(control.getAttribute("aria-controls") ?? "");
            return [...(menu?.querySelectorAll("button") ?? [])].map(
              (action) => action.getBoundingClientRect().height
            );
          });
        expect(actionHeights.length, "the actions menu draws no action at 1024 px").toBeGreaterThan(
          0
        );
        expect(
          actionHeights.filter((height) => height < 44 - 0.5),
          "an action of the actions menu is under 44 px at 1024 px"
        ).toEqual([]);
      }
      await header.getByRole("button", { exact: true, name: CONTROL_LABELS.edit_parent }).click();
      await expect(
        detailsRow(page, PROPERTY_LABELS.parent).getByRole("textbox", { name: "Parent" }),
        `the menu's parent action opened no editor of the sidebar's Parent row at ${width} px`
      ).toBeVisible();
      await page.keyboard.press("Escape");
      if (width === IPHONE_13.width) {
        await header.getByRole("button", { exact: true, name: "Open navigation" }).click();
        await expect(
          page.getByRole("dialog"),
          "the navigation's control opened no dialog at 390 px"
        ).toBeVisible();
        await page.keyboard.press("Escape");
      }
    }

    // A child of the issue, which has no children of its own, draws no children's progress.
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, `/issues/${seeded.childKeys[0]}/conversation`);
    await expectHeaderDrawn(page);
    await expect(
      issueSidebar(page).locator("[data-sidebar-children]"),
      "an issue with no children draws its progress"
    ).toHaveCount(0);

    // The parent, whose route reaches nobody, draws the header's one marker, last in the state
    // line: the line holds the status, the priority, the pull request, the count of what waits
    // and that marker, and nothing else (the design's 11.1 rows 3 to 7). Nothing waits on this
    // issue, so it draws no count, and the marker is read against the status before it.
    await patchIssue(seeded.parentKey, { labels: ["dispatch"] });
    await gotoIssue(page, `/issues/${seeded.parentKey}/conversation`);
    await expectHeaderDrawn(page);
    await expect(issueHeader(page).getByTestId("issue-route-unreachable")).toHaveCount(1);
    await expect(issueHeader(page).getByRole("button", { name: "Approve" })).toHaveCount(0);
    await expect(marginSection(page, "Review")).toContainText(CONTROL_LABELS.not_requested);
    await expect(
      issueHeader(page).getByTestId("issue-whose-turn"),
      "an issue nothing waits on draws a count"
    ).toHaveCount(0);
    expect(
      await lineOrder(page, [
        { name: "the status", selector: "[data-header-status]" },
        { name: "the route's marker", selector: '[data-testid="issue-route-unreachable"]' },
      ]),
      "the route's marker does not stand after the state line's own parts"
    ).toEqual(["the status", "the route's marker"]);
  });
});

// Row (2): a gated root's approval entries stand in the sidebar's Review group, and each reads
// the document its step approves (the design's 11.2, Review: "On a gated issue, each other
// gated document by name (Verification for the `criteria` step, Decisions for `decisions`) with
// its approval"; 11.7: "Here the claim, the route … and the approval are in the sidebar"). They
// stood in the header before.
// SLOW(>=2s): 7,145 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two more projects and
// eight more issues written with their documents and reviews, seven loads and two moves within
// the app, and three approvals pressed in the sidebar, each polled until Dispatch holds it.
test("the approval entries stand in the sidebar's Review group and read the document each step approves", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page) => {
    await createProject({ key: "GATED", name: "Gated" });
    await setGatedSteps("GATED", ["criteria", "spec"]);
    await createProject({ key: "PLAIN", name: "Plain" });

    // A root of a project that gates steps: one entry per step, in the project's order, each
    // reading its own document.
    const root = await createIssue({ project: "GATED", spec: "The plan.", title: "Gated root" });
    await requestApproval(root.primary_artifact_id ?? "", { summary: "Read it." });
    await gotoIssue(page, `/issues/${root.key}/conversation`);
    await expectHeaderDrawn(page);
    const steps = marginSection(page, "Review").getByTestId("issue-approval-steps");
    await expect
      .poll(async () =>
        steps
          .locator("[data-approval-step]")
          .evaluateAll((entries) =>
            entries.map((entry) => entry.getAttribute("data-approval-step"))
          )
      )
      .toEqual(["criteria", "spec"]);
    await expect(approvalEntry(page, "criteria")).toContainText(CONTROL_LABELS.not_requested);
    await expect(
      approvalEntry(page, "spec").getByRole("button", { name: "Awaiting approval" })
    ).toBeVisible();
    // The approval the request asks for pins a version of the spec, and that version is the
    // spec's own text. The version is the request's own: the document's approval names one only
    // once someone has reviewed it, and nobody has reviewed this spec.
    const awaiting = await getArtifact(root.primary_artifact_id ?? "");
    const pinned = (await getAsk(awaiting.approval?.ask_id ?? "")).ask.approval?.version ?? 0;
    expect(pinned, "the approval pins no version of the spec").toBeGreaterThan(0);
    expect(
      (await getArtifactVersion(root.primary_artifact_id ?? "", pinned)).markdown,
      "the document version the approval pins does not resolve to the spec's own text"
    ).toContain("The plan.");
    // The request waits on the reader, so the spec's entry carries Approve in the header,
    // and the approval it records reads back.
    await approvalEntry(page, "spec").getByRole("button", { exact: true, name: "Approve" }).click();
    await expect
      .poll(async () => (await getArtifact(root.primary_artifact_id ?? "")).approval?.state)
      .toBe("approved");
    await expect(
      approvalEntry(page, "spec").getByRole("button", { exact: true, name: "Approve" })
    ).toHaveCount(0);
    // The entry's own rule governs which document carries the two actions: a gated step carries
    // them while that document's request waits on the reader (`ApprovalSteps.tsx`'s `actionsOn`).
    // With no request waiting the list is left out and the primary document's entry carries what
    // the chip draws for it, as today's page draws it through its gate and its chip (c-fixes row
    // 34; `slots/sidebar.tsx`'s `requestedOfTheReader`): Request changes alone for an approved
    // document, and Approve with Request changes while a request waits. So the spec's answered
    // request offers no Approve, and its one action is the way to ask for changes to it.
    await expect(
      approvalEntry(page, "spec").getByRole("button", { name: /^Approve\b/ }),
      "the spec's entry carries Approve though its request is answered"
    ).toHaveCount(0);
    await expect(
      reviewActions(approvalEntry(page, "spec")),
      "the spec's answered entry carries other than its one Request changes"
    ).toHaveCount(1);

    // A request of the Verification document waits on the reader: its own entry carries Approve
    // and Request changes, and the spec's, whose request was answered, carries neither. The
    // count's press opens Dashboard with the focus on the item of the request that waits, and the
    // document's own entry still carries Approve, which answers that request.
    const verification = await createIssueArtifact(root.key, {
      content: "# Verification\n\nOne check.\n",
      name: "verification.md",
    });
    await requestApproval(verification.artifact.id, { summary: "Read it." });
    await gotoIssue(page, `/issues/${root.key}/conversation`);
    await expectHeaderDrawn(page);
    for (const action of ["Approve", "Request changes"]) {
      await expect(
        // Each action is found by the words it draws, as the header finds it (`ACTION_WORDS`):
        // where two documents' requests wait, its name also says its document.
        approvalEntry(page, "criteria").getByRole("button", {
          name: new RegExp(`^${action}\\b`),
        }),
        `the Verification document's entry carries no ${action} while its request waits`
      ).toBeVisible();
    }
    await expect(
      reviewActions(approvalEntry(page, "spec")),
      "the spec's entry carries an action while another document's request waits"
    ).toHaveCount(0);
    await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
    await waitingCount(page).click();
    await expect(page).toHaveURL(dashboardAddress(root.key));
    await expect
      .poll(() => focusedTestId(page), {
        message: "the press did not put the focus on the item of the request that waits",
      })
      .toMatch(/^dashboard-item-approval-/);
    await approvalEntry(page, "criteria")
      .getByRole("button", { name: /^Approve\b/ })
      .click();
    await expect
      .poll(async () => (await getArtifact(verification.artifact.id)).approval?.state)
      .toBe("approved");
    // Nothing waits again, so the list is left out and the primary document's entry carries its
    // Request changes alone; the Verification document's entry, which is no primary document of
    // the issue, carries none.
    await expect(reviewActions(marginSection(page, "Review"))).toHaveCount(1);
    await expect(
      reviewActions(approvalEntry(page, "criteria")),
      "the Verification document's answered entry carries an action"
    ).toHaveCount(0);

    // The page has read the projects, since it draws the gated root's steps from them, and the
    // issues it opens next it opens within the app, as a link does: so each draws what its gate
    // makes of it, not what a read of the projects still pending would. A root of a project that
    // gates nothing carries the one chip, "Not requested".
    await expect(steps.locator("[data-approval-step]")).toHaveCount(2);
    const openInApp = async (key: string) => {
      await navigateInApp(page, `/issues/${key}`);
      await expect(
        identityBand(page).getByText(key, { exact: true }),
        `the page did not open ${key}`
      ).toBeVisible();
    };
    const plain = await createIssue({ project: "PLAIN", spec: "The plan.", title: "Plain root" });
    await openInApp(plain.key);
    await expectHeaderDrawn(page);
    await expect(marginSection(page, "Review").getByTestId("issue-approval-steps")).toHaveCount(0);
    await expect(marginSection(page, "Review")).toContainText(CONTROL_LABELS.not_requested);

    // Every child carries the one chip, and no list of steps: the child of the root that gates
    // steps, opened within the app with the projects read, the child of a parent not yet
    // approved, of a parent whose spec changed since its approval, and of an approved parent.
    const oneChip = async (
      key: string,
      open = (opened: string) => gotoIssue(page, `/issues/${opened}/conversation`)
    ) => {
      await open(key);
      await expectHeaderDrawn(page);
      await expect(marginSection(page, "Review").getByTestId("issue-approval-steps")).toHaveCount(
        0
      );
      await expect(
        marginSection(page, "Review").getByText(CONTROL_LABELS.not_requested, { exact: true }),
        `the child's Review group draws no "${CONTROL_LABELS.not_requested}"`
      ).toHaveCount(1);
    };
    const gatedChild = await createIssue({
      force: true,
      parent: root.key,
      project: "GATED",
      spec: "The child's plan.",
      title: "Child of the gated root",
    });
    await oneChip(gatedChild.key, openInApp);
    const childOf = (parent: string, title: string) =>
      createIssue({ parent, project: "PLAIN", spec: "The child's plan.", title });
    const unapproved = await createIssue({
      project: "PLAIN",
      spec: "Not yet.",
      title: "Unapproved",
    });
    await oneChip((await childOf(unapproved.key, "Child of an unapproved parent")).key);
    const changed = await createIssue({
      project: "PLAIN",
      spec: "Before.",
      title: "Changed since",
    });
    await reviewArtifact(changed.primary_artifact_id ?? "", { state: "approved" });
    await editArtifact(changed.primary_artifact_id ?? "", {
      ops: [{ find: "Before.", op: "replace", with: "After." }],
    });
    expect((await getArtifact(changed.primary_artifact_id ?? "")).approval?.state).toBe("stale");
    await oneChip((await childOf(changed.key, "Child of a changed parent")).key);
    await requestApproval(plain.primary_artifact_id ?? "", { summary: "Read it." });
    await reviewArtifact(plain.primary_artifact_id ?? "", { state: "approved" });
    const child = await childOf(plain.key, "Child of an approved parent");
    await oneChip(child.key);

    // A child with an approval request open answers it from its chip in the sidebar's Review
    // group.
    await requestApproval(child.primary_artifact_id ?? "", { summary: "Read it." });
    await gotoIssue(page, `/issues/${child.key}/conversation`);
    await expectHeaderDrawn(page);
    await marginSection(page, "Review")
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(child.primary_artifact_id ?? "")).approval?.state)
      .toBe("approved");

    // The plain root's spec approved, written again, and sent back with no request open: nothing
    // waits on the reader, so the header draws neither action.
    await editArtifact(plain.primary_artifact_id ?? "", {
      ops: [{ find: "The plan.", op: "replace", with: "The plan, written again." }],
    });
    await reviewArtifact(plain.primary_artifact_id ?? "", {
      reason: "Name the rollback path.",
      state: "changes_requested",
    });
    await gotoIssue(page, `/issues/${plain.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(
      marginSection(page, "Review").getByRole("button", { name: "Changes requested" }),
      "the plain root's spec does not read its changes request"
    ).toBeVisible();
    // The approval is no draft, so both controls stand: a reviewer who asked for changes can
    // approve the document or ask again (Verification v62, row 34; root R13).
    await expect(
      reviewActions(marginSection(page, "Review")),
      "the Review group draws other than its two actions on a document with changes requested"
    ).toHaveCount(2);
  });
});

// Row (3): the header holds its limits in the typeface and, with every request for the
// typeface's file refused, in the fallback. What the file holds and its licence are not the
// header's, and the row reads neither. On the phone it reads what the 390 px viewport decides
// in the fallback, as row (1) reads it in the face, a layout claim "Phone acceptance" in
// `packages/dispatch/AGENTS.md` tags `@phone` for: the header's height limit and the 24 px
// targets at 390 px, and the page no wider than the window at 390 and 320 px.
// SLOW(>=2s): 14,270 ms on chromium and 13,365 ms on iphone (one worker, Job e2e-rows-rdf2g at
// 43949bc0): thirteen loads of the issue in two signed-in contexts, each waiting for the
// typeface to load or fail, and the header's limits measured at twelve of them.
test("the header holds its limits when the typeface does not load @phone", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });

    // The page is drawn in the typeface.
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect
      .poll(() => typefaceStatuses(page), {
        message: `the document's font set holds no ${TYPEFACE} face that loaded`,
      })
      .toEqual(["loaded"]);
    expect(
      (await headerFamilies(page))[0],
      `the header's text is not drawn in ${TYPEFACE} first`
    ).toBe(TYPEFACE);
    const address = await typefaceAddress(page);

    // With no request waiting and then one, the header holds its limits in the typeface at
    // 1440 px and 390 px; and with every request for its file refused, in the fallback, where
    // the document is also no wider than the window at four widths.
    const blocked = await asUser(browser, "alice");
    try {
      await withIssuePage(blocked, "alice");
      let refused = 0;
      await blocked.route(address, async (route) => {
        refused += 1;
        await route.abort();
      });
      const without = await blocked.newPage();
      for (const requestWaiting of [false, true]) {
        if (requestWaiting) {
          await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
        }
        for (const width of [DESKTOP.width, IPHONE_13.width]) {
          await page.setViewportSize(viewportAt(width));
          await gotoIssue(page, `/issues/${seeded.key}/conversation`);
          await expectHeaderDrawn(page);
          await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
          await expect
            .poll(() => typefaceStatuses(page), {
              message: `the ${TYPEFACE} face did not load at ${width} px`,
            })
            .toEqual(["loaded"]);
          await expectHeaderWithinItsLimit(page, width, requestWaiting, TYPEFACE);
        }
        for (const width of [DESKTOP.width, 1024, IPHONE_13.width, 320]) {
          await without.setViewportSize(viewportAt(width));
          await gotoIssue(without, `/issues/${seeded.key}/conversation`);
          await expectHeaderDrawn(without);
          await expect(issueHeader(without)).toContainText(MEASURED_TITLE);
          await expect
            .poll(() => typefaceStatuses(without), {
              message: `the ${TYPEFACE} face did not fail at ${width} px, so this is not the fallback`,
            })
            .toEqual(["error"]);
          await expectHeaderWithinItsLimit(without, width, requestWaiting, "the fallback");
          if (requestWaiting && (width === DESKTOP.width || width === IPHONE_13.width)) {
            expect(
              await undersizedTargets(without),
              `a header control fails WCAG 2.5.8 at ${width} px in the fallback`
            ).toEqual([]);
            expect(
              await shortControls(without, seeded.key),
              `a control held to 24 px is shorter at ${width} px in the fallback`
            ).toEqual([]);
          }
          const fit = await without.evaluate(() => ({
            clientWidth: document.documentElement.clientWidth,
            scrollWidth: document.documentElement.scrollWidth,
          }));
          expect
            .soft(
              fit.scrollWidth,
              `the page scrolls sideways at ${width} px without the typeface: ${fit.scrollWidth} px of page in ${fit.clientWidth} px`
            )
            .toBe(fit.clientWidth);
        }
      }
      expect(refused, "no request for the typeface reached the refusal").toBeGreaterThan(0);
    } finally {
      await blocked.close();
    }
  });
});

// Row (4): the count of what waits on the reader opens the first thing that waits. The node the
// press reaches is drawn outside the header, and other rows read it. On the phone every press
// of the count is a tap of the touch screen, a touch claim "Phone acceptance" in
// `packages/dispatch/AGENTS.md` tags `@phone` for, and each opens what the mouse's click opens on
// `chromium`.
// R5, the count's press: the count is a button, and a press from another view opens Dashboard's
// own address by a push, as a link does, with the focus on the first item of Dashboard's list. A
// press where Dashboard is drawn moves the focus to the next item and adds no history entry.
// SLOW(>=2s): three more issues written with their requests, documents and a decision, a load of
// each, and the count pressed twice and Back pressed at each width.
test("the count of what waits is a control that opens Dashboard @phone", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    // The pointer the project presses with: the mouse on `chromium`, the touch screen on `iphone`.
    const pointer: Press = desktopProject ? "click" : "tap";
    for (const [width, how] of (desktopProject
      ? [
          [DESKTOP.width, "click"],
          [IPHONE_13.width, "Enter"],
        ]
      : [[IPHONE_13.width, "tap"]]) as readonly (readonly [number, Press])[]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      // Two questions wait on alice, and the count is a button.
      await expect(waitingCount(page)).toHaveText("Waiting on you · 2");
      expect(await waitingCount(page).evaluate((count) => count.tagName)).toBe("BUTTON");

      await press(waitingCount(page), how);
      await expect(page).toHaveURL(dashboardAddress(seeded.key));
      await expect
        .poll(() => focusedTestId(page), {
          message: `the press left the focus off Dashboard's first item at ${width} px`,
        })
        .toMatch(/^dashboard-item-/);
      const first = await focusedTestId(page);

      // A press made at that address moves the focus to the next item and adds no entry.
      await press(waitingCount(page), how);
      await expect
        .poll(
          async () => {
            const now = await focusedTestId(page);
            return now.startsWith("dashboard-item-") && now !== first;
          },
          { message: `a second press left the focus on the first item at ${width} px` }
        )
        .toBe(true);

      // One Back from the second item returns to Conversation: the first press pushed and the
      // second did not. This also holds when a push replaces an available forward entry.
      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation$`));
    }

    // An approval request is all that waits: the count opens Dashboard on that request's item.
    const lone = await createIssue({
      force: true,
      project: HEADER_PROJECT,
      spec: "Plan.",
      title: "Lone",
    });
    await requestApproval(lone.primary_artifact_id ?? "", { summary: "Read it." });
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, `/issues/${lone.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
    await press(waitingCount(page), pointer);
    await expect(page).toHaveURL(dashboardAddress(lone.key));
    await expect
      .poll(() => focusedTestId(page), {
        message: "the press left the focus off the item of the request that waits",
      })
      .toMatch(/^dashboard-item-approval-/);

    // The spec approved and the Verification document's request alone waiting: the press opens
    // Dashboard on that request's item, whatever the header draws of the two documents.
    const verifying = await createIssue({
      force: true,
      project: HEADER_PROJECT,
      spec: "Plan.",
      title: "Lone Verification document",
    });
    const spec = verifying.primary_artifact_id ?? "";
    await reviewArtifact(spec, { state: "approved" });
    const verification = await createIssueArtifact(verifying.key, {
      content: "# Verification\n\nOne check.\n",
      name: "verification.md",
    });
    await requestApproval(verification.artifact.id, { summary: "Read it." });
    await gotoIssue(page, `/issues/${verifying.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
    await press(waitingCount(page), pointer);
    await expect(page).toHaveURL(dashboardAddress(verifying.key));
    await expect
      .poll(() => focusedTestId(page), {
        message: "the press left the focus off the item of the Verification document's request",
      })
      .toMatch(/^dashboard-item-approval-/);

    // A decision on the review list is all that waits: the issue's spec holds an agent's
    // `decision` block that names the requirement the spec holds, which the server reads as
    // waiting for review, and no ask of the issue is open. The count counts it, and its press
    // opens Dashboard on that decision's item.
    const decided = await createIssue({
      force: true,
      project: HEADER_PROJECT,
      spec: ":::requirement{#r1}\nThe header counts a decision that waits.\n:::\n",
      title: "Decided",
    });
    const requirement = `dispatch://${decided.key}/spec#b-r1`;
    await editArtifact(
      decided.primary_artifact_id ?? "",
      {
        ops: [
          {
            after: "end",
            markdown: `## Decisions\n\n:::decision{#d1 shaped="${requirement}"}\n### The count reads the decisions\n\nThe header counts what the Decisions filter lists for review. It shapes ${requirement}.\n:::\n`,
            op: "insert",
          },
        ],
      },
      asAgent
    );
    // The read's entries for the issue's `decision` blocks - an entry that names no document is
    // an ask's - each with the blocks its `shaped` attribute names.
    expect(
      ((await getIssueDecisions(decided.key)).entries ?? [])
        .filter((entry) => entry.document !== null)
        .map((decision) => ({
          names: (decision.shaped ?? []).map((link) => link.to.block_id),
          waiting: decision.waiting_review,
        })),
      "the server does not read the agent's decision as waiting for review"
    ).toEqual([{ names: ["r1"], waiting: true }]);
    expect((await getIssue(decided.key)).open_asks ?? [], "an ask of the issue is open").toEqual(
      []
    );
    await gotoIssue(page, `/issues/${decided.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(waitingCount(page), "a decision on the review list is not counted").toHaveText(
      "Waiting on you · 1"
    );
    await press(waitingCount(page), pointer);
    await expect(
      page,
      "the count's press with a decision waiting did not open Dashboard's address"
    ).toHaveURL(dashboardAddress(decided.key));
    await expect
      .poll(() => focusedTestId(page), {
        message: "the press left the focus off the item of the decision that waits",
      })
      .toMatch(/^dashboard-item-decision-/);
  });
});

// Row (5): the count of what waits holds only what waits on the reader. A question waits on the
// person the server resolves it to - whoever it was handed to, else the issue's assignee.
// SLOW(>=2s): 5,175 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a second person signed in
// beside alice, six loads of the issue between the two, and four writes, two before the first
// load and two between loads - two of its assignee and two questions - three of them read back
// through the API.
test("the count of what waits holds only what waits on the reader", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (alice) => {
    const issue = await createIssue({ force: true, project: HEADER_PROJECT, title: "Whose turn" });
    const bobs = await asUser(browser, "bob");
    try {
      await withIssuePage(bobs, "bob");
      const bob = await bobs.newPage();
      await bob.setViewportSize(viewportAt(DESKTOP.width));
      await patchIssue(issue.key, { assignee: "alice" });
      const asked = await createAsk(issue.key, { question: "Which way does it go?" }, asAgent);
      expect(await waitingOnPersonOf(asked.id)).toBe("alice");

      // The agent's question waits on alice, who holds the issue: her count, not bob's. Each
      // absence is read once the sidebar draws the assignee, where the design puts it (11.2).
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(alice);
      await expect(waitingCount(alice)).toHaveText("Waiting on you · 1");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(bob);
      await expect(sidebarBadgeValue(bob, `Assignee of ${issue.key}`)).toHaveText("alice");
      await expect(waitingCount(bob), "a question waiting on alice counts for bob").toHaveCount(0);

      // Bob's own question waits on alice too: it raises her count and not his.
      const bobsQuestion = await createAsk(
        issue.key,
        { question: "And who decides it?" },
        { as: "user", login: "bob" }
      );
      expect(await waitingOnPersonOf(bobsQuestion.id)).toBe("alice");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(bob);
      await expect(sidebarBadgeValue(bob, `Assignee of ${issue.key}`)).toHaveText("alice");
      await expect(waitingCount(bob), "bob's own question raised bob's count").toHaveCount(0);
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(alice)).toHaveText("Waiting on you · 2");

      // The issue handed to bob: both questions wait on him now, and none on alice.
      await patchIssue(issue.key, { assignee: "bob" });
      expect(await waitingOnPersonOf(asked.id)).toBe("bob");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(bob)).toHaveText("Waiting on you · 2");
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(alice);
      await expect(sidebarBadgeValue(alice, `Assignee of ${issue.key}`)).toHaveText("bob");
      await expect(
        waitingCount(alice),
        "the count stayed with alice after the issue went to bob"
      ).toHaveCount(0);
    } finally {
      await bobs.close();
    }
  });
});

// Row (6): a press on the status straight out of the title's editor lands on the status.
// SLOW(>=2s): 2,814 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three typed edits of the
// title and two picks of the status, each saved through Dispatch and four of them polled there,
// a pick made behind a title write a route holds, and 500 ms watched for a second write of it.
test("a press on the status straight out of the title's editor lands on the status", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const edit = editTitleButton(page);
    const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
    const status = listTrigger(issueHeader(page), "Status");

    // The control: with nothing edited, the press out of the editor lands on the status, which
    // opens its list (`MultiSelect`), whose own text box takes the focus from the trigger.
    await edit.click();
    await expect(editor).toBeFocused();
    await status.click();
    await expect(status, "the status took no press with nothing edited").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");

    // The same press with the title edited, and no Enter: the title saves and the press lands.
    await edit.click();
    await expect(editor).toBeFocused();
    await editor.pressSequentially("edited ");
    await status.click();
    await expect(status, "the press out of an edited title landed on nothing").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await expect
      .poll(async () => (await getIssue(seeded.key)).title, {
        message: "the title the reader left was not saved",
      })
      .toContain("edited");
    await listOf(status).getByRole("option", { exact: true, name: "Todo" }).click();
    await expect
      .poll(async () => (await getIssue(seeded.key)).status, {
        message: "the status picked straight after the title was not written",
      })
      .toBe("todo");

    // A status picked while the title's write is still out waits behind it in the issue's line:
    // the select draws the pick at once, and it is written once, after the title.
    // The issue is at `todo` already, so the pick is `testing`, which the select reads only if
    // the pick was drawn.
    let statusWrites = 0;
    const countStatusWrite = (request: Request) => {
      if (writesField(request, seeded.key, "status")) statusWrites += 1;
    };
    page.on("request", countStatusWrite);
    const held = `**/api/v1/issues/${seeded.key}`;
    const release = Promise.withResolvers<void>();
    let holding = false;
    await page.route(held, async (route) => {
      if (holding || !writesField(route.request(), seeded.key, "title")) {
        await route.fallback();
        return;
      }
      holding = true;
      await release.promise;
      await route.continue();
    });
    await edit.click();
    await expect(editor).toBeFocused();
    await editor.pressSequentially("held ");
    await status.click();
    await expect.poll(() => holding, { message: "the title's write was not sent" }).toBe(true);
    await listOf(status).getByRole("option", { exact: true, name: "Testing" }).click();
    await expect(
      status,
      "the status picked while the title saved was not drawn"
    ).toHaveAccessibleName("Status Testing");
    release.resolve();
    await expect
      .poll(async () => (await getIssue(seeded.key)).status, {
        message: "the status picked while the title saved was not written once",
      })
      .toBe("testing");
    expect(statusWrites, "the status picked while the title saved was not written once").toBe(1);
    await expect(
      issueHeader(page).getByRole("status"),
      "the status's write did not settle"
    ).toHaveCount(0);
    // A second write of the pick would be sent as the first one settles, so 500 ms past that is
    // many frames past where a late duplicate would show.
    await page.waitForTimeout(500);
    expect(statusWrites, "the status picked while the title saved was not written once").toBe(1);
    page.off("request", countStatusWrite);
    await page.unroute(held);

    // Escape and Enter leave the title's editor with the focus on Edit title, the button it opened
    // from, which does not open the editor again; Enter saves what was typed.
    for (const leave of ["Escape", "Enter"] as const) {
      await page.keyboard.press("Escape");
      await edit.click();
      await expect(editor).toBeFocused();
      if (leave === "Enter") await editor.pressSequentially("entered ");
      await page.keyboard.press(leave);
      await expect(editor, `${leave} left the title's editor open`).toHaveCount(0);
      await expect(edit, `${leave} dropped the focus out of the header`).toBeFocused();
    }
    await expect
      .poll(async () => (await getIssue(seeded.key)).title, {
        message: "Enter did not save the title",
      })
      .toContain("entered");
  });
});

// Row (7): ending the edit of a title of two or three lines must not move the control under it
// between the mousedown and the mouseup, as `e2e/issue.e2e.ts:1016` at 750e2716 ("issue header
// delivers the click that ends a title edit to the control under the pointer @phone") reads. On the
// phone the press is a tap of the touch screen, a touch claim "Phone acceptance" in
// `packages/dispatch/AGENTS.md` tags `@phone` for. A tap's mouse events come after its touch
// events: the order `IssueTitleRow.tsx` holds the title's height by until the press is
// delivered, at 390 px.
// SLOW(>=2s): 10,227 ms on chromium and 4,970 ms on iphone (one worker, Job e2e-rows-rdf2g at
// 43949bc0): at each width, for a title of two lines and of three, three loads of the issue and
// a title built a word at a time, each word measured in the page: twelve loads on chromium and
// six on iphone.
test("the press that ends a title edit reaches the control under it @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const tap = test.info().project.name === "iphone";
    const widths = tap ? [IPHONE_13.width] : [DESKTOP.width, IPHONE_13.width];
    for (const width of widths) {
      await page.setViewportSize(viewportAt(width));
      for (const lines of [2, 3]) {
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectHeaderDrawn(page);
        const title = await titleOfLines(page, lines);
        await patchIssue(seeded.key, { title });
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectHeaderDrawn(page);
        const heading = issueHeader(page).getByRole("heading", { level: 1 });
        await expect(heading).toHaveText(title);
        await editTitleButton(page).click();
        const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
        await expect(editor).toBeFocused();
        // The editor draws the whole title, as many lines as it takes. Read softly, so a run
        // whose editor is one line still reads the press below.
        const drawnLines = await editor.evaluate((box) =>
          Math.round(
            (box.getBoundingClientRect().height - 2) /
              Number.parseFloat(getComputedStyle(box).lineHeight)
          )
        );
        expect
          .soft(drawnLines, `the editor draws the ${lines}-line title in another number of lines`)
          .toBe(lines);
        // A real press on the count under the title, straight out of the edit.
        await pressOutOfTheEdit(page, waitingCount(page), "the count", tap);
        await expect(
          page,
          `the press out of a ${lines}-line title's edit at ${width} px landed on nothing`
        ).toHaveURL(dashboardAddress(seeded.key));

        // The same press on the status, straight out of an edit of the same title, lands too,
        // and the status takes the focus.
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectHeaderDrawn(page);
        await editTitleButton(page).click();
        await expect(editor).toBeFocused();
        const status = listTrigger(issueHeader(page), "Status");
        await pressOutOfTheEdit(page, status, "the status", tap);
        await expect(
          status,
          `the press out of a ${lines}-line title's edit at ${width} px did not reach the status`
        ).toHaveAttribute("aria-expanded", "true");
        await page.keyboard.press("Escape");
        // The title is drawn whole at every width now, so no edit leaves it clamped and none
        // puts a clamp back: the design's 11.1 row 2 draws "the title, whole … It wraps, and is
        // never cut in the header", and 11.7 drops R13's three lines with it. What a press over
        // the edit has to reach is the control under it, which this row reads above.
      }
    }
  });
});

// The row "the title is clamped again after a key ends an edit whose words the reader dragged"
// stood here. It read a title of three lines drawn whole while a press that ended its edit was
// under way and clamped to two once that press was over. The design draws the title whole at
// every width (11.1 row 2, "The title, whole … It wraps, and is never cut in the header"), so
// the heading's height no longer turns on a press and there is no clamp to come back.

// Row (8): the header's keys and the palette's rows reach the header's controls: the header's
// steps of the rows of `e2e/keyboard-issue.e2e.ts` and `e2e/keyboard-palette.e2e.ts`.
// SLOW(>=2s): 3,910 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three loads, seven writes
// of the issue and its pin - two refused by a route and one held by one - read back through the
// API, title edits, Details, and the palette opened four times.
test("the header's keys and the palette reach their controls", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    await page.setViewportSize({ height: 900, width: 1280 });
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);
    const header = issueHeader(page);
    const priority = priorityTrigger(page, key);
    const status = listTrigger(header, "Status");
    const patched: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH") patched.push(new URL(request.url()).pathname);
    });

    // p and s reach their own control, and Escape gives the focus back to the page.
    await page.keyboard.press("p");
    await expect(priority, "p did not put the focus on the priority").toBeFocused();
    await page.keyboard.press("Escape");
    await expect.poll(() => onBody(page)).toBe(true);
    await page.keyboard.press("s");
    await expect(status, "s did not put the focus on the status").toBeFocused();
    await page.keyboard.press("Escape");
    await expect.poll(() => onBody(page)).toBe(true);
    expect(patched, "a key that focuses a control wrote the issue").toEqual([]);

    // A refused write: the digit and the picker are one write, so the refusal is said once, in
    // the header, with Retry, and the issue keeps its priority.
    const refused = `**/api/v1/issues/${key}`;
    await page.route(refused, async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.continue();
        return;
      }
      await route.fulfill({
        body: JSON.stringify({ code: "ISSUE_INPUT", error: "Dispatch refused the priority" }),
        contentType: "application/json",
        status: 400,
      });
    });
    await page.keyboard.press("2");
    const failure = header
      .getByRole("alert")
      .filter({ hasText: `Could not update the priority of ${key}.` });
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    // The picker's write is refused too, and only then is the alert counted: the one the digit
    // drew is on the screen before the picker's write has been sent.
    const pickerRefused = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === `/api/v1/issues/${key}` &&
        response.status() === 400
    );
    await pickFromList(priority, "P3");
    await pickerRefused;
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    await expect.poll(() => getIssue(key)).toMatchObject({ priority: 1 });
    await page.unroute(refused);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);

    // A digit sets the priority through the picker's write, and Shift+P pins through the
    // header's own control; both hold after a new load.
    const write = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" && new URL(request.url()).pathname === `/api/v1/issues/${key}`
    );
    await page.keyboard.press("2");
    expect((await write).postDataJSON()).toEqual({ priority: 2 });
    await expect(priority).toHaveText("P2");
    await expect.poll(() => getIssue(key)).toMatchObject({ priority: 2 });
    await focusThePage(page);
    const pinned = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        new URL(response.url()).pathname === `/api/v1/me/issues/${key}/state`
    );
    await page.keyboard.press("Shift+P");
    await expect(header.locator('[data-issue-action="pin"]')).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect((await pinned).ok()).toBe(true);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(priority).toHaveText("P2");
    await expect(header.locator('[data-issue-action="pin"]')).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expectOpeningLanded(page);
    await focusThePage(page);

    // e puts the caret in the title, where every key is text: "sp0" is typed there, and Escape
    // keeps the title.
    await page.keyboard.press("e");
    const editor = header.getByRole("textbox", { name: "Issue title" });
    await expect(editor, "e did not put the caret in the title").toBeFocused();
    await page.keyboard.type("sp0");
    await expect(editor).toHaveValue(/sp0/);
    await page.keyboard.press("Escape");
    await expect(header.getByRole("heading", { level: 1 })).toHaveText("The header's issue");
    await expect
      .poll(() => getIssue(key))
      .toMatchObject({ priority: 2, title: "The header's issue" });

    // Escape and Enter leave the focus on Edit title, and `e` there opens the editor again.
    const edit = editTitleButton(page);
    for (const leave of ["Escape", "Enter"] as const) {
      await expect(edit, `${leave} dropped the focus out of the header`).toBeFocused();
      await page.keyboard.press("e");
      await expect(
        editor,
        "e did not open the title's editor from the focused Edit title"
      ).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(editor, "Enter left the title's editor open").toHaveCount(0);
    }

    // A focus the page gives back to Edit title opens no editor: the search palette, opened by
    // `Control+K` while Edit title holds the focus, takes the focus itself, so Escape, closing
    // it, gives the focus back to Edit title, and a key typed then is no part of the title.
    // Details did this before and is gone (the design's 11.4, "The Details panel, closed by
    // default… Every field it held has a place above"). Not by a control the reader presses: a
    // press leaves the focus where it is, so nothing would give it back, and the row would pass
    // with a focus that opens the editor.
    await expect(edit, "Enter dropped the focus out of the header").toBeFocused();
    await page.keyboard.press("Control+k");
    const focusPalette = page.getByRole("dialog", { name: "Search" });
    await expect(focusPalette, "Control+k on Edit title opened no palette").toBeVisible();
    await expect
      .poll(() => focusPalette.evaluate((dialog) => dialog.contains(document.activeElement)), {
        message: "the palette took no focus as it opened",
      })
      .toBe(true);
    await page.keyboard.press("Escape");
    await expect(focusPalette, "Escape left the palette open").toHaveCount(0);
    // The palette hands the focus back in the frames after it closes, so the editor is looked
    // for once they are drawn.
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      return promise;
    });
    await expect(editor, "a focus given back to Edit title opened the title's editor").toHaveCount(
      0
    );
    await expect(edit, "the palette did not give the focus back to Edit title").toBeFocused();
    await page.keyboard.press("x");
    await focusThePage(page);
    expect(
      (await getIssue(key)).title,
      "a focus given back to Edit title opened the title's editor"
    ).toBe("The header's issue");

    // The palette offers Close issue and Set priority P2, and not Reopen issue.
    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    await expect(actions.getByRole("option", { name: "Close issue" })).toBeVisible();
    await expect(actions.getByRole("option", { name: "Set priority P2" })).toBeVisible();
    await expect(actions.getByRole("option", { name: "Reopen issue" })).toHaveCount(0);
    await page.keyboard.press("Escape");
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, "Escape did not close the palette").toHaveCount(0);

    // A status picked while its write is held in flight leaves the priority taking input, and
    // the palette offers Set priority with it, as the issue's line sends that write after the
    // status's. Escape closes the palette before the status's write is let go.
    const held = `**/api/v1/issues/${key}`;
    const release = Promise.withResolvers<void>();
    let holding = 0;
    await page.route(held, async (route) => {
      if (route.request().method() === "PATCH") {
        holding += 1;
        await release.promise;
      }
      await route.continue();
    });
    await pickFromList(status, "Todo");
    await expect.poll(() => holding, { message: "the status's write was not sent" }).toBe(1);
    await expect(priority, "the priority refuses input while the status is saved").toBeEnabled();
    await focusThePage(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(
      actions.getByRole("option", { name: "Set priority P2" }),
      "the palette hides Set priority while the priority takes input"
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    release.resolve();
    await expect.poll(() => getIssue(key).then((read) => read.status)).toBe("todo");
    await expect(header.getByRole("status"), "the status's write did not settle").toHaveCount(0);
    await page.unroute(held);
    // The close keeps Dispatch's parent-status rule only once the issue's children are done, so
    // the page asks nothing before it: this row reads the palette, not the rule's question.
    await closeOpenChildren(seeded);

    // The palette's Close issue closes the issue, which then offers Reopen issue and neither
    // Close issue nor a priority, as the header offers Reopen and refuses a priority; Reopen
    // gives the issue back to the backlog. The rows are taken when the palette opens, so it
    // opens once the page has taken in the close and has no write in flight.
    await focusThePage(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    await actions.getByRole("option", { name: "Close issue" }).click();
    await expect(palette, "Close issue did not close the palette").toHaveCount(0);
    await expect.poll(() => getIssue(key).then((read) => read.status)).toBe("done");
    await expect(priority, "the closed issue's priority takes input").toBeDisabled();
    await expect(header.getByRole("status"), "the close is still being saved").toHaveCount(0);
    await focusThePage(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    const reopen = actions.getByRole("option", { name: "Reopen issue" });
    await expect(reopen, "the closed issue's palette offers no Reopen issue").toBeVisible();
    await expect(actions.getByRole("option", { name: "Close issue" })).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Set priority P2" })).toHaveCount(0);
    await reopen.click();
    await expect(palette, "Reopen issue did not close the palette").toHaveCount(0);
    await expect.poll(() => getIssue(key).then((read) => read.status)).toBe("backlog");
  });
});

/** Opens the issue `key` in a short window, `width` px wide and 420 px tall, and, once its header
 *  is drawn, makes the page 2000 px tall, taller than the window, so that the page scrolls, and
 *  scrolls it to its top. */
async function openScrollingPage(page: Page, key: string, width: number): Promise<void> {
  await page.setViewportSize({ height: 420, width });
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expectHeaderDrawn(page);
  // The outline opens with the focus on the first question that waits on the reader and holds
  // that row on screen until the reader acts or the focus leaves it, so the page's
  // growth below would scroll back to it: the focus lands, then leaves the tree.
  await expectOpeningLanded(page);
  await focusThePage(page);
  await makeThePageScroll(page);
  await nextFrames(page);
}

// Row (9): the band, which holds the identity and the title, stays when the page scrolls. On
// the phone it reads what the 390 px viewport decides, a layout claim "Phone acceptance" in
// `packages/dispatch/AGENTS.md` tags `@phone` for: the title's 20 px type and its 362 px words
// with no clamp, and the whole header scrolling off the screen with the page, where the band
// stays from 761 px up.
// SLOW(>=2s): 3,328 ms on chromium and 1,642 ms on iphone (one worker, Job e2e-rows-rdf2g at
// 43949bc0): a load into a short window at each of four widths on chromium, each page scrolled
// 320 px and polled until the band reads its stuck state.
test("the band stays when the page scrolls, and on a phone the header goes @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const widths =
      test.info().project.name === "iphone"
        ? [IPHONE_13.width]
        : [DESKTOP.width, 761, 760, IPHONE_13.width];
    for (const width of widths) {
      const wide = width > 760;
      await openScrollingPage(page, seeded.key, width);

      // With the page at its top the band has no shadow, and the title is in its own type. The
      // band reads the page's scroll on the window's scroll event, which the browser fires after
      // `scrollTo` returns, so a page scrolled before reads stuck until that event: the band's
      // state at the top is waited for.
      await expect
        .poll(async () => (await stickyReading(page))?.condensed, {
          message: `the band is stuck with the page at its top at ${width} px`,
        })
        .toBe(false);
      // Read once the band has said it is at the top (the wait above), so this one reading is the
      // settled state; the `if` only refuses a page that draws no header at all.
      const top = await stickyReading(page);
      if (top === null) throw new Error(`the page draws no header at ${width} px`);
      expect(top.shadow, `the band draws a shadow at the top at ${width} px`).toBe("none");
      const type = [top.title.weight, top.title.size, top.title.line, top.title.spacing];
      // The design language's page title, 20 px on 28 px at every width (Part 3, 15.1;
      // `IssueTitleRow.tsx`), in place of R13's 22 px on the desktop: the header draws the
      // title at the page-title size (the design's 11.1 row 2).
      expect(type, `the title's type at ${width} px with the page at its top`).toEqual([
        "600",
        "20px",
        "28px",
        `${(20 * -0.012).toFixed(2)}px`,
      ]);
      // The title is whole at every width: 11.1 row 2 takes the clamp away ("It wraps, and is
      // never cut in the header"), so no width clamps it.
      expect(top.title.clamp, `the title is clamped at ${width} px`).toBe("none");
      if (width === IPHONE_13.width) {
        // The words run the page's width less its inset, 16 px each side below 768 px (Part 3's
        // spacing scale, `PAGE_INSET`), and less the 1 px rule the title's own box keeps on
        // each side for its editor: 390 - 32 - 2 = 356 px. `main` drew them 362 px wide, on its
        // own 14 px inset.
        expect(
          Math.abs(top.title.wordsWidth - 356),
          "the title's words are not 356 px wide"
        ).toBeLessThanOrEqual(1);
      }
      // Where the properties stand: from 761 px up the line is under the title, and at 760 px
      // and below the state line stands before it, with the pull request after it (the design's
      // 11.1, "Order": "the status, the priority and what waits before the title").
      if (wide) {
        expect(
          top.properties.top,
          `the properties line is not under the title at ${width} px`
        ).toBeGreaterThanOrEqual(top.block.bottom - 1);
      } else {
        expect(
          top.properties.top,
          `the state line is not before the title at ${width} px`
        ).toBeLessThanOrEqual(top.title.top + 1);
      }

      await scrollThePageTo(page, 320);
      await expect
        .poll(async () => (await stickyReading(page))?.scrolled ?? 0, {
          message: `the page did not scroll at ${width} px`,
        })
        .toBeGreaterThan(300);
      await expect
        .poll(async () => (await stickyReading(page))?.condensed, {
          message: `the band's stuck state is wrong once scrolled at ${width} px`,
        })
        .toBe(wide);
      // The two polls above waited for the scroll and the band's stuck state, so this one reading
      // is of the settled page; null only throws.
      const scrolled = await stickyReading(page);
      if (scrolled === null) throw new Error("the header left the page as it scrolled");
      expect(
        [scrolled.title.weight, scrolled.title.size, scrolled.title.line, scrolled.title.spacing],
        `the title's type changed as the page scrolled at ${width} px`
      ).toEqual(type);
      if (wide) {
        expect(Math.abs(scrolled.block.top), "the band left the top").toBeLessThanOrEqual(1);
        // Once the page has scrolled the band is slim: the key and the title stand on one line,
        // the title cut, and the tree's project and ancestors are left out of it (the design's
        // 11.1, the paragraph under the table; `IssueHeader.tsx`'s `condensed`). `main` stacked
        // the two rows and read 68 px here, its own 22 px crumb row over a 29 px title line.
        // So the band that stays is that one line inside the band's own room - `pt-2` above and
        // `pb-0.5` below - and it is shorter than the whole band the page's top draws, read
        // from the page rather than written as a second literal: the key's row stands on the
        // title's baseline, so it reaches a little under the title's own box.
        const room = 8 + 2;
        expect(
          scrolled.block.height,
          `the band that stays holds more than one line at ${width} px: ${Math.round(scrolled.block.height)} px under a band of ${Math.round(top.block.height)} px`
        ).toBeLessThan(top.block.height - 2);
        expect(
          scrolled.block.height,
          `the band that stays is shorter than the title's line and its room at ${width} px: ${Math.round(scrolled.block.height)} px over a ${Math.round(scrolled.title.height)} px title`
        ).toBeGreaterThanOrEqual(scrolled.title.height + room - 1);
        expect(scrolled.shadow, "the stuck band draws no shadow").not.toBe("none");
        expect(
          scrolled.properties.bottom,
          "the properties line stayed on screen with the band"
        ).toBeLessThanOrEqual(scrolled.block.bottom);
        expect(scrolled.published, "the page publishes another height than the band's").toBe(
          Math.round(scrolled.block.height)
        );
        await expect(identityBand(page)).toBeInViewport();
      } else {
        expect(scrolled.block.bottom, "the header stayed on a phone").toBeLessThanOrEqual(0);
        expect(scrolled.properties.bottom).toBeLessThanOrEqual(0);
      }
    }
  });
});

/** The words `control` draws, read as a reader reads them off the screen: each glyph it draws,
 *  left to right, with a space wherever the glyphs stand more than 2 px apart and none wherever
 *  they touch. Its text content says nothing of that: a space the layout collapses is still in
 *  it, and a gap the layout opens is not. The control is one line. */
function drawnWords(control: Locator): Promise<string> {
  return control.evaluate((element) => {
    const glyphs: { char: string; left: number; right: number }[] = [];
    const range = document.createRange();
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = node.textContent ?? "";
      for (let at = 0; at < text.length; at += 1) {
        range.setStart(node, at);
        range.setEnd(node, at + 1);
        const box = range.getBoundingClientRect();
        if (box.width > 0) glyphs.push({ char: text[at] ?? "", left: box.left, right: box.right });
      }
    }
    glyphs.sort((a, b) => a.left - b.left);
    let words = "";
    let right = Number.NaN;
    for (const glyph of glyphs) {
      if (words !== "" && glyph.left - right > 2 && !words.endsWith(" ") && glyph.char !== " ") {
        words += " ";
      }
      words += glyph.char;
      right = glyph.right;
    }
    return words.replace(/\s+/g, " ").trim();
  });
}

// The count of what waits reads "Waiting on you · N" (the design's 11.1 row 6), and a reader
// reads the words the screen draws, not the text the element holds: it once drew
// "Waiting on you ( 2 )", its flex gap opening around the number, while every row's
// `toHaveText` read the right words in the text content. On the phone it reads the same at
// 390 px.
//
// The labels' count was the row's other count, and it is gone from the header with the labels:
// the design's 11.7 rewrites R13 with "R13 holds the labels in the header's one properties line.
// Here they are in the sidebar", where the group ends on the capped group's own "+N" (11.2).
// SLOW(>=2s): 2,078 ms on chromium and 1,391 ms on iphone (one worker, Job e2e-rows-rdf2g at
// 43949bc0): a load of the issue with twenty labels at 1440 px and at 390 px, and at each the
// count read twice, once as text and once glyph by glyph off the screen.
test("the header draws the words of its count as a reader reads them @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const widths =
      test.info().project.name !== "iphone" ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width];
    for (const width of widths) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(waitingCount(page)).toHaveText(/^Waiting on you · \d+$/);
      const count = ((await waitingCount(page).textContent()) ?? "").replace(/\s+/g, " ").trim();
      expect
        .soft(
          await drawnWords(waitingCount(page)),
          `the count of what waits draws other words at ${width} px`
        )
        .toBe(count);
    }
  });
});

/** A reader whose login is as long as the measured root's assignee's: 16 characters. */
const LONG_LOGIN = "dana@example.dev";

// The header holds its limits with 20 labels and the measured title, which is a real root's
// own. On a copy of that root - a root of a project that gates its spec, 24 children with 3 done,
// assigned to a 16-character login - with 20 labels and the spec's approval request waiting on
// the reader, the header once took 4 lines and 127 px at 1440 px and 11 lines and 327 px at
// 390 px. Row (1)'s seed is a child with one chip and 3 children, so no row read this issue's
// shape. This row seeds that shape and reads the header's limits with no request waiting and
// with one; on the phone it reads 390 px.
// SLOW(>=2s): 3,938 ms on chromium and 2,597 ms on iphone (one worker, Job e2e-rows-rdf2g at
// 43949bc0): a root written with 24 children, a second context signed in as the long login, and
// four loads on chromium and two on iphone, the header's limits measured after each.
test("the header holds its limits on a large gated root @phone", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(
    browser,
    async () => {
      await createProject({ key: "LIKE", name: "Large root" });
      await setGatedSteps("LIKE", ["spec"]);
      const root = await createIssue({
        force: true,
        project: "LIKE",
        spec: "The plan.",
        title: MEASURED_TITLE,
      });
      for (let at = 0; at < 24; at += 1) {
        const child = await createIssue({
          force: true,
          parent: root.key,
          project: "LIKE",
          title: `Part ${at + 1} of the root`,
        });
        if (at < 3) await patchIssue(child.key, { status: "done" });
      }
      return root;
    },
    async (_alice, root) => {
      const context = await asUser(browser, LONG_LOGIN);
      try {
        await withIssuePage(context, LONG_LOGIN);
        const page = await context.newPage();
        await patchIssue(root.key, {
          assignee: LONG_LOGIN,
          labels: [...TWENTY_LABELS],
          priority: 1,
          status: "in_progress",
        });
        const widths =
          test.info().project.name !== "iphone"
            ? [DESKTOP.width, IPHONE_13.width]
            : [IPHONE_13.width];
        for (const waiting of [false, true]) {
          if (waiting) {
            await requestApproval(root.primary_artifact_id ?? "", { summary: "Read it." });
          }
          for (const width of widths) {
            await page.setViewportSize(viewportAt(width));
            await gotoIssue(page, `/issues/${root.key}/conversation`);
            await expectHeaderDrawn(page);
            // The gate's steps and what is done under the issue stand in the sidebar now (the
            // design's 11.2, Review and "All under it"); the header keeps the tree, the title
            // and its one line of state (11.1).
            await openDetails(page);
            await expect(
              marginSection(page, "Review").getByTestId("issue-approval-steps")
            ).toBeVisible();
            await expect(
              issueSidebar(page).locator("[data-sidebar-under-it]"),
              "the sidebar draws nothing for what is done under the issue"
            ).toBeVisible();
            if (waiting) await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
            await expectHeaderWithinItsLimit(page, width, waiting, TYPEFACE);
          }
        }
      } finally {
        await context.close();
      }
    }
  );
});

// R3 at 1440 px on a project that gates two steps, where the header draws one approval entry for
// each step (R6): at most 4 lines and 130 px, with no request waiting and with one on every gated
// document, so each entry carries Approve and Request changes (decision 213). The root has the
// large root's shape above - the measured title, 20 labels, 24 children with 3 done and the
// 16-character login as its assignee - so the properties line is as long as R3's cases.
// SLOW(>=2s): 3,199 to 3,779 ms in three one-worker runs (Job e2e-rows-klnz7 at 4788afaa), when the
// row also wrote a root whose project gated three steps, and 8.1 s on one worker in a pod with the
// one root: a root written with 24 children and its gated documents, a second context signed in
// as the long login, and two loads, the header's limit measured after each.
test("the header holds its 1440 px limit on a root whose project gates two steps", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const projects = [{ key: "TWO", steps: ["criteria", "spec"] }] as const;
  await phase(
    browser,
    async () => {
      const roots: { key: string; documents: string[]; steps: readonly string[] }[] = [];
      for (const { key, steps } of projects) {
        await createProject({ key, name: `Gates ${steps.length} steps` });
        await setGatedSteps(key, [...steps]);
        const root = await createIssue({
          force: true,
          project: key,
          spec: "The plan.",
          title: MEASURED_TITLE,
        });
        // The spec is the root's own document; the criteria step gets the Verification document it
        // gates.
        const documents = [root.primary_artifact_id ?? ""];
        for (const step of steps) {
          if (step === "spec") continue;
          const made = await createIssueArtifact(root.key, {
            content: "# verification.md\n",
            name: "verification.md",
          });
          documents.push(made.artifact.id);
        }
        for (let at = 0; at < 24; at += 1) {
          const child = await createIssue({
            force: true,
            parent: root.key,
            project: key,
            title: `Part ${at + 1} of the root`,
          });
          if (at < 3) await patchIssue(child.key, { status: "done" });
        }
        roots.push({ documents, key: root.key, steps });
      }
      return roots;
    },
    async (_alice, roots) => {
      const context = await asUser(browser, LONG_LOGIN);
      try {
        await withIssuePage(context, LONG_LOGIN);
        const page = await context.newPage();
        await page.setViewportSize(viewportAt(DESKTOP.width));
        for (const root of roots) {
          await patchIssue(root.key, {
            assignee: LONG_LOGIN,
            labels: [...TWENTY_LABELS],
            priority: 1,
            status: "in_progress",
          });
          for (const waiting of [false, true]) {
            if (waiting) {
              for (const document of root.documents) {
                await requestApproval(document, { summary: "Read it." });
              }
            }
            await gotoIssue(page, `/issues/${root.key}/conversation`);
            await expectHeaderDrawn(page);
            for (const step of root.steps) {
              await expect(
                approvalEntry(page, step),
                `the header draws no entry for the ${step} step of ${root.key}`
              ).toBeVisible();
            }
            if (waiting) {
              await expect(waitingCount(page)).toHaveText(
                `Waiting on you · ${root.documents.length}`
              );
            }
            await expectHeaderWithinItsLimit(
              page,
              DESKTOP.width,
              waiting,
              TYPEFACE,
              root.steps.length
            );
          }
        }
      } finally {
        await context.close();
      }
    }
  );
});

/** Waits for the frames in which the header's labels read the line again after its width
 *  changed: the observer's notification, the frame it waits for, and the commits after it. */
function framesDrawn(page: Page, frames: number): Promise<void> {
  return page.evaluate((frames) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const next = (left: number) =>
      left === 0 ? resolve() : requestAnimationFrame(() => next(left - 1));
    next(frames);
    return promise;
  }, frames);
}

/** Measures the real font's label text widths without changing the page's layout. */
async function labelTextWidths(page: Page): Promise<number[]> {
  return issueSidebar(page)
    .getByTestId("issue-labels")
    .evaluate((host) => {
      const canvas = document.createElement("canvas");
      const context = canvas.getContext("2d");
      if (context === null) throw new Error("the browser supplied no text measurement context");
      return [...host.querySelectorAll('[data-layout-group="labels"] > span')].map((label) => {
        context.font = getComputedStyle(label).font;
        return context.measureText(label.textContent ?? "").width;
      });
    });
}

async function expectEveryLabelReachable(page: Page): Promise<void> {
  const host = issueSidebar(page).getByTestId("issue-labels");
  const group = host.locator('[data-layout-group="labels"]');
  const more = group.locator("[data-layout-more]");
  await more.click();
  for (const label of TWENTY_LABELS) {
    await expect(group.getByText(label, { exact: true })).toBeVisible();
  }
  expect(await labelsAgainstTheCount(page)).toEqual({
    cut: [],
    left: 0,
    whole: TWENTY_LABELS.length,
  });
  await more.click();
  await expect(more).toHaveAttribute("aria-expanded", "false");
}

test("the sidebar labels' count names every remaining label at every viewport width", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    for (const start of [DESKTOP.width, 1024]) {
      await page.setViewportSize(viewportAt(start));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      const read = await labelsReading(page);
      const hosts: Record<string, number>[] = [];
      const wrong: string[] = [];
      for (let by = 0; by <= 260; by += 1) {
        const width = start - by;
        await page.setViewportSize(viewportAt(width));
        await openDetails(page);
        await framesDrawn(page, 4);
        const measured = await issueSidebar(page)
          .getByTestId("issue-labels")
          .evaluate((host, read) => {
            const box = host.getBoundingClientRect();
            const group = host.querySelector('[data-layout-group="labels"]');
            return {
              drawn:
                box.width > 0 &&
                box.height > 0 &&
                group !== null &&
                group.closest('[data-testid="issue-labels"]') === host,
              host: {
                bottom: box.bottom,
                height: box.height,
                left: box.left,
                right: box.right,
                top: box.top,
                viewport: window.innerWidth,
                width: box.width,
              },
              reading: read(host),
            };
          }, read);
        expect(measured.drawn, `at ${width} px the label group is not drawn in its host`).toBe(
          true
        );
        hosts.push(measured.host);
        const { cut, left, whole } = measured.reading;
        const cap = width < 768 ? 3 : 10;
        if (whole !== cap || whole + left !== TWENTY_LABELS.length || cut.length > 0) {
          wrong.push(
            `${width} px viewport, ${JSON.stringify(measured.host)} host: ${whole} whole, ${left} remaining, ${cut.join("; ")}`
          );
        }
      }
      await testInfo.attach(`label-hosts-${start}`, {
        body: JSON.stringify(hosts),
        contentType: "application/json",
      });
      expect
        .soft(wrong, `the capped labels do not account for every label from ${start} px`)
        .toEqual([]);
      await expectEveryLabelReachable(page);
    }
  });
});

test("the sidebar labels' count names every label without clipping after the typeface loads", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const address = await typefaceAddress(page);
    const held = await asUser(browser, "alice");
    const file = Promise.withResolvers<void>();
    try {
      await withIssuePage(held, "alice");
      await held.route(address, async (route) => {
        await file.promise;
        await route.fallback();
      });
      const swapping = await held.newPage();
      await swapping.setViewportSize(DESKTOP);
      await gotoIssue(swapping, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(swapping);
      await openDetails(swapping);
      const host = issueSidebar(swapping).getByTestId("issue-labels");
      await expect(host.locator("[data-layout-more]")).toBeVisible();
      await expect
        .poll(() => typefaceStatuses(swapping), {
          message: `the ${TYPEFACE} face is not waiting for its file`,
        })
        .toEqual(["loading"]);
      await framesDrawn(swapping, 4);
      const fallbackHost = await host.boundingBox();
      const fallbackWidths = await labelTextWidths(swapping);
      const inTheFallback = await labelsAgainstTheCount(swapping);
      expect(inTheFallback.whole, "the fallback draws the capped labels").toBe(10);
      expect(inTheFallback.cut, "a fallback label is partly clipped").toEqual([]);
      expect(inTheFallback.whole + inTheFallback.left).toBe(TWENTY_LABELS.length);
      await expectEveryLabelReachable(swapping);
      file.resolve();
      await expect
        .poll(() => typefaceStatuses(swapping), {
          message: `the ${TYPEFACE} face did not load once its file was let go`,
        })
        .toEqual(["loaded"]);
      await framesDrawn(swapping, 4);
      expect(
        await labelTextWidths(swapping),
        "the loaded face changed no label text width"
      ).not.toEqual(fallbackWidths);
      const inTheFace = await labelsAgainstTheCount(swapping);
      expect(inTheFace.whole).toBe(10);
      expect(inTheFace.cut, `a label is partly clipped once ${TYPEFACE} has loaded`).toEqual([]);
      expect(inTheFace.whole + inTheFace.left).toBe(TWENTY_LABELS.length);
      // The count follows the cap, not the removed one-line fit algorithm.
      expect(inTheFace.left).toBe(inTheFallback.left);
      await testInfo.attach("label-hosts-font", {
        body: JSON.stringify({ fallback: fallbackHost, loaded: await host.boundingBox() }),
        contentType: "application/json",
      });
      await expectEveryLabelReachable(swapping);
    } finally {
      file.resolve();
      await held.close();
    }
  });
});

// A focus alone opens no title editor, so a key typed after the page or the browser gives Edit
// title the focus back is no part of the title. Row (8) reads that through Details, whose drawer
// gives the focus back again in the frames after it closes: with the heading's old `onFocus` put
// back, the editor that focus opened was closed again by that second focus, and row (8) passed.
// Here the page gives Edit title its focus back once, as a return to the window does, and nothing
// focuses it again.
// SLOW(>=2s): 1,477 to 1,896 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// e2e-rows-9whgn at 4d06932a: one load, an edit opened by e and ended by Enter, the focus taken and
// given back with two frames waited, a key typed, and the title read back from the server.
test("a focus given back to Edit title opens no editor", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);
    const header = issueHeader(page);
    const edit = editTitleButton(page);
    const editor = header.getByRole("textbox", { name: "Issue title" });
    const title = (await getIssue(seeded.key)).title;
    // Enter ends an edit with the focus on Edit title; the page then loses the focus and gives it
    // back to that button.
    await page.keyboard.press("e");
    await expect(editor, "e did not put the caret in the title").toBeFocused();
    await page.keyboard.press("Enter");
    await expect(edit, "Enter dropped the focus out of the header").toBeFocused();
    await edit.evaluate((element) => {
      (element as HTMLElement).blur();
      (element as HTMLElement).focus();
    });
    await framesDrawn(page, 2);
    await expect(editor, "a focus given back to Edit title opened the title's editor").toHaveCount(
      0
    );
    await page.keyboard.press("x");
    await focusThePage(page);
    expect(
      (await getIssue(seeded.key)).title,
      "a key typed after a focus given back to Edit title changed the title"
    ).toBe(title);
  });
});

// On the new page a keyboard pick of the status keeps the focus on the status (WCAG 2.4.3). The
// select was disabled while its own write saved, and the browser moves the focus off a disabled
// control, so after `s` and one arrow key the focus was on the page's body: a second arrow key
// did nothing, Tab started from the top, and an Escape pressed before the select was disabled
// was not taken. Each focus is read once, after the pick is drawn, because a retrying read
// passes in the frame before the pick disables the select. The status's writes are held open
// with a route, so the save stays in flight while the row reads it.
// SLOW(>=2s): 2,085 ms in one of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319 (1,573 and
// 1,748 ms in the others): one load, the status's writes held open by a route, and keyboard picks
// each followed by two frames and a read of the focus.
test("a keyboard pick of the status keeps the focus on the status while it saves", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);
    const status = listTrigger(issueHeader(page), "Status");
    await expect(status).toHaveAccessibleName("Status In progress");
    const statusFocused = () => status.evaluate((trigger) => trigger === document.activeElement);

    const held: (() => void)[] = [];
    const writes: unknown[] = [];
    await page.route(`**/api/v1/issues/${key}`, async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.continue();
        return;
      }
      writes.push(route.request().postDataJSON());
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push(resolve);
      await promise;
      await route.continue();
    });

    await page.keyboard.press("s");
    await expect(status, "s did not put the focus on the status").toBeFocused();
    // The shared list opens on ArrowDown with the status it shows active; the arrow after it
    // moves on to the next status and Enter takes it (`MultiSelect`), which closes the list and
    // gives the focus back to the trigger the list came from.
    await page.keyboard.press("ArrowDown");
    await expect(listOf(status), "ArrowDown opened no list").toBeVisible();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect(status).toHaveAccessibleName("Status Testing");
    await framesDrawn(page, 2);
    expect(
      await statusFocused(),
      "a keyboard pick of the status moved the focus off the status"
    ).toBe(true);

    // A second pick while the first saves picks again, and the focus stays.
    await page.keyboard.press("ArrowDown");
    await expect(listOf(status), "ArrowDown opened no list while the status saved").toBeVisible();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect(
      status,
      "a second keyboard pick while the status saved picked nothing"
    ).toHaveAccessibleName("Status Needs review");
    await framesDrawn(page, 2);
    expect(
      await statusFocused(),
      "a second keyboard pick of the status moved the focus off the status"
    ).toBe(true);

    // Escape, while the save is still in flight, gives the focus back to the page.
    await page.keyboard.press("Escape");
    await expect
      .poll(() => onBody(page), { message: "Escape did not leave the status while it saved" })
      .toBe(true);

    // Once the writes are let through, the issue holds the last status picked.
    await expect.poll(() => held.length).toBeGreaterThan(0);
    for (;;) {
      const release = held.shift();
      if (release === undefined) break;
      release();
      await framesDrawn(page, 2);
    }
    await page.unroute(`**/api/v1/issues/${key}`);
    await expect
      .poll(async () => (await getIssue(key)).status, {
        message: "the status picked last is not the issue's status",
      })
      .toBe("needs_review");
    expect(writes.length, "no status was written").toBeGreaterThan(0);
  });
});

/** A Tab's walk through one part of the page, read where the page stands now (`tabWalk`). */
interface TabWalk {
  /** Each control of the part that a Tab reaches - drawn, not disabled, a `tabIndex` of 0 or
   *  more - in document order: its name, its computed `scroll-margin-top` and its top on the
   *  screen. */
  readonly controls: readonly {
    readonly margin: string;
    readonly name: string;
    readonly top: number;
  }[];
  /** Which of them holds the focus, or -1 where none does. */
  readonly focused: number;
  /** How far the page has scrolled. */
  readonly scrolled: number;
}

/** `TabWalk` of `part`. With `focusNext`, it first focuses the control a Tab reaches next after
 *  the part's last one, in document order, without scrolling the page (`preventScroll`): where a
 *  focus that comes back into the part from below starts. It throws where the part holds no
 *  control, or where no control follows its last one. */
function tabWalk(part: Locator, focusNext = false): Promise<TabWalk> {
  return part.evaluate((scope, focusNext) => {
    const reached = [...document.querySelectorAll<HTMLElement>("*")].filter(
      (element) =>
        element.tabIndex >= 0 && !element.matches(":disabled") && element.checkVisibility()
    );
    const inside = reached.filter((element) => scope.contains(element));
    const name = (element: Element) => {
      const words = element.getAttribute("aria-label") ?? (element.textContent ?? "").trim();
      return `${element.tagName.toLowerCase()} "${words}"`;
    };
    if (focusNext) {
      const last = inside.at(-1);
      if (last === undefined) throw new Error(`${scope.tagName} holds no control`);
      const after = reached[reached.indexOf(last) + 1];
      if (after === undefined) {
        throw new Error(`no control follows the last one of ${scope.tagName}`);
      }
      after.focus({ preventScroll: true });
      if (document.activeElement !== after) throw new Error(`${name(after)} took no focus`);
    }
    return {
      controls: inside.map((element) => ({
        margin: getComputedStyle(element).scrollMarginTop,
        name: name(element),
        top: element.getBoundingClientRect().top,
      })),
      focused: inside.indexOf(document.activeElement as HTMLElement),
      scrolled: window.scrollY,
    };
  }, focusNext);
}

// A focus that enters the header from below moves no page. The page keeps the band at its top
// clear of what a focus brings into view (`scroll-padding-top` in `web/src/styles.css`), so
// without a top scroll margin of minus that band a focus on a header control lying in it scrolls
// the page up, and a control of what stays does not move with it. At 1440 px the identity block
// is stuck: Shift+Tab from the properties line under it walks back through every control of the
// block to its first and the page does not move, each control of the block takes minus the
// padding, and each control of the properties line takes none, so a focus there under the block
// still scrolls it out from under it. At 390 px the whole header scrolls away and the padding is
// the view row's height: Shift+Tab from below onto the header's last control, while that control
// lies 10 px below the top of the window, does not move the page, and each control of the header
// takes minus the padding. On the phone it reads 390 px.
// SLOW(>=2s): 3,657 ms on chromium and 2,183 ms on iphone with four workers (CI run
// 44646643988), 1,959 ms on chromium on one worker (Job e2e-rows-rdf2g at 43949bc0): a load into
// a short window at each width, and at 1440 px a Shift+Tab back through each control of the
// band, each followed by two frames and a walk of every element of the page.
test("a focus that enters the header from below moves no page @phone", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const widths =
      test.info().project.name === "iphone" ? [IPHONE_13.width] : [DESKTOP.width, IPHONE_13.width];
    for (const width of widths) {
      await openScrollingPage(page, seeded.key, width);

      if (width > 760) {
        await page.evaluate(() => window.scrollTo(0, 320));
        await expect
          .poll(async () => (await stickyReading(page))?.condensed, {
            message: `the band is not stuck once scrolled at ${width} px`,
          })
          .toBe(true);
        const padding = await page.evaluate(
          () => getComputedStyle(document.documentElement).scrollPaddingTop
        );
        const from = await tabWalk(identityBand(page), true);
        for (let at = from.controls.length - 1; at >= 0; at -= 1) {
          const name = from.controls[at]?.name;
          await page.keyboard.press("Shift+Tab");
          await framesDrawn(page, 2);
          const walk = await tabWalk(identityBand(page));
          expect(walk.focused, `Shift+Tab did not reach the band's ${name} at ${width} px`).toBe(
            at
          );
          expect(
            walk.scrolled,
            `Shift+Tab onto the band's ${name} moved the page at ${width} px`
          ).toBe(from.scrolled);
        }
        expect(
          from.controls.map(({ margin, name }) => `${name}: ${margin}`),
          `a control of the band takes no top scroll margin of minus the padding at ${width} px`
        ).toEqual(from.controls.map(({ name }) => `${name}: -${padding}`));
        const properties = (await tabWalk(propertiesLine(page))).controls;
        expect(
          properties.length,
          `the properties line holds no control at ${width} px`
        ).toBeGreaterThan(0);
        expect(
          properties.map(({ margin, name }) => `${name}: ${margin}`),
          `a control of the properties line takes a top scroll margin at ${width} px`
        ).toEqual(properties.map(({ name }) => `${name}: 0px`));
      } else {
        const top = await tabWalk(issueHeader(page));
        const last = top.controls.at(-1);
        if (last === undefined) throw new Error(`the header holds no control at ${width} px`);
        const to = Math.round(top.scrolled + last.top - 10);
        await page.evaluate((to) => window.scrollTo(0, to), to);
        await expect
          .poll(() => page.evaluate(() => window.scrollY), {
            message: `the page did not scroll the header's ${last.name} to the top at ${width} px`,
          })
          .toBeCloseTo(to, 0);
        const padding = await page.evaluate(
          () => getComputedStyle(document.documentElement).scrollPaddingTop
        );
        expect(
          Number.parseFloat(padding),
          `the padding at ${width} px does not reach the header's ${last.name} 10 px below the top`
        ).toBeGreaterThan(10);
        const from = await tabWalk(issueHeader(page), true);
        await page.keyboard.press("Shift+Tab");
        await framesDrawn(page, 2);
        const walk = await tabWalk(issueHeader(page));
        expect(
          walk.focused,
          `Shift+Tab did not reach the header's ${last.name} at ${width} px`
        ).toBe(from.controls.length - 1);
        expect(
          walk.scrolled,
          `Shift+Tab onto the header's ${last.name} moved the page at ${width} px`
        ).toBe(from.scrolled);
        expect(
          from.controls.map(({ margin, name }) => `${name}: ${margin}`),
          `a control of the header takes no top scroll margin of minus the padding at ${width} px`
        ).toEqual(from.controls.map(({ name }) => `${name}: -${padding}`));
      }
    }
  });
});

// The header's ⋯ menu gives the focus back to its own control, 'Issue actions', on Escape and
// after each action, as the ARIA menu-button pattern does (WCAG 2.4.3). The menu hid the focused
// action as it closed, and nothing gave the focus back, so the browser left it on the page's
// body: the next Tab started again from the top of the page. Each focus is read once, after the
// menu has closed and two frames are drawn, so a focus that only passes through the control is
// not taken for one that stays there. It reads 1440 px and 390 px, where the menu is drawn as a
// panel of its own.
// SLOW(>=2s): 2,831 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a load at 1440 px and at
// 390 px, the menu opened from the keyboard seven times, a pin and an unpin at each width waited
// on until Dispatch answers them, and two frames drawn before each read of the focus.
test("the header's menu gives the focus back to its control on Escape and after an action", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const header = issueHeader(page);
    const trigger = header.getByRole("button", {
      exact: true,
      name: CONTROL_LABELS.issue_actions,
    });
    const triggerFocused = () => trigger.evaluate((control) => control === document.activeElement);
    // Opens the menu from the keyboard and puts the focus on its action `at`, counted from 1.
    const onAction = async (at: number) => {
      await trigger.focus();
      await page.keyboard.press("Enter");
      await expect(trigger).toHaveAttribute("aria-expanded", "true");
      for (let step = 0; step < at; step += 1) await page.keyboard.press("Tab");
      // The menu was read open above, and each Tab moves the focus before its press resolves;
      // null only throws.
      const focused = await page.evaluate(
        () => (document.activeElement as HTMLElement | null)?.dataset.issueAction ?? null
      );
      if (focused === null) throw new Error(`Tab did not reach the menu's action ${at}`);
      return focused;
    };
    for (const width of [DESKTOP.width, IPHONE_13.width]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
      await focusThePage(page);

      await onAction(1);
      await page.keyboard.press("Escape");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
      await framesDrawn(page, 2);
      expect(
        await triggerFocused(),
        `Escape out of the menu left the focus off its control at ${width} px`
      ).toBe(true);

      // The menu's own actions now: Set the parent, then Agents following (the design's 11.1
      // row 9 and 11.3 - Pin and "Close issue" are controls of their own at the right of the
      // tree, and the menu holds what a reader needs rarely). The parent's action opens the
      // sidebar's Parent row at its editor, and the editor takes the focus, as every editor one
      // press from its own field does (11.3); Escape closes it and gives the focus back to the
      // row's own control, which is the sidebar's rule (`IssueSidebarGroups.tsx`).
      const parentAction = await onAction(1);
      expect(parentAction, `the menu's first action is not the parent at ${width} px`).toBe(
        "parent"
      );
      await page.keyboard.press("Enter");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
      await framesDrawn(page, 2);
      const parentEditor = detailsRow(page, PROPERTY_LABELS.parent).getByRole("textbox");
      await expect(
        parentEditor,
        `the menu's parent action by Enter opened no editor in the sidebar at ${width} px`
      ).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(
        parentEditor,
        `Escape left the sidebar's parent editor open at ${width} px`
      ).toHaveCount(0);

      // The pin, a control of the tree's row, keeps the focus across its write.
      for (const words of ["pin", "unpin"]) {
        const pin = header.locator('[data-issue-action="pin"]');
        await pin.focus();
        const written = page.waitForResponse(
          (response) =>
            response.request().method() !== "GET" &&
            new URL(response.url()).pathname.includes(seeded.key)
        );
        await page.keyboard.press("Enter");
        await written;
        await framesDrawn(page, 2);
        await expect(
          pin,
          `the ${words} by Enter left the focus off the tree's own control at ${width} px`
        ).toBeFocused();
      }
    }

    // Close issue, last, since it closes the issue. Its children are closed first, so the close
    // keeps Dispatch's parent-status rule and the page asks nothing before it.
    await closeOpenChildren(seeded);
    const close = header.locator('[data-issue-action="close"]');
    await close.focus();
    await page.keyboard.press("Enter");
    // The closed line and its Reopen stand in one box (`IssueHeader.tsx`, the design's 11.1
    // row 8), so the words are read inside it rather than as an element of their own.
    await expect(header.getByText(STATE_LINES.closed)).toBeVisible();
    await framesDrawn(page, 2);
    expect(
      await header.evaluate((box) => box.contains(document.activeElement)),
      "Close issue by Enter left the focus outside the header"
    ).toBe(true);
  });
});

/** Waits for the focused element to be in a reader's sight against the header's actions menu, the
 *  element whose id is `menuId`: the focus off the page's body and outside the menu, the menu's
 *  box apart from the focused element's, and the focused element itself drawn at its centre. A
 *  hidden menu covers nothing. `message` names the press that moved the focus there. */
async function expectFocusInSight(page: Page, menuId: string, message: string): Promise<void> {
  /** What keeps the focused element from sight: nothing, or each check above that fails. */
  const keptFromSight = async (): Promise<string[]> => {
    // Each read is inside the poll below, which reads again until this answers nothing, so one
    // instant's answer is safe here.
    const read = await page.evaluate((id) => {
      const menu = document.getElementById(id);
      if (menu === null) throw new Error(`no element carries the actions menu's id ${id}`);
      const focused = document.activeElement;
      if (focused === null || focused === document.body) return null;
      const boxOf = (element: Element) => {
        const { height, width, x, y } = element.getBoundingClientRect();
        return { height, width, x, y };
      };
      const box = boxOf(focused);
      const drawn = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      const onTop = drawn !== null && focused.contains(drawn);
      const name = focused.getAttribute("aria-label") ?? focused.textContent ?? "";
      return {
        box,
        drawn: onTop ? "" : (drawn?.outerHTML.slice(0, 120) ?? "nothing"),
        inMenu: menu.contains(focused),
        menu: menu.checkVisibility() ? boxOf(menu) : null,
        onTop,
        what: `${focused.tagName.toLowerCase()} "${name.trim()}"`,
      };
    }, menuId);
    if (read === null) return ["the focus is on the page's body"];
    const unseen: string[] = [];
    if (read.inMenu) unseen.push(`the focus is on ${read.what}, inside the menu`);
    if (read.menu !== null && !boxesApart(read.box, read.menu)) {
      unseen.push(
        `the menu at ${JSON.stringify(read.menu)} covers ${read.what} at ${JSON.stringify(read.box)}`
      );
    }
    if (!read.onTop) unseen.push(`${read.drawn} is drawn at the centre of ${read.what}`);
    return unseen;
  };
  await expect.poll(keptFromSight, { message }).toEqual([]);
}

// The header's ⋯ menu closes once Tab takes the focus on out of it, as the ARIA menu-button
// pattern closes a menu the focus leaves. At 390 px the open menu is a panel across the screen
// over the title and the properties line, and it stayed open as Tab took the focus on past its
// last action, so the focus went on to controls under it that the reader could not see (WCAG
// 2.4.11). The row opens the menu by Enter from its control, Tabs once per action and once
// more, and reads the menu closed. It then Tabs on to Edit title and then the Status,
// the two the open menu covers at 390 px, and reads the focus in sight at every control it stops
// on. It sets 390 px for every project before it reads anything, so the phone project would only
// repeat it.
// SLOW(>=2s): 1,333 to 1,941 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// e2e-rows-9whgn at 4d06932a: one load at 390 px, the menu opened by Enter, a Tab to each of its
// actions with the menu's state read at each, and one Tab more with the focus read in sight.
test("the header's menu closes once Tab takes the focus out of it, leaving the focus in sight", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.setViewportSize(IPHONE_13);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const trigger = header.getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions });
    await trigger.focus();
    await page.keyboard.press("Enter");
    await expect(trigger).toHaveAttribute("aria-expanded", "true");
    // The control names its menu from its first render, so a missing name only throws.
    const menuId = await trigger.getAttribute("aria-controls");
    if (menuId === null) throw new Error("the actions control names no menu");
    const actions = page.locator(`[id="${menuId}"] button:enabled`);
    // The control read expanded above, and the open menu draws its actions with it.
    const reachable = await actions.count();
    expect(reachable, "the open menu holds no action a Tab reaches at 390 px").toBeGreaterThan(0);
    for (let at = 0; at < reachable; at += 1) {
      await page.keyboard.press("Tab");
      await expect(actions.nth(at), `Tab ${at + 1} did not reach the menu's action`).toBeFocused();
      await expect(trigger, `Tab ${at + 1} closed the menu inside it`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
    }
    // One Tab more takes the focus out of the menu, to the header's next control.
    await page.keyboard.press("Tab");
    await expect(
      trigger,
      "the menu stayed open once Tab took the focus out of it at 390 px"
    ).toHaveAttribute("aria-expanded", "false");
    await expectFocusInSight(page, menuId, "the first Tab out of the menu left the focus unseen");
    // On from there to the Status and then Edit title, each found by its role and name: at
    // 760 px and below the state line stands before the title (the design's 11.1, "Order": "the
    // status, the priority and what waits before the title"), so the Tab order is theirs.
    for (const [what, target] of [
      ["the Status pick", listTrigger(header, "Status")],
      ["Edit title", editTitleButton(page)],
    ] as const) {
      // The first Tab out of the menu may already stand on the first of these: at 760 px and
      // below the state line comes right after the tree the menu's control stands in, so where
      // the focus is read before a press is pressed.
      let reached = await target.evaluate((element) => element === document.activeElement);
      for (let press = 1; press <= 6 && !reached; press += 1) {
        await page.keyboard.press("Tab");
        await expectFocusInSight(page, menuId, `Tab ${press} toward ${what} left the focus unseen`);
        // Each Tab moves the focus before its press resolves, so one read says where it went.
        reached = await target.evaluate((element) => element === document.activeElement);
      }
      expect(reached, `six Tabs did not take the focus on to ${what} at 390 px`).toBe(true);
    }
  });
});

/** What `focusNow` reads with the focus on the header's "Issue actions", the first place the
 *  header's keeper puts a focus whose control has gone. */
const ON_ISSUE_ACTIONS = {
  inHeader: true,
  inReview: false,
  inSidebar: false,
  onBody: false,
  what: `button ${CONTROL_LABELS.issue_actions}`,
} as const;

// A write that takes the control holding the focus off the page leaves no focus behind it: the
// parent link goes once the parent is cleared, and the focus would fall to the page's body, from
// which the next Tab starts again at the top of the page. The header's keeper places that focus
// by the header's own fallbacks, the first of which is "Issue actions" (decision 237). The focus
// is read once the write has landed and the link is gone, so a focus that only passes through a
// control is not taken for one that stays there. Details, which these rows opened to take the
// focus and hand it back, is gone (the design's 11.4), so the focus is read where the reader
// left it.
//
// The labels' count was the other control a write took off the header, and the row that read it
// is gone with it: the design's 11.7 rewrites R13's properties line - "R13 holds the labels in
// the header's one properties line. Here they are in the sidebar" - so the header draws no count
// of the labels for a write to remove, and the parent link is the control this claim is made on.
//
// The palette's own row below opens it from the same link.
// SLOW(>=2s): 1,644 to 2,040 ms in nine one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319,
// e2e-rows-9whgn at 4d06932a and e2e-rows-tnxt6 at 214ed1ee: one load, the search palette opened
// by Control+K from the parent link and its focus polled, the parent cleared and waited on until
// the link goes, and the palette closed by Escape before the focus is read.
// The Details panel this row opened by Shift+M is gone (the design's 11.4, "The Details panel,
// closed by default… Every field it held has a place above"), so the focus is read where the
// reader left it: on the parent link, and in the palette over it.
test("the palette closed after a write removed the parent link leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    // "KEY Title", whole, is the link's name (Verification v60, row 33).
    const parent = issueHeader(page).getByRole("link", {
      name: new RegExp(`^${seeded.parentKey}\\b`),
    });
    await parent.focus();
    await expect(parent, "the header's parent link took no focus").toBeFocused();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, "Control+k did not open the palette").toBeVisible();
    await expect
      .poll(() => palette.evaluate((dialog) => dialog.contains(document.activeElement)), {
        message: "the palette took no focus as it opened",
      })
      .toBe(true);
    await patchIssue(seeded.key, { parent: null });
    await expect(parent, "a cleared parent still draws the parent link").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    // With its parent link gone, the dialog cannot restore focus. The header's keeper waits
    // one task after the palette closes before handing focus to Issue actions.
    await expect(
      issueHeader(page).getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }),
      "the palette, closed after its parent link went, gave Issue actions no focus"
    ).toBeFocused();
    expect(
      await focusNow(page),
      "the palette, closed after its parent link went, left the focus off Issue actions"
    ).toEqual(ON_ISSUE_ACTIONS);
  });
});

// The same with no palette over it: the focus is on the header's parent link, which goes as the
// parent is cleared, and the header's keeper takes the focus on to "Issue actions".
test("a write that removed the parent link under the focus leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const parent = issueHeader(page).getByRole("link", {
      name: new RegExp(`^${seeded.parentKey}\\b`),
    });
    await parent.focus();
    await expect(parent, "the header's parent link took no focus").toBeFocused();
    await patchIssue(seeded.key, { parent: null });
    await expect(parent, "a cleared parent still draws the parent link").toHaveCount(0);
    await expect(
      issueHeader(page).getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }),
      "the parent link, taken away under the focus, gave Issue actions no focus"
    ).toBeFocused();
    expect(
      await focusNow(page),
      "the parent link, taken away under the focus, left the focus off Issue actions"
    ).toEqual(ON_ISSUE_ACTIONS);
  });
});

// Approve belongs to the sidebar's Review group. Another reader's approval removes it without
// a press by this reader, so the sidebar leaves the focus on the page's body and scrolls nothing.
// Request changes stays beside the chip after the request is answered; the focused Approve is
// the control that goes.
// SLOW(>=2s): 1,670 to 1,999 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// e2e-rows-9whgn at 4d06932a: one load after an approval request, another reader's approval
// written and polled until the group draws no Approve, and the focus read after it.
test("another reader's approval removes focused sidebar Approve without moving focus or scroll", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();
    await expect(
      reviewActions(marginSection(page, "Review")),
      "the group's Approve and Request changes are not found by their drawn words"
    ).toHaveCount(2);
    await approve.focus();
    await expect(approve, "the group's Approve took no focus").toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await reviewArtifact(seeded.specArtifactId, { state: "approved" }, { login: "bob" });
    await expectActionsOf(
      marginSection(page, "Review"),
      "approved",
      "once bob answered the request"
    );
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another reader's approval removed the sidebar's focused Approve"
    );
  });
});

// The palette is a real overlay outside the sidebar. Its opener can disappear while it holds
// the focus; Escape must then recover to that opener's document chip rather than to the body.
// SLOW(>=2s): a requested approval, a page load, the palette opened from Approve, another
// reader's approval and its settled actions read, then Escape and the recovered focus read.
test("the palette closed after another reader removed sidebar Approve returns focus to the document's chip", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const review = marginSection(page, "Review");
    const approve = review.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve, "the requested document carries no Approve").toBeVisible();
    await approve.focus();
    await expect(approve, "the sidebar's Approve took no focus").toBeFocused();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, "Control+k did not open the palette").toBeVisible();
    await expect
      .poll(() => palette.evaluate((dialog) => dialog.contains(document.activeElement)), {
        message: "the palette took no focus as it opened",
      })
      .toBe(true);

    await reviewArtifact(seeded.specArtifactId, { state: "approved" }, { login: "bob" });
    await expectActionsOf(review, "approved", "once another reader answered the request");
    await expect(palette, "the approval closed the palette before Escape").toBeVisible();
    await expect
      .poll(() => palette.evaluate((dialog) => dialog.contains(document.activeElement)), {
        message: "removing the palette's opener took its focus before Escape",
      })
      .toBe(true);
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    const chip = approvalChip(page, seeded.specArtifactId);
    await expect(chip, "Escape did not recover the removed opener's document chip").toBeFocused();
    await framesDrawn(page, 2);
    await expect(chip, "the recovered focus left the document's chip").toBeFocused();
  });
});

/** The documents the page sends a review of, in the order it sends them: each `POST` of
 *  `/api/v1/artifacts/{id}/reviews`, the write Approve and Request changes make. */
function reviewsSent(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (request) => {
    const reviewed = /^\/api\/v1\/artifacts\/([^/]+)\/reviews$/.exec(
      new URL(request.url()).pathname
    );
    if (request.method() === "POST" && reviewed !== null) {
      sent.push(decodeURIComponent(reviewed[1] ?? ""));
    }
  });
  return sent;
}

// With the focus on the approval chip of a document whose request waits on the reader, `a`
// presses its Approve and the approval is recorded, and the focus stays on the chip. With the
// focus on another of the header's controls, Edit title, `a` is not the approval's: it
// sends no review and the request still waits. Nor is it on the chip once the document is
// approved, which draws no Approve.
// SLOW(>=2s): 1,510 to 1,960 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// e2e-rows-9whgn at 4d06932a: one load after an approval request, a pressed on Edit title
// and two frames waited, then a pressed on the chip and polled until Dispatch records the approval,
// and a pressed again on the approved chip with two frames waited.
test("the approval chip's a approves the document whose request waits, and a elsewhere approves nothing", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    const reviewed = reviewsSent(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();

    const edit = editTitleButton(page);
    await edit.focus();
    await expect(edit).toBeFocused();
    await page.keyboard.press("a");
    await framesDrawn(page, 2);
    expect(reviewed, "a on Edit title sent a review").toEqual([]);
    expect(
      (await getArtifact(seeded.specArtifactId)).approval?.state,
      "a on Edit title answered the request"
    ).toBe("awaiting");
    await expect(approve, "a on Edit title took the chip's Approve away").toBeVisible();

    const chip = approvalChip(page, seeded.specArtifactId);
    await chip.focus();
    await expect(chip).toBeFocused();
    await page.keyboard.press("a");
    await expect
      .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
        message: "a on the chip recorded no approval",
      })
      .toBe("approved");
    expect(reviewed, "a on the chip sent other reviews than the spec's one").toEqual([
      seeded.specArtifactId,
    ]);
    // The Review group takes the approval in - the approved document keeps Request changes and
    // draws no Approve - and the focus is still on the chip, not on the page's body.
    await expectActionsOf(
      marginSection(page, "Review"),
      "approved",
      "once a on the chip approved the spec"
    );
    await framesDrawn(page, 2);
    await expect(chip, "the approval left the focus off the chip").toBeFocused();
    // The approved document's chip draws no Approve, so there `a` sends nothing more.
    await page.keyboard.press("a");
    await framesDrawn(page, 2);
    expect(reviewed, "a on the approved document's chip sent another review").toEqual([
      seeded.specArtifactId,
    ]);
  });
});

// With the focus on the chip whose request waits, or on its Approve, Shift+R presses its Request
// changes, which opens the Request changes dialog, and Escape closes the dialog and gives the
// focus back. With the focus on Edit title it opens nothing.
// SLOW(>=2s): 1,473 to 1,875 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// e2e-rows-9whgn at 4d06932a: one load after an approval request, Shift+R on Edit title
// with two frames waited, then the Request changes dialog opened by Shift+R and closed by Escape
// twice, from the chip and from its Approve.
test("the approval chip's Shift+R opens Request changes, from the chip and from its Approve", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();
    const dialog = page.getByRole("dialog", { name: "Request changes" });

    const edit = editTitleButton(page);
    await edit.focus();
    await expect(edit).toBeFocused();
    await page.keyboard.press("Shift+R");
    await framesDrawn(page, 2);
    await expect(dialog, "Shift+R on Edit title opened Request changes").toHaveCount(0);

    for (const [from, control] of [
      ["the chip", approvalChip(page, seeded.specArtifactId)],
      ["its Approve", approve],
    ] as const) {
      await control.focus();
      await expect(control).toBeFocused();
      await page.keyboard.press("Shift+R");
      await expect(dialog, `Shift+R on ${from} did not open Request changes`).toBeVisible();
      await expect(dialog.getByRole("textbox", { name: "Reason" })).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(dialog, "Escape did not close Request changes").toHaveCount(0);
      await expect(control, `Escape did not give the focus back to ${from}`).toBeFocused();
    }
    expect(
      (await getArtifact(seeded.specArtifactId)).approval?.state,
      "opening and closing Request changes answered the request"
    ).toBe("awaiting");
  });
});

// On a gated root, whose header draws an entry per step: with the requests of the spec and of
// the Verification document both waiting on the reader, each entry carries its own Approve and
// Request changes, and `a` on the Verification document's entry approves that document alone.
// The spec's request still waits, and its entry still carries its actions.
test("an approval entry's a approves that entry's document and no other", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      await createProject({ key: "GATED", name: "Gated" });
      await setGatedSteps("GATED", ["criteria", "spec"]);
      const root = await createIssue({ project: "GATED", spec: "The plan.", title: "Gated root" });
      const verification = await createIssueArtifact(root.key, {
        content: "# Verification\n\nOne check.\n",
        name: "verification.md",
      });
      const spec = root.primary_artifact_id ?? "";
      await requestApproval(spec, { summary: "Read it." });
      await requestApproval(verification.artifact.id, { summary: "Read it." });
      return { key: root.key, spec, verification: verification.artifact.id };
    },
    async (page, seeded) => {
      const reviewed = reviewsSent(page);
      // no opening focus: the seed's spec and Verification document hold no block a row draws,
      // and the issue nothing else, so the outline has no row and the page places no focus.
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(waitingCount(page)).toHaveText("Waiting on you · 2");
      for (const step of ["criteria", "spec"]) {
        for (const [words, name] of [
          ["Approve", /^Approve\b/],
          ["Request changes", /^Request changes\b/],
        ] as const) {
          await expect(
            approvalEntry(page, step).getByRole("button", { name }),
            `the ${step} entry carries no ${words} while its request waits`
          ).toBeVisible();
        }
      }

      // The Verification document's chip is the one its own entry draws.
      const chip = approvalEntry(page, "criteria").locator("[data-approval-artifact]");
      await expect(
        chip,
        "the Verification document's entry draws another document's chip"
      ).toHaveAttribute("data-approval-artifact", seeded.verification);
      await chip.focus();
      await expect(chip).toBeFocused();
      await page.keyboard.press("a");
      await expect
        .poll(async () => (await getArtifact(seeded.verification)).approval?.state, {
          message: "a on the Verification document's entry recorded no approval",
        })
        .toBe("approved");
      expect(reviewed, "a on the Verification document's entry reviewed another document").toEqual([
        seeded.verification,
      ]);
      expect(
        (await getArtifact(seeded.spec)).approval?.state,
        "a on the Verification document's entry answered the spec's request"
      ).toBe("awaiting");
      await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
      await expect(
        approvalEntry(page, "criteria").getByRole("button", {
          name: /^(Approve|Request changes)\b/,
        }),
        "the Verification document's entry still draws an action"
      ).toHaveCount(0);
      await expect(
        approvalEntry(page, "spec").getByRole("button", { exact: true, name: "Approve" }),
        "the spec's entry lost its Approve while its request waits"
      ).toBeVisible();
      await expect(
        approvalEntry(page, "spec").getByRole("button", { exact: true, name: "Request changes" }),
        "the spec's entry lost its Request changes while its request waits"
      ).toBeVisible();
      await expect(chip, "the approval left the focus off the entry's chip").toBeFocused();
    }
  );
});

// The key card lists the two keys with their lines, applying while the focus is on the chip
// whose request waits and greyed with it anywhere else; the palette offers the two as rows on
// that same focus alone, and its Request changes row opens the dialog the key does.
// SLOW(>=2s): 2,082 and 2,058 ms in two of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319
// (1,901 ms in the third): one load after an approval request, the key card opened twice with both
// its lines read each time, the palette opened twice, and Request changes opened from its row and
// closed.
test("the key card and the palette offer the approval chip's two keys while the focus is on it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    await expect(
      marginSection(page, "Review").getByRole("button", { exact: true, name: "Approve" }),
      "the chip carries no Approve while its request waits"
    ).toBeVisible();
    const chip = approvalChip(page, seeded.specArtifactId);
    const lines = [
      ["Approve the focused approval request", "a"],
      ["Request changes on the focused approval request", "Shift+R"],
    ] as const;

    const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    const issueKeys = help.getByRole("region", { exact: true, name: "Issue" });
    for (const onChip of [true, false]) {
      if (onChip) {
        await chip.focus();
        await expect(chip).toBeFocused();
      } else {
        await focusThePage(page);
      }
      await page.keyboard.press("?");
      await expect(help, "? did not open the key card").toBeVisible();
      for (const [label, keys] of lines) {
        const line = issueKeys.getByRole("listitem").filter({ hasText: label });
        await expect(line.locator("kbd"), `the key card lists no "${label}"`).toHaveText([keys]);
        await expect(
          line,
          onChip
            ? `"${label}" does not apply with the focus on the chip`
            : `"${label}" applies with the focus off the chip`
        ).toHaveAttribute("data-enabled", String(onChip));
      }
      await page.keyboard.press("Escape");
      await expect(help, "Escape did not close the key card").toHaveCount(0);
      if (onChip) await expect(chip, "the key card left the focus off the chip").toBeFocused();
    }

    const palette = page.getByRole("dialog", { name: "Search" });
    const actions = palette.getByRole("group", { name: "Actions" });
    await focusThePage(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(palette, "Control+k did not open the palette").toBeVisible();
    for (const [label] of lines) {
      await expect(
        actions.getByRole("option", { name: label }),
        `the palette offers "${label}" with the focus off the chip`
      ).toHaveCount(0);
    }
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    await chip.focus();
    await expect(chip).toBeFocused();
    await page.keyboard.press(`${await modKey(page)}+k`);
    for (const [label] of lines) {
      await expect(
        actions.getByRole("option", { name: label }),
        `the palette offers no "${label}" with the focus on the chip`
      ).toBeVisible();
    }
    await actions.getByRole("option", { name: lines[1][0] }).click();
    await expect(palette, "the palette's row did not close the palette").toHaveCount(0);
    const requestChanges = page.getByRole("dialog", { name: "Request changes" });
    await expect(requestChanges, "the palette's row opened no Request changes").toBeVisible();
    await page.keyboard.press("Escape");
    await expect(requestChanges, "Escape did not close Request changes").toHaveCount(0);
    await expect(chip, "Request changes did not give the focus back to the chip").toBeFocused();
  });
});

/** Where the focus is, as a reader of a screen reader hears it: `body` when no control holds it,
 *  and otherwise the focused element's tag and name, with whether the header, the sidebar's
 *  Review group or the sidebar itself holds it. */
function focusNow(page: Page): Promise<{
  inHeader: boolean;
  inReview: boolean;
  inSidebar: boolean;
  onBody: boolean;
  what: string;
}> {
  return page.evaluate(() => {
    const active = document.activeElement;
    const header = document.querySelector("[data-issue-page] header[data-issue-header]");
    // The approval and its two actions stand in the sidebar's Review group now, and the
    // assignee, the labels and the rest in the sidebar's other groups (the design's 11.2), so a
    // focus on one of them is a focus on the page's own controls, as a focus in the header was.
    const sidebar = document.querySelector("[data-issue-sidebar]");
    const review = sidebar?.querySelector('[data-sidebar-group="Review"]') ?? null;
    if (!(active instanceof HTMLElement) || active === document.body) {
      return { inHeader: false, inReview: false, inSidebar: false, onBody: true, what: "body" };
    }
    const name = (active.getAttribute("aria-label") ?? active.textContent ?? "").trim();
    return {
      inHeader: header?.contains(active) === true,
      inReview: review?.contains(active) === true,
      inSidebar: sidebar?.contains(active) === true,
      onBody: false,
      what: `${active.tagName.toLowerCase()} ${name.slice(0, 40)}`,
    };
  });
}

// The palette's Close issue, run with the focus on the status or the priority in the header, or
// on the assignee in the sidebar's People group where the design puts it (11.2), closes the
// issue, and the close then refuses input on that control. A keyboard reader who ran it keeps a
// focus on the page's own controls rather than on its body, from which the next Tab starts
// again at the top of the page.
// SLOW(>=2s): 3,434 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three loads, one for each
// control, each after the issue is set back in progress through the API, and the palette's
// Close issue run from each and polled until Dispatch holds the close.
test("the palette's Close issue, run from a header control, leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    // Each close keeps Dispatch's parent-status rule only once the issue's children are done, so
    // the page asks nothing before it: this row reads the focus, not the rule's question.
    await closeOpenChildren(seeded);
    const header = issueHeader(page);
    for (const [name, control] of [
      ["the status", listTrigger(header, PROPERTY_LABELS.status)],
      ["the priority", priorityTrigger(page, key)],
      ["the assignee", sidebarBadgeValue(page, `Assignee of ${key}`)],
    ] as const) {
      await patchIssue(key, { status: "in_progress" });
      await gotoIssue(page, `/issues/${key}/conversation`);
      await expectOpeningLanded(page);
      await expectHeaderDrawn(page);
      await control.focus();
      await expect(control).toBeFocused();
      await page.keyboard.press(`${await modKey(page)}+k`);
      const palette = page.getByRole("dialog", { name: "Search" });
      await expect(palette, "Control+k did not open the palette").toBeVisible();
      await palette
        .getByRole("group", { name: "Actions" })
        .getByRole("option", { name: "Close issue" })
        .click();
      await expect(palette, "the palette's row did not close the palette").toHaveCount(0);
      await expect
        .poll(async () => (await getIssue(key)).status, {
          message: `the palette's Close issue from ${name} did not close the issue`,
        })
        .toBe("done");
      await expect(header.getByText(STATE_LINES.closed)).toBeVisible();
      await framesDrawn(page, 2);
      const focus = await focusNow(page);
      expect(
        focus.onBody || !(focus.inHeader || focus.inSidebar),
        `the palette's Close issue from ${name} left the focus on ${focus.what}`
      ).toBe(false);
    }
  });
});

// A change request sent from the sidebar's Review group - from its Request changes by Enter, or
// by Shift+R from its Approve - answers the request. Today's rule keeps both actions for a
// document whose reviewer asked for changes (Verification v62, row 34), so the dialog gives the
// focus back to the button that opened it and the focus stays in the group, never on the body.
// SLOW(>=2s): 3,078 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two approval requests,
// each followed by a load, a change request typed and sent from the group, and a poll until
// Dispatch records it.
test("a change request sent from the Review group leaves the focus in the group", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    for (const [from, open] of [
      [
        "its Request changes by Enter",
        async () => {
          const button = marginSection(page, "Review").getByRole("button", {
            exact: true,
            name: "Request changes",
          });
          await button.focus();
          await page.keyboard.press("Enter");
        },
      ],
      [
        "Shift+R from its Approve",
        async () => {
          const button = marginSection(page, "Review").getByRole("button", {
            exact: true,
            name: "Approve",
          });
          await button.focus();
          await page.keyboard.press("Shift+R");
        },
      ],
    ] as const) {
      await requestApproval(seeded.specArtifactId, { summary: "Read it." });
      // no opening focus: `open` presses the control or focuses it before any key (a reader's
      // act or a script's focus), and either ends the page's opening.
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(
        marginSection(page, "Review").getByRole("button", { exact: true, name: "Approve" }),
        "the chip carries no Approve while its request waits"
      ).toBeVisible();
      await open();
      await expect(dialog, `${from} opened no Request changes`).toBeVisible();
      // The dialog is laid out, and so visible to the row, before it takes the focus: `useDialog`
      // moves the focus into its Reason box at the next animation frame, which a loaded machine
      // draws late. A key typed before that frame lands on the control that opened the dialog,
      // and the Space of "One change." then presses Approve and approves the document. A reader
      // types once the caret is in the box.
      await expect(
        dialog.getByRole("textbox", { name: "Reason" }),
        `${from} left the focus outside Request changes' Reason`
      ).toBeFocused();
      await page.keyboard.type("One change.");
      await dialog.getByRole("button", { exact: true, name: "Request changes" }).focus();
      await page.keyboard.press("Enter");
      await expect(dialog, `the change request sent from ${from} left its dialog open`).toHaveCount(
        0
      );
      await expect
        .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
          message: `the change request sent from ${from} was not recorded`,
        })
        .toBe("changes_requested");
      await expectActionsOf(
        marginSection(page, "Review"),
        "changes_requested",
        `once the change request sent from ${from} landed`
      );
      await framesDrawn(page, 2);
      const focus = await focusNow(page);
      expect(
        focus.onBody || !(focus.inHeader || focus.inReview),
        `the change request sent from ${from} left the focus on ${focus.what}`
      ).toBe(false);
    }
  });
});

// Request changes gives its Reason the focus a frame after it opens, and a loaded machine draws
// that frame late. A key typed into the dialog before that frame presses nothing behind it: the
// dialog holds the focus itself from the moment it opens. Shift+R opens it from Approve, so a
// Space that reached Approve would approve the document. The page's frames are held while the row
// types, then let go.
// SLOW(>=2s): 2.2 to 2.5 s in three one-worker runs on a dev box: one load after an approval
// request, Shift+R and the typing with the page's frames held, two frames once they go, and
// Escape.
test("a key typed into Request changes in its first frame presses no Approve behind it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    const reviewed = reviewsSent(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();
    await approve.focus();
    await expect(approve).toBeFocused();

    const frames = await holdFrames(page);
    await page.keyboard.press("Shift+R");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Shift+R on Approve opened no Request changes").toBeVisible();
    await page.keyboard.type("One change.");
    await frames.release();
    await framesDrawn(page, 2);

    expect(reviewed, "a key typed in Request changes' first frame sent a review").toEqual([]);
    expect(
      (await getArtifact(seeded.specArtifactId)).approval?.state,
      "a key typed in Request changes' first frame answered the request"
    ).toBe("awaiting");
    await expect(
      dialog.getByRole("textbox", { name: "Reason" }),
      "the frame after Request changes opened gave its Reason no focus"
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog, "Escape left Request changes open").toHaveCount(0);
  });
});

// Approve pressed by Enter on the header's chip keeps the focus while its review is written:
// it is `aria-disabled` then and a press of it does nothing, so nothing moves the focus off it
// (decision 223). Once the approval is read the header draws no Approve, and the focus goes to
// the chip of the document the reader approved, not to another control of the header. The
// review's write is held open with a route so the row can read the focus while Approve refuses
// a press.
// SLOW(>=2s): 2,093 ms in one of three one-worker runs (Job e2e-rows-9whgn at 4d06932a), and 1,548
// to 1,657 ms in three (Job e2e-rows-2chx9 at 2e3f0319): one load after an approval request, the
// review's post held by a route while Approve is pressed by Enter and the focus is read after two
// frames, then the post let go and polled until Dispatch records the approval, and two frames
// before the focus is read again.
test("Approve by Enter on the header's chip leaves the focus on the approved chip", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();
    const chip = approvalChip(page, seeded.specArtifactId);

    const review = await holdPosts(page, `**/api/v1/artifacts/${seeded.specArtifactId}/reviews`);

    await approve.focus();
    await expect(approve).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(() => review.posts(), { message: "Approve by Enter sent no review" }).toBe(1);
    await expect(
      approve,
      "Approve is not aria-disabled while its review is written"
    ).toHaveAttribute("aria-disabled", "true");
    await framesDrawn(page, 2);
    const written = await focusNow(page);
    await expect(
      approve,
      `while the review was written the focus was on ${written.what}, not on Approve`
    ).toBeFocused();

    review.release();
    await expect
      .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
        message: "Approve by Enter recorded no approval",
      })
      .toBe("approved");
    await expectActionsOf(
      marginSection(page, "Review"),
      "approved",
      "once Approve by Enter approved the spec"
    );
    await framesDrawn(page, 2);
    const focus = await focusNow(page);
    await expect(
      chip,
      `Approve by Enter left the focus on ${focus.what}, not on the spec's chip`
    ).toBeFocused();
  });
});

// Approve by Enter in the Review group keeps the focus on Approve while its review is written, and
// once the approval is read the group draws no Approve, keeps Request changes, and the chip takes a
// focus that fell to the body with Approve (the row above). A focus on the body then says only that
// a control went, not who took it. Here the reader moves to the parent's link in Details while the
// review is written, and the parent is then cleared in Dispatch: the page reads the issue again
// through its live feed, the link goes, and the focus falls to the body, where the approval landing
// leaves it, scrolling nothing. A chip that took any focus on the body as Approve went for the
// approval's own (`ApprovalChip`) would move it to the chip. Once the approval has landed the
// header draws no review action either. Details is opened before the press, by its key from the
// page's body, so the header's keeper watches no Details for the press.
// SLOW(>=2s): one load after an approval request, Details opened, the review's post held by a
// route across a write made in Dispatch, which the page reads through its live feed, then the post
// let go and polled until Dispatch records the approval, and two frames before the focus is read
// again.
test("an approval that lands after a live update took away the control the reader moved to leaves the focus on the body", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    await openDetails(page);
    const header = issueHeader(page);
    const reviewGroup = marginSection(page, "Review");
    const approve = reviewGroup.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();

    const review = await holdPosts(page, `**/api/v1/artifacts/${seeded.specArtifactId}/reviews`);
    await approve.focus();
    await expect(approve).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(() => review.posts(), { message: "Approve by Enter sent no review" }).toBe(1);

    await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parentKey);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    review.release();
    await expect
      .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
        message: "Approve by Enter recorded no approval",
      })
      .toBe("approved");
    await expectActionsOf(
      reviewGroup,
      "approved",
      "once the approval landed after the live update"
    );
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await expectStillOnBody(page, offsets, before, "the approval landed");
  });
});

// A Review-group change request keeps both actions, so its dialog returns to Request changes.
// SLOW(>=2s): 2,048 ms in one of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319 (1,602 and
// 1,657 ms in the others): one load after an approval request, the dialog opened by Enter and typed
// in, the change request sent and polled until Dispatch records it, and two frames before the focus
// is read.
test("a change request sent from the Review group's Request changes leaves the focus on it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const requestChanges = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Request changes",
    });
    await expect(
      requestChanges,
      "the chip carries no Request changes while its request waits"
    ).toBeVisible();
    await requestChanges.focus();
    await expect(requestChanges).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Enter on Request changes opened no dialog").toBeVisible();
    // The keys wait for the caret in Reason (the row "a change request sent from the header
    // leaves the focus in the header" says why).
    await expect(dialog.getByRole("textbox", { name: "Reason" })).toBeFocused();
    await page.keyboard.type("One change.");
    await dialog.getByRole("button", { exact: true, name: "Request changes" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog, "the change request left its dialog open").toHaveCount(0);
    await expect
      .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
        message: "the change request was not recorded",
      })
      .toBe("changes_requested");
    await expectActionsOf(
      marginSection(page, "Review"),
      "changes_requested",
      "once the change request from the header's Request changes landed"
    );
    await framesDrawn(page, 2);
    const focus = await focusNow(page);
    await expect(
      requestChanges,
      `the change request left the focus on ${focus.what}, not on Request changes`
    ).toBeFocused();
  });
});

// A change request sent from the Review group's Request changes after its request was answered
// while the dialog was open. Today's rule keeps Request changes for every approval that is not a
// draft (Verification v62, row 34), so bob's approval takes Approve away and leaves Request
// changes, which the dialog gives the focus back to as it shuts. Bob answers the request through
// the API while the dialog is open; Dispatch then takes the change request as a review with no
// request open.
// SLOW(>=2s): 2,002 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): one load, the dialog
// opened and typed in, bob's approval written through the API and taken in by the open page, and
// the change request sent and polled until Dispatch records it.
test("a change request sent after another reviewer answered leaves the focus on Request changes", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const requestChanges = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Request changes",
    });
    await expect(
      requestChanges,
      "the chip carries no Request changes while its request waits"
    ).toBeVisible();
    await requestChanges.focus();
    await expect(requestChanges).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Enter on Request changes opened no dialog").toBeVisible();
    // The keys wait for the caret in Reason (the row "a change request sent from the header
    // leaves the focus in the header" says why).
    await expect(dialog.getByRole("textbox", { name: "Reason" })).toBeFocused();
    await page.keyboard.type("One change.");

    await reviewArtifact(seeded.specArtifactId, { state: "approved" }, { login: "bob" });
    // The dialog stands inside the header, so its own Request changes is one of the header's
    // buttons, but no action of the chip: `reviewActions` leaves out every button of a dialog.
    await expectActionsOf(
      marginSection(page, "Review"),
      "approved",
      "once bob answered the request"
    );
    await expect(dialog, "bob's answer shut the Request changes dialog").toBeVisible();

    const submit = dialog.getByRole("button", { exact: true, name: "Request changes" });
    await submit.focus();
    await expect(submit).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(dialog, "the change request left its dialog open").toHaveCount(0);
    await expect
      .poll(async () => (await getArtifact(seeded.specArtifactId)).approval?.state, {
        message: "the change request was not recorded",
      })
      .toBe("changes_requested");
    await expectActionsOf(
      marginSection(page, "Review"),
      "changes_requested",
      "once the change request landed after bob's answer"
    );
    await framesDrawn(page, 2);
    const focus = await focusNow(page);
    await expect(
      marginSection(page, "Review").getByRole("button", { exact: true, name: "Request changes" }),
      `the change request left the focus on ${focus.what}, not on Request changes`
    ).toBeFocused();
  });
});

// Approve pressed by Enter, and then by Enter again after its review has landed but before the
// page has drawn the approval it reads back, sends one review: a shared control's write is out,
// and a press of it does nothing, until the new read is drawn (decision 223). The reads that
// redraw the chip - the issue's, which the header draws the approval from, and the document's -
// are held with a route, so the second press falls in that gap: the review's answer has reached
// the page and the server holds the approval, while the header still draws Approve. The second
// Enter is pressed where the focus is, as a keyboard reader's next Enter is, and the rule keeps
// the focus on Approve while its write is out: the row reads that it is there, so the press
// reaches Approve's own guard and not another control. The focus is read in the sidebar's Review
// group in the gap, and again once the reads go on and the group draws Request changes alone.
// SLOW(>=2s): 2,000 ms in one of three one-worker runs (Job e2e-rows-9whgn at 4d06932a), and 1,403
// to 1,983 ms in three (Job e2e-rows-2chx9 at 2e3f0319): one load after an approval request, the
// issue's and the document's reads held by a route while the review is posted and answered, the
// reads polled until the page makes one, two presses by Enter each followed by two frames, and the
// reads let go and the redraw waited on.
test("Approve pressed again by Enter before its approval is drawn sends no second review", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    const reviewed = reviewsSent(page);
    const reads = await holdReviewReads(page, seeded.key, seeded.specArtifactId);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const approve = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Approve",
    });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();

    await approve.focus();
    await expect(approve).toBeFocused();
    reads.hold();
    const answered = answeredPost(page, `/api/v1/artifacts/${seeded.specArtifactId}/reviews`, 201);
    await page.keyboard.press("Enter");
    await (await answered).finished();
    expect(
      (await getArtifact(seeded.specArtifactId)).approval?.state,
      "Approve by Enter recorded no approval"
    ).toBe("approved");
    await expect
      .poll(() => reads.issueReadsHeld(), {
        message: "the page made no read of the issue after the review landed",
      })
      .toBeGreaterThan(0);
    await expect(approve, "the header drew the approval while its reads were held").toBeVisible();
    await framesDrawn(page, 2);
    const pressedOn = await focusNow(page);
    await expect(
      approve,
      `in the gap the focus was on ${pressedOn.what}, not on Approve`
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await framesDrawn(page, 2);
    expect(reviewed, "Approve pressed again by Enter in the gap sent another review").toEqual([
      seeded.specArtifactId,
    ]);
    const inGap = await focusNow(page);
    expect(
      inGap.onBody || !(inGap.inHeader || inGap.inReview),
      `Approve pressed again in the gap left the focus on ${inGap.what}`
    ).toBe(false);

    reads.release();
    await expectActionsOf(marginSection(page, "Review"), "approved", "once the approval was drawn");
    await framesDrawn(page, 2);
    const drawn = await focusNow(page);
    expect(
      drawn.onBody || !(drawn.inHeader || drawn.inReview),
      `once the group drew the approval the focus was on ${drawn.what}`
    ).toBe(false);
    expect(reviewed, "Approve pressed again in the gap sent another review later").toEqual([
      seeded.specArtifactId,
    ]);
  });
});

// The Request changes dialog's own Request changes, pressed by Enter, and then by Enter again
// after the change request has landed but before the page has drawn it, sends one review
// (decision 223, as for Approve above). The reads are held the same way. The second Enter is
// pressed wherever the focus is then, as a keyboard reader's next Enter is: the rule keeps the
// focus on the dialog's own button while its write is out, and the dialog's one hand-over of the
// focus waits for the new read. Once the reads go on, the dialog is shut, the group draws both
// actions again, and the focus is in the sidebar's Review group.
// SLOW(>=2s): 2,256 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): one load, the dialog
// opened and typed in, the change request sent while a route holds the page's reads, the focus
// read three times after two frames each, and the redraw waited on once the reads go on.
test("Request changes in its dialog pressed again by Enter before the change request is drawn sends no second review", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    const reviewed = reviewsSent(page);
    const reads = await holdReviewReads(page, seeded.key, seeded.specArtifactId);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const requestChanges = marginSection(page, "Review").getByRole("button", {
      exact: true,
      name: "Request changes",
    });
    await expect(
      requestChanges,
      "the chip carries no Request changes while its request waits"
    ).toBeVisible();
    await requestChanges.focus();
    await expect(requestChanges).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Enter on Request changes opened no dialog").toBeVisible();
    // The keys wait for the caret in Reason (the row "a change request sent from the header
    // leaves the focus in the header" says why).
    await expect(dialog.getByRole("textbox", { name: "Reason" })).toBeFocused();
    await page.keyboard.type("One change.");
    const submit = dialog.getByRole("button", { exact: true, name: "Request changes" });
    await submit.focus();
    await expect(submit).toBeFocused();

    reads.hold();
    const answered = answeredPost(page, `/api/v1/artifacts/${seeded.specArtifactId}/reviews`, 201);
    await page.keyboard.press("Enter");
    await (await answered).finished();
    expect(
      (await getArtifact(seeded.specArtifactId)).approval?.state,
      "the change request was not recorded"
    ).toBe("changes_requested");
    await expect
      .poll(() => reads.issueReadsHeld(), {
        message: "the page made no read of the issue after the change request landed",
      })
      .toBeGreaterThan(0);
    await expect(
      marginSection(page, "Review").getByRole("button", { exact: true, name: "Approve" }),
      "the header drew the change request while its reads were held"
    ).toBeVisible();
    await framesDrawn(page, 2);
    const pressedOn = await focusNow(page);
    // This only names the dialog's state in the messages below; no step of the row depends on it.
    const dialogOpen = await dialog.isVisible();
    const where = `${pressedOn.what}, with the dialog ${dialogOpen ? "open" : "shut"}`;
    await page.keyboard.press("Enter");
    await framesDrawn(page, 2);
    expect(reviewed, `Enter pressed again in the gap, on ${where}, sent another review`).toEqual([
      seeded.specArtifactId,
    ]);
    const inGap = await focusNow(page);
    expect(
      inGap.onBody || !(inGap.inHeader || inGap.inReview),
      `Enter pressed again in the gap, on ${where}, left the focus on ${inGap.what}`
    ).toBe(false);

    reads.release();
    await expect(
      dialog,
      `the dialog is open once the change request was drawn: the Enter in the gap was on ${where}`
    ).toHaveCount(0);
    await expectActionsOf(
      marginSection(page, "Review"),
      "changes_requested",
      "once the change request was drawn"
    );
    await framesDrawn(page, 2);
    const drawn = await focusNow(page);
    expect(
      drawn.onBody || !(drawn.inHeader || drawn.inReview),
      `once the group drew the change request the focus was on ${drawn.what}`
    ).toBe(false);
    expect(reviewed, "Enter pressed again in the gap sent another review later").toEqual([
      seeded.specArtifactId,
    ]);
  });
});

// Copy issue key, the identity row's copy button, pressed by Enter and then by Enter again while
// its write is out makes one write (decision 223). Its write is the clipboard's: `copyText`
// awaits `navigator.clipboard.writeText`, so the write is out from the press until that promise
// settles, which is the write landing. The new read is the "Copied" the button draws from the
// status the settled write sets, and the button's one hand-over of the focus (`CopyButton`'s
// effect on that status) runs as it is drawn: no frame falls between the two for a press to land
// in. So a press made while the clipboard holds the write must make no write, and a press made
// once "Copied" is drawn, inside its 1.5 s, is a copy of its own and makes its one write: the
// write before it has ended, and "Copied" is what the button read back from it. The clipboard is
// replaced, before the page loads, by one that counts its writes and holds each until the row
// lets it land. Nothing disables the button, so the focus stays on it throughout.
// SLOW(>=2s): 2,005 ms in one of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319 (1,475 and
// 1,765 ms in the others): one load with a clipboard that holds its writes, three presses by Enter
// each followed by two frames or a poll of the clipboard, and the held write let land in between.
test("Copy issue key pressed again by Enter while its write is out makes no second write", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const clipboard = await holdClipboard(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const copy = header.getByRole("button", { name: new RegExp(`^Copy issue key ${seeded.key} `) });
    const copied = header.getByText("Copied", { exact: true });
    await copy.focus();
    await expect(copy).toBeFocused();

    await page.keyboard.press("Enter");
    await expect
      .poll(() => clipboard.writes(), {
        message: "Enter on Copy issue key wrote nothing to the clipboard",
      })
      .toBe(1);
    await framesDrawn(page, 2);
    await page.keyboard.press("Enter");
    await framesDrawn(page, 2);
    expect(
      await clipboard.writes(),
      "Copy issue key, pressed again while its write was out, wrote to the clipboard again"
    ).toBe(1);
    await expect(copied, "Copy issue key drew Copied while its write was held").toHaveCount(0);
    const whileOut = await focusNow(page);
    await expect(
      copy,
      `while the copy's write was out the focus was on ${whileOut.what}`
    ).toBeFocused();

    await clipboard.land();
    await expect(copied, "Copy issue key drew no Copied once its write landed").toBeVisible();
    const landed = await focusNow(page);
    await expect(copy, `once Copied was drawn the focus was on ${landed.what}`).toBeFocused();

    // A press made while Copied shows is a copy of its own (decision 255): Copied describes the
    // newest copy only, so it goes while that write is held and is drawn again once it lands.
    expect(await copied.isVisible(), "the press made for Copied's time came after it").toBe(true);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => clipboard.writes(), {
        message: "Copy issue key, pressed while Copied showed, wrote nothing",
      })
      .toBe(2);
    await expect(copied, "Copy issue key drew Copied while its second write was held").toHaveCount(
      0
    );
    await clipboard.land();
    await expect(
      copied,
      "Copy issue key drew no Copied once its second write landed"
    ).toBeVisible();
    await framesDrawn(page, 2);
    const after = await focusNow(page);
    await expect(
      copy,
      `after the copy made inside Copied's time the focus was on ${after.what}`
    ).toBeFocused();
  });
});

// Copy issue key keeps the focus on its button while its write is out (the row above), and gives
// a focus back only once `copyText`'s fallback, the temporary text box the copy focuses and
// removes, has taken it and left the page (`CopyButton`): to Copy issue key where the reader has
// not moved since the press and the box took the focus from the body or from an element that
// holds the button, as after Safari's press, and otherwise to the element the box took it from,
// where it took it from one still on the page. This clipboard takes the write, so no box ever
// runs. Here the reader moves to the parent's link in Details while the write is held, and the
// parent is then cleared in Dispatch: the page reads the issue again through its live feed, the
// link goes, and the focus falls to the body, where the write landing leaves it, scrolling
// nothing. A copy that took any focus on the body as its write landed for the copy's own would
// move it back to Copy issue key, the one control the focus was on during the copy that is still
// on the page. `@webkit` for Safari's press, which the `webkit` project lists, as the row of Copy
// issue key pressed as Safari presses it below: the copy gives the focus back to Copy issue key
// after that press, and this row shows, in WebKit too, that a copy whose box never ran moves none
// a live update left on the body.
// Details is opened before the press, by its key from the page's body, so the header's keeper
// watches no Details for the press.
// SLOW(>=2s): one load with a clipboard that holds its writes, Details opened, and the held write
// let land across a write made in Dispatch, which the page reads through its live feed, with two
// frames before the focus is read again.
test("a copy of the issue key that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const clipboard = await holdClipboard(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    await openDetails(page);
    const header = issueHeader(page);
    const copy = header.getByRole("button", { name: new RegExp(`^Copy issue key ${seeded.key} `) });
    const copied = header.getByText("Copied", { exact: true });
    await copy.focus();
    await expect(copy).toBeFocused();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => clipboard.writes(), {
        message: "Enter on Copy issue key wrote nothing to the clipboard",
      })
      .toBe(1);
    await expect(copied, "Copy issue key drew Copied while its write was held").toHaveCount(0);

    await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parentKey);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await clipboard.land();
    await expect(copied, "Copy issue key drew no Copied once its write landed").toBeVisible();
    await expectStillOnBody(page, offsets, before, "the copy's write landed");
  });
});

// The row above, with a clipboard that refuses the held write rather than taking it. The refusal
// comes once the live update has taken the parent's link away and the focus has fallen to the
// body, so `copyText` copies through its fallback, whose text box takes the focus from the body
// and leaves the page. The reader's move to the parent's link ended the press's watch, so a box
// that took the focus from the body gives none back: the focus stays on the body, and nothing
// scrolls. A copy that took that body for its press's own would move the focus to Copy issue key,
// the one control the focus was on during the copy that is still on the page. A headless engine's
// `document.execCommand("copy")` may copy or refuse, so the row waits for whichever line the
// button draws, Copied or Copy failed. `@webkit` for Safari's press, which the `webkit` project
// lists, as the row below: a box that took the focus from the body, or from the element that
// press walks to, gives it back to Copy issue key until the reader moves, and this row shows, in
// WebKit too, that it gives none back once they have.
// SLOW(>=2s): one load with a clipboard that holds its writes, Details opened, and the held write
// refused across a write made in Dispatch, which the page reads through its live feed, with two
// frames before the focus is read again.
test("a copy of the issue key whose clipboard refuses after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const clipboard = await holdClipboard(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    await openDetails(page);
    const header = issueHeader(page);
    const copy = header.getByRole("button", { name: new RegExp(`^Copy issue key ${seeded.key} `) });
    const copied = header.getByText("Copied", { exact: true });
    const failed = header.getByText(/^Copy failed - /);
    await copy.focus();
    await expect(copy).toBeFocused();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => clipboard.writes(), {
        message: "Enter on Copy issue key wrote nothing to the clipboard",
      })
      .toBe(1);
    await expect(copied, "Copy issue key drew Copied while its write was held").toHaveCount(0);

    await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parentKey);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    // What each focus the fallback's text box takes was taken from. A box that takes no focus,
    // or takes it from a control, would leave this row nothing to prove, so it fails here.
    const boxTookFrom = await page.evaluateHandle((attribute) => {
      const from: string[] = [];
      document.addEventListener("focusin", (event) => {
        if (!(event.target instanceof Element) || !event.target.hasAttribute(attribute)) return;
        const taken = event.relatedTarget;
        from.push(taken instanceof Element ? taken.outerHTML : "the body");
      });
      return from;
    }, COPY_FALLBACK_ATTRIBUTE);

    await clipboard.refuse();
    await settledState("Copy issue key's line once its clipboard refused", [
      ["Copied", copied],
      ["Copy failed", failed],
    ]);
    expect(
      await boxTookFrom.evaluate((from) => [...from]),
      "the fallback's text box took the focus from a control, or took none"
    ).toEqual(["the body"]);
    await expectStillOnBody(page, offsets, before, "the copy's clipboard refused");
  });
});

// The reader's own copy keeps its hand-back in every browser. Safari focuses no button a pointer
// press lands on: its press of Copy issue key walks up to the nearest element above it with a
// `tabindex`, such as the page's main element, and focuses that. Where the clipboard then
// refuses, `copyText`'s fallback box takes the focus from that element, which holds Copy issue
// key, and leaves the page. The reader has not moved since the press, so the loss is the copy's
// own, and the copy gives the focus to Copy issue key, as it does after a keyboard press. Each
// press is made as Safari makes it (`safariPress`), since Playwright's WebKit on Linux focuses a
// pressed button; the row above is the case the reader moved the focus and a live update took it
// away, where the body keeps it.
// SLOW(>=2s): one load with a clipboard that holds its writes, Details opened, and the held write
// refused, with the fallback box's focus read.
test("a pointer press of Copy issue key, as Safari makes it, whose clipboard refuses gives the focus back to Copy issue key @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const clipboard = await holdClipboard(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    await openDetails(page);
    const header = issueHeader(page);
    const copy = header.getByRole("button", { name: new RegExp(`^Copy issue key ${seeded.key} `) });
    const copied = header.getByText("Copied", { exact: true });
    const failed = header.getByText(/^Copy failed - /);
    // Each element the fallback's text box takes the focus from, or null for the body. A box that
    // takes no focus, or takes it from anything but an element that holds Copy issue key, where
    // Safari's press puts it, would leave this row nothing to prove, so it fails below.
    const boxTookFrom = await page.evaluateHandle((attribute) => {
      const from: (Element | null)[] = [];
      document.addEventListener("focusin", (event) => {
        if (!(event.target instanceof Element) || !event.target.hasAttribute(attribute)) return;
        from.push(event.relatedTarget instanceof Element ? event.relatedTarget : null);
      });
      return from;
    }, COPY_FALLBACK_ATTRIBUTE);

    await safariPress(copy);
    await expect
      .poll(() => clipboard.writes(), {
        message: "a pointer press of Copy issue key wrote nothing to the clipboard",
      })
      .toBe(1);
    await clipboard.refuse();
    await settledState("Copy issue key's line once its clipboard refused", [
      ["Copied", copied],
      ["Copy failed", failed],
    ]);
    expect(
      await copy.evaluate(
        (button, from) =>
          from.map((taken) => {
            if (taken === null) return "the body";
            if (taken === button) return "Copy issue key";
            return taken.contains(button)
              ? "an element that holds Copy issue key"
              : taken.outerHTML;
          }),
        boxTookFrom
      ),
      "the fallback's text box took the focus from no element that holds Copy issue key, or took none"
    ).toEqual(["an element that holds Copy issue key"]);
    await expect(
      copy,
      "the reader's own copy, pressed as Safari presses, left the focus off Copy issue key"
    ).toBeFocused();
  });
});

// A write the server refuses draws its line under the header with Retry: the pin's, from the
// menu, and the issue's, from the title. Retry by Enter keeps the focus on that Retry while the
// write runs again, so a disabled Retry whose focus a fallback took is a failure here too; once
// the write lands and the line goes, the focus is still in the header.
// SLOW(>=2s): 3,035 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two loads, each with a
// write a route refuses and then holds - the pin's from the menu, the title's from its editor -
// and the focus read after two frames while Retry's write runs and again once it lands.
test("a keyboard Retry of a refused write keeps the focus in the header", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    const header = issueHeader(page);
    for (const [line, address, method, refuse] of [
      [
        "the pin's",
        `**/api/v1/me/issues/${key}/state`,
        "PUT",
        async () => {
          const trigger = header.getByRole("button", {
            exact: true,
            name: CONTROL_LABELS.issue_actions,
          });
          await trigger.focus();
          await page.keyboard.press("Enter");
          await header.getByRole("button", { name: "Pin issue" }).focus();
          await page.keyboard.press("Enter");
        },
      ],
      [
        "the issue's",
        `**/api/v1/issues/${key}`,
        "PATCH",
        async () => {
          await editTitleButton(page).focus();
          await page.keyboard.press("e");
          await expect(header.getByRole("textbox", { name: "Issue title" })).toBeFocused();
          await page.keyboard.press("End");
          await page.keyboard.type(" again");
          await page.keyboard.press("Enter");
        },
      ],
    ] as const) {
      await gotoIssue(page, `/issues/${key}/conversation`);
      await expectOpeningLanded(page);
      await expectHeaderDrawn(page);
      // Every write is refused until Retry is pressed; the Retry's write is held open, so the
      // focus is read while it runs, and then let through.
      let refusing = true;
      const held = Promise.withResolvers<void>();
      const retried = Promise.withResolvers<void>();
      await page.route(address, async (route) => {
        if (route.request().method() !== method) {
          await route.continue();
          return;
        }
        if (refusing) {
          await route.fulfill({
            body: JSON.stringify({ code: "INVALID_INPUT", error: "Dispatch refused the write" }),
            contentType: "application/json",
            status: 400,
          });
          return;
        }
        retried.resolve();
        await held.promise;
        await route.continue();
      });
      await refuse();
      const retry = header.getByRole("button", { name: "Retry" });
      await expect(retry, `${line} refused write drew no Retry`).toBeVisible();
      await retry.focus();
      refusing = false;
      await page.keyboard.press("Enter");
      await retried.promise;
      await framesDrawn(page, 2);
      await expect(
        retry,
        `${line} Retry did not keep the focus while its write ran again`
      ).toBeFocused();
      const whileRetrying = await focusNow(page);
      expect(
        whileRetrying.onBody || !whileRetrying.inHeader,
        `${line} Retry, while its write ran again, left the focus on ${whileRetrying.what}`
      ).toBe(false);
      held.resolve();
      await expect(retry, `${line} line stayed after its write landed`).toHaveCount(0);
      await framesDrawn(page, 2);
      const landed = await focusNow(page);
      expect(
        landed.onBody || !landed.inHeader,
        `${line} line went and left the focus on ${landed.what}`
      ).toBe(false);
      await page.unroute(address);
    }
  });
});

// `Shift+P` presses the pin while the menu is shut, so it opens nothing and closes nothing: the
// focus stays where the reader had it, on the page's body or on Edit title, and never
// jumps to the menu's control.
// SLOW(>=2s): 2,489 ms with four workers (CI run 44646643988), 1,572 ms on one worker (Job
// e2e-rows-rdf2g at 43949bc0): one load, then a pin and an unpin by Shift+P, each read back on
// the pin and followed by two frames before the focus is read.
test("Shift+P pins and unpins and leaves the focus where it was", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const pin = header.locator('[data-issue-action="pin"]');
    await expect(pin).toHaveAttribute("aria-pressed", "false");

    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("Shift+P");
    await expect(pin, "Shift+P did not pin the issue").toHaveAttribute("aria-pressed", "true");
    await framesDrawn(page, 2);
    const fromBody = await focusNow(page);
    expect(
      fromBody.onBody,
      `Shift+P from the page's body moved the focus to ${fromBody.what}`
    ).toBe(true);

    const edit = editTitleButton(page);
    await edit.focus();
    await expect(edit).toBeFocused();
    await page.keyboard.press("Shift+P");
    await expect(pin, "Shift+P did not unpin the issue").toHaveAttribute("aria-pressed", "false");
    await framesDrawn(page, 2);
    await expect(edit, "Shift+P from Edit title moved the focus").toBeFocused();
  });
});

// On a gated root whose Verification document's and spec's requests both wait on the reader, `a`
// on the spec's entry - the line's last entry, after the Verification document's - approves the
// spec alone: it presses the Approve of the focused entry, never the first Approve on the line.
test("an approval entry's a approves its own document when an earlier entry also waits", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      await createProject({ key: "LAST", name: "Last entry" });
      await setGatedSteps("LAST", ["criteria", "spec"]);
      const root = await createIssue({ project: "LAST", spec: "The plan.", title: "Gated root" });
      const verification = await createIssueArtifact(root.key, {
        content: "# Verification\n\nOne check.\n",
        name: "verification.md",
      });
      const spec = root.primary_artifact_id ?? "";
      await requestApproval(spec, { summary: "Read it." });
      await requestApproval(verification.artifact.id, { summary: "Read it." });
      return { key: root.key, spec, verification: verification.artifact.id };
    },
    async (page, seeded) => {
      const reviewed = reviewsSent(page);
      // no opening focus: the seed's spec and Verification document hold no block a row draws,
      // and the issue nothing else, so the outline has no row and the page places no focus.
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(waitingCount(page)).toHaveText("Waiting on you · 2");
      const chip = approvalEntry(page, "spec").locator("[data-approval-artifact]");
      await expect(chip, "the spec's entry draws another document's chip").toHaveAttribute(
        "data-approval-artifact",
        seeded.spec
      );
      await chip.focus();
      await expect(chip).toBeFocused();
      await page.keyboard.press("a");
      await expect
        .poll(async () => (await getArtifact(seeded.spec)).approval?.state, {
          message: "a on the spec's entry recorded no approval of the spec",
        })
        .toBe("approved");
      expect(reviewed, "a on the spec's entry reviewed another document").toEqual([seeded.spec]);
      expect(
        (await getArtifact(seeded.verification)).approval?.state,
        "a on the spec's entry answered the Verification document's request"
      ).toBe("awaiting");
      await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
    }
  );
});
