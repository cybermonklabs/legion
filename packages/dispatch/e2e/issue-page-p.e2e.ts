/** @stack real each row writes the header's issue, its questions and its approval requests through
 *  the server and reads back what the header's controls write: the title, the status, the priority,
 *  the pin and an approval */
import { ACTION_WORDS } from "../web/src/features/issue-page/approval-chip-box";
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { COPY_FALLBACK_ATTRIBUTE } from "../web/src/lib/clipboard";
import { setInterests, setLiveSessions } from "./agents";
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
import { setDefaultFont } from "./default-font";
import { listOf, pickFromList } from "./filters";
import { openWithFloats, routeFloats, seedRefusedMove } from "./foot-floats";
import {
  acrossABreakpoint,
  expectStillOnBody,
  nextFrames,
  openAt,
  resizeTo,
  scrollOffsets,
} from "./frames";
import { issueSidebar, issueSidebarFold, openIssueDetails } from "./issue-details";
import { filterRow, gotoIssue, openDetails, phase } from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import {
  actionsMenuDrop,
  approvalChip,
  approvalEntry,
  asAgent,
  assigneeTrigger,
  closeOpenChildren,
  DESKTOP,
  editTitleButton,
  expectHeaderDrawn,
  HEADER_PROJECT,
  headerLabels,
  holdClipboard,
  holdFrames,
  holdLabelsAtTheirChips,
  holdReviewReads,
  IPHONE_13,
  identityBand,
  issueHeader,
  LONGEST_LABEL,
  labelsAgainstTheCount,
  labelsLeft,
  labelsReading,
  MEASURED_TITLE,
  priorityTrigger,
  propertiesLine,
  seedHeader,
  shortControls,
  stickyReading,
  TWENTY_LABELS,
  TYPEFACE,
  timesDrawn,
  titleOfLines,
  titlesOfLines,
  typefaceAddress,
  typefaceStatuses,
  undersizedTargets,
  viewportAt,
  waitingCount,
} from "./issue-page-p";
import { onBody } from "./keyboard-issue";
import { modKey } from "./keyboard-palette";
import { boxesApart } from "./layout";
import { COLUMN_WIDTHS, columnProblems } from "./page-column";
import { spendPageClock } from "./round-trips";
import { safariPress } from "./safari-press";
import { answeredPost, holdPosts, navigateInApp } from "./sends";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

async function waitingOnPersonOf(askId: string): Promise<string | undefined> {
  return (await getAsk(askId)).ask.waiting_on_person;
}

function dashboardAddress(key: string): RegExp {
  return new RegExp(`/issues/${key}/dashboard$`);
}

function focusedTestId(page: Page): Promise<string> {
  return page.evaluate(() => document.activeElement?.getAttribute("data-testid") ?? "");
}

function writesField(request: Request, key: string, field: string): boolean {
  if (request.method() !== "PATCH" || new URL(request.url()).pathname !== `/api/v1/issues/${key}`)
    return false;
  const body: unknown = request.postDataJSON();
  return typeof body === "object" && body !== null && field in body;
}

function reviewActions(scope: Locator): Locator {
  const sources = Object.values(ACTION_WORDS).map((pattern) => pattern.source);
  return scope
    .getByRole("button")
    .filter({ hasText: new RegExp(sources.join("|")) })
    .and(scope.locator(':not([role="dialog"] *)'));
}

async function openReview(page: Page): Promise<Locator> {
  return (await openIssueDetails(page)).getByTestId("issue-review");
}

function sidebarLabels(page: Page): Locator {
  return issueSidebar(page)
    .locator('[data-sidebar-group="Labels"]')
    .getByTestId("issue-labels");
}

function sidebarParent(page: Page): Locator {
  return issueSidebar(page)
    .getByRole("region", { name: "Where it sits", exact: true })
    .locator('[data-sidebar-row="Parent"]');
}

type Press = "click" | "Enter" | "tap";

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
  const box = await control.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn while the title is edited`);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.up();
}

async function openInApp(page: Page, key: string): Promise<void> {
  await navigateInApp(page, `/issues/${key}`);
  await expect(
    identityBand(page).getByText(key, { exact: true }),
    `the page did not open ${key}`
  ).toBeVisible();
}

async function expectParentBreadcrumbPaint(
  parent: Locator,
  parentKey: string,
  width: number
): Promise<void> {
  await expect(parent, `the parent link at ${width} px`).toBeVisible();
  await expect(parent, `the parent link at ${width} px`).toBeInViewport();
  const showTitle = width !== IPHONE_13.width;
  const paint = await parent.evaluate(
    (link, { parentKey, showTitle }) => {
      const clip = link.closest("[data-header-ancestor]");
      const title = link.querySelector("[data-breadcrumb-title]");
      const key = link.firstChild;
      if (
        clip === null ||
        title === null ||
        key?.nodeType !== Node.TEXT_NODE ||
        !key.textContent?.startsWith(parentKey)
      ) {
        throw new Error("The parent link has no key, title or clipping box");
      }

      const range = document.createRange();
      range.setStart(key, 0);
      range.setEnd(key, parentKey.length);
      const keyFragments = Array.from(range.getClientRects()).filter((rect) => rect.width > 0);
      range.selectNodeContents(title);
      const titleFragments = Array.from(range.getClientRects()).filter((rect) => rect.width > 0);
      const first = keyFragments[0];
      if (first === undefined || (showTitle && titleFragments.length === 0)) {
        throw new Error("The parent link has no visible text bounds");
      }

      const box = clip.getBoundingClientRect();
      const titleBox = title.getBoundingClientRect();
      const row = showTitle ? [...keyFragments, ...titleFragments] : keyFragments;
      // A text range can be taller than its CSS line box, especially in WebKit.
      const lineHeight = Number.parseFloat(getComputedStyle(link).lineHeight);
      const y = box.top + box.height / 2;
      const right = Math.min(box.right, window.innerWidth);
      const left = Math.max(box.left, 0);
      return {
        titleHidden: titleBox.width <= 1 && titleBox.height <= 1,
        roomForLine: box.height >= lineHeight - 1,
        wraps: row.some((rect) => Math.abs(rect.top - first.top) > 1),
        clipped: row
          .filter((rect) => rect.left < left - 1 || rect.right > right + 1)
          .map((rect) => `${rect.left}-${rect.right} outside ${left}-${right}`),
        covered: row.some((rect) => {
          const inset = Math.min(rect.width / 2, 1);
          return [rect.left + inset, rect.right - inset].some(
            (x) => !link.contains(document.elementFromPoint(x, y))
          );
        }),
      };
    },
    { parentKey, showTitle }
  );
  expect(paint, `the parent breadcrumb's paint at ${width} px`).toEqual({
    titleHidden: !showTitle,
    roomForLine: true,
    wraps: false,
    clipped: [],
    covered: false,
  });
}

