/** @stack real each row writes the header's issue, its questions and its approval requests through
 *  the server and reads back what the header's controls write: the title, the status, the priority,
 *  the pin and an approval */
import { ACTION_WORDS } from "../web/src/features/issue-page/approval-chip-box";
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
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
import { setDefaultFont } from "./default-font";
import type { PageReading } from "./editor";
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
import {
  closeDetails,
  detailsControl,
  filterRow,
  gotoIssue,
  openDetails,
  phase,
} from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import {
  actionsControl,
  actionsMenu,
  approvalChip,
  approvalEntry,
  asAgent,
  assigneeTrigger,
  closeOpenChildren,
  DESKTOP,
  details,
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
  labelFillingTheRoom,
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
import { pendingWrites } from "./keyed-writes";
import { COLUMN_WIDTHS, columnProblems } from "./page-column";
import { spendPageClock } from "./round-trips";
import { safariPress } from "./safari-press";
import { answeredPost, holdPosts, navigateInApp } from "./sends";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, type Route, test } from "./test";
import { expectTintedShadow } from "./tinted-shadow";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

declare global {
  interface Window {
    __labelErrors?: string[];
  }
}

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

function reviewActions(scope: Locator, { behindDialog = false }: PageReading = {}): Locator {
  const sources = Object.values(ACTION_WORDS).map((pattern) => pattern.source);
  return scope
    .getByRole("button", { includeHidden: behindDialog })
    .filter({ hasText: new RegExp(sources.join("|")) })
    .and(scope.locator(':not([role="dialog"] *)'));
}

async function expectPinned(page: Page, pinned: boolean): Promise<void> {
  const pin = identityBand(page).locator('[data-issue-action="pin"]');
  await expect(pin, "the first line's Pin says another press").toHaveAccessibleName(
    pinned ? CONTROL_LABELS.unpin_issue : CONTROL_LABELS.pin_issue
  );
  await expect(pin).toHaveText(pinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin);
  await expect(pin, "the first line's Pin claims a pressed state").not.toHaveAttribute(
    "aria-pressed"
  );
}

function waitingWords(count: number): string {
  return `${PROPERTY_LABELS.waiting_on_you} · ${count}`;
}

const WAITING_WORDS = new RegExp(`^${PROPERTY_LABELS.waiting_on_you} · \\d+$`);

async function expectTitleWhole(heading: Locator, title: string, message: string): Promise<void> {
  await expect
    .poll(
      () =>
        heading.evaluate((element) => ({
          clamp: getComputedStyle(element).webkitLineClamp,
          hidden: element.scrollHeight - element.clientHeight,
          words: (element as HTMLElement).innerText.replace(/\u200b/g, "").trim(),
        })),
      { message }
    )
    .toEqual({ clamp: "none", hidden: 0, words: title });
}

function labelsLeftWords(left: number): string {
  return `+${left} ${left === 1 ? CONTROL_LABELS.labels_left_one : CONTROL_LABELS.labels_left_many}`;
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
    identityBand(page).getByTestId("issue-path").getByText(key, { exact: true }),
    `the page did not open ${key}`
  ).toBeVisible();
}

