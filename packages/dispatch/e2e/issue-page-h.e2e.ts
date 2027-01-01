/** @stack real the seed's approvals, claim, blockers and pins are the server's own, and one row
 *  writes each control's value through Dispatch and reads it back after a reload */
import AxeBuilder from "@axe-core/playwright";
import {
  dueDateControlName,
  dueDateTextControlName,
} from "../web/src/features/issue/DueDateControl";
import { labelsControlName } from "../web/src/features/issue/IssueLabels";
import { repoControlName, repoTextControlName } from "../web/src/features/issue/RepoControl";
import {
  blockedByControlName,
  referencedByControlName,
} from "../web/src/features/issue-page/details-names";
import { DETAILS_ROW_REQUEST_EVENT } from "../web/src/features/issue-page/details-rows";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { MARGIN_SECTION_ORDER } from "../web/src/features/issue-page/page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  PHASE_WORDS,
  PROGRESS_NOUNS,
  ROLE_STATE_WORDS,
  STATE_LINES,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { PAGE_SIZE, showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import {
  priorityTriggerName,
  savingPriorityTriggerName,
} from "../web/src/features/priorities/IssuePriorityLine";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { buildDispatchReference } from "../web/src/features/refs/routes";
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
import { listOf, pickFromList } from "./filters";
import { refuseChanges } from "./foot-floats";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import {
  closeDetails,
  detailsControl,
  filterRow,
  gotoIssue,
  issuePage,
  issueRead,
  marginShell,
  openDetails,
  openMenu,
  phase,
  presetToggle,
  viewportAt,
} from "./issue-page";
import {
  addControl,
  asPlanner,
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
  marginSectionDisclosure,
  marginSlot,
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
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { assigneeTrigger, expectHeaderDrawn, priorityTrigger } from "./issue-page-p";
import { modKey } from "./keyboard-palette";
import { pendingWrites } from "./keyed-writes";
import { type LegionStateSeed, seedLegionState } from "./legion-state-seed";
import { routeSocketRoundTrips, spendPageClock } from "./round-trips";
import { safariPress } from "./safari-press";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertWhole } from "./unclipped";
import { asUser } from "./users";

const ONE_DEVELOPMENT_ROWS = [
  PROPERTY_LABELS.status,
  PROPERTY_LABELS.priority,
  PROPERTY_LABELS.assignee,
  PROPERTY_LABELS.labels,
  PROPERTY_LABELS.advances,
  PROPERTY_LABELS.parent,
  PROPERTY_LABELS.due_date,
  PROPERTY_LABELS.blocked_by,
  PROPERTY_LABELS.blocks,
  PROPERTY_LABELS.repository,
  PROPERTY_LABELS.pull_request,
  PROPERTY_LABELS.external_links,
  PROPERTY_LABELS.claim,
  PROPERTY_LABELS.route,
  PROPERTY_LABELS.components,
  PROPERTY_LABELS.tasks,
];

const ONE_DUE_DATE = "2026-12-03";

const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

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

const ROW_GLYPHS = '[data-margin-section] > div > div > div:first-child > span[aria-hidden="true"]';
const STATUS_MARK =
  '[data-margin-section="development"] > div > div:first-child > div:last-child > span > svg[data-status-glyph]';

function hiddenHeight(locator: Locator): Promise<number> {
  return locator.evaluate((element) => {
    let most = 0;
    for (let node = element.parentElement; node !== null; node = node.parentElement) {
      if (getComputedStyle(node).overflowY !== "visible") {
        most = Math.max(most, node.scrollHeight - node.clientHeight);
      }
    }
    return most;
  });
}

async function assertWholeInDetails(page: Page, locators: readonly Locator[]): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport");
  try {
    await expect(async () => {
      await page.setViewportSize(viewport);
      const hidden = Math.max(...(await Promise.all(locators.map(hiddenHeight))));
      await page.setViewportSize({ height: viewport.height + hidden + 16, width: viewport.width });
      for (const locator of locators) await assertWhole(locator);
    }).toPass({ timeout: 5_000 });
  } finally {
    await page.setViewportSize(viewport);
  }
}

function firstUnderTheHead(page: Page): Promise<string> {
  return marginShell(page).evaluate((drawer) => {
    const close = drawer.querySelector('[data-testid="details-close"]');
    const head = [...drawer.children].find((child) => close !== null && child.contains(close));
    const development = drawer.querySelector('[data-margin-section="development"]');
    if (head === undefined || development === null) return "no head or no Development";
    const walker = document.createTreeWalker(drawer, NodeFilter.SHOW_ELEMENT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (!(node instanceof HTMLElement) || head.contains(node) || node === head) continue;
      if (
        !(head.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING) ||
        node.contains(development)
      ) {
        continue;
      }
      if (node.getBoundingClientRect().height === 0) continue;
      return development === node || development.contains(node)
        ? "development"
        : node.outerHTML.slice(0, 120);
    }
    return "nothing";
  });
}