// If this test fails because it is brittle, delete it.
test("the header shows issue properties and opens its controls @phone", async ({ browser }) => {
  test.setTimeout(300_000);
  const sidebarScrollport = "[data-issue-sidebar-slot]";
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const desktopProject = test.info().project.name !== "iphone";

    const firstPass = desktopProject ? [IPHONE_13.width, DESKTOP.width] : [IPHONE_13.width];
    for (const [index, width] of firstPass.entries()) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, index === 0);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
      const review = (await openIssueDetails(page)).getByTestId("issue-review");
      await expect(review).toContainText(CONTROL_LABELS.not_requested);
      await expect(review.getByRole("button", { name: "Approve", exact: true })).toHaveCount(0);
    }

    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });

    const widths = desktopProject ? [1440, 1280, 1024, 390] : [390];
    for (const [index, width] of widths.entries()) {
      const previous = widths[index - 1];
      const loaded = previous === undefined || acrossABreakpoint(previous, width);
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, loaded);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
      if (loaded) {
        await expectOpeningLanded(page);
        await focusThePage(page);
      }
      await page.evaluate(() => window.scrollTo(0, 0));

      const header = issueHeader(page);
      const band = identityBand(page);
      const project = band.getByRole("link", { name: HEADER_PROJECT, exact: true });
      const parent = band.getByRole("link", {
        name: `${seeded.parentKey} The parent of the header's issue`,
        exact: true,
      });
      await expect(parent).toHaveAttribute("href", `/issues/${seeded.parentKey}`);
      await expectParentBreadcrumbPaint(parent, seeded.parentKey, width);
      if (width === IPHONE_13.width) {
        await expect(project).toBeHidden();
      } else {
        await expect(project).toBeInViewport();
        await assertWhole(project);
      }
      const inTheHeader: readonly (readonly [string, Locator, (string | RegExp)?])[] = [
        ["the key", band.getByText(seeded.key, { exact: true }), seeded.key],
        ["the copy control", header.getByRole("button", { name: /^Copy issue key / })],
        [
          "the actions menu",
          header.getByRole("button", { exact: true, name: "Issue actions" }),
        ],
        ["Pin", header.getByRole("button", { exact: true, name: "Pin issue" })],
        ["Close", header.getByRole("button", { exact: true, name: "Close issue" })],
        ["the status", header.getByRole("combobox", { name: "Status" })],
        ["the priority", priorityTrigger(page, seeded.key), "P1"],
        ["the count of what waits", waitingCount(page), /^Waiting on you · \d+$/],
      ];
      for (const [name, at, words] of inTheHeader) {
        await expect(at, `${name} is not drawn in the header at ${width} px`).toBeVisible();
        if (words !== undefined) {
          await expect(at, `${name} does not read "${words}" at ${width} px`).toHaveText(words);
        }
        await expect(at, `${name} is outside the ${width} px viewport`).toBeInViewport();
        await assertWhole(at);
      }
      await expect(header.getByRole("button", { name: "Details", exact: true })).toHaveCount(0);
      await expect(headerLabels(page)).toHaveCount(0);
      await expect(labelsLeft(page)).toHaveCount(0);
      await expect(
        header.getByRole("combobox", { name: "Status" }),
        `the status reads otherwise at ${width} px`
      ).toHaveText("In progress");
      await expect(
        header.locator('[role="combobox"][aria-label="Status"] svg[data-status-glyph]'),
        `the status draws another status's rings icon, or none, at ${width} px`
      ).toHaveAttribute("data-status-glyph", "in_progress");

      const issueView = page.locator("[data-issue-page]");
      await expect(
        issueView.locator("h1"),
        `the issue page does not hold one h1 at ${width} px`
      ).toHaveCount(1);
      const title = header.getByRole("heading", { level: 1 });
      await expect(title).toHaveText(MEASURED_TITLE);
      await assertWhole(title);
      await expect(issueView.getByRole("button", { name: "Edit title", exact: true })).toHaveCount(1);
      const issueFacts = issueSidebar(page)
        .getByRole("region", { name: "The row you are on", exact: true })
        .locator(`[data-focused-node="${seeded.key}"]`);
      const factTitles = (await issueFacts.isVisible())
        ? await timesDrawn(issueFacts, MEASURED_TITLE)
        : 0;
      const allTitles = await timesDrawn(issueView, MEASURED_TITLE);
      expect(
        factTitles,
        `the selected issue's facts at ${width} px repeat its title`
      ).toBeLessThanOrEqual(1);
      expect(
        allTitles - factTitles,
        `the page at ${width} px draws ${allTitles} copies, ${factTitles} in the issue's facts`
      ).toBe(1);
      expect(
        await timesDrawn(header, seeded.key),
        `the header does not draw the key once at ${width} px`
      ).toBe(1);

      if (width === DESKTOP.width) {
        await expect(
          header.getByRole("button", { exact: true, name: "Open navigation" }),
          "the navigation's control is drawn beside the rail at 1440 px"
        ).toHaveCount(0);
      }

      const sidebar = await openIssueDetails(page);
      await expect(sidebar).toHaveCount(1);
      for (const [row, text] of [
        ["Assignee", "alice"],
        ["Children", "1 of 3 done"],
        ["All under it", "1 of 3 done"],
      ] as const) {
        const value = sidebar.locator(`[data-sidebar-row="${row}"]`).getByText(text, { exact: true });
        await expect(value, `${row} in the sidebar at ${width} px`).toBeVisible();
        await assertWhole(value, sidebarScrollport);
      }
      const review = sidebar.getByTestId("issue-review");
      for (const name of ["Approve", "Request changes"]) {
        const button = review.getByRole("button", { exact: true, name });
        await expect(button).toBeVisible();
        await assertWhole(button, sidebarScrollport);
        const box = await button.boundingBox();
        expect(
          box?.height ?? 0,
          `${name} is shorter than 24 px at ${width} px`
        ).toBeGreaterThanOrEqual(24 - 0.5);
      }

      const labels = sidebarLabels(page);
      const chips = labels.locator('[data-list-part="labels"]');
      const cap = width === IPHONE_13.width ? 3 : 10;
      await expect(chips).toHaveText(TWENTY_LABELS.slice(0, cap));
      const more = labels.getByRole("button", { name: /^\+\d+, show all 20 labels$/ });
      await expect(more).toHaveText(`+${TWENTY_LABELS.length - cap}`);
      await assertWhole(more, sidebarScrollport);
      await more.click();
      await expect(chips).toHaveText([...TWENTY_LABELS]);
      for (const chip of await chips.all()) await assertWhole(chip, sidebarScrollport);
      await labels.getByRole("button", { name: "Show fewer labels", exact: true }).click();
      await expect(chips).toHaveText(TWENTY_LABELS.slice(0, cap));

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
        await review.getByRole("button", { exact: true, name: "Request changes" }).click();
        const requestChanges = page.getByRole("dialog", { name: "Request changes" });
        await expect(requestChanges, "Request changes opened no dialog at 390 px").toBeVisible();
        expect(
          await requestChanges
            .locator("textarea")
            .evaluate((reason) => getComputedStyle(reason).fontSize),
          "the Request changes dialog's reason box is under 16 px at 390 px"
        ).toBe("16px");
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

      const fold = issueSidebarFold(page);
      if (width === 1024) {
        await fold.click();
        await expect(fold).toHaveAttribute("aria-expanded", "false");
        await expect(sidebar).toBeHidden();
      }
      const actionsControl = header.getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.issue_actions,
      });
      await actionsControl.click();
      await expect(
        actionsControl,
        `the actions control opened no menu at ${width} px`
      ).toHaveAttribute("aria-expanded", "true");
      expect(
        await actionsMenuDrop(page),
        `the actions menu opens over its own control at ${width} px`
      ).toBeGreaterThanOrEqual(-0.5);
      const menuId = await actionsControl.getAttribute("aria-controls");
      if (menuId === null) throw new Error("Issue actions does not name its menu");
      const menu = page.locator(`[id="${menuId}"]`);
      if (width === 1024) {
        const actionHeights = await menu
          .locator("button[data-issue-action]")
          .evaluateAll((buttons) => buttons.map((button) => button.getBoundingClientRect().height));
        expect(actionHeights.length, "the actions menu draws no action at 1024 px").toBeGreaterThan(
          0
        );
        expect(
          actionHeights.filter((height) => height < 44 - 0.5),
          "an action of the actions menu is under 44 px at 1024 px"
        ).toEqual([]);
        const copy = menu.getByRole("button", { name: /^Copy reference\b/ });
        const copyBox = await copy.boundingBox();
        expect(copyBox?.height ?? 0, "the Copy reference icon is under 32 px at 1024 px")
          .toBeGreaterThanOrEqual(32 - 0.5);
      }
      const parentRow = sidebarParent(page);
      await menu.getByRole("button", { exact: true, name: CONTROL_LABELS.edit_parent }).click();
      await expect(actionsControl).toHaveAttribute("aria-expanded", "false");
      await expect(sidebar).toBeVisible();
      if (width === 1024) await expect(fold).toHaveAttribute("aria-expanded", "true");
      const parentInput = parentRow.getByRole("textbox", { name: "Parent", exact: true });
      await expect(parentInput).toHaveValue(seeded.parentKey);
      await expect(parentInput).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(parentInput).toHaveCount(0);
      await expect(
        parentRow.getByRole("button", { name: "Edit parent issue", exact: true })
      ).toBeFocused();
      if (width === IPHONE_13.width) {
        await header.getByRole("button", { exact: true, name: "Open navigation" }).click();
        await expect(
          page.getByRole("dialog"),
          "the navigation's control opened no dialog at 390 px"
        ).toBeVisible();
        await page.keyboard.press("Escape");
      }
    }

    if (desktopProject) {
      await page.setViewportSize(viewportAt(DESKTOP.width));
      const eleven = [...TWENTY_LABELS.slice(0, 10), LONGEST_LABEL];
      const ten = [...TWENTY_LABELS.slice(0, 9), LONGEST_LABEL];
      await patchIssue(seeded.key, { labels: eleven });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await openIssueDetails(page);
      const labels = sidebarLabels(page);
      const chips = labels.locator('[data-list-part="labels"]');
      const more = labels.getByRole("button", { name: "+1, show all 11 labels", exact: true });
      await expect(more).toBeVisible();
      await expect(chips).toHaveText(eleven.slice(0, 10));
      await more.click();
      await expect(chips).toHaveText(eleven);
      await assertWhole(chips.last(), sidebarScrollport);
      await patchIssue(seeded.key, { labels: ten });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(chips).toHaveText(ten);
      await expect(labels.locator("button[data-layout-more]")).toHaveCount(0);
      await assertWhole(chips.last(), sidebarScrollport);
    }

    await page.goto("about:blank");
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await patchIssue(seeded.key, { labels: ["dispatch"] });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(sidebarLabels(page).locator('[data-list-part="labels"]')).toHaveText(["dispatch"]);
    await expect(sidebarLabels(page).locator("button[data-layout-more]")).toHaveCount(0);
    await expect(issueHeader(page).getByTestId("issue-route-unreachable")).toHaveCount(0);

    await gotoIssue(page, `/issues/${seeded.childKeys[0]}/conversation`);
    await expectHeaderDrawn(page);
    await expect(
      issueSidebar(page).locator('[data-sidebar-row="Children"]'),
      "an issue with no children does not say None"
    ).toHaveText(/^Children\s*None$/);

    await patchIssue(seeded.parentKey, { labels: ["dispatch"] });
    await gotoIssue(page, `/issues/${seeded.parentKey}/conversation`);
    await expectHeaderDrawn(page);
    const parentSidebar = await openIssueDetails(page);
    await expect(parentSidebar.locator('[data-sidebar-row="Messages go to"]')).toContainText(
      "role:nobody-holds-this"
    );
    const parentReview = parentSidebar.getByTestId("issue-review");
    await expect(parentReview.getByRole("button", { name: "Approve", exact: true })).toHaveCount(0);
    await expect(parentReview).toContainText(CONTROL_LABELS.not_requested);
    await expect(sidebarLabels(page).locator('[data-list-part="labels"]')).toHaveText(["dispatch"]);
  });
});