test("the header shows issue properties and opens its controls @phone", async ({ browser }) => {
  test.setTimeout(300_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const parentTitle = (await getIssue(seeded.parentKey)).title;
    const desktopProject = test.info().project.name !== "iphone";

    const firstPass = desktopProject ? [IPHONE_13.width, DESKTOP.width] : [IPHONE_13.width];
    for (const [index, width] of firstPass.entries()) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, index === 0);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
      await expect(issueHeader(page)).toContainText(CONTROL_LABELS.not_requested);
      await expect(issueHeader(page).getByRole("button", { name: "Approve" })).toHaveCount(0);
    }

    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });

    let drawnAtDesktop: number | undefined;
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
      const wide = width > 760;
      const project = band.getByText(HEADER_PROJECT, { exact: true });
      const pathTitle = band.locator("[data-path-title]");
      const inTheHeader: readonly (readonly [string, Locator, (string | RegExp)?])[] = [
        ...(wide ? [["the project", project, HEADER_PROJECT] as const] : []),
        [
          "the parent",
          header.getByRole("link", { exact: true, name: `${seeded.parentKey} ${parentTitle}` }),
        ],
        [
          "the key",
          band.getByTestId("issue-path").getByText(seeded.key, { exact: true }),
          seeded.key,
        ],
        ["the copy control", header.getByRole("button", { name: /^Copy issue key / })],
        [
          "the actions menu",
          header.getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }),
        ],
        ["Details", detailsControl(page), CONTROL_LABELS.details],
        ["the status", header.getByRole("combobox", { name: "Status" })],
        ["the priority", priorityTrigger(page, seeded.key), "P1"],
        ["the assignee", assigneeTrigger(page, seeded.key).getByText("alice", { exact: true })],
        [
          "the children's progress",
          header.getByTestId("issue-progress-children"),
          `${CONTROL_LABELS.children} 1 ${CONTROL_LABELS.count_of} 3`,
        ],
        [
          "the whole tree's progress",
          header.getByTestId("issue-progress-subtree"),
          `${CONTROL_LABELS.whole_tree} 1 ${CONTROL_LABELS.count_of} 3`,
        ],
        ["the count of what waits", waitingCount(page), WAITING_WORDS],
        ["Approve", header.getByRole("button", { exact: true, name: "Approve" })],
        ["Request changes", header.getByRole("button", { exact: true, name: "Request changes" })],
      ];
      for (const [name, at, words] of inTheHeader) {
        await expect(at, `${name} is not drawn in the header at ${width} px`).toBeVisible();
        if (words !== undefined) {
          await expect(at, `${name} does not read "${words}" at ${width} px`).toHaveText(words);
        }
        await expect(at, `${name} is outside the ${width} px viewport`).toBeInViewport();
        await assertWhole(at);
      }
      if (wide) {
        await expect(
          pathTitle,
          `the path does not draw the parent's title at ${width} px`
        ).toHaveText(parentTitle);
        expect(
          await pathTitle.evaluate((words) => words.scrollWidth <= words.clientWidth),
          `the path cuts the parent's title at ${width} px`
        ).toBe(true);
      } else {
        for (const [name, at] of [
          ["the project", project],
          ["the parent's title", pathTitle],
        ] as const) {
          await expect(at, `${name} is drawn in the header at ${width} px`).toBeHidden();
        }
      }
      for (const [name, at, heard] of [
        [
          "the children's progress",
          header.getByTestId("issue-progress-children"),
          `1 ${CONTROL_LABELS.count_of} 3 ${CONTROL_LABELS.children.toLowerCase()} ${CONTROL_LABELS.count_done}`,
        ],
        [
          "the whole tree's progress",
          header.getByTestId("issue-progress-subtree"),
          `1 ${CONTROL_LABELS.count_of} 3 ${CONTROL_LABELS.count_of} ${CONTROL_LABELS.whole_tree.toLowerCase()} ${CONTROL_LABELS.count_done}`,
        ],
      ] as const) {
        await expect(at, `${name} is not named "${heard}" at ${width} px`).toHaveAccessibleName(
          heard
        );
      }
      if ((await headerLabels(page).count()) === 0) {
        await expect(
          labelsLeft(page),
          `the labels' count does not read every label at ${width} px`
        ).toHaveText(labelsLeftWords(TWENTY_LABELS.length));
        await expect(
          labelsLeft(page),
          `the labels' count is outside the ${width} px viewport`
        ).toBeInViewport();
        await assertWhole(labelsLeft(page));
      } else {
        const first = headerLabels(page).first();
        await expect(
          first,
          `the first label is not drawn in the header at ${width} px`
        ).toBeVisible();
        await expect(
          first,
          `the first label does not read "${TWENTY_LABELS[0]}" at ${width} px`
        ).toHaveText(TWENTY_LABELS[0]);
        await expect(first, `the first label is outside the ${width} px viewport`).toBeInViewport();
        await assertWhole(first);
      }
      await expect(
        header.getByRole("combobox", { name: "Status" }),
        `the status is named otherwise at ${width} px`
      ).toHaveAccessibleName(`${PROPERTY_LABELS.status} In progress`);
      await expect(
        header.locator('[data-list-part="status"] svg[data-status-glyph]'),
        `the status draws another status's rings icon, or none, at ${width} px`
      ).toHaveAttribute("data-status-glyph", "in_progress");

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

      if (width === DESKTOP.width) {
        await expect(
          header.getByRole("button", { exact: true, name: "Open navigation" }),
          "the navigation's control is drawn beside the rail at 1440 px"
        ).toHaveCount(0);
      }

      await expect(labelsLeft(page), `the labels end on no count at ${width} px`).toBeVisible();
      const drawn = await headerLabels(page).count();
      expect(drawn, `the header draws every label at ${width} px`).toBeLessThan(20);
      if (width === DESKTOP.width) drawnAtDesktop = drawn;
      await expect(labelsLeft(page)).toHaveText(labelsLeftWords(TWENTY_LABELS.length - drawn));

      if (width === DESKTOP.width || width === IPHONE_13.width) {
        expect(
          (await labelsAgainstTheCount(page, 60)).cut,
          `a label is cut in the frame after the line narrowed at ${width} px`
        ).toEqual([]);
        await propertiesLine(page).evaluate((line) => line.style.removeProperty("max-width"));
        let before = -1;
        await expect
          .poll(
            async () => {
              const now = await headerLabels(page).count();
              const words = ((await labelsLeft(page).textContent()) ?? "").replace(/\s+/g, " ");
              const settled =
                now === before && words.trim() === labelsLeftWords(TWENTY_LABELS.length - now);
              before = now;
              return settled;
            },
            { message: `the labels were not read again once the line widened at ${width} px` }
          )
          .toBe(true);
      }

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
        await header.getByRole("button", { exact: true, name: "Request changes" }).click();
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

      await labelsLeft(page).click();
      await expect(details(page), "the labels' count opened no Details").toBeVisible();
      await closeDetails(page);
      await detailsControl(page).click();
      await expect(details(page), "Details' control opened no Details").toBeVisible();
      if (width === 1024) await expectTintedShadow(details(page), "--color-margin-shadow");
      await closeDetails(page);
      await actionsControl(page).click();
      const menu = actionsMenu(page);
      await expect(menu, `the actions control opened no menu at ${width} px`).toBeVisible();
      const drop =
        (await menu.evaluate((popup) => popup.getBoundingClientRect().top)) -
        (await actionsControl(page).evaluate((control) => control.getBoundingClientRect().bottom));
      expect(
        drop,
        `the actions menu opens over its own control at ${width} px`
      ).toBeGreaterThanOrEqual(-0.5);
      if (width === 1024) await expectTintedShadow(menu, "--color-menu-shadow");
      await expect(menu, `the actions menu is out of view at ${width} px`).toBeInViewport({
        ratio: 1,
      });
      await menu.getByRole("menuitem", { exact: true, name: CONTROL_LABELS.edit_parent }).click();
      await expect(
        details(page),
        `the menu's parent action opened no Details at ${width} px`
      ).toBeVisible();
      await closeDetails(page);
      if (width === IPHONE_13.width) {
        await header.getByRole("button", { exact: true, name: "Open navigation" }).click();
        await expect(
          page.getByRole("dialog"),
          "the navigation's control opened no dialog at 390 px"
        ).toBeVisible();
        await page.keyboard.press("Escape");
      }
    }

    if (drawnAtDesktop !== undefined) {
      await page.goto("about:blank");
      await page.setViewportSize(viewportAt(DESKTOP.width));

      await patchIssue(seeded.key, {
        labels: [...TWENTY_LABELS.slice(0, drawnAtDesktop), LONGEST_LABEL],
      });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(
        labelsLeft(page),
        `${drawnAtDesktop + 1} labels at 1440 px do not end on "+1 ${CONTROL_LABELS.labels_left_one}"`
      ).toHaveText(`+1 ${CONTROL_LABELS.labels_left_one}`);
      await expect(headerLabels(page)).toHaveCount(drawnAtDesktop);

      await patchIssue(seeded.key, { labels: TWENTY_LABELS.slice(0, drawnAtDesktop) });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      for (const name of ["Approve", "Request changes"]) {
        await expect(
          issueHeader(page).getByRole("button", { exact: true, name }),
          `${name} is not drawn beside the labels before their room is read`
        ).toBeVisible();
      }
      await expect(headerLabels(page)).toHaveCount(drawnAtDesktop);
      await expect(labelsLeft(page)).toHaveCount(0);
      const lastThatFits = await labelFillingTheRoom(page, 4);
      await patchIssue(seeded.key, {
        labels: [...TWENTY_LABELS.slice(0, drawnAtDesktop), lastThatFits],
      });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expect(headerLabels(page), "labels that fit draw a count").toHaveText([
        ...TWENTY_LABELS.slice(0, drawnAtDesktop),
        lastThatFits,
      ]);
      await expect(labelsLeft(page), "labels that fit draw a count").toHaveCount(0);
    }

    await page.goto("about:blank");
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await patchIssue(seeded.key, { labels: ["dispatch"] });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(headerLabels(page)).toHaveText(["dispatch"]);
    await expect(labelsLeft(page), "a label that fits ends on a count").toHaveCount(0);
    await expect(issueHeader(page).getByTestId("issue-route-unreachable")).toHaveCount(0);

    await gotoIssue(page, `/issues/${seeded.childKeys[0]}/conversation`);
    await expectHeaderDrawn(page);
    await expect(
      issueHeader(page).getByTestId("issue-progress-children"),
      "an issue with no children draws its progress"
    ).toHaveCount(0);

    await patchIssue(seeded.parentKey, { labels: ["dispatch"] });
    await gotoIssue(page, `/issues/${seeded.parentKey}/conversation`);
    await expectHeaderDrawn(page);
    await expect(issueHeader(page).getByTestId("issue-route-unreachable")).toHaveCount(1);
    await expect(issueHeader(page).getByRole("button", { name: "Approve" })).toHaveCount(0);
    await expect(issueHeader(page)).toContainText(CONTROL_LABELS.not_requested);
    await expect(headerLabels(page)).toHaveText(["dispatch"]);
  });
});