// If this test fails because it is brittle, delete it.
test("Details opens on the properties and holds no conversation @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three } = seeded.keys;
    const desktopProject = test.info().project.name !== "iphone";
    if (desktopProject) {
      await page.setViewportSize(viewportAt(1440));
      const traffic = watchRequests(page);
      await gotoIssue(page, `/issues/${one}/conversation`);
      await expect(marginSlot(page)).toHaveCount(1);
      await expect
        .poll(() => traffic.settled(), { message: "the load's reads never ended" })
        .toBe(true);
      const urls = traffic.urls;
      const threeRef = `ref=${buildDispatchReference({ key: three, kind: "issue" })}`;
      const blocksRead = (url: string) =>
        url.includes("/api/v1/references?") && url.includes("kind=blocked_by");
      const titlesRead = (url: string) =>
        url.includes("/api/v1/reference-targets?") && url.includes(threeRef);
      const githubRead = (url: string) => new URL(url).pathname.startsWith("/api/github/rest/");
      expect(urls.filter(blocksRead), "closed Details read what ONE blocks").toEqual([]);
      expect(urls.filter(titlesRead), "closed Details read its blockers' titles").toEqual([]);
      expect(urls.filter(githubRead), "closed Details read ONE's links on GitHub").toEqual([]);
      await openDetails(page);
      await expect
        .poll(() => urls.some(blocksRead), { message: "Details read no Blocks" })
        .toBe(true);
      await expect
        .poll(() => urls.some(titlesRead), { message: "Details read no blocker's title" })
        .toBe(true);
      await expect
        .poll(() => urls.some(githubRead), {
          message: "Details read none of ONE's links on GitHub",
        })
        .toBe(true);

      expect(await firstUnderTheHead(page), "Details does not open on Development").toBe(
        "development"
      );
      for (let round = 0; round < 2; round += 1) {
        for (const section of MARGIN_SECTION_ORDER) {
          await expect(
            page.locator(`[data-margin-section="${section}"]`),
            `the page draws ${section} other than once`
          ).toHaveCount(1);
        }
        await closeDetails(page);
        await openDetails(page);
      }
      await expect(
        marginShell(page).getByRole("tab", { name: /^(Comments|Pinned)\b/ })
      ).toHaveCount(0);
      await expect(
        marginShell(page).getByText(UNPINNED_COMMENT, { exact: false }),
        "Details draws a comment of the issue"
      ).toHaveCount(0);
      await expect(
        marginShell(page).getByText(QUESTION, { exact: false }),
        "Details draws a question of the issue"
      ).toHaveCount(0);
      await expect(
        marginShell(page).locator("[title]"),
        "an element of Details carries a title"
      ).toHaveCount(0);
      const editLabels = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(one, {
          labels: TWENTY_LABELS,
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      });
      await editLabels.click();
      await expect(page.getByRole("combobox", { name: "Search or create label" })).toBeVisible();
      const labelsPopover = page
        .getByRole("listbox", { name: "Labels options" })
        .locator("xpath=..");
      await expect(labelsPopover.getByRole("option").first()).toBeVisible();
      await expect(
        marginShell(page).locator("[title]").or(labelsPopover.locator("[title]")),
        "an element of Details or of its labels' popover carries a title"
      ).toHaveCount(0);
      await page.keyboard.press("Escape");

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

    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await blockedBy.getByRole("button", { name: blockedByControlName(one, 1) }).click();
    const blockersBox = blockedBy.getByLabel(`Issues ${one} waits on`, { exact: true });
    await expect(blockersBox).toBeFocused();
    await blockersBox.press("Escape");
    await nextFrames(page);
    await expect(marginShell(page), "Escape in the blocked-by box closed Details").toBeVisible();
    await expect(blockersBox, "Escape in the blocked-by box left its editor open").toHaveCount(0);
    for (const section of MARGIN_SECTION_ORDER) {
      await expect(marginSection(page, section)).toBeVisible();
    }
    expect(
      await page
        .getByTestId("margin-sheet")
        .evaluate((sheet) => sheet.scrollWidth <= sheet.clientWidth),
      "Details scrolls sideways at 390 px"
    ).toBe(true);
    const phonePin = pinsList(page).getByRole("link", { exact: true, name: PINNED_FIRST_LINE });
    await assertWholeInDetails(page, [phonePin]);
    await phonePin.click();
    await expect(marginShell(page), "a pin's link left Details open on a phone").toBeHidden();
    await expect(page).toHaveURL(
      buildIssuePath({ id: seeded.pinnedCommentId, key: one, kind: "comment" })
    );
    await openDetails(page);
    const firstDocument = (await getIssue(one)).artifacts?.[0];
    expect(firstDocument, `${one} holds no document`).toBeDefined();
    const documentPath = buildIssuePath({
      key: one,
      kind: "artifact",
      slug: firstDocument?.slug ?? "",
    });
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

// If this test fails because it is brittle, delete it.
test("every property with a value is visible in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three } = seeded.keys;
    await putProjectDefaultRepository(PROJECT, REPOSITORY);
    await patchIssue(one, { due_date: ONE_DUE_DATE });
    const desktopProject = test.info().project.name !== "iphone";
    const oneRead = await getIssue(one);
    expect(oneRead.due_date, `${one} holds no due date`).toBe(ONE_DUE_DATE);
    const opener = oneRead.created_by?.id;
    expect(opener, `${one} names no one who opened it`).toBeDefined();

    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      await expect(
        marginSection(page, "development").locator(
          ":scope > div > div > div:first-child > span[data-page-chrome]"
        ),
        `Development's rows are out of order at ${width} px`
      ).toHaveText(ONE_DEVELOPMENT_ROWS);
      await page.evaluate(() => document.fonts.ready.then(() => undefined));
      const glyphs = await marginSlot(page)
        .locator(ROW_GLYPHS)
        .evaluateAll((spans) =>
          spans.map((span) => {
            const icon = span.querySelector("svg");
            const text = document.createRange();
            text.selectNodeContents(span);
            return {
              column: span.getBoundingClientRect().width,
              drawn: (icon ?? text).getBoundingClientRect().width,
              glyph: icon === null ? (span.textContent ?? "") : "icon",
              row: span.nextElementSibling?.textContent ?? "",
            };
          })
        );
      expect(
        glyphs.map(({ row }) => row),
        `Details measures no Blocked by glyph at ${width} px`
      ).toContain(PROPERTY_LABELS.blocked_by);
      expect
        .soft(
          glyphs
            .filter(({ column, drawn }) => drawn > column)
            .map(
              ({ column, drawn, glyph, row }) =>
                `${row}'s ${glyph}: ${drawn} px in a column of ${column} px`
            ),
          `a row's glyph is drawn wider than its column at ${width} px`
        )
        .toEqual([]);
      await expect(
        marginSlot(page).locator(STATUS_MARK),
        `the Status row's pill draws its status mark other than as one shape at ${width} px`
      ).toHaveCount(1);
      const labels = detailsRow(page, PROPERTY_LABELS.labels).locator("[data-author-text]");
      await expect
        .poll(async () =>
          (await labels.allTextContents()).filter((label) => TWENTY_LABELS.includes(label))
        )
        .toEqual(TWENTY_LABELS);
      await assertWholeInDetails(
        page,
        TWENTY_LABELS.map((label) =>
          detailsRow(page, PROPERTY_LABELS.labels).getByText(label, { exact: true })
        )
      );
      await expect(
        detailsRow(page, PROPERTY_LABELS.tasks).getByTestId("issue-progress-tasks"),
        `the ${PROPERTY_LABELS.tasks} row does not count the spec's items at ${width} px`
      ).toHaveText(`1/2 ${PROGRESS_NOUNS.tasks}`);
      for (const label of [
        PROPERTY_LABELS.status,
        PROPERTY_LABELS.priority,
        PROPERTY_LABELS.assignee,
      ]) {
        await expect(
          detailsRow(page, label).locator('button, select, input, [role="combobox"]'),
          `the ${label} row holds a control at ${width} px`
        ).toHaveCount(0);
      }
      for (const [label, row] of [
        [PROPERTY_LABELS.labels, "labels"],
        [PROPERTY_LABELS.parent, "parent"],
        [PROPERTY_LABELS.route, "route"],
      ] as const) {
        await expect(detailsRow(page, label)).toHaveAttribute("data-details-row", row);
      }
      const pullRequest = detailsRow(page, PROPERTY_LABELS.pull_request).getByRole("link", {
        name: new RegExp(`#${PULL_NUMBER}\\b`),
      });
      const repository = detailsRow(page, PROPERTY_LABELS.repository).getByRole("button", {
        exact: true,
        name: repoTextControlName(one, { resolvedRepo: REPOSITORY, words: CONTROL_NAME_WORDS }),
      });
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
          "the spec's approval request",
          detailsRow(page, PROPERTY_LABELS.approval).locator(
            '[data-approval-step="spec"] [data-approval-artifact]'
          ),
        ],
        [
          "Referenced by's control",
          marginSection(page, "references").getByRole("button", {
            exact: true,
            name: referencedByControlName(undefined),
          }),
        ],
        [
          "a document's link",
          marginSection(page, "references").getByRole("link", { name: /notes-01\.md/ }),
        ],
      ];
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
      await repository.focus();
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
      console.log(`SDB-BOX ${width} ` + (await repositoryBox.evaluate((box) => { const st = getComputedStyle(box); const frame = box.parentElement; return JSON.stringify({ client: box.clientWidth, scroll: box.scrollWidth, width: box.getBoundingClientRect().width, pad: [st.paddingLeft, st.paddingRight], font: [st.fontSize, st.fontFamily.slice(0, 40), st.letterSpacing], frame: frame ? [frame.className.slice(0, 200), frame.getBoundingClientRect().width] : null, col: box.closest("dd")?.getBoundingClientRect().width ?? null, aside: document.querySelector("aside[data-details]")?.getBoundingClientRect().width ?? null }); })));
      const { clientWidth, scrollWidth } = await repositoryBox.evaluate((box) => ({
        clientWidth: box.clientWidth,
        scrollWidth: box.scrollWidth,
      }));
      expect
        .soft(
          Math.abs(fieldWidth - columnWidth),
          `the repository's box is ${fieldWidth} px wide in a value column of ${columnWidth} px at ${width} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          scrollWidth,
          `the repository's box cuts ${REPOSITORY}: its text takes ${scrollWidth} px and the box shows ${clientWidth} px of it at ${width} px`
        )
        .toBeLessThanOrEqual(clientWidth);
      await page.keyboard.press("Escape");
      await expect(
        repository,
        `Escape in the repository's box did not give the focus back to its text at ${width} px`
      ).toBeFocused();
      await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(three);
      await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(seeded.titles.three);
      for (const label of [
        ...ONE_DEVELOPMENT_ROWS,
        PROPERTY_LABELS.opened_by,
        PROPERTY_LABELS.approval,
      ]) {
        await expect(
          detailsRow(page, label).getByText(label, { exact: true }),
          `the ${label} row draws its name other than once at ${width} px`
        ).toHaveCount(1);
      }
      if (width === 390) {
        await assertWholeInDetails(page, [
          detailsRow(page, PROPERTY_LABELS.claim).getByTestId("issue-claim"),
          pullRequest,
        ]);
      }
      await expect(addControl(page), `ONE draws the add control at ${width} px`).toHaveCount(0);
      await closeDetails(page);
    }

    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const oneLeft = showMoreName(ONE_PAST_PAGE - PAGE_SIZE);
    const blocking = detailsRow(page, PROPERTY_LABELS.blocks).getByRole("link");
    await expect(blocking).toHaveCount(PAGE_SIZE);
    await detailsRow(page, PROPERTY_LABELS.blocks).getByRole("button", { name: oneLeft }).click();
    await expect(blocking).toHaveCount(ONE_PAST_PAGE);
    expect(
      await blocking.evaluateAll((links) =>
        links
          .filter((link) => Number(getComputedStyle(link).fontWeight) < 600)
          .map((link) => link.textContent)
      ),
      "a key of Blocks is not bold"
    ).toEqual([]);
    for (const [index, key] of seeded.keys.blocks.entries()) {
      const link = detailsRow(page, PROPERTY_LABELS.blocks).getByRole("link", {
        exact: true,
        name: key,
      });
      await expect(link, `Blocks draws no ${key}`).toHaveCount(1);
      await expect(
        link.locator("xpath=following-sibling::span[1]"),
        `Blocks draws ${key} without its title`
      ).toHaveText(seeded.titles.blocks[index] ?? "");
    }
    const showMoreFiles = marginSection(page, "references").getByRole("button", {
      name: oneLeft,
    });
    await expect
      .poll(() => showMoreFiles.evaluate((button) => (button as HTMLElement).innerText), {
        message: "Files and documents' Show more is drawn without the space before its count",
      })
      .toBe(oneLeft);
    const documents = filesList(page).getByRole("link");
    await expect(documents).toHaveCount(PAGE_SIZE);
    await showMoreFiles.click();
    await expect(documents).toHaveCount(ONE_PAST_PAGE);
    const firstDocument = (await getIssue(one)).artifacts?.[0];
    expect(firstDocument, `${one} holds no document`).toBeDefined();
    await expect(documents.first()).toHaveAttribute(
      "href",
      buildIssuePath({ key: one, kind: "artifact", slug: firstDocument?.slug ?? "" })
    );
    const referencedBy = marginSection(page, "references").getByRole("button", {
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
    await page.setViewportSize(viewportAt(1440));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    await expect(documents.first()).toBeVisible();
    await expect(
      detailsRow(page, PROPERTY_LABELS.approval).getByRole("button", {
        exact: true,
        name: "Approve",
      })
    ).toBeVisible();
    const axe = await new AxeBuilder({ page })
      .withTags(AXE_TAGS)
      .include("aside[data-details]")
      .analyze();
    console.log("SDB-AXE " + JSON.stringify(axe.violations.map((v) => ({ id: v.id, nodes: v.nodes.map((n) => ({ html: n.html.slice(0, 400), target: n.target, summary: n.failureSummary })) }))));
    expect(axe.violations.map((violation) => violation.id)).toEqual([]);
  });
});