// SLOW(>=2s): 7,145 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two more projects and
// If this test fails because it is brittle, delete it.
test("the sidebar lists approval entries and reads the document each step approves", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page) => {
    await createProject({ key: "GATED", name: "Gated" });
    await setGatedSteps("GATED", ["criteria", "spec"]);
    await createProject({ key: "PLAIN", name: "Plain" });

    const root = await createIssue({ project: "GATED", spec: "The plan.", title: "Gated root" });
    await requestApproval(root.primary_artifact_id ?? "", { summary: "Read it." });
    await gotoIssue(page, `/issues/${root.key}/conversation`);
    await expectHeaderDrawn(page);
    const review = await openReview(page);
    const steps = review.getByTestId("issue-approval-steps");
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
    const awaiting = await getArtifact(root.primary_artifact_id ?? "");
    const pinned = (await getAsk(awaiting.approval?.ask_id ?? "")).ask.approval?.version ?? 0;
    expect(pinned, "the approval pins no version of the spec").toBeGreaterThan(0);
    expect(
      (await getArtifactVersion(root.primary_artifact_id ?? "", pinned)).markdown,
      "the document version the approval pins does not resolve to the spec's own text"
    ).toContain("The plan.");
    await approvalEntry(page, "spec").getByRole("button", { exact: true, name: "Approve" }).click();
    await expect
      .poll(async () => (await getArtifact(root.primary_artifact_id ?? "")).approval?.state)
      .toBe("approved");
    await expect(
      approvalEntry(page, "spec").getByRole("button", { exact: true, name: "Approve" })
    ).toHaveCount(0);
    await expect(
      review.getByRole("button", { exact: true, name: "Request changes" }),
      "Review draws Request changes with no request waiting"
    ).toHaveCount(0);

    const verification = await createIssueArtifact(root.key, {
      content: "# Verification\n\nOne check.\n",
      name: "verification.md",
    });
    await requestApproval(verification.artifact.id, { summary: "Read it." });
    await gotoIssue(page, `/issues/${root.key}/conversation`);
    await expectHeaderDrawn(page);
    await openReview(page);
    for (const action of ["Approve", "Request changes"]) {
      await expect(
        approvalEntry(page, "criteria").getByRole("button", { exact: true, name: action }),
        "the Verification document's entry carries no Approve while its request waits"
      ).toBeVisible();
    }
    await expect(
      reviewActions(approvalEntry(page, "spec")),
      "the spec's entry carries actions though no request of it waits"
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
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(verification.artifact.id)).approval?.state)
      .toBe("approved");
    await expect(reviewActions(review)).toHaveCount(0);

    await expect(steps.locator("[data-approval-step]")).toHaveCount(2);
    const plain = await createIssue({ project: "PLAIN", spec: "The plan.", title: "Plain root" });
    await openInApp(page, plain.key);
    await expectHeaderDrawn(page);
    await expect((await openReview(page)).getByTestId("issue-approval-steps")).toHaveCount(0);
    await expect(review).toContainText(CONTROL_LABELS.not_requested);

    const oneChip = async (
      key: string,
      open = (opened: string) => gotoIssue(page, `/issues/${opened}/conversation`)
    ) => {
      await open(key);
      await expectHeaderDrawn(page);
      const childReview = await openReview(page);
      await expect(childReview.getByTestId("issue-approval-steps")).toHaveCount(0);
      await expect(
        childReview.getByText(CONTROL_LABELS.not_requested, { exact: true }),
        `the child's Review draws no "${CONTROL_LABELS.not_requested}"`
      ).toHaveCount(1);
    };
    const gatedChild = await createIssue({
      force: true,
      parent: root.key,
      project: "GATED",
      spec: "The child's plan.",
      title: "Child of the gated root",
    });
    await oneChip(gatedChild.key, (opened) => openInApp(page, opened));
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

    await requestApproval(child.primary_artifact_id ?? "", { summary: "Read it." });
    await gotoIssue(page, `/issues/${child.key}/conversation`);
    await expectHeaderDrawn(page);
    await (await openReview(page)).getByRole("button", { exact: true, name: "Approve" }).click();
    await expect
      .poll(async () => (await getArtifact(child.primary_artifact_id ?? "")).approval?.state)
      .toBe("approved");

    await editArtifact(plain.primary_artifact_id ?? "", {
      ops: [{ find: "The plan.", op: "replace", with: "The plan, written again." }],
    });
    await reviewArtifact(plain.primary_artifact_id ?? "", {
      reason: "Name the rollback path.",
      state: "changes_requested",
    });
    await gotoIssue(page, `/issues/${plain.key}/conversation`);
    await expectHeaderDrawn(page);
    await openReview(page);
    await expect(
      review.getByRole("button", { name: "Changes requested" }),
      "the plain root's spec does not read its changes request"
    ).toBeVisible();
    await expect(
      reviewActions(review),
      "Review draws an action with no request waiting"
    ).toHaveCount(0);
  });
});

// If this test fails because it is brittle, delete it.
test("the header fits the viewport when the typeface does not load @phone", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });

    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect
      .poll(() => typefaceStatuses(page), {
        message: `the document's font set holds no ${TYPEFACE} face that loaded`,
      })
      .toEqual(["loaded"]);
    const address = await typefaceAddress(page);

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
        const fallbackWidths = [IPHONE_13.width, 320, 1024, DESKTOP.width];
        for (const [index, width] of fallbackWidths.entries()) {
          const previous = fallbackWidths[index - 1];
          await openAt(
            without,
            viewportAt(width),
            `/issues/${seeded.key}/conversation`,
            previous === undefined || acrossABreakpoint(previous, width)
          );
          await expectHeaderDrawn(without);
          await expect(issueHeader(without)).toContainText(MEASURED_TITLE);
          await expect
            .poll(() => typefaceStatuses(without), {
              message: `the ${TYPEFACE} face did not fail at ${width} px, so this is not the fallback`,
            })
            .toEqual(["error"]);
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

// SLOW(>=2s): three more issues written with their requests, documents and a decision, a load of
// If this test fails because it is brittle, delete it.
test("the count of what waits is a control that opens Dashboard @phone", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    const pointer: Press = desktopProject ? "click" : "tap";
    for (const [width, how] of (desktopProject
      ? [
          [DESKTOP.width, "click"],
          [IPHONE_13.width, "Enter"],
        ]
      : [[IPHONE_13.width, "tap"]]) as readonly (readonly [number, Press])[]) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, true);
      await expectHeaderDrawn(page);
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

      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation$`));
    }

    const lone = await createIssue({
      force: true,
      project: HEADER_PROJECT,
      spec: "Plan.",
      title: "Lone",
    });
    await requestApproval(lone.primary_artifact_id ?? "", { summary: "Read it." });
    await openAt(page, viewportAt(DESKTOP.width), `/issues/${lone.key}/conversation`, true);
    await expectHeaderDrawn(page);
    await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
    await press(waitingCount(page), pointer);
    await expect(page).toHaveURL(dashboardAddress(lone.key));
    await expect
      .poll(() => focusedTestId(page), {
        message: "the press left the focus off the item of the request that waits",
      })
      .toMatch(/^dashboard-item-approval-/);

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

// SLOW(>=2s): 5,175 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a second person signed in
// If this test fails because it is brittle, delete it.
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

      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(alice);
      await expect(waitingCount(alice)).toHaveText("Waiting on you · 1");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(bob);
      await expect(assigneeTrigger(bob, issue.key)).toHaveText("alice");
      await expect(waitingCount(bob), "a question waiting on alice counts for bob").toHaveCount(0);

      const bobsQuestion = await createAsk(
        issue.key,
        { question: "And who decides it?" },
        { as: "user", login: "bob" }
      );
      expect(await waitingOnPersonOf(bobsQuestion.id)).toBe("alice");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(bob);
      await expect(assigneeTrigger(bob, issue.key)).toHaveText("alice");
      await expect(waitingCount(bob), "bob's own question raised bob's count").toHaveCount(0);
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(alice)).toHaveText("Waiting on you · 2");

      await patchIssue(issue.key, { assignee: "bob" });
      expect(await waitingOnPersonOf(asked.id)).toBe("bob");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(bob)).toHaveText("Waiting on you · 2");
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(alice);
      await expect(assigneeTrigger(alice, issue.key)).toHaveText("bob");
      await expect(
        waitingCount(alice),
        "the count stayed with alice after the issue went to bob"
      ).toHaveCount(0);
    } finally {
      await bobs.close();
    }
  });
});

test("a press on the status straight out of the title's editor lands on the status", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.clock.install();
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const edit = editTitleButton(page);
    const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
    const status = issueHeader(page).getByRole("combobox", { name: "Status" });

    await edit.click();
    await expect(editor).toBeFocused();
    await status.click();
    await expect(
      listOf(status).getByRole("option", { selected: true }),
      "the status opened no list with nothing edited"
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(status, "Escape in the list did not come back to the status").toBeFocused();
    await page.keyboard.press("Escape");

    await edit.click();
    await expect(editor).toBeFocused();
    await editor.pressSequentially("edited ");
    await status.click();
    await expect(
      listOf(status).getByRole("option", { selected: true }),
      "the press out of an edited title landed on nothing"
    ).toBeFocused();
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
    await expect(status, "the status picked while the title saved was not drawn").toHaveText(
      "Testing"
    );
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
    await spendPageClock(
      page,
      500,
      () => statusWrites,
      1,
      "the status picked while the title saved was not written once"
    );
    page.off("request", countStatusWrite);
    await page.unroute(held);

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

// SLOW(>=2s): 20.4 s on chromium and 11.9 s on iphone (one worker on the two CPUs of an issue
// If this test fails because it is brittle, delete it.
test("the press that ends a title edit reaches the control under it @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const tap = test.info().project.name === "iphone";
    const widths = tap ? [IPHONE_13.width] : [DESKTOP.width, IPHONE_13.width];
    for (const [index, width] of widths.entries()) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, index === 0);
      await expectHeaderDrawn(page);
      const [twoLines, threeLines] = await titlesOfLines(page, [2, 3]);
      const titles = { 2: twoLines, 3: threeLines };
      for (const lines of [2, 3] as const) {
        const title = titles[lines];
        await patchIssue(seeded.key, { title });
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectHeaderDrawn(page);
        const heading = issueHeader(page).getByRole("heading", { level: 1 });
        await expect(heading).toHaveText(title);
        await editTitleButton(page).click();
        const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
        await expect(editor).toBeFocused();
        const drawnLines = await editor.evaluate((box) =>
          Math.round(
            (box.getBoundingClientRect().height - 2) /
              Number.parseFloat(getComputedStyle(box).lineHeight)
          )
        );
        expect
          .soft(drawnLines, `the editor draws the ${lines}-line title in another number of lines`)
          .toBe(lines);
        await pressOutOfTheEdit(page, waitingCount(page), "the count", tap);
        await expect(
          page,
          `the press out of a ${lines}-line title's edit at ${width} px landed on nothing`
        ).toHaveURL(dashboardAddress(seeded.key));

        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectHeaderDrawn(page);
        await editTitleButton(page).click();
        await expect(editor).toBeFocused();
        const status = issueHeader(page).getByRole("combobox", { name: "Status" });
        await pressOutOfTheEdit(page, status, "the status", tap);
        await expect(
          status,
          `the press out of a ${lines}-line title's edit at ${width} px did not reach the status`
        ).toHaveAttribute("aria-expanded", "true");
        await expect(
          listOf(status).getByRole("option", { selected: true }),
          `the press out of a ${lines}-line title's edit at ${width} px left the focus outside the list`
        ).toBeFocused();
        await page.keyboard.press("Escape");

        if (width === DESKTOP.width && lines === 3) {
          const edit = editTitleButton(page);
          await edit.focus();
          await expect(edit).toBeFocused();
          await page.keyboard.press("Enter");
          await expect(editor).toBeFocused();
          await page.keyboard.press("Enter");
          await expect(editor).toHaveCount(0);
          await expect
            .poll(() => heading.evaluate((title) => getComputedStyle(title).webkitLineClamp), {
              message:
                "the title stayed unclamped after a keyboard edit that followed a pressed one",
            })
            .toBe("2");
        }
      }
    }
  });
});