// SLOW(>=2s): 7,145 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two more projects and
// If this test fails because it is brittle, delete it.
test("the approval entries stay in the header and read the document each step approves", async ({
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
    const steps = issueHeader(page).getByTestId("issue-approval-steps");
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
      issueHeader(page).getByRole("button", { exact: true, name: "Request changes" }),
      "the header draws Request changes with no request waiting"
    ).toHaveCount(0);

    const verification = await createIssueArtifact(root.key, {
      content: "# Verification\n\nOne check.\n",
      name: "verification.md",
    });
    await requestApproval(verification.artifact.id, { summary: "Read it." });
    await gotoIssue(page, `/issues/${root.key}/conversation`);
    await expectHeaderDrawn(page);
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
    await expect(waitingCount(page)).toHaveText(waitingWords(1));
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
    await expect(reviewActions(issueHeader(page))).toHaveCount(0);

    await expect(steps.locator("[data-approval-step]")).toHaveCount(2);
    const plain = await createIssue({ project: "PLAIN", spec: "The plan.", title: "Plain root" });
    await openInApp(page, plain.key);
    await expectHeaderDrawn(page);
    await expect(issueHeader(page).getByTestId("issue-approval-steps")).toHaveCount(0);
    await expect(issueHeader(page)).toContainText(CONTROL_LABELS.not_requested);

    const oneChip = async (
      key: string,
      open = (opened: string) => gotoIssue(page, `/issues/${opened}/conversation`)
    ) => {
      await open(key);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page).getByTestId("issue-approval-steps")).toHaveCount(0);
      await expect(
        issueHeader(page).getByText(CONTROL_LABELS.not_requested, { exact: true }),
        `the child's header draws no "${CONTROL_LABELS.not_requested}"`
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
    await issueHeader(page).getByRole("button", { exact: true, name: "Approve" }).click();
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
    await expect(
      issueHeader(page).getByRole("button", { name: "Changes requested" }),
      "the plain root's spec does not read its changes request"
    ).toBeVisible();
    await expect(
      reviewActions(issueHeader(page)),
      "the header draws an action with no request waiting"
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
      await expect(waitingCount(page)).toHaveText(waitingWords(2));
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
    await expect(waitingCount(page)).toHaveText(waitingWords(1));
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
    await expect(waitingCount(page)).toHaveText(waitingWords(1));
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
      waitingWords(1)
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
      await expect(waitingCount(alice)).toHaveText(waitingWords(1));
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(bob);
      await expect(issueHeader(bob).getByRole("heading", { level: 1 })).toHaveText("Whose turn");
      await expect(waitingCount(bob), "a question waiting on alice counts for bob").toHaveCount(0);

      const bobsQuestion = await createAsk(
        issue.key,
        { question: "And who decides it?" },
        { as: "user", login: "bob" }
      );
      expect(await waitingOnPersonOf(bobsQuestion.id)).toBe("alice");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(bob);
      await expect(issueHeader(bob).getByRole("heading", { level: 1 })).toHaveText("Whose turn");
      await expect(waitingCount(bob), "bob's own question raised bob's count").toHaveCount(0);
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(alice)).toHaveText(waitingWords(2));

      await patchIssue(issue.key, { assignee: "bob" });
      expect(await waitingOnPersonOf(asked.id)).toBe("bob");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(bob)).toHaveText(waitingWords(2));
      await gotoIssue(alice, `/issues/${issue.key}/conversation`);
      await expectHeaderDrawn(alice);
      await expect(issueHeader(alice).getByRole("heading", { level: 1 })).toHaveText("Whose turn");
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
          await expectTitleWhole(
            heading,
            title,
            "the title is not drawn whole after a keyboard edit that followed a pressed one"
          );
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

async function expectQuietColours(
  button: Locator,
  colorScheme: "light" | "dark",
  state: "at rest" | "open" = "at rest"
): Promise<void> {
  await expect(button, "a button without the shared button's palette mark").toHaveAttribute(
    "data-palette",
    "page"
  );
  await button.page().mouse.move(0, 0);
  await expect
    .poll(
      () =>
        button.evaluate((element) => {
          const probe = document.createElement("span");
          probe.style.cssText = "color: var(--color-page-ink)";
          document.body.append(probe);
          const ink = getComputedStyle(probe).color;
          probe.remove();
          const { backgroundColor, borderTopColor, color } = getComputedStyle(element);
          const clear = "rgba(0, 0, 0, 0)";
          return {
            background: backgroundColor === clear ? "none" : "drawn",
            border: borderTopColor === clear ? "none" : borderTopColor,
            words: color === ink ? "the page's ink" : color,
          };
        }),
      { message: `a quiet button ${state} without the page's colours in ${colorScheme}` }
    )
    .toEqual({
      background: state === "open" ? "drawn" : "none",
      border: "none",
      words: "the page's ink",
    });
}

// SLOW(>=2s): seeds an issue, loads its page once, reads both colour schemes and opens the navigation.
test("on a phone Open navigation is the shared quiet icon button, in the page's colours and the size of the button beside it @phone", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await page.setViewportSize(IPHONE_13);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const button = issueHeader(page).getByRole("button", { exact: true, name: "Open navigation" });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectQuietColours(button, colorScheme);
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
    expect(
      await box(button.locator("svg")),
      "its icon is not the size of the icon beside it"
    ).toEqual(await box(actions.locator("svg")));
    await button.focus();
    await page.keyboard.press("Enter");
    const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
    await expect(navigation).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(navigation).toBeHidden();
    await expect(button, "the focus did not come back to Open navigation").toBeFocused();
  });
});

test("the header's Details, the view row's Keys and Details' Add are shared buttons in the page's colours", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await closeDetails(page);
      await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
      await expectQuietColours(detailsControl(page), colorScheme);
      await openDetails(page);
      await expect(
        detailsControl(page),
        "Details open does not say it is expanded"
      ).toHaveAttribute("aria-expanded", "true");
      await expectQuietColours(detailsControl(page), colorScheme, "open");
      for (const button of [
        filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }),
        details(page).getByRole("button", { exact: true, name: CONTROL_LABELS.add }),
      ]) {
        await expectThePagesColours(button, colorScheme);
      }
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
test("the title is drawn whole after a key ends an edit whose words the reader dragged", async ({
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
    await expectTitleWhole(
      heading,
      title,
      "the title is not drawn whole after a key ended an edit whose words were dragged"
    );
  });
});

// SLOW(>=2s): 3,910 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three loads, seven writes
// If this test fails because it is brittle, delete it.
test("the header's keys and the palette reach their controls", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    await page.setViewportSize({ height: 900, width: 1280 });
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

    const failure = header.getByRole("alert").filter({ hasText: refusal.error });
    const retry = failure.locator("..").getByRole("button", { exact: true, name: "Retry" });
    const [keyboardRefusal] = await Promise.all([
      expectRefusedPriority(2),
      page.keyboard.press("2").then(() => expect(failure).toHaveCount(1)),
    ]);
    await expect(failure).toBeVisible();
    await expect(retry).toBeVisible();
    const keyboardAlert = await failure.ariaSnapshot();
    const [pickerRefusal] = await Promise.all([
      expectRefusedPriority(3),
      pickFromList(priority, "P3"),
    ]);
    await expect(failure).toHaveCount(1);
    await expect(failure).toBeVisible();
    await expect(retry).toBeVisible();
    const pickerAlert = await failure.ariaSnapshot();
    await expect.poll(() => getIssue(key)).toMatchObject({ priority: 1 });
    await page.unroute(refused);
    const [retried] = await Promise.all([priorityResponse(), retry.click()]);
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
    expect((await pinned).ok()).toBe(true);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(priority).toHaveText("P2");
    await expectOpeningLanded(page);
    await expectPinned(page, true);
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
    await page.keyboard.press("Shift+M");
    await expect(details(page), "Shift+M on Edit title opened no Details").toBeVisible();
    await expectFocusInDetails(page, "Shift+M left the focus on Edit title, so none is given back");
    await page.keyboard.press("Escape");
    await expect(details(page), "Escape left Details open").toBeHidden();
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      return promise;
    });
    await expect(editor, "a focus given back to Edit title opened the title's editor").toHaveCount(
      0
    );
    await expect(edit, "Details did not give the focus back to Edit title").toBeFocused();
    await page.keyboard.press("x");
    await focusThePage(page);
    expect(
      (await getIssue(key)).title,
      "a focus given back to Edit title opened the title's editor"
    ).toBe("The header's issue");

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

