/** @stack real each row writes the header's issue, its questions and its approval requests through
 *  the server and reads back what the header's controls write: the title, the status, the priority,
 *  the pin and an approval */
import { statusGlyph } from "../web/src/components/status-glyph";
import { ACTION_WORDS } from "../web/src/features/issue-page/approval-chip-box";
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
import { pickFromList } from "./filters";
import { openWithFloats, routeFloats, seedRefusedMove } from "./foot-floats";
import {
  acrossABreakpoint,
  expectStillOnBody,
  nextFrames,
  openAt,
  resizeTo,
  scrollOffsets,
} from "./frames";
import { closeDetails, gotoIssue, openDetails, phase } from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import {
  actionsMenuDrop,
  approvalChip,
  approvalEntry,
  asAgent,
  assigneeTrigger,
  attachHeaderLabels,
  closeOpenChildren,
  DESKTOP,
  details,
  editTitleButton,
  expectHeaderDrawn,
  expectHeaderWithinItsLimit,
  firstControlOfRowOne,
  HEADER_PROJECT,
  headerFamilies,
  headerLabels,
  headerLimit,
  headerParts,
  headerReading,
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
  lineOrder,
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
import { safariPress } from "./safari-press";
import { answeredPost, holdPosts, navigateInApp } from "./sends";
import { settledState } from "./settled";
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

function labelsLeftWords(left: number): string {
  return `+${left} ${left === 1 ? CONTROL_LABELS.labels_left_one : CONTROL_LABELS.labels_left_many}`;
}

function exactly(words: string): RegExp {
  return new RegExp(`^${words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`);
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
  // Both callers wait for the header drawn and the title's editor focused first, so the control
  // is drawn here; a null box only throws.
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

// SLOW(>=2s): 27.6 s on chromium and 11.4 s on iphone (one worker on the two CPUs of an issue
test("the header holds its list and its limits at every width @phone", async ({ browser }) => {
  test.setTimeout(300_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const desktopProject = test.info().project.name !== "iphone";

    const firstPass = desktopProject ? [IPHONE_13.width, DESKTOP.width] : [IPHONE_13.width];
    for (const [index, width] of firstPass.entries()) {
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, index === 0);
      await expectHeaderDrawn(page);
      await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
      await expect(issueHeader(page)).toContainText(CONTROL_LABELS.not_requested);
      await expect(issueHeader(page).getByRole("button", { name: "Approve" })).toHaveCount(0);
      await expectHeaderWithinItsLimit(page, width, false, TYPEFACE);
    }

    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    const named = [
      new RegExp(`^a ${seeded.parentKey}$`),
      /^button Open navigation$/,
      /^button Copy issue key /,
      /^button Issue actions$/,
      /^button Details$/,
      /^h1 /,
      exactly(`button ${CONTROL_LABELS.edit_title}`),
      /^select Status$/,
      new RegExp(`^button Priority of ${seeded.key} P1$`),
      new RegExp(`^button Assignee of ${seeded.key} alice$`),
      /^issue-header$/,
      /^issue-details-control$/,
      /^issue-state-actions$/,
      /^issue-header-labels$/,
      /^issue-labels-left$/,
      /^issue-progress-children$/,
      /^issue-progress-subtree$/,
      /^issue-whose-turn$/,
      /^issue-approval-steps$/,
      /^button (Awaiting approval|Approve|Request changes)/,
      /^issue-route-unreachable$/,
      exactly(`text ${HEADER_PROJECT}`),
      exactly("text ›"),
      exactly(`text ${seeded.key}`),
      exactly(`text ${CONTROL_LABELS.not_requested}`),
    ];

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
      const inTheHeader: readonly (readonly [string, Locator, (string | RegExp)?])[] = [
        ["the project", band.getByText(HEADER_PROJECT, { exact: true }), HEADER_PROJECT],
        ["the parent", header.getByRole("link", { exact: true, name: seeded.parentKey })],
        ["the key", band.getByText(seeded.key, { exact: true }), seeded.key],
        ["the copy control", header.getByRole("button", { name: /^Copy issue key / })],
        [
          "the actions menu",
          header.getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }),
        ],
        ["Details", header.getByTestId("issue-details-control"), CONTROL_LABELS.details],
        ["the status", header.getByRole("combobox", { name: "Status" })],
        ["the priority", priorityTrigger(page, seeded.key), "P1"],
        ["the assignee", assigneeTrigger(page, seeded.key), "alice"],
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
        ["the count of what waits", waitingCount(page), /^Waiting on you \(\d+\)$/],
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
      // The first label, or, where no chip fits whole on the line, the labels' count alone,
      // which then names every label.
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
      expect(
        await header.getByRole("combobox", { name: "Status" }).inputValue(),
        `the status reads otherwise at ${width} px`
      ).toBe("in_progress");
      await expect(
        header.locator('label:has(> select[aria-label="Status"]) svg[data-status-glyph]'),
        `the status draws another shape, or none, at ${width} px`
      ).toHaveAttribute("data-status-glyph", statusGlyph("in_progress"));
      expect(
        await header
          .getByRole("button", { exact: true, name: "Approve" })
          .evaluate((approve) => [
            getComputedStyle(approve).backgroundColor,
            getComputedStyle(approve).color,
          ]),
        `Approve is not drawn in the ink at ${width} px`
      ).toEqual(["rgb(28, 25, 23)", "rgb(255, 255, 255)"]);

      const parts = await headerParts(page);
      expect(
        parts.filter((part) => !named.some((pattern) => pattern.test(part))),
        `the header draws parts its list does not name at ${width} px`
      ).toEqual([]);
      expect(
        [`text ${HEADER_PROJECT}`, `text ${seeded.key}`].filter((words) => !parts.includes(words)),
        `the header's parts leave out the words it draws as text at ${width} px`
      ).toEqual([]);
      const order = [
        "select Status",
        `button Priority of ${seeded.key} P1`,
        `button Assignee of ${seeded.key} alice`,
        "issue-progress-children",
        "issue-whose-turn",
        "issue-header-labels",
      ];
      expect(
        parts.filter((part) => order.includes(part)),
        `the properties line is out of the list's order at ${width} px`
      ).toEqual(order);
      expect(
        await lineOrder(page, [
          { name: "the count", selector: '[data-testid="issue-whose-turn"]' },
          { name: "the approval control", selector: "[data-approval-artifact]" },
          { name: "the labels", selector: '[data-testid="issue-header-labels"]' },
        ]),
        `the approval control is not between the count and the labels at ${width} px`
      ).toEqual(["the count", "the approval control", "the labels"]);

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
      await header.getByTestId("issue-details-control").click();
      await expect(details(page), "Details' control opened no Details").toBeVisible();
      await closeDetails(page);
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
    expect(
      await lineOrder(page, [
        { name: "the approval control", selector: "span", words: CONTROL_LABELS.not_requested },
        { name: "the route's marker", selector: '[data-testid="issue-route-unreachable"]' },
        { name: "the labels", selector: '[data-testid="issue-header-labels"]' },
      ]),
      `the route's marker is not between "${CONTROL_LABELS.not_requested}" and the labels`
    ).toEqual(["the approval control", "the route's marker", "the labels"]);
  });
});