async function expectThePagesColours(
  button: Locator,
  colorScheme: "light" | "dark"
): Promise<void> {
  await expect(button, "a button without the shared button's palette mark").toHaveAttribute(
    "data-palette",
    "page"
  );
  await expectPageControlColours(button, colorScheme);
}

async function expectPageControlColours(
  button: Locator,
  colorScheme: "light" | "dark"
): Promise<void> {
  const looks = () =>
    button.evaluate((element) => {
      const probe = document.createElement("span");
      probe.style.cssText =
        "color: var(--color-page-muted); background: var(--color-page-paper); border: 1px solid var(--color-page-line)";
      document.body.append(probe);
      const look = (one: Element) => {
        const { backgroundColor, borderTopColor, color } = getComputedStyle(one);
        return { backgroundColor, borderTopColor, color };
      };
      const read = { drawn: look(element), page: look(probe) };
      probe.remove();
      return read;
    });
  const { page: own } = await looks();
  await expect
    .poll(
      async () => (await looks()).drawn,
      `a button without the page's colours in ${colorScheme}`
    )
    .toEqual(own);
}

// SLOW(>=2s): seeds an issue, loads its page once, reads both colour schemes and opens the navigation.
test("on a phone Open navigation is the shared small button, in the page's colours and the size of the button beside it @phone", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.setViewportSize(IPHONE_13);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const button = issueHeader(page).getByRole("button", { exact: true, name: "Open navigation" });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectThePagesColours(button, colorScheme);
    }
    const actions = issueHeader(page).getByRole("button", {
      exact: true,
      name: CONTROL_LABELS.issue_actions,
    });
    const box = async (drawn: Locator) => {
      const read = await drawn.boundingBox();
      if (read === null) throw new Error("the header's button is not drawn");
      return { height: read.height, width: read.width };
    };
    expect(await box(button), "Open navigation is not the size of the button beside it").toEqual(
      await box(actions)
    );
    expect(await box(button.locator("svg")), "its icon is not as high as small words").toEqual({
      height: 12,
      width: 12,
    });
    await button.focus();
    await page.keyboard.press("Enter");
    const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
    await expect(navigation).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(navigation).toBeHidden();
    await expect(button, "the focus did not come back to Open navigation").toBeFocused();
  });
});

test("Keys and the sidebar label editor use the page's colours", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.setViewportSize(viewportAt(1024));
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await openIssueDetails(page);
      await expectThePagesColours(
        filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }),
        colorScheme
      );
      await expectPageControlColours(
        sidebarLabels(page).getByRole("button", {
          exact: true,
          name: `${CONTROL_LABELS.add_label} ${CONTROL_LABELS.control_name_to} ${seeded.key}`,
        }),
        colorScheme
      );
    }
  });
});

for (const font of [16, 24]) {
  test(`a press at a side edge of the title's open editor moves the caret to that end of the line, with the browser's font at ${font} px`, async ({
    browser,
  }) => {
    await phase(browser, seedHeader, async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await setDefaultFont(page, font);
      const heading = issueHeader(page).getByRole("heading", { level: 1 });
      const title = await heading.innerText();
      const frame = await heading.boundingBox();
      const key = await identityBand(page)
        .getByText(HEADER_PROJECT, { exact: true })
        .first()
        .boundingBox();
      if (frame === null || key === null) throw new Error("the header is not drawn");
      expect(frame.x + 1 + font / 4, "the title does not start below its key").toBeCloseTo(key.x);
      const middle = frame.y + frame.height / 2;

      await editTitleButton(page).click();
      const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
      await expect(editor).toBeFocused();
      const caret = () => editor.evaluate((box: HTMLTextAreaElement) => box.selectionStart);
      await page.keyboard.press("Home");
      await expect.poll(caret).toBe(0);
      await page.mouse.click(frame.x + frame.width - 1.5, middle);
      await expect(editor, "a press at the right edge closed the editor").toBeFocused();
      await expect.poll(caret, "the press at the right edge left the caret").toBe(title.length);
      await page.mouse.click(frame.x + 1.5, middle);
      await expect(editor, "a press at the left edge closed the editor").toBeFocused();
      await expect.poll(caret, "the press at the left edge left the caret").toBe(0);
    });
  });
}

// SLOW(>=2s): 6.5 s (one worker on the two CPUs of an issue pod, at 16b96e0b): two loads, a
// If this test fails because it is brittle, delete it.
test("the title is clamped again after a key ends an edit whose words the reader dragged", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const title = await titleOfLines(page, 3);
    await patchIssue(seeded.key, { title });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const heading = issueHeader(page).getByRole("heading", { level: 1 });
    const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
    await expect(heading).toHaveText(title);
    await editTitleButton(page).click();
    await expect(editor).toBeFocused();

    await editor.selectText();
    const box = await editor.boundingBox();
    if (box === null) throw new Error("the title's editor is not drawn while it is focused");
    const from = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    const heard = await page.evaluateHandle(() => {
      const events: string[] = [];
      for (const type of ["dragstart", "pointercancel", "dragend", "mouseup", "click"]) {
        window.addEventListener(type, () => events.push(type), true);
      }
      return events;
    });
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
    await page.mouse.move(from.x, from.y + 240, { steps: 8 });
    await page.mouse.up();
    await expect
      .poll(() => heard.jsonValue(), { message: "the press on the selected words made no drag" })
      .toContain("dragend");
    const events = await heard.jsonValue();
    for (const release of ["mouseup", "click"]) {
      expect(events, `the drag of the selected words sent its press's ${release}`).not.toContain(
        release
      );
    }

    await expect(editor, "the drag of the title's words moved the focus").toBeFocused();
    await page.keyboard.press("Enter");
    await expect(editor).toHaveCount(0);
    await expect(heading, "the drop of the title's words changed the title").toHaveText(title);
    await expect
      .poll(() => heading.evaluate((element) => getComputedStyle(element).webkitLineClamp), {
        message: "the title stayed unclamped after a key ended an edit whose words were dragged",
      })
      .toBe("2");
  });
});

// SLOW(>=2s): 3,910 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three loads, seven writes
// If this test fails because it is brittle, delete it.
test("the header's keys and the palette reach their controls", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    await page.setViewportSize({ height: 900, width: 1024 });
    const issuePath = `/api/v1/issues/${key}`;
    const refused = `**${issuePath}`;
    const refusal = { code: "ISSUE_INPUT", error: "Dispatch refused the priority" };
    await page.route(refused, async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.continue();
        return;
      }
      await route.fulfill({ json: refusal, status: 400 });
    });
    const priorityResponse = () =>
      page.waitForResponse(
        (response) =>
          response.request().method() === "PATCH" && new URL(response.url()).pathname === issuePath
      );
    const expectRefusedPriority = async (value: 2 | 3) => {
      const response = await priorityResponse();
      const request = response.request().postDataJSON();
      expect(request).toEqual({ priority: value });
      expect(response.status(), `the P${value} write bypassed the refusal`).toBe(400);
      const answer = await response.json();
      expect(answer).toEqual(refusal);
      return { request, status: response.status(), answer };
    };
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);
    const header = issueHeader(page);
    const priority = priorityTrigger(page, key);
    const status = header.getByRole("combobox", { name: "Status" });
    const patched: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH") patched.push(new URL(request.url()).pathname);
    });

    await page.keyboard.press("p");
    await expect(priority, "p did not put the focus on the priority").toBeFocused();
    await page.keyboard.press("Escape");
    await expect.poll(() => onBody(page)).toBe(true);
    await page.keyboard.press("s");
    await expect(status, "s did not put the focus on the status").toBeFocused();
    await page.keyboard.press("Escape");
    await expect.poll(() => onBody(page)).toBe(true);
    expect(patched, "a key that focuses a control wrote the issue").toEqual([]);

    const failure = header
      .getByRole("alert")
      .filter({ hasText: `Could not update the priority of ${key}.` });
    const [keyboardRefusal] = await Promise.all([
      expectRefusedPriority(2),
      page.keyboard.press("2").then(() => expect(failure).toHaveCount(1)),
    ]);
    await expect(failure).toBeVisible();
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    const keyboardAlert = await failure.ariaSnapshot();
    const [pickerRefusal] = await Promise.all([
      expectRefusedPriority(3),
      pickFromList(priority, "P3"),
    ]);
    await expect(failure).toHaveCount(1);
    await expect(failure).toBeVisible();
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    const pickerAlert = await failure.ariaSnapshot();
    await expect.poll(() => getIssue(key)).toMatchObject({ priority: 1 });
    await page.unroute(refused);
    const [retried] = await Promise.all([
      priorityResponse(),
      failure.getByRole("button", { name: "Retry" }).click(),
    ]);
    expect(retried.request().postDataJSON()).toEqual({ priority: 3 });
    expect(retried.ok(), "Retry did not save the refused priority").toBe(true);
    await expect(failure).toHaveCount(0);
    await expect(priority).toHaveText("P3");
    await expect.poll(() => getIssue(key)).toMatchObject({ priority: 3 });
    await test.info().attach("priority refusal and retry", {
      body: JSON.stringify({
        method: retried.request().method(),
        path: new URL(retried.url()).pathname,
        keyboard: { ...keyboardRefusal, alert: keyboardAlert },
        picker: { ...pickerRefusal, alert: pickerAlert },
        retry: { request: retried.request().postDataJSON(), status: retried.status() },
      }),
      contentType: "application/json",
    });
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);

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
    const unpin = header.getByRole("button", { name: CONTROL_LABELS.unpin_issue, exact: true });
    await expect(unpin).toHaveAttribute("aria-pressed", "true");
    expect((await pinned).ok()).toBe(true);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(priority).toHaveText("P2");
    await expect(unpin).toHaveAttribute("aria-pressed", "true");
    await expectOpeningLanded(page);
    await focusThePage(page);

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

    await expect(edit, "Enter dropped the focus out of the header").toBeFocused();
    const sidebar = issueSidebar(page);
    const fold = issueSidebarFold(page);
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await expect(sidebar).toBeHidden();
    await page.keyboard.press("Shift+M");
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(sidebar).toBeVisible();
    await framesDrawn(page, 2);
    await expect(edit, "opening issue properties moved focus from Edit title").toBeFocused();

    await page.keyboard.press("Shift+M");
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await expect(sidebar).toBeHidden();
    await framesDrawn(page, 2);
    await expect(editor, "folding issue properties opened the title's editor").toHaveCount(0);
    await expect(edit, "folding issue properties moved focus from Edit title").toBeFocused();
    await page.keyboard.press("x");
    await focusThePage(page);
    expect(
      (await getIssue(key)).title,
      "toggling issue properties changed the title"
    ).toBe("The header's issue");

    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    const close = actions.getByRole("option", { name: "Close issue", exact: true });
    await expect(close).toBeVisible();
    await expect(actions.getByRole("option", { name: "Set priority P2" })).toBeVisible();
    await expect(actions.getByRole("option", { name: "Reopen issue" })).toHaveCount(0);
    await page.keyboard.press("Escape");
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, "Escape did not close the palette").toHaveCount(0);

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
    await closeOpenChildren(seeded);

    await focusThePage(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    await close.click();
    await expect(palette, "Close issue did not close the palette").toHaveCount(0);
    await expect.poll(() => getIssue(key).then((read) => read.status)).toBe("done");
    await expect(priority, "the closed issue's priority takes input").toBeDisabled();
    await expect(header.getByRole("status"), "the close is still being saved").toHaveCount(0);
    await focusThePage(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    const reopen = actions.getByRole("option", { name: "Reopen issue" });
    await expect(reopen, "the closed issue's palette offers no Reopen issue").toBeVisible();
    await expect(close).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Set priority P2" })).toHaveCount(0);
    await reopen.click();
    await expect(palette, "Reopen issue did not close the palette").toHaveCount(0);
    await expect.poll(() => getIssue(key).then((read) => read.status)).toBe("backlog");
  });
});