const LONGEST_LABEL = "a-label-of-forty-characters-and-no-space";

// If this test fails because it is brittle, delete it.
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

const LONG_REPOSITORY = "acme/a-repository-name-of-exactly-forty-chars";

// If this test fails because it is brittle, delete it.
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

function detailsHeadBottom(page: Page): Promise<number> {
  return marginShell(page).evaluate((drawer) => {
    const close = drawer.querySelector('[data-testid="details-close"]');
    const head = [...drawer.children].find((child) => close !== null && child.contains(close));
    return head?.getBoundingClientRect().bottom ?? Number.NaN;
  });
}

// If this test fails because it is brittle, delete it.
test("Add brings a control it reaches into view, so its popover opens under Details' head @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await page.setViewportSize({ height: 400, width: 390 });
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const labelsControl = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
      name: labelsControlName(two, { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    await expect(labelsControl).toHaveCount(1);
    await addControl(page).evaluate((control) => control.scrollIntoView({ block: "end" }));
    await nextFrames(page);
    const headBottom = await detailsHeadBottom(page);
    const before = await labelsControl.boundingBox();
    expect(
      (before?.y ?? 0) + (before?.height ?? 0),
      "the Labels control is in view below the head before Add reaches it, so the row proves nothing"
    ).toBeLessThanOrEqual(headBottom);
    await addControl(page).click();
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.labels })
      .click();
    const popover = page.getByRole("listbox", { name: "Labels options" }).locator("xpath=..");
    await expect(popover).toBeVisible();
    const [control, opened] = [await labelsControl.boundingBox(), await popover.boundingBox()];
    expect(
      control?.y ?? -1,
      "Add pressed the Labels control under Details' head"
    ).toBeGreaterThanOrEqual(headBottom - 1);
    expect(opened?.y ?? -1, "the labels' popover opened over Details' head").toBeGreaterThanOrEqual(
      headBottom - 1
    );
    await page.keyboard.press("Escape");
  });
});