// SLOW(>=2s): 7,145 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): two more projects and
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
    await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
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

for (const [name, position, offset, overflow, partlyVisible, extraCounted] of [
  ["fully clipped extra line is excluded", "absolute", 26, "hidden", false, false],
  ["partially visible extra line exceeds the limit", "absolute", 14, "hidden", true, true],
  ["visibly overflowing extra line exceeds the limit", "absolute", 26, "visible", false, true],
  [
    "an extra line its clipping parent does not hold exceeds the limit",
    "static",
    226,
    "hidden",
    false,
    true,
  ],
] as const) {
  test(`the header reader respects overflow clips: ${name}`, async ({ page }) => {
    const baseLines = Array.from({ length: 9 }, (_, index) => `Header line ${index + 1}`);
    await page.setContent(`
      <!doctype html>
      <html>
        <body style="margin: 0">
          <main data-issue-page style="font: 16px/20px monospace; width: 300px">
            <header data-issue-header style="display: contents">
              <div style="height: 260px; position: relative">
                <h1 style="font: inherit; margin: 0">${baseLines[0]}</h1>
                ${baseLines
                  .slice(1)
                  .map((line) => `<div>${line}</div>`)
                  .join("")}
                <div data-clip style="height: 20px; left: 0; overflow: ${overflow}; position: ${position}; top: 200px; width: 280px">
                  <span data-extra style="left: 0; position: absolute; top: ${offset}px; white-space: nowrap">Extra line</span>
                </div>
              </div>
            </header>
            <div data-filter-row style="height: 20px"></div>
          </main>
        </body>
      </html>
    `);
    const geometry = await page.locator("[data-clip]").evaluate((clip) => {
      const extra = clip.querySelector("[data-extra]");
      const row = document.querySelector("[data-filter-row]");
      if (extra === null || row === null) throw new Error("the clipping fixture is incomplete");
      const range = document.createRange();
      range.selectNodeContents(extra);
      const text = range.getBoundingClientRect();
      return {
        bandBottom: row.getBoundingClientRect().top,
        clipBottom: clip.getBoundingClientRect().bottom,
        overflow: getComputedStyle(clip).overflowY,
        position: getComputedStyle(clip).position,
        textBottom: text.bottom,
        textTop: text.top,
      };
    });
    expect(geometry.overflow).toBe(overflow);
    expect(geometry.position).toBe(position);
    expect(geometry.textBottom).toBeLessThan(geometry.bandBottom);
    expect(geometry.textBottom).toBeGreaterThan(geometry.clipBottom);
    expect(geometry.textTop < geometry.clipBottom, "the extra line starts inside the clip").toBe(
      partlyVisible
    );
    const reading = await headerReading(page);
    expect(reading).toEqual({
      height: 260,
      lines: extraCounted ? [...baseLines, "Extra line"] : baseLines,
    });
    const limit = headerLimit(IPHONE_13.width, true, 1);
    if (limit === undefined) throw new Error("390 px has no header limit");
    expect(
      (reading?.lines.length ?? 0) > limit.lines,
      `${reading?.lines.length} lines against the ${limit.lines}-line limit`
    ).toBe(extraCounted);
  });
}