async function openScrollingPage(page: Page, key: string, width: number): Promise<void> {
  await openAt(page, { height: 420, width }, `/issues/${key}/conversation`, true);
  await expectHeaderDrawn(page);
  await expectOpeningLanded(page);
  await focusThePage(page);
  await page.evaluate(() => {
    const page = document.querySelector("[data-issue-page]");
    if (page instanceof HTMLElement) page.style.minHeight = "2000px";
    window.scrollTo(0, 0);
  });
  await nextFrames(page);
}

for (const width of [IPHONE_13.width, 1366]) {
  // SLOW(>=2s): the header's seed and a load of the issue on a touch screen
  test(`on a touch screen ${width} px wide Status takes a press over 44 px and covers no control above or below it`, async ({
    browser,
  }) => {
    const seeded = await seedHeader();
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: viewportAt(width),
    });
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      expect(
        await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
        "UNKNOWN: the window has no touch screen, so no press area stands"
      ).toBe(true);
      const status = issueHeader(page).getByRole("combobox", { name: "Status" });
      const readPressArea = () =>
        status.evaluate((pill, height) => {
          const { left, right, top, bottom } = pill.getBoundingClientRect();
          const middle = (top + bottom) / 2;
          const covered: string[] = [];
          let near = 0;
          for (const other of document.querySelectorAll("a, button")) {
            const box = other.getBoundingClientRect();
            if (other === pill || !other.checkVisibility() || box.width === 0) continue;
            if (Math.min(right, box.right) - Math.max(left, box.left) < 1) continue;
            near += 1;
            const over =
              Math.min(middle + height / 2, box.bottom) - Math.max(middle - height / 2, box.top);
            if (over > 0.5) {
              covered.push(`${other.getAttribute("aria-label") ?? other.textContent}: ${over} px`);
            }
          }
          const missed: number[] = [];
          for (let away = 1 - height / 2; away < height / 2; away += 1) {
            const hit = document.elementFromPoint((left + right) / 2, middle + away);
            if (!pill.contains(hit)) missed.push(away);
          }
          return { covered, missed, near };
        }, 44);
      const clear = { covered: [], missed: [], near: expect.any(Number) };
      const apart = await readPressArea();
      expect.soft(apart, "the press area with the line at its full width").toEqual(clear);
      expect(apart.near, "UNKNOWN: no control stands over or under Status").toBeGreaterThan(1);

      const tap = async (edge: "the title's last" | "the area's first" | "the area's last") => {
        const pill = await status.boundingBox();
        const title = await editTitleButton(page).boundingBox();
        if (pill === null || title === null) throw new Error("the header lost a control");
        const middle = pill.y + pill.height / 2;
        const y = {
          "the area's first": middle - 21,
          "the area's last": middle + 21,
          "the title's last": title.y + title.height - 1,
        }[edge];
        await page.touchscreen.tap(pill.x + pill.width / 2, y);
      };
      await tap("the title's last");
      const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
      await expect.soft(editor, "a tap on the title's lower edge edits no title").toBeFocused();
      await page.keyboard.press("Escape");
      await expect(editor).toHaveCount(0);
      for (const edge of ["the area's first", "the area's last"] as const) {
        await tap(edge);
        await expect
          .soft(status, `a tap on ${edge} pixel opens no list`)
          .toHaveAttribute("aria-expanded", "true");
        await page.keyboard.press("Escape");
        await expect(status).toHaveAttribute("aria-expanded", "false");
      }

      await status.evaluate((pill) => {
        const line = pill.closest<HTMLElement>('[data-testid="issue-state-actions"]');
        if (line === null) throw new Error("Status stands in no properties line");
        const right = Number.parseFloat(getComputedStyle(line).paddingRight);
        const width = pill.getBoundingClientRect().right - line.getBoundingClientRect().left;
        line.style.maxWidth = `${Math.ceil(width + right)}px`;
      });
      await nextFrames(page);
      expect
        .soft(await readPressArea(), "the press area with the next control on a line under it")
        .toEqual(clear);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): 3,328 ms on chromium and 1,642 ms on iphone (one worker, Job e2e-rows-rdf2g at
// If this test fails because it is brittle, delete it.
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

      await expect
        .poll(async () => (await stickyReading(page))?.condensed, {
          message: `the band is stuck with the page at its top at ${width} px`,
        })
        .toBe(false);
      const top = await stickyReading(page);
      if (top === null) throw new Error(`the page draws no header at ${width} px`);
      expect(top.shadow, `the band draws a shadow at the top at ${width} px`).toBe("none");
      const type = [top.title.weight, top.title.size, top.title.line, top.title.spacing];
      expect(type, `the title's type at ${width} px with the page at its top`).toEqual(
        wide
          ? ["600", "22px", "29px", `${(22 * -0.012).toFixed(3)}px`]
          : ["600", "20px", "26px", `${(20 * -0.012).toFixed(2)}px`]
      );
      if (width === DESKTOP.width) expect(top.title.clamp).toBe("2");
      if (width === IPHONE_13.width) {
        expect(top.title.clamp).toBe("none");
        expect(
          Math.abs(top.title.wordsWidth - 362),
          "the title's words are not 362 px wide"
        ).toBeLessThanOrEqual(1);
      }
      expect(
        top.properties.top,
        "the properties line is not under the title"
      ).toBeGreaterThanOrEqual(top.block.bottom - 1);

      await page.evaluate(() => window.scrollTo(0, 320));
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
      const scrolled = await stickyReading(page);
      if (scrolled === null) throw new Error("the header left the page as it scrolled");
      expect(
        [scrolled.title.weight, scrolled.title.size, scrolled.title.line, scrolled.title.spacing],
        `the title's type changed as the page scrolled at ${width} px`
      ).toEqual(type);
      if (wide) {
        expect(Math.abs(scrolled.block.top), "the band left the top").toBeLessThanOrEqual(1);
        expect(scrolled.block.height, "the band that stays is not 63 px").toBeGreaterThanOrEqual(
          62
        );
        expect(scrolled.block.height, "the band that stays is not 63 px").toBeLessThanOrEqual(64);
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

// SLOW(>=2s): 2,078 ms on chromium and 1,391 ms on iphone (one worker, Job e2e-rows-rdf2g at
// If this test fails because it is brittle, delete it.
test("the header draws the words of its two counts as a reader reads them @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const widths =
      test.info().project.name !== "iphone" ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width];
    for (const width of widths) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, true);
      await expectHeaderDrawn(page);
      await expect(waitingCount(page)).toHaveText(/^Waiting on you \(\d+\)$/);
      const count = ((await waitingCount(page).textContent()) ?? "").replace(/\s+/g, " ").trim();
      expect
        .soft(
          await drawnWords(waitingCount(page)),
          `the count of what waits draws other words at ${width} px`
        )
        .toBe(count);
      await expect(labelsLeft(page)).toHaveText(/^\+\d+ labels?$/);
      const left = ((await labelsLeft(page).textContent()) ?? "").replace(/\s+/g, " ").trim();
      expect
        .soft(
          await drawnWords(labelsLeft(page)),
          `the labels' count draws other words at ${width} px`
        )
        .toBe(left);
    }
  });
});

const LONG_LOGIN = "dana@example.dev";