test("Add's menu opens in view in the page's colours, and End, a name and Tab move in it as in every shared menu", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.keys.two}/conversation`);
    await openDetails(page);
    const add = addControl(page);
    await add.evaluate((control) => control.scrollIntoView({ block: "end" }));
    await add.focus();
    await page.keyboard.press("Tab");
    const after = await page.evaluateHandle(() => document.activeElement);
    await page.keyboard.press("Shift+Tab");
    await expect(add, "Shift+Tab does not come back to Add").toBeFocused();
    await page.keyboard.press("Enter");
    const entries = openMenu(page).getByRole("menuitem");
    await expect(entries.first(), "Enter on Add does not reach the first entry").toBeFocused();
    await expect(openMenu(page), "Add's menu opens out of view").toBeInViewport({ ratio: 1 });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      const { drawn, page: own } = await openMenu(page).evaluate((list) => {
        const focused = document.activeElement;
        if (focused === null || !list.contains(focused)) throw new Error("no entry has the focus");
        const probe = document.createElement("span");
        probe.style.cssText =
          "color: var(--color-page-ink); background: var(--color-page-paper); border: 1px solid var(--color-page-hair)";
        const mark = document.createElement("span");
        mark.style.background = "var(--color-page-mark)";
        document.body.append(probe, mark);
        const look = (box: Element, words: Element, under: Element) => ({
          border: getComputedStyle(box).borderTopColor,
          ink: getComputedStyle(words).color,
          mark: getComputedStyle(under).backgroundColor,
          paper: getComputedStyle(box).backgroundColor,
        });
        const looks = { drawn: look(list, focused, focused), page: look(probe, probe, mark) };
        probe.remove();
        mark.remove();
        return looks;
      });
      expect(drawn, `Add's menu without the page's colours in ${colorScheme}`).toEqual(own);
    }
    await page.keyboard.press("End");
    await expect(entries.last(), "End does not reach the last entry").toBeFocused();
    await page.keyboard.type(PROPERTY_LABELS.labels.slice(0, 3));
    await expect(
      openMenu(page).getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.labels }),
      "typing a name does not reach its entry"
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(openMenu(page), "Tab leaves Add's menu open").toHaveCount(0);
    await expect
      .poll(
        () => after.evaluate((control) => control === document.activeElement),
        "Tab in Add's menu does not go to the control after Add"
      )
      .toBe(true);
  });
});

test("Add's menu keeps its mark on the entry in focus once another person fills in a property above it", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.keys.two}/conversation`);
    await openDetails(page);
    await addControl(page).focus();
    await page.keyboard.press("Enter");
    const entry = (name: string) => openMenu(page).getByRole("menuitem", { exact: true, name });
    await expect(openMenu(page).getByRole("menuitem").first()).toBeFocused();
    await expect(entry(PROPERTY_LABELS.labels)).toBeVisible();
    await page.keyboard.type(PROPERTY_LABELS.repository);
    await expect(entry(PROPERTY_LABELS.repository)).toBeFocused();
    await patchIssue(seeded.keys.two, { labels: ["filled-in"] });
    await expect(entry(PROPERTY_LABELS.labels), "Labels stayed in the menu").toHaveCount(0);
    await nextFrames(page);
    await expect(entry(PROPERTY_LABELS.repository), "the focus moved").toBeFocused();
    await expect(
      openMenu(page).locator("[data-highlighted]"),
      "the mark is not on the entry in focus"
    ).toHaveText(PROPERTY_LABELS.repository);
  });
});

for (const width of [1440, 1024]) {
  test(`on a touch screen ${width} px wide each entry of Add's menu is 44 px high and the menu is whole in view`, async ({
    browser,
  }) => {
    const seeded = await seedDetailsIssue();
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      await gotoIssue(page, `/issues/${seeded.keys.two}/conversation`);
      await openDetails(page);
      await addControl(page).tap();
      const menu = openMenu(page);
      const entries = menu.getByRole("menuitem");
      await expect(entries.first()).toBeVisible();
      const heights = await entries.evaluateAll((all) =>
        all.map((entry) => (entry instanceof HTMLElement ? entry.offsetHeight : 0))
      );
      expect(heights).toEqual(heights.map(() => 44));
      await expect(menu).toBeInViewport({ ratio: 1 });
      await expect(entries.last(), "the last entry is cut off").toBeInViewport({ ratio: 1 });
    } finally {
      await context.close();
    }
  });
}

for (const width of [390, 1366]) {
  // SLOW(>=2s): Details' seed and a load of the issue on a touch screen
  test(`on a touch screen ${width} px wide a section's heading, the due date and the repository in Details take a press over 44 px`, async ({
    browser,
  }) => {
    const seeded = await seedDetailsIssue();
    const { one } = seeded.keys;
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      await withIssuePage(context, "alice");
      const page = await context.newPage();
      await gotoIssue(page, `/issues/${one}/conversation`);
      await expectHeaderDrawn(page);
      await expect(filterRow(page), "the page draws no row of views").toBeVisible();
      await openDetails(page);
      const tap = async (control: Locator, across: number, away: number) => {
        await control.scrollIntoViewIfNeeded();
        const box = await control.boundingBox();
        if (box === null) throw new Error("Details lost a control");
        await page.touchscreen.tap(box.x + box.width * across, box.y + box.height / 2 + away);
      };

      const heading = marginSectionDisclosure(page, "development");
      let open = true;
      await expect(heading).toHaveAttribute("aria-expanded", "true");
      const gap = await heading.evaluate((button) => {
        const row = button.closest("section")?.getBoundingClientRect();
        const sign = button.closest("h2")?.querySelector('[aria-hidden="true"]');
        if (row === undefined || !sign) throw new Error("the heading lost its row or its sign");
        return [
          row.right - button.getBoundingClientRect().right,
          sign.getBoundingClientRect().left - row.left,
        ];
      });
      expect(
        gap,
        "the heading does not end, or its sign does not start, where the row does"
      ).toEqual([expect.closeTo(0, 0), expect.closeTo(0, 0)]);
      for (const across of [0.1, 0.98]) {
        for (const away of [-21, 21]) {
          await tap(heading, across, away);
          open = !open;
          await expect(
            heading,
            `a tap ${away} px from the heading's middle, ${across} of its width along, does not work it`
          ).toHaveAttribute("aria-expanded", String(open));
        }
      }

      const row = detailsRow(page, PROPERTY_LABELS.repository);
      const repositoryWords = row.getByRole("button", {
        exact: true,
        name: repoTextControlName(one, { resolvedRepo: REPOSITORY, words: { CONTROL_LABELS } }),
      });
      const repository = row.getByRole("combobox", { exact: true, name: repoControlName(one) });
      const dueDateRow = detailsRow(page, PROPERTY_LABELS.due_date);
      const dueDateWords = dueDateRow.getByRole("button", {
        exact: true,
        name: dueDateTextControlName(one, { dueDate: null, words: { CONTROL_LABELS } }),
      });
      const dueDate = dueDateRow.getByLabel(dueDateControlName(one), { exact: true });
      for (const [what, words, box] of [
        ["due date", dueDateWords, dueDate],
        ["repository", repositoryWords, repository],
      ] as const) {
        for (const away of [-21, 21]) {
          await tap(words, 0.5, away);
          await expect(
            box,
            `a tap ${away} px from the middle of the ${what}'s words opens no box`
          ).toBeFocused();
          await page.keyboard.press("Escape");
          await expect(words).toBeFocused();
        }
      }
      await repositoryWords.tap();
      await expect(repository).toBeFocused();
      for (const away of [-21, 21]) {
        await tap(repository, 0.5, away);
        await nextFrames(page);
        await expect(
          repository,
          `a tap ${away} px from the middle of the repository's box takes the focus out of it`
        ).toBeFocused();
      }
      const clear = row.getByRole("button", {
        exact: true,
        name: `Clear the repository of ${one}`,
      });
      await clear.scrollIntoViewIfNeeded();
      expect(
        await clear.evaluate((button) => {
          const box = button.getBoundingClientRect();
          return button.contains(document.elementFromPoint(box.x + box.width / 2, box.y + 1));
        }),
        "the repository's box takes the presses on the top of the button under it"
      ).toBe(true);
    } finally {
      await context.close();
    }
  });
}