function pressAreaOf(
  control: Locator
): Promise<{ readonly covered: string[]; readonly missed: number[]; readonly near: number }> {
  return control.evaluate((pill, height) => {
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
}

// SLOW(>=2s): the header's seed and a load of the issue
test("with a mouse the outline that the focus draws on the header's counts has the corner of the frame it stands in, and the title's block does not cover its top", async ({
  browser,
}) => {
  const seeded = await seedHeader();
  await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
  const context = await asUser(browser, "alice", { viewport: DESKTOP });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await page.keyboard.press("Tab");
    for (const [what, count] of [
      ["what waits on the reader", waitingCount(page)],
      ["the labels left", labelsLeft(page)],
    ] as const) {
      await count.focus();
      const reading = () =>
        count.evaluate((button) => {
          const { outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(button);
          const reach = Number.parseFloat(outlineOffset) + Number.parseFloat(outlineWidth);
          const { height, left, right, top } = button.getBoundingClientRect();
          const corner = (element: Element | null) =>
            element === null
              ? Number.NaN
              : Math.min(
                  Number.parseFloat(getComputedStyle(element).borderTopLeftRadius),
                  height / 2
                );
          const hit = document.elementFromPoint((left + right) / 2, top - reach + 0.5);
          return {
            covered: hit === null || hit.closest("[data-identity-block]") !== null,
            drawn: outlineStyle !== "none" && reach > 0,
            followsFrame: corner(button) >= corner(button.parentElement),
          };
        });
      await expect
        .poll(reading, { message: `the outline on the count of ${what}` })
        .toEqual({ covered: false, drawn: true, followsFrame: true });
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the header's seed and a load of the issue
test("with a mouse at 1024 px the header's assignee takes a press down 44 px of its middle", async ({
  browser,
}) => {
  const seeded = await seedHeader();
  const context = await asUser(browser, "alice", { viewport: viewportAt(1024) });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await page.evaluate(() => window.scrollTo(0, 0));
    await nextFrames(page);
    const assignee = assigneeTrigger(page, seeded.key);
    await expect(assignee).toBeVisible();
    expect(
      (await pressAreaOf(assignee)).missed,
      "px from its middle where no press counts"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

for (const width of [IPHONE_13.width, 1366]) {
  // SLOW(>=2s): the header's seed and a load of the issue on a touch screen
  test(`on a touch screen ${width} px wide the header's counts take a press down 44 px of their middle, over no visible link or button`, async ({
    browser,
  }) => {
    const seeded = await seedHeader();
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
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
      await expectOpeningLanded(page);
      await page.evaluate(() => window.scrollTo(0, 0));
      await nextFrames(page);
      let near = 0;
      for (const [what, count] of [
        ["what waits on the reader", waitingCount(page)],
        ["the labels left", labelsLeft(page)],
      ] as const) {
        await expect(count, `the header counts not ${what}`).toBeVisible();
        await expect
          .poll(() => pressAreaOf(count), { message: `the press area of the count of ${what}` })
          .toEqual({ covered: [], missed: [], near: expect.any(Number) });
        near += (await pressAreaOf(count)).near;
      }
      expect(near, "UNKNOWN: no control stands over or under either count").toBeGreaterThan(0);
      await labelsLeft(page).tap();
      await expect(details(page), "a tap on the labels' count opened no Details").toBeVisible();
    } finally {
      await context.close();
    }
  });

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
      await expectOpeningLanded(page);
      await page.evaluate(() => window.scrollTo(0, 0));
      await nextFrames(page);
      const status = issueHeader(page).getByRole("combobox", { name: "Status" });
      const readPressArea = () => pressAreaOf(status);
      const clear = { covered: [], missed: [], near: expect.any(Number) };
      const apart = await readPressArea();
      expect.soft(apart, "the press area with the line at its full width").toEqual(clear);
      expect(apart.near, "UNKNOWN: no control stands over or under Status").toBeGreaterThan(1);

      const tap = async (edge: "the title's edge" | "the area's first" | "the area's last") => {
        const pill = await status.boundingBox();
        const title = await editTitleButton(page).boundingBox();
        if (pill === null || title === null) throw new Error("the header lost a control");
        const middle = pill.y + pill.height / 2;
        const y = {
          "the area's first": middle - 21,
          "the area's last": middle + 21,
          "the title's edge": title.y > middle ? title.y + 1 : title.y + title.height - 1,
        }[edge];
        await page.touchscreen.tap(pill.x + pill.width / 2, y);
      };
      await tap("the title's edge");
      const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
      await expect
        .soft(editor, "a tap on the title's edge next to Status edits no title")
        .toBeFocused();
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
        const line = pill.closest<HTMLElement>(
          '[data-testid="issue-state-actions"], [data-testid="issue-head-state"]'
        );
        if (line === null) throw new Error("Status stands in no line of the header");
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
      expect(type, `the title's type at ${width} px with the page at its top`).toEqual([
        "600",
        "20px",
        "28px",
        `${(20 * -0.012).toFixed(2)}px`,
      ]);
      await expectTitleWhole(
        issueHeader(page).getByRole("heading", { level: 1 }),
        "The header's issue",
        `the title is not drawn whole at ${width} px`
      );
      if (width === IPHONE_13.width) {
        expect(
          Math.abs(top.title.wordsWidth - 366),
          "the title's words are not 366 px wide"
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
        const line = await issueHeader(page).getByTestId("issue-identity").boundingBox();
        if (line === null) throw new Error(`the band draws no first line at ${width} px`);
        expect(
          Math.abs(scrolled.block.height - (line.height + 8)),
          `the band that stays is not its first line and the 8 px over it at ${width} px`
        ).toBeLessThanOrEqual(1);
        expect(
          scrolled.title.bottom,
          "the title stayed on screen with the band"
        ).toBeLessThanOrEqual(scrolled.block.bottom);
        expect(scrolled.shadow, "the stuck band draws no shadow").not.toBe("none");
        await expectTintedShadow(identityBand(page), "--color-header-shadow");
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
      await expect(waitingCount(page)).toHaveText(WAITING_WORDS);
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
test("the header shows whole-tree progress and approvals on a large gated root @phone", async ({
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
            await expect(issueHeader(page).getByTestId("issue-approval-steps")).toBeVisible();
            await expect(issueHeader(page).getByTestId("issue-progress-subtree")).toBeVisible();
            if (waiting) await expect(waitingCount(page)).toHaveText(waitingWords(1));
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
          const box = line.querySelector('[data-testid="issue-header-labels"]');
          const readingItsLabels = () => box?.classList.contains("opacity-0") === true;
          for (let by = 0; by <= 260; by += 1) {
            line.style.maxWidth = `${full - by}px`;
            for (let frames = 0; frames < 4 || (frames < 60 && readingItsLabels()); frames += 1) {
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

// SLOW(>=2s): a second context signed in, its typeface held until the line has narrowed and widened.
// If this test fails because it is brittle, delete it.
test("the labels raise no window error when the line narrows, widens or its typeface loads", async ({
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
      await held.addInitScript(() => {
        const errors: string[] = [];
        window.__labelErrors = errors;
        window.addEventListener("error", (event) => errors.push(event.message));
      });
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
      const errorsOnceDrawn = async (step: string) => {
        await expect(swapping.getByTestId("issue-header-labels")).not.toHaveClass(/\bopacity-0\b/);
        await framesDrawn(swapping, 4);
        return {
          errors: await swapping.evaluate(() => [...(window.__labelErrors ?? ["no listener"])]),
          step,
        };
      };
      const steps = [await errorsOnceDrawn("drawn in the fallback")];
      await propertiesLine(swapping).evaluate((line) => {
        line.style.maxWidth = "600px";
      });
      steps.push(await errorsOnceDrawn("the line narrowed to 600 px"));
      await propertiesLine(swapping).evaluate((line) => {
        line.style.maxWidth = "";
      });
      steps.push(await errorsOnceDrawn("the line widened again"));
      file.resolve();
      await expect
        .poll(() => typefaceStatuses(swapping), {
          message: `the ${TYPEFACE} face did not load once its file was let go`,
        })
        .toEqual(["loaded"]);
      steps.push(await errorsOnceDrawn(`${TYPEFACE} loaded`));
      expect(steps).toEqual([
        { errors: [], step: "drawn in the fallback" },
        { errors: [], step: "the line narrowed to 600 px" },
        { errors: [], step: "the line widened again" },
        { errors: [], step: `${TYPEFACE} loaded` },
      ]);
    } finally {
      await held.close();
    }
  });
});

// SLOW(>=2s): the header's seed with 20 labels written, then one load of the issue.
// If this test fails because it is brittle, delete it.
test("the labels' count keeps the focus while the line narrows, and Enter still opens Details", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expect
      .poll(() => typefaceStatuses(page), { message: `the ${TYPEFACE} face did not load` })
      .toEqual(["loaded"]);
    const box = issueHeader(page).getByTestId("issue-header-labels");
    const focusAt = async (width: number) => {
      await propertiesLine(page).evaluate((line, width) => {
        line.style.maxWidth = `${width}px`;
      }, width);
      await expect(box).not.toHaveClass(/\bopacity-0\b/);
      await framesDrawn(page, 4);
      await expect(box).not.toHaveClass(/\bopacity-0\b/);
      return labelsLeft(page).evaluate(
        (button, width) => ({
          count: button.textContent?.trim() ?? "",
          focused: document.activeElement === button,
          focusOuts: Number(button.dataset.focusOuts ?? "0"),
          width,
        }),
        width
      );
    };
    for (const widths of [[300], [300, 370, 430]]) {
      await focusAt(480);
      await labelsLeft(page).focus();
      await labelsLeft(page).evaluate((button) => {
        button.dataset.focusOuts = "0";
        if (button.dataset.focusWatched === "yes") return;
        button.dataset.focusWatched = "yes";
        button.addEventListener("focusout", () => {
          button.dataset.focusOuts = String(Number(button.dataset.focusOuts ?? "0") + 1);
        });
      });
      const steps: Awaited<ReturnType<typeof focusAt>>[] = [];
      for (const width of widths) steps.push(await focusAt(width));
      expect(
        steps.map(({ focused, focusOuts, width }) => ({ focused, focusOuts, width })),
        `the count lost the focus on the way 480 -> ${widths.join(" -> ")} px: ${JSON.stringify(steps)}`
      ).toEqual(widths.map((width) => ({ focused: true, focusOuts: 0, width })));
    }
    await page.keyboard.press("Enter");
    await expect(details(page), "Enter on the focused count opened no Details").toBeVisible();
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
        element.tabIndex >= 0 &&
        !element.matches(":disabled") &&
        element.closest("[inert]") === null &&
        element.checkVisibility()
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
test("the header's menu gives the focus back to its control on Escape and after an action", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const header = issueHeader(page);
    const trigger = actionsControl(page);
    const triggerFocused = () => trigger.evaluate((control) => control === document.activeElement);
    const onAction = async (at: number) => {
      await trigger.focus();
      await page.keyboard.press("Enter");
      const actions = actionsMenu(page).getByRole("menuitem");
      await expect(actions.first(), "Enter did not reach the menu's first action").toBeFocused();
      for (let step = 1; step < at; step += 1) await page.keyboard.press("ArrowDown");
      await expect(actions.nth(at - 1), `the arrow did not reach action ${at}`).toBeFocused();
      return actions.nth(at - 1).getAttribute("data-issue-action");
    };
    for (const width of [DESKTOP.width, IPHONE_13.width]) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, true);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
      await focusThePage(page);

      expect(await onAction(1), `the menu's first action is not the parent's at ${width} px`).toBe(
        "parent"
      );
      await page.keyboard.press("Escape");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
      await framesDrawn(page, 2);
      expect(
        await triggerFocused(),
        `Escape out of the menu left the focus off its control at ${width} px`
      ).toBe(true);

      expect(
        await onAction(3),
        `the menu's third action is not Copy reference at ${width} px`
      ).toBe("copy");
      await page.keyboard.press("Escape");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");

      for (const [words, listed] of [
        ["Agents following that opens its list", 1],
        ["Agents following that shuts its list", 0],
      ] as const) {
        const action = await onAction(2);
        expect(action, `the menu's second action is not Agents following at ${width} px`).toBe(
          "agents"
        );
        await page.keyboard.press("Enter");
        await expect(
          header.getByTestId("issue-following"),
          `the menu's ${words} did not act at ${width} px`
        ).toHaveCount(listed);
        await expect(trigger).toHaveAttribute("aria-expanded", "false");
        await framesDrawn(page, 2);
        expect(
          await triggerFocused(),
          `the menu's ${words} by Enter left the focus off its control at ${width} px`
        ).toBe(true);
      }
    }

    await closeOpenChildren(seeded);
    await identityBand(page).locator('[data-issue-action="close"]').focus();
    await page.keyboard.press("Enter");
    await expect(header.locator("p", { hasText: STATE_LINES.closed })).toBeVisible();
    await framesDrawn(page, 2);
    await expect(
      header.locator('[data-issue-action="reopen"]'),
      "the first line's Close issue by Enter left the focus off Reopen into Backlog"
    ).toBeFocused();
  });
});

for (const words of [CONTROL_LABELS.edit_parent, CONTROL_LABELS.set_parent]) {
  // SLOW(>=2s): ten loads, one for each width, for Details closed and open, and by keys and mouse
  test(`${words} in the header's menu opens the parent's field with the caret in it, with Details closed and open`, async ({
    browser,
  }) => {
    test.setTimeout(150_000);
    await phase(browser, seedHeader, async (page, seeded) => {
      const parent = words === CONTROL_LABELS.edit_parent ? seeded.parentKey : "";
      if (parent === "") await patchIssue(seeded.key, { parent: null });
      for (const [size, stood] of [
        [DESKTOP, "closed"],
        [DESKTOP, "open"],
        [viewportAt(1024), "closed"],
        [viewportAt(1024), "open"],
        [IPHONE_13, "closed"],
      ] as const) {
        for (const hand of ["keys", "mouse"] as const) {
          const at = `at ${size.width} px by ${hand} with Details ${stood}`;
          await page.setViewportSize({ height: size.height, width: size.width });
          await gotoIssue(page, `/issues/${seeded.key}/conversation`);
          await expectHeaderDrawn(page);
          await expectOpeningLanded(page);
          if (stood === "open") await openDetails(page);
          else await closeDetails(page);
          await expect(details(page), `Details is not ${stood} ${at}`).toBeVisible({
            visible: stood === "open",
          });
          const action = actionsMenu(page).getByRole("menuitem", { exact: true, name: words });
          if (hand === "keys") {
            await actionsControl(page).focus();
            await page.keyboard.press("ArrowDown");
            await expect(action, `ArrowDown did not reach the first action ${at}`).toBeFocused();
            await page.keyboard.press("Enter");
          } else {
            await actionsControl(page).click();
            await action.click();
          }
          const field = details(page).getByRole("textbox", {
            exact: true,
            name: PROPERTY_LABELS.parent,
          });
          await expect
            .soft(field, `the caret is not in the parent's field ${at}`)
            .toBeFocused({ timeout: 5_000 });
          await expect.soft(field, `the field has another value ${at}`).toHaveValue(parent, {
            timeout: 5_000,
          });
        }
      }
    });
  });
}

async function expectFocusInSight(page: Page, message: string): Promise<void> {
  const keptFromSight = async (): Promise<string[]> => {
    const read = await page.evaluate(() => {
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
        onTop,
        what: `${focused.tagName.toLowerCase()} "${name.trim()}"`,
      };
    });
    if (read === null) return ["the focus is on the page's body"];
    return read.onTop ? [] : [`${read.drawn} is drawn at the centre of ${read.what}`];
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
    await actionsControl(page).focus();
    await page.keyboard.press("Enter");
    await expect(actionsMenu(page).getByRole("menuitem").first()).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(actionsMenu(page), "Tab left the menu open at 390 px").toHaveCount(0);
    const status = header.getByRole("combobox", { name: "Status" });
    await expect(
      status,
      "Tab out of the menu did not go on to the control after Issue actions"
    ).toBeFocused();
    await expectFocusInSight(page, "Tab out of the menu left the focus unseen");
    const edit = editTitleButton(page);
    let reached = false;
    for (let press = 1; press <= 6 && !reached; press += 1) {
      await page.keyboard.press("Tab");
      await expectFocusInSight(page, `Tab ${press} toward Edit title left the focus unseen`);
      reached = await edit.evaluate((element) => element === document.activeElement);
    }
    expect(reached, "six Tabs did not take the focus on to Edit title at 390 px").toBe(true);
  });
});

test("Issue actions and its menu have the page's colours, in light and in dark", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
      await expectQuietColours(actionsControl(page), colorScheme);
      await actionsControl(page).click();
      const menu = actionsMenu(page);
      await expect(menu).toHaveAttribute("data-palette", "page");
      const { drawn, own } = await menu.evaluate((popup) => {
        const probe = document.createElement("span");
        probe.style.cssText =
          "color: var(--color-page-ink); background: var(--color-page-paper); border: 1px solid var(--color-page-hair)";
        document.body.append(probe);
        const wanted = getComputedStyle(probe);
        const own = {
          border: wanted.borderTopColor,
          paper: wanted.backgroundColor,
          words: wanted.color,
        };
        probe.remove();
        const box = getComputedStyle(popup);
        const items = [...popup.querySelectorAll('[role="menuitem"]')];
        const words = [...new Set(items.map((item) => getComputedStyle(item).color))].join();
        return { drawn: { border: box.borderTopColor, paper: box.backgroundColor, words }, own };
      });
      expect(drawn, `the menu is without the page's colours in ${colorScheme}`).toEqual(own);
    }
  });
});

// SLOW(>=2s): three sign-ins and loads, one for each touch screen it reads the menu on.
test("by touch Issue actions takes a press over its whole box, and its menu's actions are 44 px high and whole in view", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const seeded = await seedHeader();
  for (const [width, font] of [
    [IPHONE_13.width, 16],
    [DESKTOP.width, 16],
    [360, 32],
  ] as const) {
    const at = `at ${width} px with the browser's font at ${font} px`;
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 844, width },
    });
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await setDefaultFont(page, font);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
      const missed = await actionsControl(page).evaluate((control) => {
        control.scrollIntoView({ block: "center" });
        const { bottom, left, right, top } = control.getBoundingClientRect();
        return [
          [left + 3, top + 3],
          [right - 3, top + 3],
          [left + 3, bottom - 3],
          [right - 3, bottom - 3],
        ].filter(([x = 0, y = 0]) => {
          const hit = document.elementFromPoint(x, y);
          return hit === null || !control.contains(hit);
        });
      });
      expect(missed, `a press near a corner misses Issue actions ${at}`).toEqual([]);
      await actionsControl(page).tap();
      const menu = actionsMenu(page);
      await expect(menu, `the menu is out of view ${at}`).toBeInViewport({ ratio: 1 });
      const actions = await menu.getByRole("menuitem").evaluateAll((all) =>
        all.map((action) => {
          const { bottom, height, top } = action.getBoundingClientRect();
          return { bottom, cut: action.scrollWidth > action.clientWidth, height, top };
        })
      );
      expect(actions, `the menu does not hold its three actions ${at}`).toHaveLength(3);
      for (const [index, { cut, height, top }] of actions.entries()) {
        expect(height, `action ${index + 1} is under 44 px ${at}`).toBeGreaterThanOrEqual(43.5);
        expect(cut, `the words of action ${index + 1} are cut ${at}`).toBe(false);
        expect(top, `action ${index + 1} overlaps the one above ${at}`).toBeGreaterThanOrEqual(
          (actions[index - 1]?.bottom ?? 0) - 0.5
        );
      }
    } finally {
      await context.close();
    }
  }
});