// If this test fails because it is brittle, delete it.
test("the sidebar shows whole-tree progress and approvals on a large gated root @phone", async ({
  browser,
}) => {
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
            await openAt(page, viewportAt(width), `/issues/${root.key}/conversation`, true);
            await expectHeaderDrawn(page);
            const review = await openReview(page);
            await expect(review.getByTestId("issue-approval-steps")).toBeVisible();
            await expect(issueSidebar(page).locator('[data-sidebar-row="All under it"]')).toContainText(
              "3 of 24 done"
            );
            if (waiting) await expect(waitingCount(page)).toHaveText("Waiting on you · 1");
          }
        }
      } finally {
        await context.close();
      }
    }
  );
});

function framesDrawn(page: Page, frames: number): Promise<void> {
  return page.evaluate((frames) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const next = (left: number) =>
      left === 0 ? resolve() : requestAnimationFrame(() => next(left - 1));
    next(frames);
    return promise;
  }, frames);
}

// SLOW(>=2s): 2,088 frames - four at each of 261 widths of the line, at two viewport widths -
// If this test fails because it is brittle, delete it.
test("the labels' count names every label the line leaves out, at every width of the line", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    for (const width of [DESKTOP.width, 1024]) {
      if (width !== DESKTOP.width) await resizeTo(page, viewportAt(width));
      await expectHeaderDrawn(page);
      await expect(labelsLeft(page)).toBeVisible();
      const read = await labelsReading(page);
      const wrong = await propertiesLine(page).evaluate(
        async (line, { labels, read }) => {
          const full = line.getBoundingClientRect().width;
          const wrong: string[] = [];
          for (let by = 0; by <= 260; by += 1) {
            line.style.maxWidth = `${full - by}px`;
            for (let frames = 0; frames < 4; frames += 1) {
              const drawn = Promise.withResolvers<void>();
              requestAnimationFrame(() => drawn.resolve());
              await drawn.promise;
            }
            const { cut, left, whole } = read(line);
            if (whole + left !== labels || cut.length > 0) {
              wrong.push(
                `${(full - by).toFixed(0)} px: ${whole} drawn whole, ${cut.length} cut, the count names ${left}, of ${labels}`
              );
            }
          }
          line.style.maxWidth = "";
          return wrong;
        },
        { labels: TWENTY_LABELS.length, read }
      );
      expect
        .soft(wrong, `the labels' count does not name the labels left out at ${width} px`)
        .toEqual([]);
    }
  });
});

// SLOW(>=2s): 3,146 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a second context signed in
// If this test fails because it is brittle, delete it.
test("the labels' count names every label the line does not draw whole after the typeface loads", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const address = await typefaceAddress(page);

    const held = await asUser(browser, "alice");
    try {
      await withIssuePage(held, "alice");
      const file = Promise.withResolvers<void>();
      await held.route(address, async (route) => {
        await file.promise;
        await route.fallback();
      });
      const swapping = await held.newPage();
      await swapping.setViewportSize(DESKTOP);
      await gotoIssue(swapping, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(swapping);
      await expect(labelsLeft(swapping)).toBeVisible();
      await expect
        .poll(() => typefaceStatuses(swapping), {
          message: `the ${TYPEFACE} face is not waiting for its file`,
        })
        .toEqual(["loading"]);

      await holdLabelsAtTheirChips(swapping);
      const labelsOnceDrawn = async () => {
        await framesDrawn(swapping, 4);
        return labelsAgainstTheCount(swapping);
      };
      const inTheFallback = await settledValue("the labels in the fallback", labelsOnceDrawn);
      expect(inTheFallback.whole, "the line draws no label in the fallback").toBeGreaterThan(0);
      expect(inTheFallback.cut, "a label is cut in the fallback").toEqual([]);
      expect(
        inTheFallback.whole + inTheFallback.left,
        `in the fallback ${inTheFallback.whole} labels are drawn whole and the count names ${inTheFallback.left}`
      ).toBe(TWENTY_LABELS.length);

      file.resolve();
      await expect
        .poll(() => typefaceStatuses(swapping), {
          message: `the ${TYPEFACE} face did not load once its file was let go`,
        })
        .toEqual(["loaded"]);
      const inTheFace = await settledValue("the labels in the loaded face", labelsOnceDrawn);
      expect(inTheFace.cut, `a label is cut once ${TYPEFACE} has loaded`).toEqual([]);
      expect(
        inTheFace.whole + inTheFace.left,
        `once ${TYPEFACE} has loaded ${inTheFace.whole} labels are drawn whole and the count names ${inTheFace.left}`
      ).toBe(TWENTY_LABELS.length);
      expect(
        inTheFace.left,
        `the face pushed no label off the line: the count names ${inTheFace.left} once ${TYPEFACE} has loaded and ${inTheFallback.left} in the fallback`
      ).toBeGreaterThan(inTheFallback.left);
    } finally {
      await held.close();
    }
  });
});

// SLOW(>=2s): 1,477 to 1,896 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): 2,085 ms in one of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319 (1,573 and
// If this test fails because it is brittle, delete it.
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
    const status = issueHeader(page).getByRole("combobox", { name: "Status" });
    await expect(status).toHaveText("In progress");
    const statusFocused = () => status.evaluate((control) => control === document.activeElement);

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
    const step = async (row: string) => {
      await page.keyboard.press("ArrowDown");
      await expect(
        listOf(status).getByRole("option", { exact: true, name: row }),
        `an arrow key did not reach ${row} in the list of the status`
      ).toBeFocused();
    };
    await step("In progress");
    await step("Testing");
    expect(writes, "an arrow key wrote a status").toEqual([]);
    await page.keyboard.press("Enter");
    await expect(status).toHaveText("Testing");
    await expect(status).toBeFocused();
    await framesDrawn(page, 2);
    expect(
      await statusFocused(),
      "a keyboard pick of the status moved the focus off the status"
    ).toBe(true);

    await step("Testing");
    await step("Needs review");
    await page.keyboard.press("Enter");
    await expect(status, "a second pick while the status saved picked nothing").toHaveText(
      "Needs review"
    );
    await expect(status).toBeFocused();
    await framesDrawn(page, 2);
    expect(
      await statusFocused(),
      "a second keyboard pick of the status moved the focus off the status"
    ).toBe(true);

    await page.keyboard.press("Escape");
    await expect
      .poll(() => onBody(page), { message: "Escape did not leave the status while it saved" })
      .toBe(true);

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

interface TabWalk {
  readonly controls: readonly {
    readonly margin: string;
    readonly name: string;
    readonly top: number;
  }[];
  readonly focused: number;
  readonly scrolled: number;
}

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

// SLOW(>=2s): 3,657 ms on chromium and 2,183 ms on iphone with four workers (CI run
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): 2,831 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a load at 1440 px and at
// If this test fails because it is brittle, delete it.
test("the header returns focus after menu Escape and Close, and keeps it after Pin and Unpin", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const session = "e2e-header-keyboard-reader";
    const reader = "Header keyboard reader";
    await setLiveSessions([{ session_id: session, title: reader }]);
    await setInterests([
      { session_id: session, topics: [`notifications.dispatch.issue.${seeded.key}.>`] },
    ]);
    const header = issueHeader(page);
    const copyKey = header
      .getByRole("navigation", { name: "Tree", exact: true })
      .getByRole("button", { name: new RegExp(`^Copy issue key ${seeded.key}(?: |$)`) });
    const close = header.getByRole("button", { exact: true, name: CONTROL_LABELS.close_issue });
    const trigger = header.getByRole("button", {
      exact: true,
      name: CONTROL_LABELS.issue_actions,
    });
    for (const width of [DESKTOP.width, IPHONE_13.width]) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, true);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
      await focusThePage(page);

      await copyKey.focus();
      await expect(copyKey).toBeFocused();
      await page.keyboard.press("Tab");

      for (const [name, next, pressed] of [
        ["Pin issue", "Unpin issue", "true"],
        ["Unpin issue", "Pin issue", "false"],
      ] as const) {
        const pin = header.getByRole("button", { name, exact: true });
        await expect(pin).toBeEnabled();
        await expect(pin, `the pin control in the Tab order at ${width} px`).toBeFocused();
        const written = page.waitForResponse(
          (response) =>
            response.request().method() === "PUT" &&
            new URL(response.url()).pathname === `/api/v1/me/issues/${seeded.key}/state`
        );
        await page.keyboard.press("Enter");
        expect((await written).ok(), `${name} by Enter at ${width} px`).toBe(true);
        await expect(trigger).toHaveAttribute("aria-expanded", "false");
        const toggled = header.getByRole("button", { name: next, exact: true });
        await expect(toggled).toHaveAttribute("aria-pressed", pressed);
        await framesDrawn(page, 2);
        await expect(toggled, `${name} by Enter at ${width} px`).toBeFocused();
      }

      await page.keyboard.press("Tab");
      await expect(close, `Tab from Pin at ${width} px`).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(trigger, `Tab from Close at ${width} px`).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(trigger).toHaveAttribute("aria-expanded", "true");
      const menuId = await trigger.getAttribute("aria-controls");
      if (menuId === null) throw new Error("Issue actions does not name its menu");
      const menu = page.locator(`[id="${menuId}"]`);
      const parent = menu.getByRole("button", { name: CONTROL_LABELS.edit_parent, exact: true });
      await page.keyboard.press("Tab");
      await expect(parent, `Tab into Issue actions at ${width} px`).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
      await framesDrawn(page, 2);
      await expect(trigger, `Escape out of the menu at ${width} px`).toBeFocused();

      const agents = header.getByRole("region", { name: "Subscribed agents" });
      await expect(agents).toBeHidden();
      await page.keyboard.press("Enter");
      await expect(trigger).toHaveAttribute("aria-expanded", "true");
      const following = menu.getByRole("button", { name: "Agents following 1", exact: true });
      await expect(following).toBeVisible();
      await page.keyboard.press("Tab");
      await expect(parent).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(following, `Tab to Agents following at ${width} px`).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(agents.getByText(reader, { exact: true })).toBeVisible();
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
      await framesDrawn(page, 2);
      await expect(trigger, `Agents following by Enter at ${width} px`).toBeFocused();
    }

    await closeOpenChildren(seeded);
    await page.keyboard.press("Shift+Tab");
    await expect(close, "Shift+Tab from Issue actions to Close issue").toBeFocused();
    await page.keyboard.press("Enter");
    await expect(header.getByText(STATE_LINES.closed, { exact: true })).toBeVisible();
    await framesDrawn(page, 2);
    await expect(
      trigger,
      "Close issue by Enter did not return focus to Issue actions"
    ).toBeFocused();
  });
});