// SLOW(>=2s): 18.9 s on chromium and 19.8 s on iphone (one worker on the two CPUs of an issue
test("the header holds its limits when the typeface does not load @phone", async ({ browser }) => {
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
    expect(
      (await headerFamilies(page))[0],
      `the header's text is not drawn in ${TYPEFACE} first`
    ).toBe(TYPEFACE);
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
        for (const [index, width] of [DESKTOP.width, IPHONE_13.width].entries()) {
          if (index > 0 || requestWaiting) {
            await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, true);
          }
          await expectHeaderDrawn(page);
          await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
          await expect
            .poll(() => typefaceStatuses(page), {
              message: `the ${TYPEFACE} face did not load at ${width} px`,
            })
            .toEqual(["loaded"]);
          await expectHeaderWithinItsLimit(page, width, requestWaiting, TYPEFACE);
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
          if (requestWaiting && width === IPHONE_13.width) {
            await attachHeaderLabels(without, "fallback-header-390-waiting");
          }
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

// SLOW(>=2s): three more issues written with their requests, documents and a decision, a load of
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
      await expect(waitingCount(page)).toHaveText("Waiting on you (2)");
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
    await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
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
    await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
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
      "Waiting on you (1)"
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
      await expect(waitingCount(alice)).toHaveText("Waiting on you (1)");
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
      await expect(waitingCount(alice)).toHaveText("Waiting on you (2)");

      await patchIssue(issue.key, { assignee: "bob" });
      expect(await waitingOnPersonOf(asked.id)).toBe("bob");
      await gotoIssue(bob, `/issues/${issue.key}/conversation`);
      await expect(waitingCount(bob)).toHaveText("Waiting on you (2)");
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

// SLOW(>=2s): 2,814 ms (one worker, Job e2e-rows-rdf2g at 43949bc0): three typed edits of the
test("a press on the status straight out of the title's editor lands on the status", async ({
  browser,
}) => {
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectHeaderDrawn(page);
    const edit = editTitleButton(page);
    const editor = issueHeader(page).getByRole("textbox", { name: "Issue title" });
    const status = issueHeader(page).getByRole("combobox", { name: "Status" });

    await edit.click();
    await expect(editor).toBeFocused();
    await status.click();
    await expect(status, "the status took no focus with nothing edited").toBeFocused();
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");

    await edit.click();
    await expect(editor).toBeFocused();
    await editor.pressSequentially("edited ");
    await status.click();
    await expect(status, "the press out of an edited title landed on nothing").toBeFocused();
    await expect
      .poll(async () => (await getIssue(seeded.key)).title, {
        message: "the title the reader left was not saved",
      })
      .toContain("edited");
    await status.selectOption("todo");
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
    await status.selectOption("testing");
    await expect(status, "the status picked while the title saved was not drawn").toHaveValue(
      "testing"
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
    // A second write of the pick would be sent as the first one settles, so 500 ms past that is
    // many frames past where a late duplicate would show.
    await page.waitForTimeout(500);
    expect(statusWrites, "the status picked while the title saved was not written once").toBe(1);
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

// SLOW(>=2s): 6.5 s (one worker on the two CPUs of an issue pod, at 16b96e0b): two loads, a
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
    // The editor is focused above, so it is drawn here; a null box only throws.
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
    await status.selectOption("todo");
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

// SLOW(>=2s): 3,328 ms on chromium and 1,642 ms on iphone (one worker, Job e2e-rows-rdf2g at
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
      // Read once the band has said it is at the top (the wait above), so this one reading is the
      // settled state; the `if` only refuses a page that draws no header at all.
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

// SLOW(>=2s): 3,938 ms on chromium and 2,597 ms on iphone (one worker, Job e2e-rows-rdf2g at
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
            await openAt(page, viewportAt(width), `/issues/${root.key}/conversation`, true);
            await expectHeaderDrawn(page);
            await expect(issueHeader(page).getByTestId("issue-approval-steps")).toBeVisible();
            await expect(issueHeader(page).getByTestId("issue-progress-subtree")).toBeVisible();
            if (waiting) await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
            await expectHeaderWithinItsLimit(page, width, waiting, TYPEFACE);
          }
        }
      } finally {
        await context.close();
      }
    }
  );
});