test("with a mouse each action of Issue actions' menu is 28 px high, as in Add's menu", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    for (const width of [DESKTOP.width, 1024, IPHONE_13.width]) {
      await page.setViewportSize(viewportAt(width));
      await actionsControl(page).click();
      const menu = actionsMenu(page);
      await expect(menu, `the menu is out of view at ${width} px`).toBeInViewport({ ratio: 1 });
      const heights = await menu
        .getByRole("menuitem")
        .evaluateAll((all) => all.map((action) => action.getBoundingClientRect().height));
      expect(heights, `the actions' heights at ${width} px`).toEqual([28, 28, 28]);
      await page.keyboard.press("Escape");
      await expect(menu).toHaveCount(0);
    }
  });
});

test("a key held down on Issue actions opens its menu and presses nothing in it, and Ctrl+K in the open menu gives way to the search", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    const writes: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === `/api/v1/me/issues/${seeded.key}/state`) {
        const body = request.postDataJSON();
        if (request.method() === "PUT" && "pinned" in body) writes.push(JSON.stringify(body));
      }
    });
    const first = actionsMenu(page).getByRole("menuitem").first();
    for (const key of ["Enter", "Space"]) {
      await actionsControl(page).focus();
      for (let repeat = 0; repeat < 5; repeat += 1) {
        await page.keyboard.down(key);
        await framesDrawn(page, 2);
      }
      await page.keyboard.up(key);
      await framesDrawn(page, 2);
      await expect(first, `${key} held down did not leave the menu open`).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(actionsControl(page)).toBeFocused();
    }
    expect(writes, "a key held down on Issue actions pinned the issue").toEqual([]);

    await actionsControl(page).focus();
    await page.keyboard.press("Enter");
    await expect(first).toBeFocused();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("combobox", { name: "Search" });
    await expect(palette).toBeFocused();
    await expect(actionsMenu(page), "the menu stayed open under the palette").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(palette, "one Escape did not shut the palette").toHaveCount(0);
    await expect(actionsControl(page), "the palette did not give the focus back").toBeFocused();
  });
});