test("with a mouse in a low window Add's menu keeps its entries 28 px high and scrolls to the last", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    await page.setViewportSize({ height: 400, width: 1440 });
    await gotoIssue(page, `/issues/${seeded.keys.two}/conversation`);
    await openDetails(page);
    await addControl(page).click();
    const menu = openMenu(page);
    const entries = menu.getByRole("menuitem");
    await expect(entries.first()).toBeVisible();
    const heights = await entries.evaluateAll((all) =>
      all.map((entry) => (entry instanceof HTMLElement ? entry.offsetHeight : 0))
    );
    expect(heights).toEqual(heights.map(() => 28));
    expect(
      await menu.evaluate((list) => list.scrollHeight > list.clientHeight),
      "the menu does not scroll"
    ).toBe(true);
    await expect(menu, "Add's menu is out of view").toBeInViewport({ ratio: 1 });
    await page.keyboard.press("End");
    await expect(entries.last(), "End does not scroll to the last entry").toBeInViewport({
      ratio: 1,
    });
  });
});

test("a press in the composer while Add's menu is open shuts the menu and leaves the focus in the composer", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.keys.two}/conversation`);
    await openDetails(page);
    await addControl(page).click();
    await expect(openMenu(page)).toBeVisible();
    const words = composerField(page);
    await words.click({ position: { x: 10, y: 8 } });
    await expect(openMenu(page)).toHaveCount(0);
    await nextFrames(page);
    await expect(words, "Add's menu took the focus from the pressed composer").toBeFocused();
  });
});

test("one Escape shuts the search opened over Add's menu, and the focus is on Add again", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.keys.two}/conversation`);
    await openDetails(page);
    await addControl(page).focus();
    await page.keyboard.press("Enter");
    await expect(openMenu(page).getByRole("menuitem").first()).toBeFocused();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const palette = page.getByRole("combobox", { name: "Search" });
    await expect(palette).toBeFocused();
    await expect(openMenu(page), "Add's menu stayed open under the search").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(palette, "one Escape did not shut the search").toHaveCount(0);
    await expect(addControl(page), "the search did not give the focus back").toBeFocused();
  });
});

// If this test fails because it is brittle, delete it.
test("Add skips checkVisibility when mutations stay inside Details' history @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const history = page.getByTestId("issue-history");
    await expect(history).toBeVisible();
    await expect(history.getByText(ANSWER_LINES.loading_history)).toHaveCount(0);
    await expect(addControl(page)).toBeVisible();
    await nextFrames(page);

    const result = await page.evaluate(async () => {
      const historyEl = document.querySelector('[data-testid="issue-history"]');
      const heading = historyEl?.querySelector("h2");
      const labelsBtn = document.querySelector<HTMLElement>(
        'button[aria-label^="Add a label to "]'
      );
      if (
        !(historyEl instanceof HTMLElement) ||
        !(heading instanceof HTMLElement) ||
        labelsBtn === null
      ) {
        throw new Error("Expected history heading and Labels control in Details");
      }
      const orig = Element.prototype.checkVisibility;
      let calls = 0;
      Element.prototype.checkVisibility = function checkVisibilitySpy(
        options?: CheckVisibilityOptions
      ) {
        calls += 1;
        return orig.call(this, options);
      };
      const waitTwoFrames = () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
        );
      try {
        const span = document.createElement("span");
        heading.append(span);
        span.setAttribute("aria-label", "hydrated ref");
        span.setAttribute("class", "italic");
        await waitTwoFrames();
        span.remove();
        await waitTwoFrames();
        const historyCalls = calls;

        labelsBtn.setAttribute("aria-disabled", "true");
        await waitTwoFrames();
        const outsideCalls = calls - historyCalls;
        labelsBtn.removeAttribute("aria-disabled");
        await waitTwoFrames();
        return { historyCalls, outsideCalls };
      } finally {
        Element.prototype.checkVisibility = orig;
      }
    });
    expect(result.historyCalls, "history mutation triggered checkVisibility").toBe(0);
    expect(
      result.outsideCalls,
      "outside control mutation did not trigger checkVisibility"
    ).toBeGreaterThan(0);
  });
});

// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, and a load to read back each write.
// If this test fails because it is brittle, delete it.
test("each control in Details saves and reads back", async ({ browser }) => {
  test.setTimeout(300_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three, two } = seeded.keys;
    const reopen = async (key: string) => {
      const path = `/issues/${key}/conversation`;
      await page.goto(path, { waitUntil: "commit" });
      await expect(issuePage(page), `${path} drew no [data-issue-page]`).toHaveCount(1);
      await issueRead(page, path);
      await openDetails(page);
    };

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
      .toEqual(relabelled);
    await closeDetails(page);
    await page.keyboard.press("l");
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
    await expect(marginShell(page), "l did not open Details").toBeVisible();
    await page.keyboard.press("Escape");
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

    await reopen(two);
    await expect(detailsRow(page, PROPERTY_LABELS.parent)).toContainText(CONTROL_LABELS.none);
    await expect(detailsRow(page, PROPERTY_LABELS.parent).getByRole("button").first()).toHaveText(
      CONTROL_LABELS.set_parent
    );
    await expect(
      detailsRow(page, PROPERTY_LABELS.repository).getByRole("button", {
        exact: true,
        name: repoTextControlName(two, { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      }),
      "TWO resolves to no repository, but its Repository row does not read None"
    ).toHaveText(CONTROL_LABELS.none);
    await addControl(page).click();
    const twoStored = await getIssue(two);
    await expect(
      issuePage(page).getByRole("heading", { level: 1, name: twoStored.title })
    ).toBeVisible();
    const assignee = assigneeTrigger(page, two);
    await expect(assignee, "the header draws no assignee control for TWO").toBeVisible();
    expect(twoStored.assignee, "TWO has an assignee, so Add would list none").toBeNull();
    await expect(
      openMenu(page).getByRole("menuitem"),
      "the Add menu lists other than TWO's empty fields, in `IssueAddMenu`'s order"
    ).toHaveText([
      PROPERTY_LABELS.parent,
      PROPERTY_LABELS.assignee,
      PROPERTY_LABELS.labels,
      PROPERTY_LABELS.route,
      PROPERTY_LABELS.due_date,
      PROPERTY_LABELS.blocked_by,
      PROPERTY_LABELS.repository,
      PROPERTY_LABELS.components,
      PROPERTY_LABELS.advances,
    ]);
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.assignee })
      .click();
    await expect(
      listOf(assignee),
      "Add's Assignee opened no list of the header's assignee control"
    ).toBeVisible();
    await expect(
      assignee,
      "the header's assignee control does not say its list is open"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(marginShell(page), "Add's Assignee left Details open").toBeHidden();
    await page.keyboard.press("Escape");
    await expect(listOf(assignee)).toHaveCount(0);
    await presetToggle(page, "conversation").focus();
    await openDetails(page);
    await addControl(page).click();
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.parent })
      .click();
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
    await expect(parentRow.getByRole("button").first()).toHaveText(CONTROL_LABELS.edit_parent);
    await expect(parentRow.getByRole("link", { exact: true, name: one })).toBeVisible();
    const advancesRow = detailsRow(page, PROPERTY_LABELS.advances);
    await expect(advancesRow).toContainText(PRIORITY_TITLE);
    await expect(advancesRow).toContainText(CONTROL_LABELS.advances_inherited);
    await advancesRow.getByRole("button", { name: priorityTriggerName(two, false) }).click();
    await expect(priorityPicker(page)).toBeVisible();
    await expect(priorityPicker(page)).not.toContainText(ANSWER_LINES.loading_priorities);
    await expect(
      priorityPicker(page).getByRole("option", { name: PRIORITY_TITLE }),
      "TWO can remove the priority it inherits from ONE"
    ).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(priorityPicker(page)).toHaveCount(0);
    const routeRow = detailsRow(page, PROPERTY_LABELS.route);
    const routeBox = routeRow.getByLabel(PROPERTY_LABELS.route, { exact: true });
    await routeRow.getByRole("button", { name: "Messages default to no route" }).click();
    await expect(routeBox).toBeVisible();
    await page.evaluate(() => {
      (window as Window & { detailsStayed?: boolean }).detailsStayed = true;
    });
    await parentRow.getByRole("link", { exact: true, name: one }).click();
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

    const noRoute = routeRow.getByRole("button", { name: "Messages default to no route" });
    await expect(noRoute).toHaveText(CONTROL_LABELS.none);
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
    await expect(page.getByTestId("issue-details-route-unreachable")).toHaveCount(1);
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
      page.getByTestId("issue-details-route-unreachable"),
      "Details says a route that reaches a live session reaches nobody"
    ).toHaveCount(0);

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
    const blocker = detailsRow(page, PROPERTY_LABELS.blocked_by).getByRole("link", {
      exact: true,
      name: three,
    });
    await expect(blocker).toBeVisible();
    expect(
      Number(await blocker.evaluate((element) => getComputedStyle(element).fontWeight))
    ).toBeGreaterThanOrEqual(600);
    await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(seeded.titles.three);

    await reopen(three);
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(0);
    await togglePriority(
      page,
      marginSlot(page).getByRole("button", { name: priorityTriggerName(three, true) }),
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
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(0);

    await expect(detailsRow(page, PROPERTY_LABELS.approval)).toContainText(CHANGES_REASON);
    await reopen(one);
    const approval = detailsRow(page, PROPERTY_LABELS.approval);
    await expect(approval.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await approval.getByRole("button", { exact: true, name: "Request changes" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await reopen(two);
    await expect(
      detailsRow(page, PROPERTY_LABELS.approval).getByRole("button", {
        name: /^(Approve|Request changes)$/,
      })
    ).toHaveCount(0);

    await reopen(one);
    await detailsRow(page, PROPERTY_LABELS.claim)
      .getByRole("button", { name: `Release the claim on ${one}` })
      .click();
    await expect.poll(async () => (await getIssue(one)).claim).toBeNull();
    await reopen(one);
    await expect(detailsRow(page, PROPERTY_LABELS.claim)).toContainText(CONTROL_LABELS.none);

    await reopen(two);
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await marginSectionDisclosure(page, "development").click();
    await expect(detailsRow(page, PROPERTY_LABELS.repository)).toBeHidden();
    expect(
      await page.evaluate(() => localStorage.getItem("dispatch.issue.margin-sections:alice"))
    ).toBe("development");
    await reopen(one);
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await marginShell(page).evaluate(
      (aside, [event, row]) => aside.dispatchEvent(new CustomEvent(event, { detail: row })),
      [DETAILS_ROW_REQUEST_EVENT, "labels"] as const
    );
    await expect(
      marginSectionDisclosure(page, "development"),
      "a request for the Labels row left Development closed"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(detailsRow(page, PROPERTY_LABELS.labels)).toBeVisible();
    await marginSectionDisclosure(page, "development").click();
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await marginSectionDisclosure(page, "development").click();
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    await patchIssue(two, { status: "done" });
    expect((await getIssue(two)).labels ?? []).toEqual([]);
    await reopen(two);
    await closeDetails(page);
    await page.keyboard.press("l");
    await nextFrames(page);
    await expect(marginShell(page), "l opened Details on a Done issue with no labels").toBeHidden();
    await openDetails(page);
    await expect(
      detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: "Edit labels",
        exact: true,
      }),
      "a Done issue with no labels offers an active label picker"
    ).toHaveAttribute("aria-disabled", "true");
    await expect(addControl(page), "a closed issue draws the add control").toHaveCount(0);
  });
});

function priorityLine(page: Page): Locator {
  return marginSlot(page).getByTestId("issue-advances");
}

function priorityPicker(page: Page): Locator {
  return page.getByRole("listbox", { name: "Priorities options" });
}

function heldPriorityTrigger(scope: Locator, key: string): Locator {
  return scope.getByRole("button", { name: savingPriorityTriggerName(key, CONTROL_NAME_WORDS) });
}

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

const SECOND_PRIORITY_TITLE = "Details hold a second priority";

interface HeldIssue {
  readonly landed: Promise<void>;
  readonly readsHeld: () => number;
  readonly releaseReads: () => Promise<void>;
  readonly releaseWrite: () => void;
  readonly writeOut: Promise<void>;
  readonly writes: () => number;
}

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
        holdingReads = true;
        await route.fulfill({ response: await route.fetch() });
        landed.resolve();
        return;
      }
      if (request.method() !== "GET" || !holdingReads) return route.fallback();
      readsHeld += 1;
      await readsGo.promise;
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

async function readHeld(page: Page, issue: HeldIssue): Promise<void> {
  await expect
    .poll(() => issue.readsHeld(), { message: "the page read the issue no more after its write" })
    .toBeGreaterThan(0);
  await nextFrames(page);
}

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