// SLOW(>=2s): 3,199 to 3,779 ms in three one-worker runs (Job e2e-rows-klnz7 at 4788afaa), when the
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
                `Waiting on you (${root.documents.length})`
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
      await framesDrawn(swapping, 4);
      const inTheFallback = await labelsAgainstTheCount(swapping);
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
      await framesDrawn(swapping, 4);
      const inTheFace = await labelsAgainstTheCount(swapping);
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
    await expect(status).toHaveValue("in_progress");
    const statusFocused = () => status.evaluate((select) => select === document.activeElement);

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
    await page.keyboard.press("ArrowDown");
    await expect(status).toHaveValue("testing");
    await framesDrawn(page, 2);
    expect(
      await statusFocused(),
      "a keyboard pick of the status moved the focus off the status"
    ).toBe(true);

    await page.keyboard.press("ArrowDown");
    await expect(status, "a second arrow key while the status saved picked nothing").toHaveValue(
      "needs_review"
    );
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
      await openAt(page, viewportAt(width), `/issues/${seeded.key}/conversation`, true);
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

      for (const words of ["pin", "unpin"]) {
        const action = await onAction(1);
        expect(action, `the menu's first action is not the pin at ${width} px`).toBe("pin");
        const written = page.waitForResponse(
          (response) =>
            response.request().method() !== "GET" &&
            new URL(response.url()).pathname.includes(seeded.key)
        );
        await page.keyboard.press("Enter");
        await written;
        await expect(trigger).toHaveAttribute("aria-expanded", "false");
        await framesDrawn(page, 2);
        expect(
          await triggerFocused(),
          `the menu's ${words} by Enter left the focus off its control at ${width} px`
        ).toBe(true);
      }
    }

    await closeOpenChildren(seeded);
    const action = await onAction(2);
    expect(action, "the menu's second action is not Close issue").toBe("close");
    await page.keyboard.press("Enter");
    await expect(header.getByText(STATE_LINES.closed, { exact: true })).toBeVisible();
    await framesDrawn(page, 2);
    expect(
      await triggerFocused(),
      "the menu's Close issue by Enter left the focus off its control"
    ).toBe(true);
  });
});

async function expectFocusInSight(page: Page, menuId: string, message: string): Promise<void> {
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

// SLOW(>=2s): 1,333 to 1,941 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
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
        // Each Tab moves the focus before its press resolves, so one read says where it went.
        reached = await target.evaluate((element) => element === document.activeElement);
      }
      expect(reached, `six Tabs did not take the focus on to ${what} at 390 px`).toBe(true);
    }
  });
});

const ON_ISSUE_ACTIONS = {
  inHeader: true,
  onBody: false,
  what: `button ${CONTROL_LABELS.issue_actions}`,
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
      "Details, closed after its labels' count went, left the focus off Issue actions"
    ).toEqual(ON_ISSUE_ACTIONS);
  });
});

// SLOW(>=2s): 1,644 to 2,040 ms in nine one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319,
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
    await expect(count, "one label still draws the labels' count").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(palette, "Escape did not close the palette").toHaveCount(0);
    await expect(details(page), "Escape in the palette closed Details too").toBeVisible();
    await expectFocusInDetails(page, "the palette did not give the focus back into Details");
    await escapeDetails(page);
    expect(
      await focusNow(page),
      "Details, closed after the palette and after its labels' count went, left the focus off Issue actions"
    ).toEqual(ON_ISSUE_ACTIONS);
  });
});

test("Details closed after a write removed the parent link leaves the focus in the header", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectHeaderDrawn(page);
    const parent = issueHeader(page).getByRole("link", { exact: true, name: seeded.parentKey });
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
      "Details, closed after its parent link went, left the focus off Issue actions"
    ).toEqual(ON_ISSUE_ACTIONS);
  });
});

// SLOW(>=2s): 1,670 to 1,999 ms in six one-worker runs, Jobs e2e-rows-2chx9 at 2e3f0319 and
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
      await expect(waitingCount(page)).toHaveText("Waiting on you (2)");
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
      await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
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
      await expect(waitingCount(page)).toHaveText("Waiting on you (2)");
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
      await expect(waitingCount(page)).toHaveText("Waiting on you (1)");
    }
  );
});

// SLOW(>=2s): a change refused on the issues table, and the new page read at six widths with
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