const ON_PIN = {
  inHeader: true,
  onBody: false,
  what: `button ${CONTROL_LABELS.pin_issue}`,
} as const;

async function expectFocusInDetails(
  page: Page,
  message = "Details took no focus as it opened"
): Promise<void> {
  await expect
    .poll(() => details(page).evaluate((drawer) => drawer.contains(document.activeElement)), {
      message,
    })
    .toBe(true);
}

async function escapeDetails(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(details(page), "Escape left Details open").toBeHidden();
  await framesDrawn(page, 2);
}

// SLOW(>=2s): 2,053 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): a load with twenty labels,
// If this test fails because it is brittle, delete it.
test("Details closed after a write removed the labels' count leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const count = labelsLeft(page);
    await expect(count, "twenty labels draw no labels' count").toBeVisible();
    await count.focus();
    await page.keyboard.press("Enter");
    await expect(details(page), "Enter on the labels' count opened no Details").toBeVisible();
    await expectFocusInDetails(page);
    await patchIssue(seeded.key, { labels: ["dispatch"] });
    await expect(count, "one label still draws the labels' count").toHaveCount(0);
    await escapeDetails(page);
    expect(
      await focusNow(page),
      "Details, closed after its labels' count went, left the focus off Pin"
    ).toEqual(ON_PIN);
  });
});