test.describe("the shared controls of Details keep the focus while their write lands", () => {
  // If this test fails because it is brittle, delete it.
  test("Details' priority picker keeps the focus in the priority's line while a removal lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { one, parent } = seeded.keys;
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // SLOW(>=2s): it seeds 25 issues, 20 documents and an imported component model, signs in with
  // If this test fails because it is brittle, delete it.
  test("Details' Blocked by Cancel keeps the focus in its row while the save is out, and the save sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { three, two } = seeded.keys;
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const issue = await holdIssue(page, two, true);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const open = row.getByRole("button", { name: blockedByControlName(two, 0) });
      await open.focus();
      await page.keyboard.press("Enter");
      await expect(row.getByLabel(`Issues ${two} waits on`, { exact: true })).toBeFocused();
      await page.keyboard.type(three);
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

// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, one load of ONE, and a save held open
// If this test fails because it is brittle, delete it.
test("a blocked-by save that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, parent, three, two } = seeded.keys;
    const issue = await holdIssue(page, one, true);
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
    await page.keyboard.press("Enter");
    await expect.poll(issue.writes, { message: "the route did not hold the save" }).toBe(1);

    await liveUpdateTakesTheParentLink(page, one, parent);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    issue.releaseWrite();
    await expect(box, "the save landed and its editor is still open").toHaveCount(0);
    await expect(row.getByRole("link", { exact: true, name: two })).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the save landed");
  });
});

async function safariPressFocus(button: Locator, details: Locator): Promise<string> {
  const detailsBox = await details.elementHandle();
  return button.evaluate((element, box) => {
    const walked = element.parentElement?.closest("[tabindex]") ?? null;
    if (walked === null) return "body";
    return walked === box ? "Details" : walked.tagName.toLowerCase();
  }, detailsBox);
}

// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, and at each of two widths a load of TWO
// If this test fails because it is brittle, delete it.
test("a pointer press of the blocked-by editor's Cancel, then of its Save, as Safari makes it, hands the focus back to the row's control at 1440 px and at 390 px @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three, two } = seeded.keys;
    const rounds = [
      { added: three, typed: three, waitsOn: 0, walksTo: "body", width: 1440 },
      { added: one, typed: ` ${one}`, waitsOn: 1, walksTo: "Details", width: 390 },
    ];
    for (const { added, typed, waitsOn, walksTo, width } of rounds) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const box = row.getByLabel(`Issues ${two} waits on`, { exact: true });
      const control = row.getByRole("button", { name: blockedByControlName(two, waitsOn) });

      await safariPress(control);
      await expect(box).toBeFocused();
      const cancel = row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel });
      expect(
        await safariPressFocus(cancel, marginShell(page)),
        `at ${width} px Safari's press of Cancel puts the focus elsewhere than the row reads it`
      ).toBe(walksTo);
      await safariPress(cancel);
      await expect(
        box,
        `at ${width} px Cancel was pressed and the editor is still open`
      ).toHaveCount(0);
      await expect(
        control,
        `at ${width} px a pointer press of Cancel closed the editor and the focus did not go back to the row's control`
      ).toBeFocused();

      await safariPress(control);
      await expect(box).toBeFocused();
      await page.keyboard.press("End");
      await page.keyboard.type(typed);
      const save = row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by });
      expect(
        await safariPressFocus(save, marginShell(page)),
        `at ${width} px Safari's press of Save puts the focus elsewhere than the row reads it`
      ).toBe(walksTo);
      await safariPress(save);
      await expect(box, `at ${width} px the save landed and its editor is still open`).toHaveCount(
        0
      );
      await expect(row.getByRole("link", { exact: true, name: added })).toBeVisible();
      await expect(
        row.getByRole("button", { name: blockedByControlName(two, waitsOn + 1) }),
        `at ${width} px a pointer press of Save closed the editor as its save landed and the focus did not go back to the row's control`
      ).toBeFocused();
    }
  });
});

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
test("Details' priority picker's removal of an issue's last priority keeps the focus in Details' priority place once the line moves back beside Add, and sends one write", async ({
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
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(0);
    const addPriority = priorityLine(page).getByRole("button", {
      name: priorityTriggerName(one, true),
    });
    await expect(addPriority).toBeVisible();
    await expectFocusKept(
      page,
      priorityLine(page),
      issue,
      "once the new read moved the line back beside Add"
    );
    await expect(
      addPriority,
      "once the new read moved the line back beside Add, the focus is not on its add control"
    ).toBeFocused();
  });
});

const LEGION = CONTROL_LABELS.legion;
const ROLE = CONTROL_LABELS.collaborator_roles;

function literally(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

function thenATime(words: string): RegExp {
  return new RegExp(`^${literally(words)} \\S`, "u");
}

function roleLine(role: keyof typeof ROLE, state: keyof typeof ROLE_STATE_WORDS): string {
  return `${ROLE[role]} ${ROLE_STATE_WORDS[state]}`;
}

// If this test fails because it is brittle, delete it.
test("the Details panel holds the Legion block with the phase, every role and the place @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one, two } = seeded.keys;
    await page.setViewportSize(viewportAt(test.info().project.name === "iphone" ? 390 : 1440));
    const live = await routeLiveLegion(page);
    await gotoIssue(page, `/issues/${one}`);
    await openDetails(page);
    const block = legionBlock(page);
    await expect(block, `Details holds no block named ${LEGION.heading}`).toBeVisible();
    const read = await getIssueLegion(one);
    if (read.state === null || read.read === null) throw new Error(`${one} read no Legion state`);

    const phaseLine = legionLine(page, "phase");
    await expect(phaseLine).toHaveText(
      thenATime(`${PHASE_WORDS.steps.implementing} ${LEGION.since}`)
    );
    await expect(phaseLine.locator("time")).toHaveAttribute("datetime", read.state.phase_since);
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "in_turn"),
      roleLine("planner", "starting"),
      roleLine("implementer", "in_turn"),
      roleLine("tester", "idle"),
    ]);
    await expect(legionLine(page, "place")).toHaveText(LEGION.at_work);
    const readLine = legionLine(page, "read");
    await expect(readLine).toHaveText(thenATime(LEGION.read_at));
    await expect(readLine.locator("time")).toHaveAttribute("datetime", read.read.at);
    await assertWholeInDetails(page, [block]);

    await expect(marginSlot(page), `Details lists no run of ${one}`).toContainText(RUN_AGENT);
    await expect(block.getByRole("list")).toHaveCount(1);
    await expect(block, "the block draws a run").not.toContainText(RUN_AGENT);
    await expect(
      block.locator("[data-step-run], [data-history-item], [data-event-seq]")
    ).toHaveCount(0);

    await expect(
      marginSlot(page).locator('[data-margin-section] [data-testid="legion-block"]')
    ).toHaveCount(0);
    await expect(block.getByRole("button"), "the block holds a control").toHaveCount(0);
    expect(
      await block.evaluate((element) => element.nextElementSibling?.getAttribute("data-testid")),
      "the block does not stand directly above the history"
    ).toBe("issue-history");

    const header = page.locator("[data-issue-header]");
    await expect(header).toHaveCount(1);
    for (const word of [
      LEGION.heading,
      PHASE_WORDS.steps.implementing,
      LEGION.at_work,
      ROLE_STATE_WORDS.in_turn,
      ROLE_STATE_WORDS.starting,
      LEGION.read_at,
    ]) {
      await expect(header, `the header says "${word}"`).not.toContainText(word);
    }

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
      roleLine("planner", "starting"),
      roleLine("implementer", "idle"),
      roleLine("tester", "idle"),
    ]);
    await expect(block).not.toContainText(PHASE_WORDS.steps.implementing);

    await gotoIssue(page, `/issues/${two}`);
    await openDetails(page);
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

interface DrawnState {
  readonly what: string;
  readonly state: LegionStateSeed;
  readonly phase: string;
  readonly place: string | null;
  readonly link?: string;
}

const ASK_MARKUP = '<img data-wait-markup="ask" src="x" onerror="window.__legionWaitMarkup = 1">';
const KIND_MARKUP = '<b data-wait-markup="kind">ask</b>';