async function expectFocusInSight(page: Page, menuId: string, message: string): Promise<void> {
  const keptFromSight = async (): Promise<string[]> => {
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

// SLOW(>=2s): 1,333 to 1,941 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// If this test fails because it is brittle, delete it.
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
    const menuId = await trigger.getAttribute("aria-controls");
    if (menuId === null) throw new Error("the actions control names no menu");
    const actions = page.locator(`[id="${menuId}"] button:enabled`);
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
    await page.keyboard.press("Tab");
    await expect(
      trigger,
      "the menu stayed open once Tab took the focus out of it at 390 px"
    ).toHaveAttribute("aria-expanded", "false");
    await expectFocusInSight(page, menuId, "the first Tab out of the menu left the focus unseen");
    for (const [what, target] of [
      ["Edit title", editTitleButton(page)],
      ["the Status select", header.getByRole("combobox", { name: "Status" })],
    ] as const) {
      let reached = false;
      for (let press = 1; press <= 6 && !reached; press += 1) {
        await page.keyboard.press("Tab");
        await expectFocusInSight(page, menuId, `Tab ${press} toward ${what} left the focus unseen`);
        reached = await target.evaluate((element) => element === document.activeElement);
      }
      expect(reached, `six Tabs did not take the focus on to ${what} at 390 px`).toBe(true);
    }
  });
});

async function openLabelsByKeyboard(page: Page): Promise<Locator> {
  await openIssueDetails(page);
  const labels = sidebarLabels(page);
  const toggle = labels.locator("button[data-layout-more]");
  await expect(toggle, "twenty labels draw no reveal control").toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await toggle.focus();
  await expect(toggle).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(toggle).toHaveAccessibleName("Show fewer labels");
  await expect(toggle).toBeFocused();
  await expect(labels.locator('[data-list-part="labels"]')).toHaveText([...TWENTY_LABELS]);
  return toggle;
}

// SLOW(>=2s): 2,053 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a load with twenty labels,
// If this test fails because it is brittle, delete it.
test("removing a focused label reveal gives focus to Edit labels", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const toggle = await openLabelsByKeyboard(page);
    await patchIssue(seeded.key, { labels: ["dispatch"] });
    await expect(toggle, "one label still draws the reveal control").toHaveCount(0);
    await expect(sidebarLabels(page).locator('[data-list-part="labels"]')).toHaveText(["dispatch"]);
    await expect(
      sidebarLabels(page).getByRole("button", { name: "Edit labels", exact: true })
    ).toBeFocused();
  });
});

// SLOW(>=2s): 1,644 to 2,040 ms in nine one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319,
// If this test fails because it is brittle, delete it.
test("Escape from Search gives focus to Edit labels when the reveal control went away", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const toggle = await openLabelsByKeyboard(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, "the palette did not open from the Labels reveal").toBeVisible();
    await expect
      .poll(() => palette.evaluate((dialog) => dialog.contains(document.activeElement)), {
        message: "the palette took no focus as it opened",
      })
      .toBe(true);
    await expect(toggle).toHaveCount(1);
    await patchIssue(seeded.key, { labels: ["dispatch"] });
    await expect(toggle, "one label still draws the reveal control").toHaveCount(0);
    await expect(palette).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    await expect(issueSidebar(page), "Escape in the palette hid the sidebar").toBeVisible();
    await expect(sidebarLabels(page).locator('[data-list-part="labels"]')).toHaveText(["dispatch"]);
    await expect(
      sidebarLabels(page).getByRole("button", { name: "Edit labels", exact: true })
    ).toBeFocused();
  });
});

// If this test fails because it is brittle, delete it.
test("clearing the parent while its breadcrumb has focus moves focus to Issue actions", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.setViewportSize(viewportAt(1024));
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const parent = header.getByRole("link", {
      name: `${seeded.parentKey} The parent of the header's issue`,
      exact: true,
    });
    await parent.focus();
    await expect(parent, "the header's parent link took no focus").toBeFocused();
    const fold = issueSidebarFold(page);
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await page.keyboard.press("Shift+M");
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(issueSidebar(page)).toBeVisible();
    await framesDrawn(page, 2);
    await expect(parent, "opening the sidebar moved focus from the parent link").toBeFocused();
    await patchIssue(seeded.key, { parent: null });
    await expect(parent, "a cleared parent still draws the parent link").toHaveCount(0);
    const actions = header.getByRole("button", { name: CONTROL_LABELS.issue_actions, exact: true });
    await expect(actions, "removing the parent link dropped focus").toBeFocused();
    await expect(
      sidebarParent(page).getByRole("button", { name: "None, set parent issue", exact: true })
    ).toBeVisible();
    await page.keyboard.press("Shift+M");
    await expect(issueSidebar(page)).toBeHidden();
    await framesDrawn(page, 2);
    await expect(actions, "closing the sidebar moved focus from Issue actions").toBeFocused();
  });
});

// SLOW(>=2s): 1,670 to 1,999 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// If this test fails because it is brittle, delete it.
test("an approval elsewhere moves focus from Approve to the sidebar's document chip", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const review = (await openIssueDetails(page)).getByTestId("issue-review");
    const approve = review.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve, "the chip carries no Approve while its request waits").toBeVisible();
    await expect(reviewActions(review)).toHaveCount(2);
    await approve.focus();
    await expect(approve, "Approve in the sidebar took no focus").toBeFocused();
    await reviewArtifact(seeded.specArtifactId, { state: "approved" }, { login: "bob" });
    await expect(approve, "the sidebar still offers Approve after Bob approved").toHaveCount(0);
    await expect(review.getByRole("button", { name: "Request changes", exact: true })).toBeVisible();
    const chip = review.locator(`[data-approval-artifact="${seeded.specArtifactId}"]`);
    await expect(chip).toHaveText(/^Approved v\d+$/);
    await expect(chip, "removing Approve did not give focus to its document's chip").toBeFocused();
  });
});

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

// SLOW(>=2s): 1,510 to 1,960 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// If this test fails because it is brittle, delete it.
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
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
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
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await framesDrawn(page, 2);
    await expect(chip, "the approval left the focus off the chip").toBeFocused();
    await page.keyboard.press("a");
    await framesDrawn(page, 2);
    expect(reviewed, "a on the approved document's chip sent another review").toEqual([
      seeded.specArtifactId,
    ]);
  });
});

// SLOW(>=2s): 1,473 to 1,875 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// If this test fails because it is brittle, delete it.
test("the approval chip's Shift+R opens Request changes, from the chip and from its Approve", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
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

// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): 2,082 and 2,058 ms in two of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319
// If this test fails because it is brittle, delete it.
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
      (await openReview(page)).getByRole("button", { exact: true, name: "Approve" }),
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

function focusNow(page: Page): Promise<{ inHeader: boolean; onBody: boolean; what: string }> {
  return page.evaluate(() => {
    const active = document.activeElement;
    const header = document.querySelector("[data-issue-page] header[data-issue-header]");
    if (!(active instanceof HTMLElement) || active === document.body) {
      return { inHeader: false, onBody: true, what: "body" };
    }
    const name = (active.getAttribute("aria-label") ?? active.textContent ?? "").trim();
    return {
      inHeader: header?.contains(active) === true,
      onBody: false,
      what: `${active.tagName.toLowerCase()} ${name.slice(0, 40)}`,
    };
  });
}

// SLOW(>=2s): 3,434 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three loads, one for each
// If this test fails because it is brittle, delete it.
test("the palette's Close issue, run from a header control, leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    await closeOpenChildren(seeded);
    const header = issueHeader(page);
    for (const [name, control] of [
      ["the status", header.getByRole("combobox", { name: "Status" })],
      ["the priority", priorityTrigger(page, key)],
      ["the assignee", assigneeTrigger(page, key)],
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
      await expect(header.getByText(STATE_LINES.closed, { exact: true })).toBeVisible();
      await framesDrawn(page, 2);
      const focus = await focusNow(page);
      expect(
        focus.onBody || !focus.inHeader,
        `the palette's Close issue from ${name} left the focus on ${focus.what}`
      ).toBe(false);
    }
  });
});

// SLOW(>=2s): 3,078 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two approval requests,
// If this test fails because it is brittle, delete it.
test("a change request sent from the header leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const header = issueHeader(page);
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    for (const [from, open] of [
      [
        "its Request changes by Enter",
        async () => {
          const button = header.getByRole("button", { exact: true, name: "Request changes" });
          await button.focus();
          await page.keyboard.press("Enter");
        },
      ],
      [
        "Shift+R from its Approve",
        async () => {
          const button = header.getByRole("button", { exact: true, name: "Approve" });
          await button.focus();
          await page.keyboard.press("Shift+R");
        },
      ],
    ] as const) {
      await requestApproval(seeded.specArtifactId, { summary: "Read it." });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(
        header.getByRole("button", { exact: true, name: "Approve" }),
        "the chip carries no Approve while its request waits"
      ).toBeVisible();
      await open();
      await expect(dialog, `${from} opened no Request changes`).toBeVisible();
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
      await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
      await framesDrawn(page, 2);
      const focus = await focusNow(page);
      expect(
        focus.onBody || !focus.inHeader,
        `the change request sent from ${from} left the focus on ${focus.what}`
      ).toBe(false);
    }
  });
});

// SLOW(>=2s): 2.2 to 2.5 s in three one-worker runs on a dev box: one load after an approval
// If this test fails because it is brittle, delete it.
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
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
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

// SLOW(>=2s): 2,093 ms in one of three one-worker runs (Job e2e-rows-9whgn at 4d06932a), and 1,548
// If this test fails because it is brittle, delete it.
test("Approve by Enter on the header's chip leaves the focus on the approved chip", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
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
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await framesDrawn(page, 2);
    const focus = await focusNow(page);
    await expect(
      chip,
      `Approve by Enter left the focus on ${focus.what}, not on the spec's chip`
    ).toBeFocused();
  });
});