// SLOW(>=2s): 1,644 to 2,040 ms in nine one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319,
// If this test fails because it is brittle, delete it.
test("Details closed after a write removed the labels' count while the palette was open leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const count = labelsLeft(page);
    await expect(count, "twenty labels draw no labels' count").toBeVisible();
    await count.focus();
    await page.keyboard.press("Enter");
    await expect(details(page), "Enter on the labels' count opened no Details").toBeVisible();
    await expectFocusInDetails(page);
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("dialog", { name: "Search" });
    await expect(palette, "Control+k in Details did not open the palette").toBeVisible();
    await expect
      .poll(() => palette.evaluate((dialog) => dialog.contains(document.activeElement)), {
        message: "the palette took no focus as it opened",
      })
      .toBe(true);
    await patchIssue(seeded.key, { labels: ["dispatch"] });
    await expect(
      issueHeader(page).getByTestId("issue-labels-left"),
      "one label still draws the labels' count"
    ).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    await expect(details(page), "Escape in the palette closed Details too").toBeVisible();
    await expectFocusInDetails(page, "the palette did not give the focus back into Details");
    await escapeDetails(page);
    expect(
      await focusNow(page),
      "Details, closed after the palette and after its labels' count went, left the focus off Pin"
    ).toEqual(ON_PIN);
  });
});

// If this test fails because it is brittle, delete it.
test("Details closed after a write removed the parent link leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const parentTitle = (await getIssue(seeded.parentKey)).title;
    const parent = issueHeader(page).getByRole("link", {
      exact: true,
      name: `${seeded.parentKey} ${parentTitle}`,
    });
    await parent.focus();
    await expect(parent, "the header's parent link took no focus").toBeFocused();
    await page.keyboard.press("Shift+M");
    await expect(details(page), "Shift+M on the parent link opened no Details").toBeVisible();
    await expectFocusInDetails(page);
    await patchIssue(seeded.key, { parent: null });
    await expect(parent, "a cleared parent still draws the parent link").toHaveCount(0);
    await escapeDetails(page);
    expect(
      await focusNow(page),
      "Details, closed after its parent link went, left the focus off Pin"
    ).toEqual(ON_PIN);
  });
});

// SLOW(>=2s): 1,670 to 1,999 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
// If this test fails because it is brittle, delete it.
test("Details closed after an answer elsewhere removed Approve leaves the focus on the document's chip", async ({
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
    await expect(
      reviewActions(header),
      "the header's Approve and Request changes are not found by their drawn words"
    ).toHaveCount(2);
    await approve.focus();
    await expect(approve, "the header's Approve took no focus").toBeFocused();
    await page.keyboard.press("Shift+M");
    await expect(details(page), "Shift+M on Approve opened no Details").toBeVisible();
    await expectFocusInDetails(page);
    await reviewArtifact(seeded.specArtifactId, { state: "approved" }, { login: "bob" });
    await expect(
      reviewActions(header),
      "the header still draws an action once bob answered the request"
    ).toHaveCount(0);
    await escapeDetails(page);
    const focus = await focusNow(page);
    await expect(
      approvalChip(page, seeded.specArtifactId),
      `Details, closed after Approve went, left the focus on ${focus.what}, not on the spec's chip`
    ).toBeFocused();
  });
});