// If this test fails because it is brittle, delete it.
test("the Legion block names the place, the wait and a failed read in each state", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one, quiet, two } = seeded.keys;
    const { askId, document } = seeded;
    const live = await routeLiveLegion(page);
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const block = legionBlock(page);
    const place = legionLine(page, "place");
    await expect(place).toHaveText(LEGION.at_work);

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
        await openDetails(page);
      }
    }
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "idle"),
      roleLine("planner", "idle"),
    ]);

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

    await closeDetails(page);
    live.refuse = true;
    await openDetails(page);
    await expect(block.getByRole("alert")).toHaveText(ANSWER_LINES.legion_unreadable);
    live.refuse = false;
    const retry = block.getByRole("button", { exact: true, name: CONTROL_LABELS.retry });
    const drawn = await retry.boundingBox();
    expect(drawn?.height, "Retry is not as high as the page's other small buttons").toBeCloseTo(24);
    await retry.click();
    await expect(block.getByRole("alert")).toHaveCount(0);
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since}`)
    );

    await seedLegionState(one, { phase: "done" });
    await expect(block, "a done issue draws a block").toHaveCount(0, { timeout: 5_000 });

    await seedLegionState(two, { phase: "planning" });
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since_before}`)
    );

    await gotoIssue(page, `/issues/${quiet}/conversation`);
    await openDetails(page);
    await expect
      .poll(() => live.answered.includes(quiet), {
        message: `${quiet}'s Legion read never answered`,
      })
      .toBe(true);
    await expect(legionBlock(page), "a project that names no daemon draws a block").toHaveCount(0);
  });
});

// If this test fails because it is brittle, delete it.
test("the Legion block reads nothing while Details is shut", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one } = seeded.keys;
    const live = await routeLiveLegion(page);
    const socketRoundTrip = await routeSocketRoundTrips(page);
    const legionReads: string[] = [];
    page.on("request", (request) => {
      const { pathname, searchParams } = new URL(request.url());
      const included = searchParams.getAll("include").flatMap((names) => names.split(","));
      if (pathname === `/api/v2/issues/${one}` && included.includes("legion")) {
        legionReads.push(request.url());
      }
    });
    const traffic = watchRequests(page);
    const subscriptions = () => live.subscribed.filter((issue) => issue === one).length;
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
    await spendAbsenceWindow();
    expect(subscriptions(), "Details shut subscribed the issue's Legion state").toBe(0);
    expect(legionReads, "Details shut read the issue's Legion state").toEqual([]);

    await openDetails(page);
    await expect
      .poll(subscriptions, {
        message: "opening Details opened no live view of the issue's Legion state",
      })
      .toBe(1);
    await expect
      .poll(() => live.answered.includes(one), {
        message: "no snapshot of the issue's Legion state came over /ws/live",
      })
      .toBe(true);
    await expect(legionBlock(page)).toBeVisible();
    expect(subscriptions(), "open Details subscribed the issue's Legion state twice").toBe(1);
    expect(legionReads, "open Details read the issue's Legion state by its route").toEqual([]);

    await closeDetails(page);
    await expect
      .poll(() => live.unsubscribed.filter((issue) => issue === one).length, {
        message: "shutting Details kept the live view of the issue's Legion state",
      })
      .toBe(1);
    await spendAbsenceWindow();
    expect(subscriptions(), "Details shut subscribed the issue's Legion state again").toBe(1);
    expect(legionReads).toEqual([]);
  });
});

// SLOW(>=2s): Seeds 21 pins and waits for another device's unpin to replace the focused row with the held-back pin; see the module doc of `components/focus-place.ts`.
// If this test fails because it is brittle, delete it.
test("an Unpin in Details' Pinned that another device takes away, with no press of the reader's, gives the focus to no other pin's Unpin @webkit", async ({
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

// SLOW(>=2s): seeds an anchored comment, holds its read through a reader act, then waits for the load to settle.
// If this test fails because it is brittle, delete it.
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
    await expectQueriesSettled(page, traffic, () => expect(placed).toBeFocused());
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

// SLOW(>=2s): the issue page loads at a phone's width and Details opens.
test("at 390 px Add lists Assignee, which closes Details and opens the header's list of people @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const details = page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.details });
    await expect(details, "Details is no dialog at 390 px").toBeVisible();
    await addControl(page).click();
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.assignee })
      .click();
    await expect(details, "Add's Assignee left Details open over the header").toBeHidden();
    await expect(
      listOf(assigneeTrigger(page, two)),
      "Add's Assignee opened no list of the header's assignee control"
    ).toBeVisible();
  });
});

// SLOW(>=2s): two issue pages load at a phone's width, a write is refused and Details opens.
test("at 390 px a refused change can be read and discarded in the corner while Details is open @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { three, two } = seeded.keys;
    await refuseChanges(page, two);
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${two}/conversation`);
    await pickFromList(priorityTrigger(page, two), /^P2/);
    await expect(page.getByRole("alert").filter({ hasText: "Move refused" })).toBeVisible();
    await gotoIssue(page, `/issues/${three}/conversation`);
    const refused = pendingWrites(page);
    await expect(refused).toContainText(two);
    await detailsControl(page).click();
    const details = page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.details });
    await expect(details, "Details is no dialog at 390 px").toBeVisible();
    await expect(assigneeTrigger(page, three), "the page behind Details is read").toHaveCount(0);
    const discard = refused.getByRole("button", { exact: true, name: "Discard" });
    await expect(discard, "a screen reader cannot reach the refused change").toBeVisible();
    await discard.press("Enter");
    await expect(refused).toHaveCount(0);
    await expect(details, "the press in the corner closed Details").toBeVisible();
  });
});

// SLOW(>=2s): the issue page loads, Details opens at a narrow width and the comments read fails.
test("History says the comments could not be read, in the drawer at a narrow width @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await page.route(`**/api/v1/issues/${two}/comments`, async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      return route.fulfill({ json: { code: "INTERNAL", error: "no answer" }, status: 500 });
    });
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const details = page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.details });
    await expect(details, "Details is no dialog at 390 px").toBeVisible();
    const history = details.getByTestId("issue-history");
    const failed = history.getByText(STATE_LINES.comments_unreadable);
    await expect(failed, "History drew no line for the comments it could not read").toBeVisible();
    await assertWholeInDetails(page, [
      failed,
      history.getByRole("button", { exact: true, name: CONTROL_LABELS.retry }),
    ]);
    expect(
      await details.evaluate((drawer) => drawer.scrollWidth <= drawer.clientWidth),
      "Details scrolls sideways at 390 px"
    ).toBe(true);
  });
});

// SLOW(>=2s): the issue page loads with Details open, and the comments' refresh fails through every
// attempt the page makes at it before a Retry reads them.
test("History keeps the comments it read and says that their refresh failed, until a keyboard Retry reads them", async ({
  browser,
}) => {
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await createComment(two, { body: "Read before the failure." }, asPlanner);
    let refused = false;
    await page.route(`**/api/v1/issues/${two}/comments`, async (route) => {
      if (route.request().method() !== "GET" || !refused) return route.fallback();
      return route.fulfill({
        json: { code: "UNAVAILABLE", error: "the comments are down" },
        status: 503,
      });
    });
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const history = page.getByTestId("issue-history");
    const before = history.getByText("Read before the failure.");
    await expect(before).toBeVisible();

    refused = true;
    await createComment(two, { body: "Written while the read fails." }, asPlanner);
    const failed = history.getByText(STATE_LINES.comments_not_refreshed);
    await expect(failed, "History said nothing of the refresh that failed").toBeVisible({
      timeout: 30_000,
    });
    await expect(before).toBeVisible();

    refused = false;
    await history.getByRole("button", { exact: true, name: CONTROL_LABELS.retry }).press("Enter");
    await expect(failed).toHaveCount(0);
    await expect(history.getByText("Written while the read fails.")).toBeVisible();
    await expect(
      history.getByRole("heading", { exact: true, name: CONTROL_LABELS.history }),
      "the focus was lost with Retry"
    ).toBeFocused();
  });
});