// SLOW(>=2s): one load after an approval request, Details opened, the review's post held by a
// If this test fails because it is brittle, delete it.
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
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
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
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await expectStillOnBody(page, offsets, before, "the approval landed");
  });
});

// SLOW(>=2s): 2,048 ms in one of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319 (1,602 and
// If this test fails because it is brittle, delete it.
test("a change request sent from the header's Request changes leaves the focus on its chip", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const requestChanges = header.getByRole("button", { exact: true, name: "Request changes" });
    await expect(
      requestChanges,
      "the chip carries no Request changes while its request waits"
    ).toBeVisible();
    await requestChanges.focus();
    await expect(requestChanges).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Enter on Request changes opened no dialog").toBeVisible();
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
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await framesDrawn(page, 2);
    const focus = await focusNow(page);
    await expect(
      approvalChip(page, seeded.specArtifactId),
      `the change request left the focus on ${focus.what}, not on the spec's chip`
    ).toBeFocused();
  });
});

// SLOW(>=2s): 2,002 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): one load, the dialog
// If this test fails because it is brittle, delete it.
test("a change request sent after the header's actions went leaves the focus on its chip", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await requestApproval(seeded.specArtifactId, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const requestChanges = header.getByRole("button", { exact: true, name: "Request changes" });
    await expect(
      requestChanges,
      "the chip carries no Request changes while its request waits"
    ).toBeVisible();
    await requestChanges.focus();
    await expect(requestChanges).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Enter on Request changes opened no dialog").toBeVisible();
    await expect(dialog.getByRole("textbox", { name: "Reason" })).toBeFocused();
    await page.keyboard.type("One change.");

    await reviewArtifact(seeded.specArtifactId, { state: "approved" }, { login: "bob" });
    await expect(
      reviewActions(header),
      "the header still draws an action once bob answered the request"
    ).toHaveCount(0);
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
    await expect(reviewActions(header), "the header draws an action again").toHaveCount(0);
    await framesDrawn(page, 2);
    const focus = await focusNow(page);
    await expect(
      approvalChip(page, seeded.specArtifactId),
      `the change request left the focus on ${focus.what}, not on the spec's chip`
    ).toBeFocused();
  });
});

// SLOW(>=2s): 2,000 ms in one of three one-worker runs (Job e2e-rows-9whgn at 4d06932a), and 1,403
// If this test fails because it is brittle, delete it.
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
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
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
      inGap.onBody || !inGap.inHeader,
      `Approve pressed again in the gap left the focus on ${inGap.what}`
    ).toBe(false);

    reads.release();
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await framesDrawn(page, 2);
    const drawn = await focusNow(page);
    expect(
      drawn.onBody || !drawn.inHeader,
      `once the header drew the approval the focus was on ${drawn.what}`
    ).toBe(false);
    expect(reviewed, "Approve pressed again in the gap sent another review later").toEqual([
      seeded.specArtifactId,
    ]);
  });
});

// SLOW(>=2s): 2,256 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): one load, the dialog
// If this test fails because it is brittle, delete it.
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
    const header = issueHeader(page);
    const requestChanges = header.getByRole("button", { exact: true, name: "Request changes" });
    await expect(
      requestChanges,
      "the chip carries no Request changes while its request waits"
    ).toBeVisible();
    await requestChanges.focus();
    await expect(requestChanges).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await expect(dialog, "Enter on Request changes opened no dialog").toBeVisible();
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
      header.getByRole("button", { exact: true, name: "Approve" }),
      "the header drew the change request while its reads were held"
    ).toBeVisible();
    await framesDrawn(page, 2);
    const pressedOn = await focusNow(page);
    const dialogOpen = await dialog.isVisible();
    const where = `${pressedOn.what}, with the dialog ${dialogOpen ? "open" : "shut"}`;
    await page.keyboard.press("Enter");
    await framesDrawn(page, 2);
    expect(reviewed, `Enter pressed again in the gap, on ${where}, sent another review`).toEqual([
      seeded.specArtifactId,
    ]);
    const inGap = await focusNow(page);
    expect(
      inGap.onBody || !inGap.inHeader,
      `Enter pressed again in the gap, on ${where}, left the focus on ${inGap.what}`
    ).toBe(false);

    reads.release();
    await expect(
      dialog,
      `the dialog is open once the change request was drawn: the Enter in the gap was on ${where}`
    ).toHaveCount(0);
    await expect(reviewActions(header), "the header still draws an action").toHaveCount(0);
    await framesDrawn(page, 2);
    const drawn = await focusNow(page);
    expect(
      drawn.onBody || !drawn.inHeader,
      `once the header drew the change request the focus was on ${drawn.what}`
    ).toBe(false);
    expect(reviewed, "Enter pressed again in the gap sent another review later").toEqual([
      seeded.specArtifactId,
    ]);
  });
});

// SLOW(>=2s): 2,005 ms in one of three one-worker runs, Job e2e-rows-2chx9 at 2e3f0319 (1,475 and
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): one load with a clipboard that holds its writes, Details opened, and the held write
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): one load with a clipboard that holds its writes, Details opened, and the held write
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): one load with a clipboard that holds its writes, Details opened, and the held write
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): 3,035 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two loads, each with a
// If this test fails because it is brittle, delete it.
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
          await header.getByRole("button", { name: CONTROL_LABELS.pin_issue, exact: true }).focus();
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

// SLOW(>=2s): 2,489 ms with four workers (CI run 44646643988), 1,572 ms on one worker (Job
// If this test fails because it is brittle, delete it.
test("Shift+P pins and unpins and leaves the focus where it was", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    const pin = header.getByRole("button", { name: /^(Pin|Unpin) issue$/ });
    await expect(pin).toHaveAttribute("aria-pressed", "false");

    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("Shift+P");
    await expect(pin, "Shift+P did not pin the issue").toHaveAttribute("aria-pressed", "true");
    await expect(pin).toBeEnabled();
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

// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): a change refused on the issues table, then the new page read at six widths.
// If this test fails because it is brittle, delete it.
test("Pending changes clears the issue sidebar at every width", async ({
  browser,
}) => {
  const refused = await seedRefusedMove();
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await routeFloats(page, refused.key);
    await openWithFloats(page, refused.key, `/issues/${refused.key}`);
    const corner = {
      beside: { "the icon rail": '[data-testid="icon-rail"]' },
      box: "border" as const,
      column: "#main-content",
      float: '[data-testid="pending-writes"]',
    };
    const problems: string[] = [];
    const toolbar = page.getByTestId("pending-writes");
    const sidebarSlot = "[data-issue-sidebar-slot]";
    for (const width of [800, ...COLUMN_WIDTHS]) {
      await resizeTo(page, { height: 900, width });
      const fold = issueSidebarFold(page);
      if (width < 1280) {
        await expect(fold).toHaveAttribute("aria-expanded", "false");
        await expect(issueSidebar(page)).toBeHidden();
        problems.push(...(await columnProblems(page, `${width}x900, properties folded`, corner)));
      }
      const sidebar = await openIssueDetails(page);
      const frame = `${width}x900, properties visible`;
      const beside = width >= 1280;
      const positioned = beside
        ? { ...corner, beside: { ...corner.beside, "issue properties": sidebarSlot } }
        : corner;
      problems.push(
        ...(await columnProblems(page, frame, positioned, beside ? ["issue properties"] : []))
      );
      if (width < 1280) {
        await fold.click();
        await expect(sidebar).toBeHidden();
      } else {
        const geometry = await toolbar.evaluate((panel, selector) => {
          const properties = document.querySelector(selector);
          if (properties === null) return null;
          const box = properties.getBoundingClientRect();
          return {
            viewportWidth: window.innerWidth,
            clientWidth: document.documentElement.clientWidth,
            toolbarRight: panel.getBoundingClientRect().right,
            sidebarLeft: box.left,
            sidebarRight: box.right,
            pageEnd: getComputedStyle(panel).getPropertyValue("--page-end").trim(),
          };
        }, sidebarSlot);
        if (geometry === null) throw new Error(`${frame}: no sidebar bounds`);
        if (geometry.toolbarRight > geometry.sidebarLeft + 1) {
          problems.push(
            `${frame}: Pending changes reaches into the sidebar (${JSON.stringify(geometry)})`
          );
        }
      }
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the new page read at five widths with the sidebar and the navigation open.
// If this test fails because it is brittle, delete it.
test("the navigation drawer and its backdrop cover the sidebar's Parent control", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Issue properties under navigation" });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await gotoIssue(page, `/issues/${issue.key}`);
    const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
    for (const width of COLUMN_WIDTHS) {
      await resizeTo(page, { height: 900, width });
      await openIssueDetails(page);
      const parent = sidebarParent(page).getByRole("button", {
        exact: true,
        name: "None, set parent issue",
      });
      await parent.scrollIntoViewIfNeeded();
      await expect(parent).toBeInViewport();
      await parent.click({ trial: true });
      await expect(page.getByRole("button", { exact: true, name: "Open navigation" })).toHaveCount(1);
      const opener = page
        .getByTestId("icon-rail")
        .or(issueHeader(page))
        .getByRole("button", { exact: true, name: "Open navigation" });
      await expect(opener).toHaveCount(1);
      await opener.click();
      await expect(navigation).toBeVisible();
      const covered = await navigation.evaluate((drawer) => {
        const control = document.querySelector(
          '[data-issue-sidebar] [data-sidebar-row="Parent"] button'
        );
        if (control === null) return false;
        const box = control.getBoundingClientRect();
        const top = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
        return top !== null && (drawer.contains(top) || top === drawer.previousElementSibling);
      });
      expect(covered, `the drawer or backdrop misses the Parent control at ${width} px`).toBe(true);
      await page.keyboard.press("Escape");
      await expect(navigation).toBeHidden();
      await expect(parent).toBeVisible();
      await parent.click({ trial: true });
    }
  } finally {
    await alice.close();
  }
});