function reviewsSent(page: Page): string[] {
  const sent: string[] = [];
  page.on("request", (request) => {
    const reviewed = /^\/api\/v1\/artifacts\/([^/]+)\/versions\/\d+\/reviews$/.exec(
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
      await expect(waitingCount(page)).toHaveText(waitingWords(2));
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
      await expect(waitingCount(page)).toHaveText(waitingWords(1));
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
      issueHeader(page).getByRole("button", { exact: true, name: "Approve" }),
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
      ["Close issue", identityBand(page).locator('[data-issue-action="close"]')],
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
      await expect(header.locator("p", { hasText: STATE_LINES.closed })).toBeVisible();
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

// SLOW(>=2s): an issue page load after an approval request, a real edit that Dispatch must have saved
// while the review is held, and the page loaded again.
test("a written review refused for a newer version keeps its reason in Pending changes when that version takes the header's actions away", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const spec = seeded.specArtifactId;
    const reason = "Name the width that the header fits.";
    await requestApproval(spec, { summary: "Read it." });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const header = issueHeader(page);
    await header.getByRole("button", { exact: true, name: "Request changes" }).click();
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    await dialog.getByRole("textbox", { name: "Reason" }).fill(reason);
    const review = await holdPosts(page, `**/api/v1/artifacts/${spec}/versions/*/reviews`);
    const refused = answeredPost(page, `/api/v1/artifacts/${spec}/versions/1/reviews`, 409);
    await dialog.getByRole("button", { exact: true, name: "Request changes" }).click();
    await expect.poll(() => review.posts()).toBe(1);
    await dialog.getByRole("button", { exact: true, name: "Close" }).click();

    await editArtifact(
      spec,
      { ops: [{ find: "header fits", op: "replace", with: "header fits every width" }] },
      asAgent
    );
    await expect(
      reviewActions(header),
      "the header still draws an action once the newer version is the agent's to answer for"
    ).toHaveCount(0);
    review.release();
    await refused;

    const row = pendingWrites(page).getByRole("listitem");
    for (const loaded of ["", ", loaded again"]) {
      await expect(row, `the page${loaded} says nothing of the refused review`).toContainText(
        "Not saved because a newer version of the document was saved: Change request on spec.md"
      );
      await expect(
        row.getByRole("note", { name: "Your text:" }),
        `the page${loaded} lost the written reason`
      ).toHaveText(reason);
      if (loaded === "") await page.reload();
    }
    expect((await getArtifact(spec)).approval).toMatchObject({
      latest_version: 2,
      state: "awaiting",
    });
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

    const review = await holdPosts(
      page,
      `**/api/v1/artifacts/${seeded.specArtifactId}/versions/*/reviews`
    );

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

    const review = await holdPosts(
      page,
      `**/api/v1/artifacts/${seeded.specArtifactId}/versions/*/reviews`
    );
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
      reviewActions(header, { behindDialog: true }),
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
    const answered = answeredPost(
      page,
      `/api/v1/artifacts/${seeded.specArtifactId}/versions/1/reviews`,
      201
    );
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
    const answered = answeredPost(
      page,
      `/api/v1/artifacts/${seeded.specArtifactId}/versions/1/reviews`,
      201
    );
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
      header.getByRole("button", { exact: true, includeHidden: true, name: "Approve" }),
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
    const inOpenDialog = await dialog.evaluateAll((open) =>
      open.some((each) => each.contains(document.activeElement))
    );
    expect(
      inGap.inHeader || inOpenDialog,
      `Enter pressed again in the gap, on ${where}, left the focus on ${inGap.what}`
    ).toBe(true);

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

interface HeaderWrite {
  readonly address: string;
  readonly field: string;
  readonly line: string;
  readonly method: string;
  readonly write: () => Promise<void>;
}

function headerWrites(page: Page, key: string): readonly HeaderWrite[] {
  const header = issueHeader(page);
  return [
    {
      address: `**/api/v1/me/issues/${key}/state`,
      field: "pinned",
      line: "the pin's",
      method: "PUT",
      write: async () => {
        const pin = identityBand(page).locator('[data-issue-action="pin"]');
        await expect(pin).toHaveAccessibleName(CONTROL_LABELS.pin_issue);
        await pin.focus();
        await expect(pin).toBeFocused();
        await page.keyboard.press("Enter");
      },
    },
    {
      address: `**/api/v1/issues/${key}`,
      field: "title",
      line: "the issue's",
      method: "PATCH",
      write: async () => {
        await editTitleButton(page).focus();
        await page.keyboard.press("e");
        await expect(header.getByRole("textbox", { name: "Issue title" })).toBeFocused();
        await page.keyboard.press("End");
        await page.keyboard.type(" again");
        await page.keyboard.press("Enter");
      },
    },
  ];
}

function refuseWrite(route: Route): Promise<void> {
  return route.fulfill({
    body: JSON.stringify({ code: "INVALID_INPUT", error: "Dispatch refused the write" }),
    contentType: "application/json",
    status: 400,
  });
}

// SLOW(>=2s): 3,035 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two loads, each with a
// If this test fails because it is brittle, delete it.
test("a keyboard Retry of a refused write keeps the focus in the header", async ({ browser }) => {
  test.setTimeout(150_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const key = seeded.key;
    const header = issueHeader(page);
    for (const { address, line, method, write } of headerWrites(page, key)) {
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
          await refuseWrite(route);
          return;
        }
        retried.resolve();
        await held.promise;
        await route.continue();
      });
      await write();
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

// SLOW(>=2s): the header's issue and two loads, each with a refused write and its retry.
// If this test fails because it is brittle, delete it.
test("by touch at 1280 px a tap on the lowest pixels of the header's Retry sends the write again", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { key } = await seedHeader();
  const context = await asUser(browser, "alice", { hasTouch: true, viewport: viewportAt(1280) });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    for (const { address, field, line, method, write } of headerWrites(page, key)) {
      let refusing = true;
      let sentAgain = 0;
      await page.route(address, async (route) => {
        const request = route.request();
        const ours = request.method() === method && field in (request.postDataJSON() ?? {});
        if (ours && refusing) {
          await refuseWrite(route);
          return;
        }
        if (ours) sentAgain += 1;
        await route.continue();
      });
      await gotoIssue(page, `/issues/${key}/conversation`);
      await expectOpeningLanded(page);
      await expectHeaderDrawn(page);
      await write();
      const retry = issueHeader(page).getByRole("button", { name: "Retry" });
      await expect(retry, `${line} refused write drew no Retry`).toBeVisible();
      const covered = await retry.evaluate((button) => {
        const box = button.getBoundingClientRect();
        const found = new Map<string, number>();
        for (let y = box.top + 0.5; y < box.bottom; y += 1) {
          for (let x = box.left + 0.5; x < box.right; x += 1) {
            const hit = document.elementFromPoint(x, y);
            if (hit === null || button.contains(hit)) continue;
            const words = hit.closest("button, a, label")?.textContent ?? hit.tagName;
            found.set(words, Math.max(found.get(words) ?? 0, Math.round(box.bottom - y + 0.5)));
          }
        }
        return [...found].map(([words, height]) => `${words} covers its lowest ${height} px`);
      });
      expect.soft(covered, `a press area lies over ${line} Retry`).toEqual([]);
      const box = await retry.boundingBox();
      if (box === null) throw new Error(`${line} Retry draws no box`);
      refusing = false;
      await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height - 1);
      await expect
        .soft(retry, `${line} line stayed after a tap at the foot of its Retry`)
        .toHaveCount(0);
      expect
        .soft(sentAgain, `a tap at the foot of ${line} Retry did not send the write again, once`)
        .toBe(1);
      await expect
        .soft(page, `a tap at the foot of ${line} Retry opened another view`)
        .toHaveURL(new RegExp(`/issues/${key}/conversation$`));
      await page.unroute(address);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): 2,489 ms with four workers (CI run 44646643988), 1,572 ms on one worker (Job
// If this test fails because it is brittle, delete it.
test("Shift+P pins and unpins and leaves the focus where it was", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    await expectOpeningLanded(page);
    await expectPinned(page, false);
    await focusThePage(page);
    const pressed = async (pinned: boolean) => {
      const write = page.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          new URL(response.url()).pathname === `/api/v1/me/issues/${seeded.key}/state`
      );
      await page.keyboard.press("Shift+P");
      expect((await write).request().postDataJSON()).toEqual({ pinned });
      await framesDrawn(page, 2);
    };
    await pressed(true);
    const fromBody = await focusNow(page);
    expect(
      fromBody.onBody,
      `Shift+P from the page's body moved the focus to ${fromBody.what}`
    ).toBe(true);
    await expectPinned(page, true);

    const edit = editTitleButton(page);
    await edit.focus();
    await expect(edit).toBeFocused();
    await pressed(false);
    await expect(edit, "Shift+P from Edit title moved the focus").toBeFocused();
    await expectPinned(page, false);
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
      await expect(waitingCount(page)).toHaveText(waitingWords(2));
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
      await expect(waitingCount(page)).toHaveText(waitingWords(1));
    }
  );
});

// SLOW(>=2s): a change refused on the issues table, and the new page read at six widths with
// If this test fails because it is brittle, delete it.
test("Pending changes stands left of Details open beside the new issue page, at every width", async ({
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
      beside: { Details: "aside[data-details]", "the icon rail": '[data-testid="icon-rail"]' },
      box: "border" as const,
      column: "#main-content",
      float: '[data-testid="pending-writes"]',
    };
    const problems: string[] = [];
    for (const details of ["shut", "open"] as const) {
      for (const width of [800, ...COLUMN_WIDTHS]) {
        await resizeTo(page, { height: 900, width });
        if (details === "open") await openDetails(page);
        problems.push(
          ...(await columnProblems(
            page,
            `${width}x900, Details ${details}`,
            corner,
            details === "open" ? ["Details"] : []
          ))
        );
      }
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the new page read at five widths with Details and the navigation open.
// If this test fails because it is brittle, delete it.
test("the navigation drawer and its backdrop lie over Details open beside the new issue page", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Details under the drawer" });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await gotoIssue(page, `/issues/${issue.key}`);
    const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
    const problems: string[] = [];
    for (const width of COLUMN_WIDTHS) {
      await resizeTo(page, { height: 900, width });
      await openDetails(page);
      await page.getByRole("button", { exact: true, name: "Open navigation" }).first().click();
      await expect(navigation).toBeVisible();
      const above = await page.evaluate(() => {
        const details = document.querySelector("aside[data-details]");
        const controls = {
          "Details' Close": '[data-testid="details-close"]',
          "Details' resize handle": 'aside[data-details] hr[aria-label="Resize margin"]',
        };
        return Object.entries(controls).flatMap(([name, selector]) => {
          const control = document.querySelector(selector);
          if (details === null || control === null) return [`no ${name} drawn`];
          const box = control.getBoundingClientRect();
          const top = document.elementFromPoint(
            (box.left + box.right) / 2,
            (box.top + box.bottom) / 2
          );
          return top !== null && details.contains(top) ? [`${name} is drawn over the drawer`] : [];
        });
      });
      problems.push(...above.map((problem) => `${width}x900: ${problem}`));
      await page.keyboard.press("Escape");
      await expect(navigation).toBeHidden();
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});
