/** the rows upload documents and files, name their versions, read the references the server
 *  indexes, and read back what the server stored; an opened document's live socket and the
 *  page's own carry the server's frames
 *  @stack real the server stores uploads and versions, indexes references, sends live frames */

/*
 * Piece 7 of part N: the rows of Documents and the document it opens, with its versions, its
 * Rebuild and what it references; of the filter row, the page's own words and its reflow at each
 * control; of every address of today's page and an address that moves the focus once; of the
 * first screen and the first load's budget; and of Escape and `t c` out of a view. Each reads the
 * new page turned on (`withIssuePage`, through `phase` or each row's own context). Each row but
 * the one of Escape and `t c`, which is new, was `e2e/issue-page-n.e2e.ts`'s, under its source's
 * title; that file keeps part N's other rows. The rows' helpers are
 * `e2e/issue-page-n-documents.ts`'s.
 */

import { DOCUMENT_OPENINGS, type OpeningWay } from "../web/src/__tests__/document-openings";
import type {
  Artifact,
  ArtifactBlock,
  IssueAskRow,
  IssueDecisions,
  MyRepliesResponse,
} from "../web/src/api/types";
import { ASK_FORM_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { COMPOSER_WORDS } from "../web/src/features/conversation/composer-words";
import { FILTER_ROW_ATTRIBUTE } from "../web/src/features/issue-page/identity-block";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { shortDay } from "../web/src/features/issue-page/node-time";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  ADDRESS_FALLBACK_WORDS,
  ANSWER_SOURCES,
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  DECLARED_WORDS,
  EMPTY_STATE_LINES,
  FILE_WORDS,
  GAP_LINES,
  NODE_REFERENCES_WORDS,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
  PRESET_ORDER,
  type Preset,
  STATE_LINES,
  UNASKED_SOURCES,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { isFilter } from "../web/src/features/issue-page/presets";
import { ROW_CONTROL_ATTRIBUTE, ROW_MORE_ATTRIBUTE } from "../web/src/features/issue-page/row-fit";
import { PAGE_SIZE, showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createNamedVersion,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactBlocks,
  getArtifactText,
  getIssue,
  getIssueDecisions,
  listComments,
  listMyReplies,
  patchIssue,
  requestApproval,
  uploadIssueFile,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { startAskBack } from "./ask-card";
import { barAction, selectEditorText } from "./editor";
import { nextFrames } from "./frames";
import {
  type BaselineSeed,
  seedNoChildren,
  seedRequestBaseline,
  seedTwiceTheNodes,
  seedWholeIssue,
  seedWholeIssueAdvancing,
  type WholeIssueSeed,
} from "./issue-layout-seed";
import { asPlanner, PROJECT, plannerActor } from "./issue-layout-seed-support";
import {
  checkBlockId,
  OPEN_QUESTION_BLOCK_ID,
  planTaskBlockId,
  requirementBlockId,
  requirementText,
} from "./issue-layout-seed-text";
import {
  closeDetails,
  contentsPane,
  filterRow,
  gotoIssue,
  iconRail,
  issuePage,
  marginShell,
  openDetails,
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
  presetChooser,
  presetCount,
  presetRow,
  presetToggle,
  presetToggles,
  presetToolbar,
} from "./issue-page";
import {
  DESKTOP,
  type DrawnRow,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  focusThePage,
  nodeRow,
  nodeRows,
  PHONE,
  rowBody,
  tree,
  unfoldEveryBranch,
} from "./issue-page-g";
import { legionLine, marginSection, marginSlot, TWENTY_LABELS } from "./issue-page-h";
import {
  activePreset,
  childRows,
  childrenSection,
  FALLBACK_LINES,
  focusedNodeId,
  focusInside,
  GONE_COMMENT,
  nodeBodies,
  onScreen,
  openEveryDeeperBranch,
  pickPreset,
} from "./issue-page-i";
import { drawnContentsEntries } from "./issue-page-j";
import {
  daemonOf,
  focusedNodeFacts,
  handoffLineOf,
  historyItem,
  historyPanel,
  rowFacts,
  stepRun,
  whollyInHistoryView,
} from "./issue-page-m";
import { gotoIssueOnItsFirstLoad } from "./issue-page-n";
import {
  type AddressContent,
  type AddressSeed,
  assertNoSidewaysScroll,
  chromeTexts,
  dashboardView,
  dashboardWaiting,
  documentLink,
  documentRow,
  documentsList,
  documentsRows,
  drawsPart,
  expectActiveControl,
  expectDashboardDrawn,
  expectFocusLandedOnce,
  filterBox,
  filterControl,
  filterRowLooks,
  filterRowReading,
  firstDocumentLink,
  heldFilterControl,
  identityBlock,
  logFocusMoves,
  moreControl,
  nodeMenuButton,
  OLD_PAGE_ADDRESSES,
  offThePalette,
  openDocuments,
  openedArtifact,
  openedEditor,
  openFilterBox,
  openIssueActions,
  openOutlineSheetAtWidth,
  openPageState,
  openVersionControl,
  PART_ADDRESSES,
  type PageState,
  putNewestRun,
  REFLOW_STATES,
  type RowTool,
  rowIndicesWithoutAuthorScrollers,
  rowSelector,
  SHORT_ID,
  scrollersOutsideAuthorText,
  seedLongCounts,
  settleAfterResize,
  showMoreControl,
  specAddress,
  stateName,
  statesByProjectWidth,
  twinComment,
  undividedTexts,
  uploadInDocuments,
  VIEWS_FOCUS,
  versionControl,
  versionControlButton,
  versionPicker,
  WORD_STATES,
} from "./issue-page-n-documents";
import { withIssuePage } from "./issue-page-option";
import {
  approvalChip,
  expectHeaderDrawn,
  IPHONE_13,
  MEASURED_TITLE,
  viewportAt,
} from "./issue-page-p";
import { decisionsBody } from "./issue-page-q";
import {
  expectThreadsDrawn,
  isDaemon,
  NEW_REPLIES,
  openedRecord,
  recordBox,
  recordEntry,
  threadRows,
  threadsPath,
  threadsView,
} from "./issue-page-threads";
import { TYPEFACE, typefaceStatuses } from "./issue-page-typeface";
import { verificationBody } from "./issue-page-v";
import { seedLegionState } from "./legion-state-seed";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import { settledState, settledValue } from "./settled";
import {
  readWideBlocks,
  STORED_TEXT_LEADS,
  STORED_TEXT_PLACES,
  type StoredTextPlace,
  type StoredTextSeed,
  seedStoredTexts,
  wideBlockFailures,
} from "./stored-text-places";
import {
  type Browser,
  type BrowserContext,
  test as dispatchTest,
  expect,
  type Locator,
  type Page,
} from "./test";
import { type ApiRequests, expectLoadSettled, watchApiRequests } from "./traffic";
import {
  assertEachFitsItsBox,
  assertFitsItsBox,
  assertPageFits,
  assertWhole,
  assertWholeAcross,
} from "./unclipped";
import { asUser } from "./users";

/** e2e/test.ts's `test`, whose own context - the `page` a row takes - has the new page turned on
 *  for the login it signs in (`withIssuePage`): each row of this file reads the new page. */
const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

/** A context signed in as `login` with the new page turned on, for a row that opens its own. */
async function asReader(browser: Browser, login: string): Promise<BrowserContext> {
  const context = await asUser(browser, login);
  await withIssuePage(context, login);
  return context;
}

// ---- from 29111db16c41:packages/dispatch/e2e/issue-layout.e2e.ts

/** The kinds of node the issue holds that are no node of its conversation, so no row of the
 *  outline is one (the root spec's R1, R3). */
const NOT_CONVERSATION: readonly string[] = ["document", "handoff", "image"];

/** Fails on every row of `rows` that is a document, a file or a handoff of the issue: by its
 *  kind, and by its id, which for a document is its slug. */
function expectNoIssueNodeRows(
  rows: readonly DrawnRow[],
  slugs: ReadonlySet<string>,
  where: string
): void {
  expect(
    rows
      .filter((row) => NOT_CONVERSATION.includes(row.type ?? "") || slugs.has(row.id ?? ""))
      .map((row) => `${row.type} ${row.id}`),
    `${where} draws a row for a document, a file or a handoff of the issue, which are nodes of the issue and not of its conversation`
  ).toEqual([]);
}

// The first screen: at 1440 x 900 the first node of the conversation starts at most 150 px down
// and at least six nodes have their words on the first screen in full; at 390 px, in the tests'
// browser, it starts at most 335 px down, whether or not an approval request waits on the
// reader: the limit for a 280 px header, since root R13 allows a title of more than two lines
// (the parts' decision 617). Read on this issue's own 115-character title with twenty labels,
// with the page at its top.
test("the first node starts on the first screen, with six nodes in full at 1440 px @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  /** Where the outline's first row starts, and how many rows stand whole between the band at
   *  the top and the box at the foot, with the page scrolled to its top. */
  const firstScreen = (page: Page): Promise<{ top: number; whole: number }> =>
    tree(page).evaluate((outline) => {
      window.scrollTo(0, 0);
      const style = getComputedStyle(document.documentElement);
      const foot = Number.parseFloat(style.getPropertyValue("--issue-composer-height")) || 0;
      const cards = [...outline.querySelectorAll<HTMLElement>("[data-node-row]")].map((row) =>
        (row.querySelector("[data-node-card]") ?? row).getBoundingClientRect()
      );
      return {
        top: cards[0]?.top ?? Number.POSITIVE_INFINITY,
        whole: cards.filter((card) => card.top >= 0 && card.bottom <= window.innerHeight - foot)
          .length,
      };
    });
  await phase(browser, seedWholeIssueAdvancing, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...TWENTY_LABELS], title: MEASURED_TITLE });
    const desktopProject = test.info().project.name !== "iphone";
    for (const requestWaiting of [false, true]) {
      if (requestWaiting)
        await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
      const seed = requestWaiting ? "a request waiting" : "no request waiting";
      for (const width of desktopProject ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width]) {
        await page.setViewportSize(viewportAt(width));
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectIssuePageDrawn(page);
        await expect(identityBlock(page)).toContainText(MEASURED_TITLE);
        await expect(
          nodeRows(page).first(),
          `the outline draws no row at ${width} px`
        ).toBeVisible();
        // The page opens with the focus on what waits on the reader, which is drawn by then.
        await expect.poll(async () => (await focusedNodeId(page)) !== null).toBe(true);
        const reading = await firstScreen(page);
        const limit = width === DESKTOP.width ? 150 : 335;
        console.log(
          `first screen at ${width} px with ${seed}: first node at ${reading.top.toFixed(1)} px, ${reading.whole} nodes whole`
        );
        test.info().annotations.push({
          description: `${width} px, ${seed}: first node at ${reading.top.toFixed(1)} px, ${reading.whole} nodes whole`,
          type: "first-screen",
        });
        expect
          .soft(
            reading.top,
            `the first node starts ${reading.top.toFixed(1)} px down, past ${limit} px, at ${width} px with ${seed}`
          )
          .toBeLessThanOrEqual(limit);
        if (width !== DESKTOP.width) continue;
        expect
          .soft(
            reading.whole,
            `${reading.whole} nodes have their words on the first screen in full at 1440 x 900 with ${seed}`
          )
          .toBeGreaterThanOrEqual(6);
      }
    }
  });
});

// The build rulings' ruling 5, "The filter row": one line at every width, from 320 px to 1920 px.
// Of its eight controls Documents stands after Threads, in the row and in the one control below
// 1280 px; the two small controls, the version control (with a view on or a document open) and
// the filter by words, stand at its right end before Keys from 1024 px, each drawn as Keys is,
// and the words box opens from its control. Below 1024 px, with a view on, they stand in the
// Outline sheet the Outline control opens; on Documents, and with a document open, the page draws
// no sheet and the version control stands at the row's end. Each control and the open box is at
// least 24 px tall, the row is drawn in the page's colours alone, and `t a` and `t f` open
// Documents' list with the focus on its first row and the box with the caret in it (part N's R4).
test("the filter row is one line at every width @phone", async ({ browser }) => {
  // Measured in the issue pod, alone: 47.0 s on chromium, which reads nine widths of three
  // controls, and 13.4 s on iphone, which reads one. Its slowest run under four workers on
  // 4 CPUs was 198 s, on chromium, in builds Job `e2e-rows-tphw7`; the bound is at least twice
  // that, rounded up to ten seconds.
  test.setTimeout(400_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    const names = PRESET_ORDER.map((one) => PRESET_NAMES[one]);
    const specName =
      ((await getIssue(seeded.key)).artifacts ?? []).find((one) => one.id === seeded.specArtifactId)
        ?.name ?? "";
    for (const width of desktopProject
      ? [1920, 1440, 1279, 1025, 1024, 1000, 761, 390, 320]
      : [390]) {
      await page.setViewportSize(viewportAt(width));
      for (const preset of ["conversation", "spec", "documents"] as const) {
        await gotoIssue(page, presetPath(seeded.key, preset));
        if (preset !== "documents") await expectIssuePageDrawn(page);
        await expectActiveControl(page, preset);
        const on =
          preset === "documents"
            ? PRESET_NAMES.documents
            : preset === "spec"
              ? "the Spec filter"
              : "no filter";
        const at = `at ${width} px with ${on} on`;
        const version = preset === "spec" ? [CONTROL_LABELS.version] : [];
        const filter = preset === "documents" ? [] : [CONTROL_LABELS.filter];
        const keys = width > 760 ? [CONTROL_LABELS.keys] : [];
        // Below 1024 px a view's two small controls stand in the Outline sheet; Documents draws no
        // outline and so no sheet.
        const inSheet = width < 1024 && preset !== "documents";
        if (width >= 1024 && preset === "spec") {
          await expect(versionControlButton(page), `no version control ${at}`).toBeVisible();
        }
        if (inSheet && preset === "spec") {
          // The sheet opens from the Outline control, which stands in the row below 1024 px: a row
          // that draws none leaves the version control nowhere.
          await expect(outlineControl(page), `no Outline control at ${width} px`).toBeVisible();
        }
        // `expectActiveControl` above waited for the view's controls, which stand inside the
        // filter row, so the row is drawn and one read finds it.
        const row = await filterRowReading(page);
        if (row === null) throw new Error(`the page draws no filter row ${at}`);
        console.log(`filter row ${at}: ${JSON.stringify(row)}`);
        const wrapped = `the filter row is not one line ${at}: ${row.controls.join(" | ")}`;
        expect(row.lines, wrapped).toBe(1);
        expect(row.overflow, `the filter row runs past its own edge ${at}`).toBeLessThanOrEqual(1);
        // 35 px for the row of eight, drawn from 1280 px, and 8 px above and below the 34 px one
        // control below that.
        expect(row.height, `the filter row is taller than the picture's ${at}`).toBeLessThanOrEqual(
          width >= 1280 ? 36 : 51
        );
        // Each control, the view's and the small ones alike, takes WCAG 2.2's 24 px target at
        // least.
        expect(
          row.controls.filter((_, index) => (row.heights[index] ?? 0) < 24),
          `a control of the filter row is under 24 px tall ${at}: ${JSON.stringify(row.heights)}`
        ).toEqual([]);
        // Every colour the row draws is one of B's page colours of the scheme drawn: the light
        // one here, the dark one at the end of the walk.
        expect(
          await offThePalette(page, "light"),
          `the filter row draws a colour that is no page colour ${at}`
        ).toEqual([]);
        await assertPageFits(page);
        // Documents stands after Threads: among the eight controls from 1280 px, and in the one
        // control's menu below that; then, in the row's order, what the sheet leaves in it.
        const head = width >= 1280 ? names : [expect.any(String)];
        const rest = inSheet ? [CONTROL_LABELS.outline] : [...version, ...filter];
        expect(row.controls, `the filter row's controls are not the picture's ${at}`).toEqual([
          ...head,
          ...rest,
          ...keys,
        ]);
        if (width >= 1024) {
          // Each small control is drawn as the prototype draws Keys: a 1 px border in #ECEAE7, a
          // 7 px radius, 12 px text of weight 500 on a 20 px line, in #57534E.
          const looks = await filterRowLooks(page);
          expect(looks[CONTROL_LABELS.keys], `Keys is not the prototype's ${at}`).toMatchObject({
            border: "1px solid rgb(236, 234, 231)",
            color: "rgb(87, 83, 78)",
            font: "12px 500 20px",
            radius: "7px",
          });
          for (const name of [...version, ...filter]) {
            expect(looks[name], `${name} is not drawn as Keys is ${at}`).toEqual(
              looks[CONTROL_LABELS.keys]
            );
          }
        }
        if (width < 1280 && preset === "conversation") {
          // Documents is an entry of the one control, after Threads: a radio of the shared
          // display menu (`DisplayMenu`).
          await presetChooser(page).click();
          const items = openMenu(page).getByRole("radio");
          await expect(
            items,
            `the one control's menu does not hold the row's ${names.length} controls ${at}`
          ).toHaveCount(names.length);
          for (const [index, name] of names.entries()) {
            await expect(
              items.nth(index),
              `the one control's entry ${index + 1} is not ${name} ${at}`
            ).toHaveAccessibleName(new RegExp(`^${name}( |$)`, "u"));
          }
          await page.keyboard.press("Escape");
          await expect(openMenu(page)).toHaveCount(0);
        }
        if (preset === "documents") {
          await expect(heldFilterControl(page), `Documents draws a Filter ${at}`).toHaveCount(0);
          await expect(filterBox(page), `Documents draws the words box ${at}`).toHaveCount(0);
          await expect(outlineControl(page), `Documents draws a sheet ${at}`).toHaveCount(0);
          continue;
        }
        if (!inSheet) continue;
        // Below 1024 px the version control of the view and the filter by words stand in the
        // sheet, drawn open; the box is at least 24 px tall.
        await outlineControl(page).click();
        const sheet = outlineSheet(page);
        await expect(sheet).toBeVisible();
        await expect(
          sheet.getByTestId("issue-version-control"),
          `the version control is not in the Outline sheet at ${width} px`
        ).toHaveCount(version.length);
        const box = sheet.getByRole("searchbox", { name: CONTROL_LABELS.filter });
        await expect(box, `the Outline sheet holds no words box ${at}`).toBeVisible();
        expect(
          (await box.boundingBox())?.height ?? 0,
          `the words box in the Outline sheet is under 24 px tall ${at}`
        ).toBeGreaterThanOrEqual(24);
        await page.keyboard.press("Escape");
        await expect(sheet).toHaveCount(0);
      }
    }

    // The dark scheme draws the row in its own page colours.
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    await expectActiveControl(page, "spec");
    await page.emulateMedia({ colorScheme: "dark" });
    // A control eases its colour over 150 ms after the scheme changes (`styles.css`).
    await expect
      .poll(() => offThePalette(page, "dark"), {
        message: "the filter row draws a colour that is no page colour in the dark scheme",
      })
      .toEqual([]);
    await page.emulateMedia({ colorScheme: "light" });

    // With a document open from Documents' list, at 1000 px and at 390 px the page draws no
    // Outline sheet, and the version control stands at the row's end, where it opens.
    for (const width of desktopProject ? [1000, IPHONE_13.width] : [IPHONE_13.width]) {
      const at = `with a document open at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(seeded.key, "documents"));
      await documentLink(page, specName).click();
      await expect(openedEditor(page), `the spec does not open from Documents ${at}`).toBeVisible();
      await expect
        .poll(async () => (await filterRowReading(page))?.controls, {
          message: `the row does not hold the one control and the version control ${at}`,
        })
        .toEqual([
          expect.any(String),
          CONTROL_LABELS.version,
          ...(width > 760 ? [CONTROL_LABELS.keys] : []),
        ]);
      await expect(outlineControl(page), `an Outline sheet is drawn ${at}`).toHaveCount(0);
      await openVersionControl(page);
      await expect(versionControl(page), `the version control does not open ${at}`).toBeVisible();
      await expect(
        heldFilterControl(page),
        `a document Documents opened draws a Filter ${at}`
      ).toHaveCount(0);
    }

    // `t a` opens Documents' list with the focus on its first row, and `t f` there turns
    // Conversation on with the caret in the words box, at 1440 px and, where the box stands in the
    // Outline sheet, at 390 px.
    for (const width of desktopProject ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await page.keyboard.press("t");
      await page.keyboard.press("a");
      await expect(page, `t a does not open Documents' address at ${width} px`).toHaveURL(
        new RegExp(`/issues/${seeded.key}/documents$`)
      );
      await expect(
        firstDocumentLink(page),
        `t a does not put the focus on Documents' first row at ${width} px`
      ).toBeFocused();
      await page.keyboard.press("t");
      await page.keyboard.press("f");
      await expect(
        tree(page),
        `t f on Documents does not turn Conversation on at ${width} px`
      ).toBeVisible();
      await expect(
        filterBox(page),
        `t f does not put the caret in the words box at ${width} px`
      ).toBeFocused();
    }

    // The words box opens from its control with the caret in it, narrows the outline by `?q=`,
    // stays open while it holds words, and shuts back into its control once emptied and left.
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expect(
      filterBox(page),
      "the words box is drawn before its control is pressed"
    ).toHaveCount(0);
    await filterControl(page).click();
    await expect(filterBox(page)).toBeFocused();
    expect(
      (await filterBox(page).boundingBox())?.height ?? 0,
      "the open words box is under 24 px tall at 1440 px"
    ).toBeGreaterThanOrEqual(24);
    await filterBox(page).fill("zzz-no-such-words");
    await expect(page).toHaveURL(/[?&]q=zzz-no-such-words/);
    await filterBox(page).blur();
    await expect(filterBox(page), "the box shut while it held words").toBeVisible();
    expect((await filterRowReading(page))?.lines, "the open words box broke the line").toBe(1);
    await filterBox(page).fill("");
    await filterBox(page).blur();
    await expect(filterBox(page), "the emptied box stayed open").toHaveCount(0);
    await expect(filterControl(page)).toBeVisible();
  });
});

/** How many entries `fourDigitCounts` adds to each read a count of the view row comes from:
 *  with the seed's own, under a hundred of each, every count is then four digits. */
const ADDED_ENTRIES = 1000;

/** The block types whose nodes three of the filters count (`presets.ts`'s `COUNTED_KINDS`):
 *  Spec's requirements, Verification's checks and Plan's plan tasks. Decisions counts nodes that
 *  no blocks read gives (`fourDigitCounts`). */
const COUNTED_BLOCK_TYPES = ["requirement", "check", "plan_task"] as const;

/**
 * Makes every count the view row draws on `page` four digits, as a large issue's are. Seeding
 * thousands of nodes through the API takes far too long, so each read the counts come from is
 * answered with `ADDED_ENTRIES` generated entries added to the server's own answer, each with an
 * id of its own, so each is a node or a row of its own. The names read finds nothing at a copy's
 * address, so a block's copy draws no words; no count reads words.
 *
 * - Spec, Verification and Plan count the tree's nodes of their kinds (`presets.ts`'s
 *   `filterSignals`), whose blocks come from each document's blocks read (`useIssueTree.ts`):
 *   each blocks read that holds a block of a counted type gains copies of its first, with no
 *   pointers, so each copy sits under the issue, in the document that plays the part.
 * - Decisions counts the questions and the decision nodes, less each decision that restates an
 *   answer, which come from the issue's decisions read and its asks read (`tree-drafts.ts`'s
 *   `addDecisions` and `addAsks`). Each gains copies of an entry that waits on nobody, so the
 *   header's count of what waits on the reader and Dashboard's list stay as they are: of a
 *   decision not waiting for review, with no question it answers and no link, so it sits under
 *   the issue, restates no answer and shapes no statement; and of a question already answered
 *   or closed, anchored to nothing and in no document's block, so no margin and no document
 *   draws it.
 * - Threads counts the rows of the reader's unread threads of the issue
 *   (`threads/ThreadList.tsx`'s `useWaitingCount`), so that read gains copies of its first row.
 */
async function fourDigitCounts(page: Page, key: string): Promise<void> {
  await page.route("**/api/v1/artifacts/*/blocks", async (route) => {
    const answer = await route.fetch();
    if (!answer.ok()) return route.fulfill({ response: answer });
    const blocks = ((await answer.json()) as ArtifactBlock[] | null) ?? [];
    const copies = COUNTED_BLOCK_TYPES.flatMap((type) => {
      const first = blocks.find((block) => block.type === type);
      return first === undefined
        ? []
        : Array.from({ length: ADDED_ENTRIES }, (_, index) => ({
            ...first,
            attributes: [],
            id: `${first.id}-copy-${index}`,
            token: `${first.token}-copy-${index}`,
          }));
    });
    await route.fulfill({ json: [...blocks, ...copies], response: answer });
  });
  const decisionsRead = (url: URL): boolean => url.pathname === `/api/v1/issues/${key}/decisions`;
  await page.route(decisionsRead, async (route) => {
    const answer = await route.fetch();
    if (!answer.ok()) return route.fulfill({ response: answer });
    const read = (await answer.json()) as IssueDecisions;
    const decisions = read.decisions ?? [];
    // A decision's address names its block of the decisions document (`#b-<id>`), which is the
    // node the tree draws for it (`statement-rules.ts`'s `nodeIdOf`).
    const first = decisions.find(
      (decision) => !decision.waiting_review && decision.ref.includes("#")
    );
    const copies =
      first === undefined
        ? []
        : Array.from({ length: ADDED_ENTRIES }, (_, index) => {
            const block = `${first.block_id}-copy-${index}`;
            const document = first.ref.slice(0, first.ref.indexOf("#"));
            return {
              ...first,
              asks: [],
              block_id: block,
              links: [],
              ref: `${document}#b-${block}`,
            };
          });
    await route.fulfill({
      json: { ...read, decisions: [...decisions, ...copies] },
      response: answer,
    });
  });
  // The tree's read of every ask of the issue (`useIssueTree.ts`'s `issueAsksQuery`); the open
  // asks' read, which the header's count and Dashboard send, is left as it is.
  const asksRead = (url: URL): boolean =>
    url.pathname === `/api/v1/issues/${key}/asks` && url.searchParams.get("state") === "all";
  await page.route(asksRead, async (route) => {
    const answer = await route.fetch();
    if (!answer.ok()) return route.fulfill({ response: answer });
    const asks = (await answer.json()) as IssueAskRow[] | { readonly threads?: unknown };
    // A read under no order, as the tree's is, answers the rows themselves.
    if (!Array.isArray(asks)) return route.fulfill({ response: answer });
    const first = asks.find((ask) => ask.kind === "question" && ask.state !== "open");
    const copies =
      first === undefined
        ? []
        : Array.from({ length: ADDED_ENTRIES }, () => ({
            ...first,
            anchor: null,
            anchor_artifact: undefined,
            anchor_block: undefined,
            artifact_id: null,
            block_artifact: undefined,
            block_id: null,
            id: crypto.randomUUID(),
            last_reply: null,
            opened_event_id: undefined,
            thread: undefined,
          }));
    await route.fulfill({ json: [...asks, ...copies], response: answer });
  });
  const unreadThreads = (url: URL): boolean =>
    url.pathname === "/api/v1/me/replies" &&
    url.searchParams.get("issue") === key &&
    url.searchParams.get("state") === "unread";
  await page.route(unreadThreads, async (route) => {
    const answer = await route.fetch();
    if (!answer.ok()) return route.fulfill({ response: answer });
    const replies = (await answer.json()) as MyRepliesResponse;
    const rows = replies.rows ?? [];
    const first = rows[0];
    const copies =
      first === undefined
        ? []
        : Array.from({ length: ADDED_ENTRIES }, (_, index) => ({
            ...first,
            thread_id: `${first.thread_id}-copy-${index}`,
          }));
    await route.fulfill({
      json: { ...replies, rows: [...rows, ...copies], total: rows.length + copies.length },
      response: answer,
    });
  });
}

/** A box as Playwright's `boundingBox` reads one, in CSS pixels of the window. */
interface DrawnBox {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** Where `box` stands across the window, as a failure names it: `612.5-701.0`. */
function spanOf(box: DrawnBox): string {
  return `${box.x.toFixed(1)}-${(box.x + box.width).toFixed(1)}`;
}

/** One control of the view row as the reader sees it: its name and its box. */
interface DrawnControl {
  readonly name: string;
  readonly box: DrawnBox;
  /** Each point of the control - its left edge, its centre and its right edge, 2 px in - where
   *  another element is drawn over it, named. */
  readonly covered: readonly string[];
}

/** The view row's small control named `name` at its end: Version, Filter or Keys. */
function rowTool(page: Page, name: string): Locator {
  return filterRow(page).getByRole("button", { exact: true, name });
}

/** The view row as `drawnRowLine` reads it: its box and its toolbar's, each null where the page
 *  lays it out as no box, and each control it draws on its line, in the row's order. */
interface DrawnRowLine {
  readonly controls: DrawnControl[];
  readonly row: DrawnBox | null;
  readonly toolbar: DrawnBox | null;
}

/**
 * Reads the view row from 1280 px up: the box of the row and of its toolbar, and each control
 * the row draws on its line, in the row's order - each of `PRESET_ORDER`'s controls, its toggle
 * with the label that holds its signal, then each small control at its end, Filter as its open
 * words box where it is open, and More - with its box and the points of it another element
 * covers: at its left edge, its centre and its right edge, 2 px in, on its middle line, the
 * element the page draws topmost there, unless that element is the control's own. A press there
 * would reach that element. A control in More is not drawn on the row.
 *
 * It reads them all in one round trip, one `evaluateAll` on the union of the locators a reader
 * finds them by, in place of a call for each, because on a page of thousands of rows each call
 * lays the page out again: in the trace of builds Job `e2e-rows-ctt42`, the row "the view row
 * draws every control whole with a view on and long counts > with no view on, at 1440 px", alone
 * at one worker, took 2.3 to 3.5 s a call, and the about forty calls of each reading - each
 * control's `isVisible`, `boundingBox` and covered points - were most of its time.
 *
 * In the page each element is told by the mark the row's own code gives it: the row by
 * `FILTER_ROW_ATTRIBUTE`, the toolbar by its role, a control by the `ROW_CONTROL_ATTRIBUTE` it or
 * its nearest element that carries one holds, and More by its box's `ROW_MORE_ATTRIBUTE`. Two
 * elements of one part fail the reading, as Playwright's strict mode failed that locator's own
 * call. A control is drawn as Playwright 1.64.1's `isVisible` reads it: `checkVisibility()`,
 * computed `visibility: visible` and a box of some width and height. A box is
 * `getBoundingClientRect`'s, as `boundingBox` answers it in the main frame; the row or the
 * toolbar has none where it is laid out as no box (no `getClientRects`), where `boundingBox`
 * answers null.
 */
async function drawnRowLine(page: Page): Promise<DrawnRowLine> {
  const controls: (readonly [string | null, Locator])[] = [
    ...PRESET_ORDER.map(
      (preset) => [preset, presetToggle(page, preset).locator("xpath=..")] as const
    ),
    ["version", rowTool(page, CONTROL_LABELS.version)],
    ["filter", rowTool(page, CONTROL_LABELS.filter).or(filterBox(page))],
    ["keys", rowTool(page, CONTROL_LABELS.keys)],
    [null, moreControl(page)],
  ];
  const union = controls.reduce(
    (all, [, control]) => all.or(control),
    filterRow(page).or(presetToolbar(page))
  );
  // One instant's answer is the reading: the caller waits for the counts and the face first, so
  // the row stands still and each box is its settled one; and a tool the row does not draw in
  // this state (Version, Filter), a control in More and More where nothing is in it are no
  // control of the row's line.
  const read = await union.evaluateAll(
    (elements, marks) =>
      elements.map((element) => {
        const rect = element.getBoundingClientRect();
        const box = { height: rect.height, width: rect.width, x: rect.x, y: rect.y };
        const part = element.hasAttribute(marks.row)
          ? "row"
          : element.getAttribute("role") === "toolbar"
            ? "toolbar"
            : undefined;
        if (part !== undefined) {
          const laidOut = element.getClientRects().length > 0;
          return { box: laidOut ? box : null, covered: [], part, token: null };
        }
        const holder = element.closest(`[${marks.control}], [${marks.more}]`);
        if (holder === null) {
          throw new Error(
            `the view row's reading found a ${element.tagName.toLowerCase()} that is no part of the row`
          );
        }
        const token = holder.getAttribute(marks.control);
        const visible =
          element.checkVisibility() &&
          getComputedStyle(element).visibility === "visible" &&
          rect.width > 0 &&
          rect.height > 0;
        if (!visible) return { box: null, covered: [], part: "control", token };
        const y = rect.top + rect.height / 2;
        const points = [
          ["left edge", rect.left + 2],
          ["centre", rect.left + rect.width / 2],
          ["right edge", rect.right - 2],
        ] as const;
        const covered: string[] = [];
        for (const [where, x] of points) {
          const hit = document.elementFromPoint(x, y);
          if (hit !== null && element.contains(hit)) continue;
          const named = hit?.closest("button, a, label, [role]") ?? hit;
          const words = (named?.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 30);
          covered.push(
            `its ${where} (x ${Math.round(x)}) is under ${
              named === null
                ? "nothing the page draws"
                : `${named.tagName.toLowerCase()} "${words}"`
            }`
          );
        }
        return { box, covered, part: "control", token };
      }),
    { control: ROW_CONTROL_ATTRIBUTE, more: ROW_MORE_ATTRIBUTE, row: FILTER_ROW_ATTRIBUTE }
  );
  const only = (part: string, token: string | null) => {
    const found = read.filter((one) => one.part === part && one.token === token);
    if (found.length > 1) {
      const name = part === "control" ? rowControlName(token) : `the ${part}`;
      throw new Error(`${found.length} elements are the view row's ${name}`);
    }
    return found[0];
  };
  const drawn: DrawnControl[] = [];
  for (const [token] of controls) {
    const control = only("control", token);
    if (control === undefined || control.box === null) continue;
    drawn.push({ box: control.box, covered: control.covered, name: rowControlName(token) });
  }
  return {
    controls: drawn,
    row: only("row", null)?.box ?? null,
    toolbar: only("toolbar", null)?.box ?? null,
  };
}

/** What keeps a control of `controls` from being whole: a control that stands past the row's
 *  box, a control of `PRESET_ORDER` past the toolbar's, whose next sibling is then drawn over
 *  it, two controls whose boxes overlap by more than 1 px, and each point another element
 *  covers. */
function notWhole(controls: readonly DrawnControl[], row: DrawnBox, toolbar: DrawnBox): string[] {
  const presets = new Set<string>(PRESET_ORDER.map((preset) => PRESET_NAMES[preset]));
  const right = (box: DrawnBox) => box.x + box.width;
  const faults: string[] = [];
  for (const [index, control] of controls.entries()) {
    const { box, name } = control;
    if (box.x < row.x - 1 || right(box) > right(row) + 1) {
      faults.push(`${name} (x ${spanOf(box)}) stands outside the row (x ${spanOf(row)})`);
    }
    if (presets.has(name) && right(box) > right(toolbar) + 1) {
      faults.push(
        `${name} (x ${spanOf(box)}) ends past the toolbar that holds the controls (x ${spanOf(toolbar)})`
      );
    }
    for (const other of controls.slice(index + 1)) {
      const overlap = Math.min(right(box), right(other.box)) - Math.max(box.x, other.box.x);
      const sameLine = box.y < other.box.y + other.box.height && other.box.y < box.y + box.height;
      if (sameLine && overlap > 1) {
        faults.push(`${name} and ${other.name} overlap by ${overlap.toFixed(1)} px`);
      }
    }
    for (const point of control.covered) faults.push(`${name}: ${point}`);
  }
  return faults;
}

/** Where the row's drawn controls are not on one line: the lowest top of a control is not above
 *  the highest bottom of another. */
function notOneLine(controls: readonly DrawnControl[]): string[] {
  const lowestTop = Math.max(...controls.map(({ box }) => box.y));
  const highestBottom = Math.min(...controls.map(({ box }) => box.y + box.height));
  return lowestTop < highestBottom
    ? []
    : [
        `a control starts at y ${lowestTop.toFixed(1)}, where another has ended (y ${highestBottom.toFixed(1)})`,
      ];
}

/** One item of More's open menu as drawn: the control it stands for, by its name's first word
 *  (each view's name and each small control's is one word), the name it is read by - the words of
 *  the elements its `aria-labelledby` names, or its own words where it names none - and whether
 *  it is marked as the view that is on (`aria-current="page"`). */
interface MoreItem {
  readonly current: boolean;
  readonly control: string;
  readonly name: string;
}

/** Each item of More's open menu, in its order. */
function moreMenuItems(page: Page): Promise<MoreItem[]> {
  return openMenu(page)
    .locator('[role^="menuitem"]')
    .evaluateAll((items) =>
      items.map((item) => {
        const labels = item.getAttribute("aria-labelledby");
        const words =
          labels === null
            ? (item.textContent ?? "")
            : labels
                .split(" ")
                .map((id) => document.getElementById(id)?.textContent ?? "")
                .join(" ");
        const name = words.replace(/\s+/gu, " ").trim();
        return {
          current: item.getAttribute("aria-current") === "page",
          control: name.split(" ")[0] ?? "",
          name,
        };
      })
    );
}

/** The name More's menu draws the control named `control` with: a view's name with the count
 *  and the words its toggle draws, which a toggle in More keeps (`[data-preset-signal]`), and a
 *  small control's own name. */
async function drawnAs(page: Page, control: string): Promise<string> {
  const preset = PRESET_ORDER.find((one) => PRESET_NAMES[one] === control);
  if (preset === undefined) return control;
  const [signal = ""] = await presetRow(page)
    .locator(`[data-preset-signal="${preset}"]`)
    .allTextContents();
  const words = signal.replace(/\s+/gu, " ").trim();
  return words === "" ? control : `${control} ${words}`;
}

/** The two widths the view row is read at from 1280 px: the desktop's and the row's least. */
const VIEW_ROW_WIDTHS = [DESKTOP.width, 1280] as const;

/** The readings of the view row on `page` that its rows below share: `readRow` reads the row as
 *  drawn with a view on and its tools at its end, `pressFilterInMore` opens the words box from
 *  More's menu, and `walkMore` walks More by keyboard alone. */
function viewRowReadings(page: Page): {
  readonly pressFilterInMore: (where: string) => Promise<void>;
  readonly readRow: (where: string, active: Preset, tools: readonly RowTool[]) => Promise<string[]>;
  readonly walkMore: (where: string) => Promise<void>;
} {
  /** Reads the box of the row and of its toolbar, and each control the row draws, logging every
   *  control's box, and reads that each is whole and the row one line. Answers the controls. */
  const readDrawn = async (where: string): Promise<DrawnControl[]> => {
    // The reading is of the row as a reader presses it, and above 760 px the row scrolls away
    // with the header: a view's load can leave the page scrolled past it, where no point of a
    // control is on the screen to read what is drawn there. So it is brought on screen first.
    await filterRow(page).scrollIntoViewIfNeeded();
    await nextFrames(page);
    // The caller waited for every count, each tool and the face, and the frames above for the
    // scroll, so the boxes read here are the row's, the toolbar's and each control's settled
    // ones: nothing the row holds waits for a read any more.
    const { controls, row, toolbar } = await drawnRowLine(page);
    if (row === null || toolbar === null) throw new Error(`${where}: the view row draws no box`);
    const boxes = controls.map((control) => `${control.name} ${spanOf(control.box)}`).join(", ");
    const measured = `row ${spanOf(row)}, toolbar ${spanOf(toolbar)}: ${boxes}`;
    console.log(`view row ${where}: ${measured}`);
    test.info().annotations.push({ description: `${where}: ${measured}`, type: "view-row" });
    expect
      .soft(notWhole(controls, row, toolbar), `${where}: a control of the view row is not whole`)
      .toEqual([]);
    expect.soft(notOneLine(controls), `${where}: the view row is not one line`).toEqual([]);
    return controls;
  };
  /** Reads the row as drawn `where`, with `active` on and `tools` at its end, once every count
   *  is four digits, the page's typeface has loaded and each of `tools` is drawn, on the row or
   *  in More. Answers the controls in More, by name. */
  const readRow = async (
    where: string,
    active: Preset,
    tools: readonly RowTool[]
  ): Promise<string[]> => {
    for (const preset of PRESET_ORDER.filter((one) => one === "threads" || isFilter(one))) {
      // A load draws each count only once the read it comes from has answered with the entries
      // `fourDigitCounts` adds - for the filters, the tree's read of the added nodes - and in CI
      // under load that took longer than the default 15000 ms: the retry of run 46355649459, at
      // dbbcef6d, failed in 1.0 minute on Spec's count not showing four digits within it. The
      // wait is eight times that default.
      await expect(
        presetCount(page, preset),
        `${where}: ${PRESET_NAMES[preset]} draws no count of four digits`
      ).toHaveText(/^\d{4}$/u, { timeout: 120_000 });
    }
    for (const tool of tools) {
      await expect(
        filterRow(page).locator(`[${ROW_CONTROL_ATTRIBUTE}="${tool}"]`),
        `${where}: the view row draws no ${CONTROL_LABELS[tool]}`
      ).toBeAttached();
    }
    await expect
      .poll(() => typefaceStatuses(page), {
        message: `${where}: the ${TYPEFACE} face did not load`,
      })
      .toEqual(["loaded"]);
    await nextFrames(page);
    // The counts, the tools and the face have all answered above, so the row is settled.
    const controls = await readDrawn(where);
    const order = [
      ...PRESET_ORDER.map((preset) => PRESET_NAMES[preset]),
      ...tools.map((tool) => CONTROL_LABELS[tool]),
    ];
    const onRow = [...controls]
      .sort((one, other) => one.box.x - other.box.x)
      .map(({ name }) => name)
      .filter((name) => name !== CONTROL_LABELS.more);
    expect
      .soft(onRow, `${where}: the order of the controls left on the row is not the row's own`)
      .toEqual(order.slice(0, onRow.length));
    // More is drawn where a control is in it; where none is, the row's last control is drawn
    // on the row, since the controls move into More from the row's end.
    const more = await settledState(`${where}: More or the row's last control`, [
      ["drawn", moreControl(page)],
      ["not drawn", filterRow(page).locator(`[${ROW_CONTROL_ATTRIBUTE}="${tools.at(-1)}"]`)],
    ]);
    let inMore: MoreItem[] = [];
    if (more === "drawn") {
      await moreControl(page).click();
      await expect(openMenu(page), `${where}: More opens no menu`).toBeVisible();
      // The menu was read drawn just above, and it draws every item in the commit that opens
      // it, so one read finds each of them.
      inMore = await moreMenuItems(page);
      await page.keyboard.press("Escape");
      await expect(openMenu(page), `${where}: Escape leaves More's menu open`).toBeHidden();
    }
    expect
      .soft(
        [...onRow, ...inMore.map(({ control }) => control)],
        `${where}: the controls on the row and then in More's menu are not the row's controls in their fixed order`
      )
      .toEqual(order);
    for (const item of inMore) {
      expect
        .soft(
          item.name,
          `${where}: More's menu does not draw ${item.control} with its count and its words`
        )
        .toBe(await drawnAs(page, item.control));
    }
    const name = PRESET_NAMES[active];
    if (onRow.includes(name)) {
      await expect
        .soft(presetToggle(page, active), `${where}: ${name} is not pressed on the row`)
        .toHaveAttribute("aria-pressed", "true");
    } else {
      expect
        .soft(
          inMore.find(({ control }) => control === name)?.current,
          `${where}: ${name}, in More, is not marked as the view that is on in its menu`
        )
        .toBe(true);
    }
    return inMore.map(({ control }) => control);
  };
  /** Presses Filter in More's menu `where` it is in it, and reads that the words box opens with
   *  the caret in it, at the row's end before More, every control of the row whole. */
  const pressFilterInMore = async (where: string): Promise<void> => {
    await moreControl(page).click();
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: CONTROL_LABELS.filter })
      .click();
    await expect(
      filterBox(page),
      `${where}: Filter in More's menu does not open the words box with the caret in it`
    ).toBeFocused();
    await nextFrames(page);
    const controls = await readDrawn(`${where}, the words box open`);
    expect
      .soft(
        [...controls]
          .sort((one, other) => one.box.x - other.box.x)
          .map(({ name }) => name)
          .slice(-2),
        `${where}: the open words box does not stand at the row's end before More`
      )
      .toEqual([CONTROL_LABELS.filter, CONTROL_LABELS.more]);
  };
  /** Walks More `where` by keyboard alone (root R11): Tab reaches it from the toolbar's one tab
   *  stop; Enter, and then, the menu shut again, Space each open its menu with the focus on its
   *  first item; Down moves the focus through its items in their order, and from the last to
   *  the first; Enter on Filter opens the words box with the caret in it; and, the menu opened
   *  again from More, which Tab reaches from the box, Escape shuts it and gives More the focus. */
  const walkMore = async (where: string): Promise<void> => {
    const walk = `${where}, the keyboard walk of More`;
    const more = moreControl(page);
    const items = openMenu(page).locator('[role^="menuitem"]');
    const holdsFocus = (control: Locator) =>
      control.evaluate((element) => element === document.activeElement);
    await presetToolbar(page).locator('button[tabindex="0"]').focus();
    // Through the small controls drawn on the row after the toolbar, at most three, to More.
    for (let presses = 0; presses < 4 && !(await holdsFocus(more)); presses += 1) {
      await page.keyboard.press("Tab");
    }
    await expect(more, `${walk}: Tab does not reach More`).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      items.first(),
      `${walk}: Enter on More does not open its menu with the focus on its first item`
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(openMenu(page), `${walk}: Escape leaves More's menu open`).toBeHidden();
    await expect(more, `${walk}: Escape leaves the focus off More`).toBeFocused();
    await page.keyboard.press("Space");
    await expect(
      items.first(),
      `${walk}: Space on More does not open its menu with the focus on its first item`
    ).toBeFocused();
    // The menu's first item holds the focus just above, and the menu draws every item in the
    // commit that opens it, so one read finds each of them.
    const names = (await moreMenuItems(page)).map(({ control }) => control);
    for (const [at, name] of names.entries()) {
      if (at > 0) await page.keyboard.press("ArrowDown");
      await expect(
        items.nth(at),
        `${walk}: the arrow keys do not move the focus to ${name}, item ${at + 1} of More's menu`
      ).toBeFocused();
    }
    await page.keyboard.press("ArrowDown");
    await expect(
      items.first(),
      `${walk}: Down on More's last item does not move the focus to its first`
    ).toBeFocused();
    const filterAt = names.indexOf(CONTROL_LABELS.filter);
    expect(filterAt, `${walk}: Filter is not in More's menu`).toBeGreaterThanOrEqual(0);
    for (let at = 0; at < filterAt; at += 1) await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect(
      filterBox(page),
      `${walk}: Enter on Filter does not open the words box with the caret in it`
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(more, `${walk}: Tab from the words box does not reach More`).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(openMenu(page), `${walk}: Enter on More does not open its menu`).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(openMenu(page), `${walk}: Escape does not shut More's menu`).toBeHidden();
    await expect(more, `${walk}: Escape does not return the focus to More`).toBeFocused();
  };
  return { pressFilterInMore, readRow, walkMore };
}

// Part N's R4 under root R2's rule (`#b-r-view-row`, root spec version 185, c-row-fit): from
// 1280 px the view row draws each control that fits whole, with its count and its words, and the
// controls that do not fit move, from the row's end, into More at its end, whose menu draws each
// with its count and its words and opens each as the row does. Here every control holds a long
// signal, as a large issue's does: every count is four digits (`fourDigitCounts`) on the
// long-count seed (`seedLongCounts`). At 1440 x 900 and at 1280 px, each with Details shut and
// open, with the Spec view on and then with a document opened from Documents' list, each loaded
// in each of those four states, and with no view on, whose Conversation is loaded once, at
// 1440 px, and reaches 1280 px by a resize of that load (rule 3), read at each width with Details
// shut and open, each control drawn on the row is whole - inside the row's box, a control of the
// toolbar inside the toolbar's, overlapping no other control, and the topmost element at its left
// edge, its centre and its right edge is its own, so a press there lands on it (`notWhole`) - and
// the row is one line; the controls on the row, from its start, and then those in More's menu
// are the row's controls in their fixed order, the version control,
// Filter and Keys at its end, each in More's menu with its count and its words; and the control
// that is on is pressed on the row, or marked as the view that is on in More's menu where it is
// in More. With the Spec view on, Filter in More's menu opens the words box with the caret in it,
// at the row's end before More; and at 1280 px with Details open More is walked by keyboard alone
// (root R11). Each reading of a drawn row is soft, and each logs every control's box.
// The readings are two rows, each on a seed of its own, so that each stays well inside its bound
// beside the shard's other workers and the shard table weighs each: the views at both widths,
// and Conversation with no view on at both, from its one cold load at 1440 px.
// SLOW(>=2s): R7's seed with fifteen answered remarks and every count at four digits, in each row;
// and the loads and readings each row names.
test.describe("the view row draws every control whole with a view on and long counts", () => {
  // Each row fails by its own deadline, inside the 18 minutes the shard's browser step has.
  test.describe.configure({ timeout: 720_000 });
  test("with the Spec view on and with a document opened from Documents' list, at 1440 and 1280 px", async ({
    browser,
  }) => {
    await phase(browser, seedLongCounts, async (page, seeded) => {
      await fourDigitCounts(page, seeded.key);
      const notes = ((await getIssue(seeded.key)).artifacts ?? []).find(
        (one) => one.slug === seeded.documents.cited
      );
      if (notes === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
      const { pressFilterInMore, readRow, walkMore } = viewRowReadings(page);
      for (const width of VIEW_ROW_WIDTHS) {
        await page.setViewportSize(viewportAt(width));
        for (const details of ["shut", "open"] as const) {
          const at = `at ${width} px with Details ${details}`;
          // Every load draws Details shut.
          const load = async (path: string): Promise<void> => {
            await gotoIssue(page, path);
            if (details === "open") await openDetails(page);
          };

          // The Spec view on: its version control, Filter and Keys are the row's last controls.
          await load(presetPath(seeded.key, "spec"));
          const specMore = await readRow(`${at} with the Spec view on`, "spec", [
            "version",
            "filter",
            "keys",
          ]);
          if (specMore.includes(CONTROL_LABELS.filter)) {
            await pressFilterInMore(`${at} with the Spec view on`);
          }
          if (width === 1280 && details === "open") {
            await load(presetPath(seeded.key, "spec"));
            await readRow(`${at} with the Spec view on, for the keyboard walk`, "spec", [
              "version",
              "filter",
              "keys",
            ]);
            await walkMore(`${at} with the Spec view on`);
          }

          // A document opened from Documents' list: Documents is on, and the document's version
          // control is among the row's controls. The list is loaded at its address, not pressed
          // open: Documents may stand in More.
          await gotoIssue(page, presetPath(seeded.key, "documents"));
          await documentLink(page, notes.name).click();
          await expect(
            openedArtifact(page).getByRole("heading", { exact: true, level: 2, name: notes.name }),
            `Documents' list does not open ${notes.name} ${at}`
          ).toBeVisible();
          await expect(openedEditor(page)).toContainText(
            "The measurements behind the first requirement."
          );
          if (details === "open") await openDetails(page);
          await readRow(`${at} with ${notes.name} opened from Documents' list`, "documents", [
            "version",
            "keys",
          ]);
        }
      }
    });
  });

  // No view on: the filter by words is among the row's controls, and no version control. Its
  // Conversation draws the thousands of nodes `fourDigitCounts` adds, so it is loaded once, at
  // 1440 px, with Details shut as every load draws it, and read again with Details opened by a
  // press. 1280 px is reached from that load by a resize (rule 3), with Details shut again by its
  // own Close, as a reader shuts it: once the page has settled - two frames, then two equal
  // readings in a row of the row's line that `readRow` reads (`settleAfterResize` over
  // `drawnRowLine`) - it is read with Details shut and again with Details opened by a press.
  // After each press, `readRow` waits two frames before it reads, within which the page has
  // drawn what the press gave it (`nextFrames`).
  test("with no view on, at 1440 px and at 1280 px", async ({ browser }) => {
    await phase(browser, seedLongCounts, async (page, seeded) => {
      await fourDigitCounts(page, seeded.key);
      const { readRow } = viewRowReadings(page);
      const readAt = async (width: number): Promise<void> => {
        for (const details of ["shut", "open"] as const) {
          const at = `at ${width} px with Details ${details}`;
          if (details === "open") await openDetails(page);
          await readRow(`${at} with no view on`, "conversation", ["filter", "keys"]);
        }
      };
      const [loaded, resized] = VIEW_ROW_WIDTHS;
      await page.setViewportSize(viewportAt(loaded));
      await gotoIssueOnItsFirstLoad(page, presetPath(seeded.key, "conversation"));
      await readAt(loaded);
      await closeDetails(page);
      await page.setViewportSize(viewportAt(resized));
      await settleAfterResize(page, () => drawnRowLine(page));
      await readAt(resized);
    });
  });
});

// Part N's R4 under root R2's rule (c-row-fit): where every control fits, nothing moves into
// More and no More is drawn. On R7's seed at 1920 px with the Spec view on, More is not drawn,
// and every control of the row - Dashboard to Documents, then Version, Filter and Keys - is drawn
// on it, whole.
// SLOW(>=2s): R7's seed and one load of the Spec view at 1920 px.
test("the view row draws no More where every control fits", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize(viewportAt(1920));
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    await expectActiveControl(page, "spec");
    for (const preset of PRESET_ORDER.filter(isFilter)) {
      await expect(presetCount(page, preset), `${PRESET_NAMES[preset]} draws no count`).toHaveText(
        /^\d+$/u
      );
    }
    for (const tool of ["version", "filter", "keys"] as const) {
      await expect(
        filterRow(page).locator(`[${ROW_CONTROL_ATTRIBUTE}="${tool}"]`),
        `the view row draws no ${CONTROL_LABELS[tool]}`
      ).toBeAttached();
    }
    await expect
      .poll(() => typefaceStatuses(page), { message: `the ${TYPEFACE} face did not load` })
      .toEqual(["loaded"]);
    await nextFrames(page);
    await expect(moreControl(page), "More is drawn where every control fits").toBeHidden();
    // The counts, the tools and the face have answered above, so the boxes read here are the
    // row's, the toolbar's and each control's settled ones; at 1920 px the load leaves the row on
    // the screen.
    const { controls, row, toolbar } = await drawnRowLine(page);
    if (row === null || toolbar === null) throw new Error("the view row draws no box");
    expect(
      controls.map(({ name }) => name),
      "a control of the view row is not drawn on it at 1920 px"
    ).toEqual([
      ...PRESET_ORDER.map((preset) => PRESET_NAMES[preset]),
      CONTROL_LABELS.version,
      CONTROL_LABELS.filter,
      CONTROL_LABELS.keys,
    ]);
    expect
      .soft(notWhole(controls, row, toolbar), "at 1920 px a control of the view row is not whole")
      .toEqual([]);
  });
});

/** The marks `readViewRow` finds the view row's controls by: each control's own (`row-fit.ts`'s
 *  `ROW_CONTROL_ATTRIBUTE`) and More's box's (`ROW_MORE_ATTRIBUTE`). */
const ROW_MARKS = { control: ROW_CONTROL_ATTRIBUTE, more: ROW_MORE_ATTRIBUTE } as const;

/** One control of the view row as `readViewRow` reads it, in CSS pixels of the window: the token
 *  it carries (`ROW_CONTROL_ATTRIBUTE`, which More's box does not carry), its box's left and right
 *  edges, the left and right edges of what it draws with its own padding and border (null where
 *  it draws nothing), and the words it draws. */
interface DrawnRowControl {
  readonly box: { readonly left: number; readonly right: number };
  readonly drawn: { readonly left: number; readonly right: number } | null;
  readonly token: string | null;
  readonly words: string;
}

/** The view row as `readViewRow` reads it: the view's controls drawn on it, in its order; the
 *  controls drawn at its end - the version control, Filter, Keys and More - in its order; and the
 *  words each item of More's menu draws, while the menu is open. */
interface DrawnViewRow {
  readonly end: readonly DrawnRowControl[];
  readonly items: readonly string[];
  readonly views: readonly DrawnRowControl[];
}

/**
 * Reads the view row `row` in the page (`evaluate`), as `DrawnViewRow` gives it. A control moved
 * into More (`row-fit.ts`'s `IN_MORE`, drawn `visibility: hidden`) is no control of the row, and
 * More is one only where it is drawn. What a control draws is its text and its icons: the glyphs
 * of each text node, read through a `Range` without the whitespace at either end, and each `svg`
 * and `img`; each only where it is drawn - not hidden, not transparent, and in no box that clips
 * it to a pixel or less, as words for screen readers alone are - and none of More's open menu,
 * which hangs below More and takes no part of its box. A control's drawn edges are the union of
 * those boxes with its own padding and border: the computed padding and border of each element
 * from the control's box down to the element that holds its leftmost box, at the left, and down
 * to the one that holds its rightmost box, at the right. Its words are its drawn text nodes', in
 * their order.
 */
function readViewRow(
  row: Element,
  marks: { readonly control: string; readonly more: string }
): DrawnViewRow {
  const menu = '[role="menu"]';
  // Whether `element`, inside `scope`, is drawn.
  const drawnIn = (element: Element, scope: Element): boolean => {
    if (element.closest(menu) !== null && scope.closest(menu) === null) return false;
    if (!element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return false;
    for (let at: Element | null = element; at !== null; at = at.parentElement) {
      const style = getComputedStyle(at);
      const box = at.getBoundingClientRect();
      const clips = style.overflowX !== "visible" || style.overflowY !== "visible";
      if (clips && box.width <= 1 && box.height <= 1) return false;
      if (at === scope) break;
    }
    return true;
  };
  // The padding and border on `side` of each element from `from` up to `scope`, both counted.
  const edge = (from: Element, scope: Element, side: "left" | "right"): number => {
    let sum = 0;
    for (let at: Element | null = from; at !== null; at = at.parentElement) {
      const style = getComputedStyle(at);
      sum +=
        Number.parseFloat(style.getPropertyValue(`padding-${side}`)) +
        Number.parseFloat(style.getPropertyValue(`border-${side}-width`));
      if (at === scope) break;
    }
    return sum;
  };
  // Each text node `scope` draws, with the element that holds it and its glyphs' boxes.
  const textsOf = (scope: Element) => {
    const texts: { readonly boxes: DOMRect[]; readonly owner: Element; readonly text: string }[] =
      [];
    const walker = document.createTreeWalker(scope, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = node.textContent ?? "";
      const start = text.search(/\S/u);
      const owner = node.parentElement;
      if (start < 0 || owner === null || !drawnIn(owner, scope)) continue;
      const range = document.createRange();
      range.setStart(node, start);
      range.setEnd(node, text.trimEnd().length);
      const boxes = [...range.getClientRects()].filter((box) => box.width > 0 && box.height > 0);
      if (boxes.length > 0) texts.push({ boxes, owner, text });
    }
    return texts;
  };
  const read = (control: Element): DrawnRowControl => {
    const texts = textsOf(control);
    const pieces = texts.flatMap(({ boxes, owner }) =>
      boxes.map((box) => ({ left: box.left, owner, right: box.right }))
    );
    for (const icon of control.querySelectorAll("svg, img")) {
      const iconBox = icon.getBoundingClientRect();
      const owner = icon.parentElement;
      if (iconBox.width === 0 || iconBox.height === 0) continue;
      if (owner === null || !drawnIn(icon, control)) continue;
      pieces.push({ left: iconBox.left, owner, right: iconBox.right });
    }
    const leftmost = [...pieces].sort((one, other) => one.left - other.left).at(0);
    const rightmost = [...pieces].sort((one, other) => other.right - one.right).at(0);
    const box = control.getBoundingClientRect();
    return {
      box: { left: box.left, right: box.right },
      drawn:
        leftmost === undefined || rightmost === undefined
          ? null
          : {
              left: leftmost.left - edge(leftmost.owner, control, "left"),
              right: rightmost.right + edge(rightmost.owner, control, "right"),
            },
      token: control.getAttribute(marks.control),
      words: texts
        .map(({ text }) => text)
        .join(" ")
        .replace(/\s+/gu, " ")
        .trim(),
    };
  };
  const toolbar = row.querySelector('[role="toolbar"]');
  return {
    end: [...row.querySelectorAll(`[${marks.control}], [${marks.more}]`)]
      .filter(
        (element) =>
          toolbar?.contains(element) !== true &&
          element.checkVisibility({ visibilityProperty: true })
      )
      .map(read),
    items: [...row.querySelectorAll(`${menu} [role^="menuitem"]`)].map((item) => read(item).words),
    views: [...(toolbar?.querySelectorAll(`[${marks.control}]`) ?? [])]
      .filter((element) => element.checkVisibility({ visibilityProperty: true }))
      .map(read),
  };
}

/** The name a failure gives a control of the view row, by its token (`ROW_CONTROL_ATTRIBUTE`): a
 *  view's name, a small control's, or More's, whose box carries none. */
function rowControlName(token: string | null): string {
  if (token === null) return CONTROL_LABELS.more;
  const preset = PRESET_ORDER.find((one) => one === token);
  if (preset !== undefined) return PRESET_NAMES[preset];
  return token === "version" || token === "filter" || token === "keys"
    ? CONTROL_LABELS[token]
    : token;
}

/** Every name an item of More's menu can draw first: each view's and each small control's. */
const MENU_ITEM_NAMES: readonly string[] = [
  ...PRESET_ORDER.map((preset) => PRESET_NAMES[preset]),
  CONTROL_LABELS.version,
  CONTROL_LABELS.filter,
  CONTROL_LABELS.keys,
];

/** A mark drawn before a name, as the dot More's menu draws before the view that is on: no word. */
const MARK_BEFORE_NAME = /^[^\p{L}\p{N}]+/u;

/** The name the item of More's menu that draws `words` draws first. */
function menuItemName(words: string): string {
  const drawn = words.replace(MARK_BEFORE_NAME, "");
  return (
    MENU_ITEM_NAMES.find((name) => drawn === name || drawn.startsWith(`${name} `)) ??
    drawn.split(" ")[0] ??
    ""
  );
}

/** Each gap of `group` - from one control's drawn right edge to the next one's drawn left edge -
 *  that is not the group's first gap, within 1 px, as part N's R4 names it `where`. */
function unequalGaps(group: readonly DrawnRowControl[], where: string): string[] {
  const drawn = group.flatMap(({ drawn: edges, token }) =>
    edges === null ? [] : [{ edges, name: rowControlName(token) }]
  );
  const gaps = drawn.slice(1).map(({ edges }, index) => ({
    after: drawn[index].name,
    gap: edges.left - drawn[index].edges.right,
  }));
  const [first, ...rest] = gaps;
  if (first === undefined) return [];
  return rest
    .filter(({ gap }) => Math.abs(gap - first.gap) > 1)
    .map(
      ({ after, gap }) =>
        `${where}, the gap after ${after} is ${gap.toFixed(1)} px and the gap after ${first.after} is ${first.gap.toFixed(1)} px`
    );
}

/** Each control of `controls`, by its name and the words it draws, that draws more than its name
 *  and at most one count after it, as part N's R4 names it `where`, with the words beside the
 *  count. A mark before the name is no word. */
function wordsBesideCounts(
  controls: readonly { readonly name: string; readonly words: string }[],
  where: string
): string[] {
  return controls.flatMap(({ name, words }) => {
    const drawn = words.replace(MARK_BEFORE_NAME, "");
    const beside =
      drawn === name || drawn.startsWith(`${name} `)
        ? drawn
            .slice(name.length)
            .trim()
            .replace(/^\d+(?:\s+|$)/u, "")
        : drawn;
    return beside === ""
      ? []
      : [`${name}'s control draws words beside its count ${where}: "${beside}"`];
  });
}

/**
 * Holds the view row, drawn `where` on `seed` and settled, to part N's R4 (c-row-gaps), each
 * reading soft and in this order: in each group - the view's controls, and the controls at the
 * row's end - one equal gap between any two next to each other; each control as wide as what it
 * draws; and each view's control, on the row and, where More is drawn, in More's menu, drawing
 * its name and at most one count and no other words. `end` is what the row's end holds where
 * every control fits on the row, as at 1920 px (`the view row draws no More where every control
 * fits`), and is undefined where a control may stand in More. Logs every control's box and what
 * it draws.
 */
async function expectRowDrawsWhatItHolds(
  page: Page,
  where: string,
  seed: string,
  end: readonly string[] | undefined
): Promise<void> {
  const row = await settledValue(`the view row ${where}`, () =>
    filterRow(page).evaluate(readViewRow, ROW_MARKS)
  );
  const measured = (
    [
      ["the view's controls", row.views],
      ["the row's end", row.end],
    ] as const
  )
    .map(
      ([group, controls]) =>
        `${group} ${controls
          .map(
            ({ box, drawn, token }) =>
              `${rowControlName(token)} ${box.left.toFixed(1)}-${box.right.toFixed(1)} drawing ${
                drawn === null ? "nothing" : `${drawn.left.toFixed(1)}-${drawn.right.toFixed(1)}`
              }`
          )
          .join(", ")}`
    )
    .join("; ");
  console.log(`view row ${where} on ${seed}: ${measured}`);
  test.info().annotations.push({
    description: `${where} on ${seed}: ${measured}`,
    type: "view-row-gaps",
  });
  expect
    .soft(row.views.length, `fewer than three of the view's controls are drawn on the row ${where}`)
    .toBeGreaterThanOrEqual(3);
  if (end !== undefined) {
    expect
      .soft(
        row.end.map(({ token }) => rowControlName(token)),
        `the row's end is not ${end.join(", ")} ${where}`
      )
      .toEqual(end);
  }
  const blank = [...row.views, ...row.end]
    .filter(({ drawn }) => drawn === null)
    .map(({ token }) => `${rowControlName(token)} draws no text and no icon ${where}`);
  expect.soft(blank, blank[0] ?? "").toEqual([]);
  const gaps = [...unequalGaps(row.views, where), ...unequalGaps(row.end, where)];
  expect.soft(gaps, gaps[0] ?? "").toEqual([]);
  const wider = [...row.views, ...row.end].flatMap(({ box, drawn, token }) => {
    if (drawn === null) return [];
    const boxWidth = box.right - box.left;
    const drawnWidth = drawn.right - drawn.left;
    return Math.abs(boxWidth - drawnWidth) <= 1
      ? []
      : [
          `${rowControlName(token)} is wider than what it draws ${where}: ${boxWidth.toFixed(1)} px against ${drawnWidth.toFixed(1)} px`,
        ];
  });
  expect.soft(wider, wider[0] ?? "").toEqual([]);
  const worded = wordsBesideCounts(
    row.views.map(({ token, words }) => ({ name: rowControlName(token), words })),
    where
  );
  expect.soft(worded, worded[0] ?? "").toEqual([]);
  // More is drawn where a control is in it; where none is, Keys, the row's last control, is drawn
  // on the row, since the controls move into More from the row's end.
  const more = await settledState(`${where}: More or Keys on the row`, [
    ["drawn", moreControl(page)],
    ["not drawn", filterRow(page).locator(`[${ROW_CONTROL_ATTRIBUTE}="keys"]`)],
  ]);
  if (more === "not drawn") return;
  await moreControl(page).click();
  await expect(openMenu(page), `${where}: More opens no menu`).toBeVisible();
  const { items } = await settledValue(`More's menu ${where}`, () =>
    filterRow(page).evaluate(readViewRow, ROW_MARKS)
  );
  await page.keyboard.press("Escape");
  await expect(openMenu(page), `${where}: Escape leaves More's menu open`).toBeHidden();
  expect.soft(items.length, `More's menu draws no item ${where}`).toBeGreaterThan(0);
  const inMore = wordsBesideCounts(
    items.map((words) => ({ name: menuItemName(words), words })),
    `in More's menu ${where}`
  );
  expect.soft(inMore, inMore[0] ?? "").toEqual([]);
}

/** The mark part N's R4 gives a view's own header: drawn in the stage above the view's content
 *  while the view is open, it holds the words the view's control drew beside its count. */
const VIEW_SIGNAL_HEAD = "[data-view-signal-head]";

/** R7's seed with one remark of the reader's that another person has answered and the reader has
 *  not read, so the Threads control draws a count and its words at every load, as
 *  `seedLongCounts` gives it fifteen. */
async function seedWholeIssueWithNewReply(): Promise<WholeIssueSeed> {
  const seeded = await seedWholeIssue();
  const remark = await createComment(seeded.key, { body: "The reader's remark on the view row." });
  await createComment(
    seeded.key,
    { body: "An answer to the reader's remark.", reply_to: remark.id },
    { login: "bob" }
  );
  return seeded;
}

/** An issue that holds nothing a filter counts - no statement, no check, no plan task, no
 *  decision and no question - and no reply to the reader: each filter's count is 0, with no check
 *  failing and no decision to review, and Threads has no count (`presets.ts`'s `filterSignals`,
 *  `IssuePresets.tsx`'s `drawnSignal`). */
async function seedNothingToCount(): Promise<{ readonly key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  return await createIssue({ project: "CORE", title: "Draw the view row with nothing to count" });
}

/** The states the row of one equal gap reads the view row in: each control that is on, with the
 *  words its failures name it by, and the small controls the row's end holds where every control
 *  fits. */
const GAP_VIEWS = [
  {
    preset: "conversation",
    small: [CONTROL_LABELS.filter, CONTROL_LABELS.keys],
    under: "Conversation",
  },
  {
    preset: "spec",
    small: [CONTROL_LABELS.version, CONTROL_LABELS.filter, CONTROL_LABELS.keys],
    under: "the Spec view",
  },
] as const;

/** The widths it reads them at: from 1280 px, where the view row is its controls in a line, to
 *  1920 px, where every control fits on it. */
const GAP_WIDTHS = [1280, 1440, 1920] as const;

// Part N's R4 (c-row-gaps): from 1280 px the view's controls stand one after another with one
// equal gap between any two, and the version control, Filter, Keys and More, each where it is
// drawn, stand at the row's end in that order with one equal gap of their own; each control is as
// wide as what it draws - its text and its icons, with its own padding and border - so none keeps
// room for a count or words it does not draw (`readViewRow`); each view's control, on the row and
// in More's menu, draws its name and at most one count and no other words; and the words the
// controls drew after a count stand in the open view's own header, above its content: under
// Verification its failing checks, under Decisions its decisions to review, and under Threads its
// words beside its count. The row is read at 1280, 1440 and 1920 px, under Conversation and under
// the Spec view, each load waited out until the page has stopped reading: on R7's seed, with one
// of the reader's remarks answered so Threads draws its count, and on an issue whose filters
// count nothing. Then on R7's seed each of the three views is opened at its address at 1280 px
// and its header read. Every reading is soft, the gaps first, then the widths, then the words,
// then the headers, and each state logs every control's box and what it draws.
// SLOW(>=2s): R7's seed and an issue of its own; on each, at three widths, a load of Conversation
// and of the Spec view, each waited out until the page has stopped reading for 1.5 s; then three
// loads of a view on R7's seed.
test("the view row's controls stand with one equal gap and each is as wide as what it draws", async ({
  browser,
}) => {
  // Fifteen loads, each waited out until nothing has been in flight for 1.5 s, and two seeds; on
  // a page that draws no view header, each of the three readings of one waits out the 15 s expect
  // timeout. By that sum the row takes about two minutes, which no run has measured yet, and the
  // bound is over twice that.
  test.setTimeout(300_000);
  /** Reads the view row of `key`, on `seed`, in each state at each width, once the page has
   *  stopped reading, `counts` holds there and the page's face has loaded. */
  const readEveryState = async (
    page: Page,
    traffic: ApiRequests,
    key: string,
    seed: string,
    counts: (where: string) => Promise<void>
  ): Promise<void> => {
    for (const width of GAP_WIDTHS) {
      await page.setViewportSize(viewportAt(width));
      for (const { preset, small, under } of GAP_VIEWS) {
        const where = `at ${width} px under ${under}`;
        await gotoIssue(page, presetPath(key, preset));
        await expectActiveControl(page, preset);
        await expectLoadSettled(traffic);
        await counts(where);
        await expect
          .poll(() => typefaceStatuses(page), {
            message: `${where}: the ${TYPEFACE} face did not load`,
          })
          .toEqual(["loaded"]);
        await expectRowDrawsWhatItHolds(page, where, seed, width === 1920 ? small : undefined);
      }
    }
  };

  await phase(browser, seedWholeIssueWithNewReply, async (page, seeded) => {
    // The page marks a thread read once its newest reply has stood on the screen for a second
    // (`useMarkThreadRead`, `PUT /api/v1/me/threads/{id}/read`), which a load of Conversation can
    // do to the remark the seed answered, and Threads' count would be 0 from then on. Each mark is
    // answered here and never reaches the server, so every load draws the seed's count.
    await page.route(
      (url) => /^\/api\/v1\/me\/threads\/[^/]+\/read$/u.test(url.pathname),
      (route) =>
        route.request().method() === "PUT" ? route.fulfill({ status: 204 }) : route.continue()
    );
    const traffic = watchApiRequests(page);
    // Threads' count by its own rule: the reader's unread threads, less those the Legion daemon
    // began (`issue-page-threads.ts`'s `waitingPages`).
    const newReplies = (
      (await listMyReplies({ issue: seeded.key, state: "unread" })).rows ?? []
    ).filter((row) => !isDaemon(row.root_author, PROJECT)).length;
    expect(newReplies, "the seed holds no reply new to the reader").toBeGreaterThan(0);
    // Decisions' to review by the tree's rule (`decision-review.ts`'s `inReviewList`): an agent's
    // decision that waits for the reader's review and that a link ties to a statement - on R7's
    // seed the first, the fifth and the sixth of its `decisions.md`, three.
    const toReview = ((await getIssueDecisions(seeded.key)).decisions ?? []).filter(
      (decision) => decision.waiting_review && (decision.links ?? []).length > 0
    ).length;
    expect(toReview, "R7's seed holds no decision to review").toBeGreaterThan(0);
    await test.step("R7's seed", () =>
      readEveryState(page, traffic, seeded.key, "R7's seed", async (where) => {
        for (const preset of PRESET_ORDER.filter(isFilter)) {
          await expect(
            presetCount(page, preset),
            `${where}: ${PRESET_NAMES[preset]} draws no count`
          ).toHaveText(/^\d+$/u);
        }
        await expect(
          presetCount(page, "threads"),
          `${where}: Threads does not draw its count of ${newReplies}`
        ).toHaveText(String(newReplies));
      }));
    await test.step("R7's seed, each view's own header", async () => {
      await page.setViewportSize(viewportAt(1280));
      // R7's seed fails one check, its second (`checks.failed`).
      const heads = [
        {
          content: verificationBody(page).locator("[data-verification-card]"),
          count: 1,
          preset: "verification",
          words: "failing",
        },
        {
          content: decisionsBody(page).locator("[data-node-row]"),
          count: toReview,
          preset: "decisions",
          words: "to review",
        },
        { content: threadRows(page), count: newReplies, preset: "threads", words: NEW_REPLIES },
      ] as const;
      for (const { content, count, preset, words } of heads) {
        const name = PRESET_NAMES[preset];
        const drawn = `${count} ${words}`;
        await gotoIssue(page, presetPath(seeded.key, preset));
        await expect(content.first(), `the ${name} view draws no content`).toBeVisible();
        await expectLoadSettled(traffic);
        const head = issuePage(page).locator(VIEW_SIGNAL_HEAD);
        await expect
          .soft(head.first(), `the ${name} view's header does not draw ${drawn}`)
          .toHaveText(new RegExp(`(?<!\\d)${drawn}(?![\\p{L}\\p{N}])`, "u"));
        const placed = await settledValue(`the ${name} view's header`, async () => {
          const top = await content
            .first()
            .evaluate((element) => element.getBoundingClientRect().top);
          return await head.evaluateAll(
            (found, view) => [
              ...(found.length > 1 ? [`the ${view.name} view draws ${found.length} headers`] : []),
              ...found.flatMap((one) => [
                ...(one.closest(
                  "[data-filter-row], header[data-issue-header], aside[data-details]"
                ) === null
                  ? []
                  : [`the ${view.name} view's header is drawn outside the stage`]),
                ...(one.getBoundingClientRect().bottom <= view.top + 1
                  ? []
                  : [`the ${view.name} view's header does not stand above its content`]),
              ]),
            ],
            { name, top }
          );
        });
        expect.soft(placed, placed[0] ?? "").toEqual([]);
      }
    });
  });

  await phase(browser, seedNothingToCount, async (page, seeded) => {
    const traffic = watchApiRequests(page);
    const seed = "an issue with nothing to count";
    await test.step(seed, () =>
      readEveryState(page, traffic, seeded.key, seed, async (where) => {
        for (const preset of PRESET_ORDER.filter(isFilter)) {
          await expect(
            presetCount(page, preset),
            `${where}: ${PRESET_NAMES[preset]} draws no count of 0`
          ).toHaveText("0");
        }
        await expect(presetCount(page, "threads"), `${where}: Threads draws a count`).toHaveCount(
          0
        );
        await expect(
          presetRow(page).locator("[data-preset-flag]"),
          `${where}: a control draws words of a check failing or a decision to review`
        ).toHaveCount(0);
      })
    );
  });
});

// Part N's R4 and R2: Documents is active while its list or a document opened from it is drawn,
// and a document opens at its own address, `/issues/<key>/artifacts/<slug>`, in place of the
// list; on Documents the row draws no Filter. A cold load of that address, as a link or a reload
// reaches it, draws the document, so Documents is the active control there and no Filter is
// drawn, at 1440 px.
test("a cold load of a document's address makes Documents the active control", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const notes = ((await getIssue(seeded.key)).artifacts ?? []).find(
      (one) => one.slug === seeded.documents.cited
    );
    if (notes === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
    await page.setViewportSize(viewportAt(DESKTOP.width));
    await gotoIssue(page, `/issues/${seeded.key}/artifacts/${notes.slug}`);
    await expect(
      openedArtifact(page).getByRole("heading", { exact: true, level: 2, name: notes.name }),
      `a cold load of ${notes.name}'s address draws no document at 1440 px`
    ).toBeVisible();
    await expect(openedEditor(page)).toContainText(
      "The measurements behind the first requirement."
    );
    await expect(
      rowTool(page, CONTROL_LABELS.keys),
      "the view row is not drawn at 1440 px"
    ).toBeVisible();
    const pressed = await presetToggles(page).evaluateAll((toggles) =>
      toggles
        .filter((toggle) => toggle.getAttribute("aria-pressed") === "true")
        .map((toggle) => toggle.querySelector("[data-preset-name]")?.textContent ?? "")
    );
    console.log(`a cold load of ${notes.name}'s address: the control on is ${pressed.join(", ")}`);
    await expect
      .soft(filterControl(page), `a cold load of ${notes.name}'s address draws a Filter at 1440 px`)
      .toHaveCount(0);
    await expectActiveControl(page, "documents");
  });
});

/** How many rows of each kind `seedWholeIssue` draws with every branch open, from the seed's own
 *  record of what it wrote where it keeps one: the 12 requirements and the one citing a
 *  document, a result for each check but the one recorded with none, the two comment threads
 *  with their replies and the comment anchored to a block, the three messages of the one
 *  conversation, and the children; and the open question and the answered one. The issue is no
 *  row: the header names it (part G's R8). The summary's callout is the head's three sentences
 *  and no row (R8), and no document and no file is a row (the root spec's R1, R3). */
function rowsOfTheWholeIssue(seeded: WholeIssueSeed): Record<string, number> {
  const checks = seeded.checks.all.length;
  return {
    ask: 2,
    check: checks,
    child_issue: seeded.children.keys.length,
    comment: seeded.comments.threads.length + seeded.comments.replies.length + 1,
    decision: seeded.decisions.length,
    message: Object.keys(seeded.messages).length,
    plan_task: seeded.planTasks.length,
    requirement: seeded.requirements.length + 1,
    result: checks - 1,
  };
}

/** How many of `rows` there are of each kind. */
function rowsByKind(rows: readonly DrawnRow[]): Record<string, number> {
  const kinds: Record<string, number> = {};
  for (const row of rows) {
    const kind = row.type ?? "<no type>";
    kinds[kind] = (kinds[kind] ?? 0) + 1;
  }
  return kinds;
}

/** Every string `value` holds, however deeply: a declared table's entries. */
function phrasesOf(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(phrasesOf);
  return [];
}

/** Every string `value` holds, however deeply, but that each line of it cut where the issue's
 *  own key goes (`{ before, after }`) is one string, with `key` in its place. */
function linesWithKey(value: unknown, key: string): string[] {
  if (typeof value !== "object" || value === null) return phrasesOf(value);
  if (
    "before" in value &&
    "after" in value &&
    typeof value.before === "string" &&
    typeof value.after === "string"
  ) {
    return [`${value.before}${key}${value.after}`];
  }
  return Object.values(value).flatMap((child) => linesWithKey(child, key));
}

/** The text the issue page, the Outline sheet and Details draw now, as `innerText` reads it, less
 *  one kind of element: a refused button's own reason, which the screen does not draw. A refused
 *  `RefusableButton` (`aria-disabled="true"`) carries its reason as its accessible description
 *  from the load on, in a line of its own that its `aria-describedby` names and `sr-only` clips
 *  to 1 px (`components/RefusableButton.tsx`); the answer area draws the reason on screen, under
 *  its box, only once the reader presses the button (`inbox/AskAnswerArea.tsx`). A screen reader
 *  hears that description and the screen draws none of it, but `innerText` reads the text of an
 *  element clipped to 1 px all the same. So each element whose id a button with
 *  `aria-disabled="true"` names in `aria-describedby`, and whose box is at most 1 px wide and
 *  1 px high, is left out of the reading. Nothing else is: a reason drawn on screen, and hidden
 *  text that describes no refused button, are read. Details and the phone's Thread dialog stand
 *  outside the issue page's root (the shell mounts the margin, `app.tsx`), so each is a root of
 *  its own; a root that is not rendered now draws nothing and is not read, since `innerText`
 *  reads all the text of an element that is not rendered. The elements are hidden, the texts
 *  read and each element's inline `display` put back in one call in the page, so no drawing in
 *  between is read with them half hidden. */
async function drawnText(page: Page): Promise<string> {
  return await issuePage(page)
    .or(outlineSheet(page))
    .or(marginShell(page))
    .or(page.getByRole("dialog", { exact: true, name: "Thread" }))
    .evaluateAll((roots: HTMLElement[]) => {
      const descriptions = new Set(
        [...document.querySelectorAll('button[aria-disabled="true"][aria-describedby]')]
          .flatMap((button) => button.getAttribute("aria-describedby")?.split(/\s+/u) ?? [])
          .map((id) => document.getElementById(id))
          .filter((element): element is HTMLElement => {
            if (element === null) return false;
            const box = element.getBoundingClientRect();
            return box.width <= 1 && box.height <= 1;
          })
      );
      const kept = [...descriptions].map((element) => ({
        display: element.style.display,
        element,
      }));
      try {
        for (const { element } of kept) element.style.display = "none";
        return roots
          .filter((root) => root.checkVisibility())
          .map((root) => root.innerText)
          .join("\n");
      } finally {
        for (const { display, element } of kept) element.style.display = display;
      }
    });
}

/** Shows Dashboard's next five items until it draws `item` or none is left. Dashboard draws what
 *  waits on the reader five items at a time, newest first
 *  (`dashboard/WaitingList.tsx:225-231,256`), so an item written before others can stand past
 *  the five it draws first. */
async function showDashboardItem(page: Page, item: Locator): Promise<void> {
  const nextFive = dashboardWaiting(page).getByRole("button", {
    name: new RegExp(`^${DASHBOARD_WORDS.next_five}\\b`, "u"),
  });
  // Each press is waited out for two frames, so each count reads what the last press drew.
  while ((await item.count()) === 0 && (await nextFive.isVisible())) {
    await nextFive.click();
    await nextFrames(page);
  }
}

/** One refused send the row presses: the item that holds it and the line its reason is drawn on
 *  after the press, the box it sends, and its name and reason. */
interface RefusedSend {
  readonly box: Locator;
  readonly button: Locator;
  readonly item: Locator;
  readonly name: string;
  readonly reason: string;
}

/** The send named `name` in `item`, which sends `box` and refuses it with `reason`. */
function refusedSend(item: Locator, box: Locator, name: string, reason: string): RefusedSend {
  return { box, button: item.getByRole("button", { exact: true, name }), item, name, reason };
}

/** The send named `send` of the `MentionComposer` in `scope` that draws the box named `box`, over
 *  an empty draft, which it refuses with `COMPOSER_WORDS.refusals.empty`
 *  (`conversation/MentionComposer.tsx`'s `draftRefusal`). Every composer is a form named "Comment
 *  composer", and a thread card or a record draws two at once, so the form is narrowed to the one
 *  that holds the box, and the line of its reason is read inside it. */
function emptyDraftSend(page: Page, scope: Locator, box: string, send: string): RefusedSend {
  const form = scope
    .getByRole("form", { name: "Comment composer" })
    .filter({ has: page.getByRole("textbox", { exact: true, name: box }) });
  const field = form.getByRole("textbox", { exact: true, name: box });
  return refusedSend(form, field, send, COMPOSER_WORDS.refusals.empty);
}

/**
 * c-documents (4) at the press, over `sends` drawn together at `where`. Before any act each send
 * is refused and carries its reason as its description, and the screen draws the reason nowhere
 * (`drawnText`); a press draws it on a line under the box the send sends, wider and taller than
 * the 1 px a hidden description is clipped to, and the description still holds it. The reading
 * leaves out a hidden description only, so once the lines are drawn it reads every reason.
 */
async function expectReasonsAtThePress(
  page: Page,
  where: string,
  sends: readonly RefusedSend[]
): Promise<void> {
  for (const { button, name, reason } of sends) {
    await expect(button, `${where}: ${name} is not refused before any act`).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await expect(
      button,
      `${where}: ${name}'s description does not hold its reason at load`
    ).toHaveAccessibleDescription(reason);
  }
  const atLoad = await drawnText(page);
  for (const { name, reason } of sends) {
    expect(atLoad, `${where} draws ${name}'s reason before the reader presses it`).not.toContain(
      reason
    );
  }
  for (const { box, button, item, name, reason } of sends) {
    // The press is made with the focus on the button and the button at the middle of the
    // screen, and the focus says where it landed: a refused button takes no unforced press
    // (`aria-disabled` is Playwright's "not enabled"), and a forced one lands on whatever is
    // drawn at that point, which on a phone can be the box pinned at the page's foot.
    await button.focus();
    await expect(button, `${where}: ${name} takes no focus`).toBeFocused();
    await button.evaluate((element) => {
      element.scrollIntoView({ block: "center" });
    });
    await button.click({ force: true });
    await expect(button, `${where}: the press did not land on ${name}`).toBeFocused();
    const line = item.getByText(reason, { exact: true });
    await expect(line, `${where}: a press on ${name} draws no line with its reason`).toBeVisible();
    // The line is read where it stands: wider and taller than the 1 px a hidden description is
    // clipped to, and its top at or below the bottom of the box the send sends.
    await expect
      .poll(
        async () => {
          const lineBox = await line.boundingBox();
          const fieldBox = await box.boundingBox();
          if (lineBox === null || fieldBox === null) return "not drawn";
          if (lineBox.width <= 1 || lineBox.height <= 1) return "clipped to 1 px";
          const under = lineBox.y >= fieldBox.y + fieldBox.height;
          return under ? "drawn under the box" : "drawn above the box's bottom";
        },
        { message: `${where}: where a press on ${name} draws its reason` }
      )
      .toBe("drawn under the box");
    await expect(
      button,
      `${where}: ${name}'s description does not hold its reason after the press`
    ).toHaveAccessibleDescription(reason);
  }
  const afterPress = await drawnText(page);
  for (const { name, reason } of sends) {
    expect(
      afterPress,
      `${where}: the reading leaves out ${name}'s reason drawn on screen`
    ).toContain(reason);
  }
}

/** The whole issue (`seedWholeIssue`) and a second comment whose id shares its first eight
 *  characters with the first thread's (`twinComment`), so the spec's address with that short id
 *  under `?mark=` lists both over the document (`document-matches` of `WORD_STATES`), and the
 *  issue's address of a comment with that short id lists both in the outline's place
 *  (`item-matches`). The twin is a thread of its own, so it stands among the seed's threads, and
 *  the walk over every row reads its row too (`rowsOfTheWholeIssue`). */
async function seedWordStates(): Promise<WholeIssueSeed> {
  const seeded = await seedWholeIssue();
  const [thread = ""] = seeded.comments.threads;
  const twin = await twinComment(thread, "The second comment the prefix names.");
  return {
    ...seeded,
    comments: { ...seeded.comments, threads: [...seeded.comments.threads, twin] },
  };
}

// c-plain-words, and part N's R9 over INV-2's word states (`WORD_STATES`): each control of the
// view row on, Documents' list among them, a document open, that document under the list of the
// two comments a short `?mark=` names, and the issue's address of a comment written short that
// two comments share, with the same list in the outline's place, at 1440 px and at 390 px.
test("the page draws no internal word and no helper text @phone", async ({ browser }) => {
  // The check reads the page's chrome in INV-2's twenty-two word states (eleven states at two
  // widths, each state loaded once at the project's width - 1440 px on chromium, 390 px on iphone
  // - and read at the other width after a resize and rule 3's settle) and in the body of every row
  // the seeded issue draws with every branch open - 59 of them - each reading read against seven
  // patterns and the declared list. One `expect` per reading was 70,000 calls at about 4 ms each -
  // 281 s of assertion beside 20 s of page work - so each state gathers every offender it finds
  // and names them in one assertion, which reads the same strength and says more: a state that
  // draws three internal words names all three rather than the first. The press readings at the
  // row's end - Dashboard, Threads' record, and the opened document's thread card and Comments
  // tab, each at two widths - are eight loads more, and the References list at two widths two
  // more; the bound stays at the earlier cold-load figure for a slow leg.
  test.setTimeout(390_000);
  await phase(browser, seedWordStates, async (page, seeded) => {
    // The page's one declared list of what it draws unasked holds names, states, labels and
    // one-line lines that say what a place, a node or the issue holds or lacks; an entry that
    // is a sentence about the page or about Dispatch is helper text, and fails here (R22).
    const lines = new Set([EMPTY_STATE_LINES, GAP_LINES, STATE_LINES].flatMap(phrasesOf));
    const helperText = UNASKED_SOURCES.flatMap(phrasesOf).filter((phrase) => {
      const words = wordsIn(phrase);
      if (words.includes("dispatch") || words.includes("press")) return true;
      if (!phrase.trimEnd().endsWith(".")) return false;
      return !lines.has(phrase) || /\bthe page\b/iu.test(phrase) || words.includes("row");
    });
    expect(helperText, "the page declares helper text among what it draws unasked").toEqual([]);
    // What the page says only in answer to the reader's own act, read on each fresh load below.
    // `ADDRESS_FALLBACK_WORDS` cuts its lines where the issue's own key goes, and the page draws
    // each whole, `Back to <key>`, so its lines are read whole, with the seeded issue's key in
    // its place: a piece of one read alone is a piece of the page's own words too - `back` alone
    // is "Back to ", which part N's "Back to Documents" holds. Every other cut line is cut where
    // another name goes - a key the reader typed (`BLOCKED_BY_REFUSALS`), an author, a time, a
    // count of hours - which no load knows, so its pieces are read alone, as before.
    const answers = ANSWER_SOURCES.flatMap((source) =>
      source === ADDRESS_FALLBACK_WORDS ? linesWithKey(source, seeded.key) : phrasesOf(source)
    )
      .map((phrase) => phrase.trim())
      .filter((phrase) => phrase.length > 3);

    // An identifier, a fragment, a slug, and the schema and enumeration tokens the check names.
    const banned = [
      /[0-9a-f]{8}-[0-9a-f]{4}-/i,
      /#b-/,
      /before_merge/,
      /no-result/,
      /plan_task/,
      /\bartifact\b/i,
      /\bblock\b/i,
    ];

    const checkChrome = (where: string, texts: readonly string[], undivided: readonly string[]) => {
      expect(texts.length, `${where} marks none of its own words as the page's`).toBeGreaterThan(0);
      const offenders: string[] = [];
      for (const text of texts) {
        for (const pattern of banned) {
          if (pattern.test(text)) offenders.push(`"${text}" holds ${pattern}`);
        }
        const undeclared = wordsIn(text).filter((word) => !DECLARED_WORDS.includes(word));
        if (undeclared.length > 0) {
          offenders.push(
            `"${text}" draws ${JSON.stringify(undeclared)}, which the page declares nowhere`
          );
        }
      }
      expect(
        offenders,
        `${where} draws internal words where a name belongs: ${offenders.join("; ")}`
      ).toEqual([]);
      // The attribute is what decides what this test covers, so it is asserted too: text the page
      // divides into neither its own words nor an author's would never be read above.
      expect(
        undivided,
        `${where} draws text that is neither the page's own words nor an author's`
      ).toEqual([]);
    };

    const readChrome = async (where: string) => {
      // A page still filling lists fewer of its own words, never a wrong one, and each later
      // view reads the words it adds, so one read of the words drawn now serves.
      checkChrome(where, await chromeTexts(page), await undividedTexts(page));
    };

    const readWords = async () => ({
      chrome: await chromeTexts(page),
      drawn: await drawnText(page),
      undivided: await undividedTexts(page),
    });

    const projectWidth = test.info().project.name === "iphone" ? PHONE.width : DESKTOP.width;
    for (const { otherWidths, state } of statesByProjectWidth(WORD_STATES, projectWidth)) {
      await page.setViewportSize({
        height: projectWidth < 1024 ? PHONE.height : DESKTOP.height,
        width: projectWidth,
      });
      // `openPageState` waits for what the state draws - a view's rows, Dashboard's list read,
      // the list's rows, the document's words - since a page read before its own reads land is a
      // head and a frame, which draw no internal word because they draw almost nothing. What it
      // cannot say is that the page has finished filling: it reads the state's first rows, and
      // the walk over every row's body below covers the rest.
      await openPageState(page, seeded.key, state);
      const checkAt = (
        width: number,
        reading: {
          readonly chrome: readonly string[];
          readonly drawn: string;
          readonly undivided: readonly string[];
        }
      ) => {
        const where = `${stateName(state)} at ${width} px`;
        checkChrome(where, reading.chrome, reading.undivided);
        // A fresh load of the page is no act of the reader's: nothing the page says in answer to
        // one - a refusal, a key's report, a write's line, a box's description - is drawn, in the
        // page or in the Outline sheet an address opened. A refused button's reason is its
        // description from the load on, heard and not drawn, and it is all the reading leaves out
        // (`drawnText`).
        expect(
          answers.filter((answer) => reading.drawn.includes(answer)),
          `${where} draws on load what the page says only in answer to the reader`
        ).toEqual([]);
      };
      checkAt(projectWidth, await readWords());
      for (const width of otherWidths) {
        await page.setViewportSize({
          height: width < 1024 ? PHONE.height : DESKTOP.height,
          width,
        });
        const settled = await settleAfterResize(page, readWords);
        checkAt(width, settled);
      }
    }

    // Every node's body in turn, where a type's attributes and its state are drawn in full.
    // The page opens folded to the frontier (R1): measured on this seed, the first drawing holds
    // half its comments, one of its three messages and none of its results, so a walk over that
    // drawing reads no result's body at all. So every branch is opened first, and every branch
    // below the drawn levels, as a reader opens them to read past the fold - once the page has
    // stopped reading, since a row that lands after the twisties were pressed lands folded - and
    // the rows are read against the seed's own count of every kind, so a kind that is still
    // folded, or not yet drawn, fails here rather than leaving its bodies out of the walk.
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const settling = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectLoadSettled(settling);
    await unfoldEveryBranch(page);
    await openEveryDeeperBranch(page);
    const seededRows = rowsOfTheWholeIssue(seeded);
    await expect
      .poll(async () => rowsByKind(await drawnRows(page)), {
        message: "the unfolded tree does not draw a row for every node the seed wrote",
      })
      .toEqual(seededRows);
    const rows = nodeRows(page);
    // The poll above saw every row the seed wrote drawn, on a page whose reads had gone quiet,
    // so one count holds them all.
    const count = await rows.count();
    expect(count, "the walk is not over every row the seed wrote").toBe(
      Object.values(seededRows).reduce((sum, kind) => sum + kind, 0)
    );
    for (let index = 0; index < count; index += 1) {
      const row = rows.nth(index);
      await row.focus();
      // The focus opens the body, and the body is waited for to draw words of its own, because
      // `readChrome` over an empty body reads the rest of the page and passes. What the wait
      // cannot say is which words those are; that is what `readChrome` is for.
      await expect(rowBody(row), `row ${index} opens no body on focus`).toBeAttached();
      await expect(
        rowBody(row),
        `the body of row ${index} drew no text of its own, so there is nothing in it to read`
      ).not.toHaveText(/^\s*$/u);
      await readChrome(`the body of row ${index}`);
    }

    // A document opened from Documents' list with its References list drawn (R2, R9): what the
    // issue's documents reference is drawn open beside an opened document, so its words are the
    // page's too. The seed's documents reference nothing until the notes link a document of the
    // parent issue, as row (1) seeds it; the list is read once the issue's references hold it and
    // the opened document draws its first entry, at 1440 px and at 390 px.
    const cited = ((await getIssue(seeded.key)).artifacts ?? []).find(
      (one) => one.slug === seeded.documents.cited
    );
    if (cited === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
    const foreign = await createIssueArtifact(seeded.parentKey, {
      content: "# Foreign\n\nA document of the parent issue.\n",
      name: "foreign.md",
    });
    await editArtifact(cited.id, {
      ops: [
        {
          after: "end",
          markdown: `Revision 1, which reads dispatch://${seeded.parentKey}/artifact/${foreign.artifact.slug}.`,
          op: "insert",
        },
      ],
    });
    await expect
      .poll(
        async () =>
          (
            (await (await page.request.get(`/api/v1/issues/${seeded.key}/references`)).json())
              .members ?? []
          ).length,
        { message: "the issue's references hold no document of another issue" }
      )
      .toBeGreaterThan(0);
    for (const width of [DESKTOP.width, PHONE.width]) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      const where = `${cited.name} opened from ${PRESET_NAMES.documents}' list with its References list drawn at ${width} px`;
      await gotoIssue(page, presetPath(seeded.key, "documents"));
      await documentLink(page, cited.name).click();
      await expect(openedEditor(page), `${where}: no editor`).toBeVisible();
      const references = openedArtifact(page).getByRole("region", { name: "References" });
      await expect(
        references.getByRole("listitem").first(),
        `${where}: the References list draws no entry`
      ).toBeVisible();
      await readChrome(where);
    }

    // c-documents (4) at the press, on Dashboard at 1440 px and at 390 px, over four refused
    // sends. The open question's item starts with Answer, which refuses while no option is picked
    // and no words are written. Ask back, once picked from its menu, sends the box to the asker
    // as a reply and refuses an empty box (`inbox/draft-store.ts`). The thread of a question the
    // planner asked, the reader answered and the planner replied under holds the third: the
    // Reply of its reply box (`inbox/AskThread.tsx`'s `AskReplyComposer`), which refuses an empty
    // box with the same reason. A comment of the reader's that the planner replied under holds
    // the fourth: the Send of its reply box (`conversation/MentionComposer.tsx`), which refuses
    // an empty box (`conversation/composer-words.ts`). The seed writes no thread Dashboard lists,
    // so the row writes both here, after the walk, whose count of the seed's rows they would
    // change. Each send carries its reason as its description before it is pressed, and the screen
    // draws it nowhere; a press draws it on a line under the box, and the description still
    // holds it. The reading leaves out a hidden description only, so once the lines are drawn it
    // reads all four.
    const asked = await createAsk(seeded.key, { question: "Which runs did it pass?" }, asPlanner);
    await answerAsk(asked.id, { expected_edited_at: null, selected: [], text: "The phone runs." });
    await createComment(seeded.key, { ask_id: asked.id, body: "And on a laptop?" }, asPlanner);
    const comment = await createComment(seeded.key, { body: "Which runs did the change pass?" });
    await createComment(
      seeded.key,
      { body: "The runs it passed, one line each.", reply_to: comment.id },
      asPlanner
    );
    for (const width of [DESKTOP.width, PHONE.width]) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
      const dashboard = { kind: "view", preset: "dashboard" } as const;
      await openPageState(page, seeded.key, dashboard);
      const where = `${stateName(dashboard)} at ${width} px`;
      const question = dashboardWaiting(page).getByTestId(
        `dashboard-item-question-${seeded.openQuestion.askId}`
      );
      const askThread = dashboardWaiting(page).getByTestId(`dashboard-item-thread-${asked.id}`);
      const commentThread = dashboardWaiting(page).getByTestId(
        `dashboard-item-thread-${comment.id}`
      );
      // The two threads are the newest items and the question one of the oldest, which can stand
      // past the five Dashboard draws first.
      await showDashboardItem(page, question);
      await expect(question, `${where} draws no item for the open question`).toBeVisible();
      await expect(askThread, `${where} draws no item for the answered question`).toBeVisible();
      await expect(commentThread, `${where} draws no item for the reader's comment`).toBeVisible();
      const answerBox = question.getByRole("textbox", {
        exact: true,
        name: ASK_FORM_WORDS.your_answer,
      });
      // Each thread's reply box is named "Reply". The answered question's send is named "Reply"
      // too (`AskReplyComposer`), and the comment's "Send" (`MentionComposer`).
      const askReplyBox = askThread.getByRole("textbox", { exact: true, name: "Reply" });
      const commentReplyBox = commentThread.getByRole("textbox", { exact: true, name: "Reply" });
      await expectReasonsAtThePress(page, where, [
        refusedSend(question, answerBox, ASK_FORM_WORDS.answer, ASK_FORM_WORDS.refused.answer),
      ]);
      await startAskBack(question);
      await expectReasonsAtThePress(page, where, [
        refusedSend(question, answerBox, ASK_FORM_WORDS.ask_back, ASK_FORM_WORDS.refused.empty),
        refusedSend(askThread, askReplyBox, "Reply", ASK_FORM_WORDS.refused.empty),
        refusedSend(commentThread, commentReplyBox, "Send", COMPOSER_WORDS.refusals.empty),
      ]);
    }

    // The same reading over the other plain-layout composers the new page draws, each at 1440 px
    // and at 390 px: Threads' record of the comment thread above, with the reply box at its foot
    // and the reader's comment opened to edit; and the spec opened with Details open, with the
    // card of a comment of the reader's anchored on it opened - its reply box, and the comment
    // opened to edit - and the Comments tab's box, which the selection bar's Comment opens. An
    // edit box opens holding the comment's words, and its Save refuses an empty draft and no
    // other (`conversation/MentionComposer.tsx`'s `draftRefusal`: words left as they were are no
    // refusal), so each edit box is emptied first and read with an empty draft's reason. Each
    // place is read once on load too, once the page's reads have gone quiet: Threads' record is
    // none of the states above, and the spec opened is read again with the comment the row has
    // anchored on it since. The spec is read before Details opens, since Details draws its parts
    // in answer to the press that opens it, a handoff's loading line among them
    // (`issue-page/HistoryHandoff.tsx`), and a load draws none of that.
    const anchored = await createComment(seeded.key, {
      anchor: { artifact: "spec", quote: requirementText(3) },
      body: "The third requirement is the one the margin reads.",
    });
    const readOnLoad = async (where: string) => {
      const loaded = await drawnText(page);
      expect(
        answers.filter((answer) => loaded.includes(answer)),
        `${where} draws on load what the page says only in answer to the reader`
      ).toEqual([]);
    };
    for (const width of [DESKTOP.width, PHONE.width]) {
      await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });

      const atThreads = `the reader's comment opened in Threads at ${width} px`;
      const threadsTraffic = watchApiRequests(page);
      await gotoIssue(page, threadsPath(seeded.key, comment.id));
      await expect(openedRecord(page), `${atThreads}: no record`).toHaveAttribute(
        "data-thread-record",
        comment.id
      );
      await expectLoadSettled(threadsTraffic);
      await readOnLoad(atThreads);
      const threadsReply = emptyDraftSend(page, recordBox(page, "foot"), "Reply", "Send");
      const rootEntry = recordEntry(page, comment.id);
      await rootEntry.getByRole("button", { exact: true, name: CONTROL_LABELS.edit }).click();
      const threadsEdit = emptyDraftSend(page, rootEntry, "Edit comment", "Save");
      await expect(
        threadsEdit.box,
        `${atThreads}: Edit opens no box holding the comment's words`
      ).toHaveValue(/\S/u);
      await threadsEdit.box.fill("");
      await expectReasonsAtThePress(page, atThreads, [threadsReply, threadsEdit]);

      const atSpec = `the spec opened at ${width} px`;
      const documentTraffic = watchApiRequests(page);
      await openPageState(page, seeded.key, { kind: "document" });
      await expectLoadSettled(documentTraffic);
      await readOnLoad(atSpec);
      const atDocument = `the spec opened with Details at ${width} px`;
      await openDetails(page);
      const card = marginShell(page).locator(`[data-margin-item="${anchored.id}"]`);
      await expect(
        card,
        `${atDocument}: Details draws no card for the reader's comment`
      ).toBeVisible();
      // Below 768 px the margin opens a card in the phone's Thread dialog
      // (`margin/MarginSheet.tsx`'s `isPhoneViewport`), and from there up in place, in Details.
      await card.locator('button[aria-expanded="false"]').first().click();
      const threadCard =
        width < 768 ? page.getByRole("dialog", { exact: true, name: "Thread" }) : card;
      const atCard = `the card of the reader's comment on the spec at ${width} px`;
      await threadCard.getByRole("button", { exact: true, name: "Edit" }).click();
      const cardReply = emptyDraftSend(page, threadCard, "Reply", "Send");
      const cardEdit = emptyDraftSend(page, threadCard, "Edit comment", "Save");
      await expect(
        cardEdit.box,
        `${atCard}: Edit opens no box holding the comment's words`
      ).toHaveValue(/\S/u);
      await cardEdit.box.fill("");
      await expectReasonsAtThePress(page, atCard, [cardReply, cardEdit]);

      // The Comments tab's box opens over words the reader selects, from the selection bar's
      // Comment, in Details. Details can stand open from the place before, and at 390 px it
      // covers the document, so it is closed first; and the words are scrolled on screen before
      // they are selected, since the bar stands beside the selection (`e2e/editor.ts`'s
      // `barAction`), as a reader selects words they can see. The Comment may open Details
      // itself; where it does not, the header's control opens it, since the Shift+M that
      // `openDetails` presses would be typed into a box that holds the focus.
      const atComments = `the Comments tab's box over the spec at ${width} px`;
      await openPageState(page, seeded.key, { kind: "document" });
      await closeDetails(page);
      await openedEditor(page).getByText(requirementText(4)).first().scrollIntoViewIfNeeded();
      await selectEditorText(page, requirementText(4));
      await barAction(page, "Comment");
      const detailsControl = identityBlock(page).getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.details,
      });
      await nextFrames(page);
      // The Comment has had two frames to draw its box and to open Details where it opens it, so
      // one read of the header's control says whether Details is open now.
      if ((await detailsControl.getAttribute("aria-expanded")) === "false") {
        await detailsControl.click();
      }
      const commentsTab = marginShell(page).locator("[data-margin-composer]:not([hidden])");
      await expect(commentsTab, `${atComments}: Details draws no box`).toBeVisible();
      await expectReasonsAtThePress(page, atComments, [
        emptyDraftSend(page, commentsTab, "Comment", "Send"),
      ]);
    }
  });
});

/** A paragraph of the seeded Verification document's own text, which no node of the outline
 *  holds: the page draws it only where that document is opened (`specDocument`'s siblings in
 *  `e2e/issue-layout-seed-text.ts`). */
const VERIFICATION_PROSE = "How the issue page is proved.";

/** The newest version of `artifact`: the one its row of Documents' list names. */
function newestVersion(artifact: Artifact): NonNullable<Artifact["versions"]>[number] | undefined {
  return [...(artifact.versions ?? [])].sort((one, other) => other.number - one.number)[0];
}

/** How many documents the row seeds so that Documents' list, which draws `PAGE_SIZE` rows at a
 *  time, has a second page of its own (root R40). */
const DOCUMENTS_SEEDED = 25;

/** A "Download version N" link of an opened document's versions as a reader sees it (part N's
 *  R2): its words read off the boxes they are drawn in, with a space only where a drawn space
 *  stands or two runs of its text stand apart on one line by at least half a space of its own
 *  font, and a line break where a run starts below the one before; how many lines its words stand
 *  on; and its `innerText`. A space the markup holds that no box draws is no space to a reader. */
interface DrawnDownload {
  readonly innerText: string;
  readonly lines: number;
  readonly seen: string;
}

/** Each "Download version N" link `versions` draws, as `DrawnDownload` reads it. */
function drawnDownloads(versions: Locator): Promise<DrawnDownload[]> {
  return versions.evaluate((list) => {
    const measure = document.createElement("canvas").getContext("2d");
    return [...list.querySelectorAll<HTMLAnchorElement>("a[download]")].map((link) => {
      const style = getComputedStyle(link);
      if (measure !== null) {
        measure.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      }
      const space = measure?.measureText(" ").width ?? 0;
      let seen = "";
      let lines = 0;
      let lineBottom = Number.NEGATIVE_INFINITY;
      let last: DOMRect | undefined;
      const walker = document.createTreeWalker(link, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const range = document.createRange();
        range.selectNodeContents(node);
        const boxes = [...range.getClientRects()].filter((box) => box.width > 0);
        const first = boxes[0];
        if (first === undefined) continue;
        for (const box of boxes) {
          if (box.top >= lineBottom - 1) lines += 1;
          lineBottom = box.top >= lineBottom - 1 ? box.bottom : Math.max(lineBottom, box.bottom);
        }
        const text = (node.textContent ?? "").replace(/\s+/gu, " ");
        if (last !== undefined) {
          if (first.top >= last.bottom - 1) seen += "\n";
          else if (first.left - last.right >= space / 2 && !seen.endsWith(" ")) seen += " ";
        }
        seen += seen.endsWith(" ") || seen.endsWith("\n") ? text.trimStart() : text;
        last = boxes.at(-1);
      }
      return { innerText: link.innerText, lines, seen: seen.trim() };
    });
  });
}

/** Fails on each "Download version N" link of `versions` that a reader does not see as
 *  "Download version N" on one line: its words as drawn (`DrawnDownload`), and its `innerText`
 *  with its white space collapsed. Soft, as the first screen's readings are, so a run names every
 *  width and every list where it fails and the row reads on past it. */
async function expectDownloadsDrawnWhole(versions: Locator, where: string): Promise<void> {
  const named = new RegExp(`^${CONTROL_LABELS.download_version} \\d+$`, "u");
  await expect(
    versions.getByRole("link", { name: named }).first(),
    `the versions draw no download ${where}`
  ).toBeVisible();
  const drawn = await drawnDownloads(versions);
  expect(drawn.length, `the versions draw no download ${where}`).toBeGreaterThan(0);
  expect
    .soft(
      drawn.filter(
        ({ innerText, lines, seen }) =>
          lines !== 1 || !named.test(seen) || !named.test(innerText.replace(/\s+/gu, " ").trim())
      ),
      `a version's download is not drawn as "${CONTROL_LABELS.download_version} N" on one line ${where}`
    )
    .toEqual([]);
}

// c-documents (1), R2, R3, R4 and R16: a document is opened from Documents' list, and no menu, no
// row of the outline and no view draws one. The seeded issue is today's model, an issue the
// conversion has not reached, so its spec, plan and verification documents are listed as every
// other document is; a converted issue's query nodes are owed until the conversion is on `main`.
test("documents open from Documents and are never rows of the outline @phone", async ({
  browser,
}) => {
  // Measured in the issue pod, alone: 41.5 s on chromium and 40.6 s on iphone, for the views and
  // Documents' list at two widths, a document opened and left four ways, 25 versions and 25
  // documents seeded and read. Its slowest run under four workers on 4 CPUs was 180 s, on
  // chromium, in builds Job `e2e-rows-tphw7`; the bound is at least twice that, rounded up to ten
  // seconds.
  test.setTimeout(360_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const artifacts = (await getIssue(seeded.key)).artifacts ?? [];
    const slugs = new Set(artifacts.map((artifact) => artifact.slug));
    const verification = artifacts.find((one) => one.id === seeded.verificationArtifactId);
    if (verification === undefined) throw new Error(`${seeded.key} holds no Verification document`);
    const documentsAddress = new RegExp(`/issues/${seeded.key}/documents$`);
    const verificationAddress = new RegExp(`/issues/${seeded.key}/artifacts/${verification.slug}$`);

    // No document and no file is a row of the outline, and no document's text and no editor
    // is drawn, with no filter and with each on, at 1440 px with every branch open and at
    // 390 px. Dashboard and Threads are drawn in place of the outline, so there it is read once
    // Dashboard and its list, or Threads' own view, are drawn, with no outline to unfold.
    for (const size of [DESKTOP, PHONE]) {
      await page.setViewportSize({ height: size.height, width: size.width });
      for (const preset of PRESET_ORDER.filter((one) => one !== "documents")) {
        const where = `the ${PRESET_NAMES[preset]} preset at ${size.width} px`;
        await gotoIssue(page, presetPath(seeded.key, preset));
        if (preset === "dashboard") {
          await expectDashboardDrawn(page, where);
        } else if (preset === "threads") {
          await expectThreadsDrawn(page, where);
        } else {
          await expectIssuePageDrawn(page);
          if (size.width >= 1024) await unfoldEveryBranch(page);
        }
        expectNoIssueNodeRows(await drawnRows(page), slugs, where);
        expect(
          await page.getByRole("region", { name: "Document editor" }).count(),
          `${where} draws a document's editor with no document opened`
        ).toBe(0);
        expect(
          await page.getByText(VERIFICATION_PROSE).count(),
          `${where} draws the Verification document's own text with no document opened`
        ).toBe(0);
      }
    }

    // Documents is the control of the view row that lists every document and file of the issue,
    // each with its version and its last change, and draws no outline beside the list, no three
    // sentences, no children's section, no Contents pane and no Filter. No menu of the page lists
    // a document, nor draws the node menu that held them. A document the list opens is drawn in
    // place of the list, with its head, its versions and its references; Back to Documents and
    // Escape return to the list, with the focus on the document's row.
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expect(nodeMenuButton(page), `the page draws a node menu ${where}`).toHaveCount(0);
      await openIssueActions(page);
      for (const artifact of artifacts) {
        await expect(
          page.getByRole("menuitem").filter({ hasText: artifact.name }),
          `a menu of the page lists ${artifact.name} ${where}`
        ).toHaveCount(0);
      }
      await openDocuments(page);
      await expectActiveControl(page, "documents");
      await expect(page, `Documents does not open its address ${where}`).toHaveURL(
        documentsAddress
      );
      for (const artifact of artifacts) {
        const row = documentRow(page, artifact.name);
        const missing = `Documents' list draws no row of ${artifact.name} ${where}`;
        await expect(row, missing).toHaveCount(1);
        const latest = newestVersion(artifact);
        const day = latest === undefined ? "" : shortDay(latest.created_at);
        const named = `${FILE_WORDS.version} ${latest?.number}${day === "" ? "" : ` · ${day}`}`;
        await expect(
          row,
          `${artifact.name}'s row does not name its version and its last change ${where}`
        ).toContainText(named);
      }
      for (const name of [CONTROL_LABELS.upload, CONTROL_LABELS.new_document]) {
        const control = documentsList(page).getByRole("button", { exact: true, name });
        await expect(control, `Documents' list draws no ${name} ${where}`).toHaveCount(1);
      }
      for (const [what, drawn] of [
        ["the issue's three sentences", page.getByTestId("issue-three-things")],
        ["the children's section", childrenSection(page)],
        ["the Contents pane", contentsPane(page)],
        ["the outline", tree(page)],
        ["an Outline sheet", outlineControl(page)],
        ["a Filter", heldFilterControl(page)],
        ["the words box", filterBox(page)],
      ] as const) {
        await expect(drawn, `Documents' list draws ${what} ${where}`).toHaveCount(0);
      }

      // The Verification document opened from the list: its text, its editor and its versions,
      // under its head, which names the version it shows, who wrote it and its day.
      await documentLink(page, verification.name).click();
      await expect(page, `the list's item does not open the document ${where}`).toHaveURL(
        verificationAddress
      );
      await expect(
        page.getByText(VERIFICATION_PROSE),
        `the document opened from Documents draws none of its own text ${where}`
      ).toBeVisible();
      await expect(
        openedEditor(page),
        `the opened document draws no editor ${where}`
      ).toBeVisible();
      for (const [what, drawn] of [
        ["the outline", tree(page)],
        ["the children's section", childrenSection(page)],
        ["the Contents pane", contentsPane(page)],
        ["the list it was opened from", documentsList(page)],
      ] as const) {
        await expect(drawn, `${what} is still drawn beside the document ${where}`).toHaveCount(0);
      }
      await expect(
        versionPicker(page),
        `the version control beside the filters does not read the opened document ${where}`
      ).toHaveCount(1);
      await expect(
        openedArtifact(page).getByRole("region", { name: /^Versions for / }),
        `the opened document draws no versions ${where}`
      ).toHaveCount(1);
      // Each version's download reads "Download version N" on one line, as a reader sees it.
      await expectDownloadsDrawnWhole(
        openedArtifact(page).getByRole("region", { name: /^Versions for / }),
        `in the document opened from Documents ${where}`
      );
      const newest = newestVersion(await getArtifact(seeded.verificationArtifactId));
      if (newest === undefined)
        throw new Error("the seeded Verification document holds no version");
      await expect(openedArtifact(page).getByTestId("artifact-header")).toContainText(
        verification.name
      );
      const authors = (newest.authors ?? []).length > 0 ? ".+ · " : "";
      await expect(
        openedArtifact(page).getByTestId("opened-artifact-version"),
        `the head does not name the version it shows, who wrote it and its day ${where}`
      ).toHaveText(
        new RegExp(
          `^${FILE_WORDS.version} ${newest.number} · ${authors}${shortDay(newest.created_at)}$`,
          "u"
        )
      );
      await expect(
        page.getByRole("button", { exact: true, name: CONTROL_LABELS.close_document }),
        `the opened document draws today's way back to the conversation ${where}`
      ).toHaveCount(0);
      const back = CONTROL_LABELS.back_to_documents;
      await page.getByRole("button", { exact: true, name: back }).click();
      await expect(
        documentsList(page),
        `${back} does not return to the list ${where}`
      ).toBeVisible();
      await expect(page).toHaveURL(documentsAddress);
      await expect(
        documentLink(page, verification.name),
        `${back} leaves the focus off the document's row ${where}`
      ).toBeFocused();
      const backLeft = `${back} leaves the document drawn ${where}`;
      await expect(openedArtifact(page), backLeft).toHaveCount(0);
      // Escape from a document the list opened returns to the list as well.
      await documentLink(page, verification.name).click();
      await expect(openedEditor(page), `the document did not open again ${where}`).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(
        documentsList(page),
        `Escape did not return to Documents' list ${where}`
      ).toBeVisible();
      await expect(page).toHaveURL(documentsAddress);
      await expect(
        documentLink(page, verification.name),
        `Escape leaves the focus off the document's row ${where}`
      ).toBeFocused();
      const escapeLeft = `Escape leaves the document drawn ${where}`;
      await expect(openedArtifact(page), escapeLeft).toHaveCount(0);
    }

    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });

    // Escape on the list returns to the view the reader came from, and, after a cold load of the
    // list, to Conversation.
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    await expectIssuePageDrawn(page);
    await openDocuments(page);
    await page.keyboard.press("Escape");
    await expect(
      page,
      "Escape on Documents' list does not return to the view it came from"
    ).toHaveURL(new RegExp(`/issues/${seeded.key}/spec$`));
    await expectActiveControl(page, "spec");
    await gotoIssue(page, presetPath(seeded.key, "documents"));
    await expect(documentsList(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(
      tree(page),
      "Escape on Documents' list after a cold load does not return to Conversation"
    ).toBeVisible();
    // Conversation's own address: the issue's own draws Dashboard.
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation$`));
    await expectActiveControl(page, "conversation");

    // The block that cites a document carries a chip in its words that opens it, named by the
    // page's word for a document: a document's name is its file name, which no chip draws
    // (part G's R4). Escape from the document the chip opened returns to the chip's row, with
    // the focus on the chip.
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    await unfoldEveryBranch(page);
    const citing = nodeRow(page, blockNodeId(specSlug, seeded.documents.citingBlock)).first();
    await citing.focus();
    const chip = citing.locator(
      `a[data-row-chip][data-row-reference="dispatch://${seeded.key}/artifact/${seeded.documents.cited}"]`
    );
    await expect(chip, "the block that cites a document carries no chip for it").toHaveCount(1);
    await expect(chip, "the chip names the document other than by the page's word").toHaveText(
      NODE_TYPE_NAMES.document
    );
    await chip.click();
    await expect(page, "the chip does not open the document it names").toHaveURL(
      new RegExp(`/issues/${seeded.key}/artifacts/${seeded.documents.cited}$`)
    );
    await expect(
      page.getByText("The measurements behind the first requirement.", { exact: true }),
      "the chip opened no text of the document it names"
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(
      page,
      "Escape from a document a chip opened does not return to the outline"
    ).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation$`));
    await expect(
      chip,
      "Escape from a document a chip opened leaves the focus off the chip"
    ).toBeFocused();

    // Upload, in Documents' list, uploads a file.
    await openDocuments(page);
    await uploadInDocuments(page, {
      buffer: Buffer.from("# Uploaded\n\nFrom Documents' list.\n"),
      mimeType: "text/markdown",
      name: "uploaded.md",
    });
    await expect
      .poll(async () => ((await getIssue(seeded.key)).artifacts ?? []).map((one) => one.name))
      .toContain("uploaded.md");
    await expect(
      documentRow(page, "uploaded.md"),
      "the list draws no row of the upload"
    ).toHaveCount(1);

    // A document's versions, every one of them named or not, drawn 20 at a time with no control
    // that hides any; and what it references and what references it, drawn open (R2). The notes
    // hold more than 20 versions, one of them named, the newest not.
    const cited = artifacts.find((one) => one.slug === seeded.documents.cited);
    if (cited === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
    // The notes link a document of another issue, which is what the page's list of what the
    // issue's documents reference holds.
    const foreign = await createIssueArtifact(seeded.parentKey, {
      content: "# Foreign\n\nA document of the parent issue.\n",
      name: "foreign.md",
    });
    const revise = (revision: number) =>
      editArtifact(cited.id, {
        ops: [
          {
            after: "end",
            markdown:
              revision === 1
                ? `Revision 1, which reads dispatch://${seeded.parentKey}/artifact/${foreign.artifact.slug}.`
                : `Revision ${revision}.`,
            op: "insert",
          },
        ],
      });
    for (let revision = 1; revision <= 12; revision += 1) await revise(revision);
    await createNamedVersion(cited.id, "The twelfth revision");
    for (let revision = 13; revision <= 25; revision += 1) await revise(revision);
    const versions = (await getArtifact(cited.id)).versions ?? [];
    const manyVersions = "the seed holds no more versions of the notes than a page draws";
    expect(versions.length, manyVersions).toBeGreaterThan(PAGE_SIZE);
    expect(
      versions.filter((one) => one.named),
      "the seed names no version of the notes"
    ).not.toEqual([]);
    const newestOfNotes = newestVersion({ ...cited, versions });
    expect(newestOfNotes?.named, "the newest version of the notes is named").toBe(false);
    await expect
      .poll(
        async () =>
          (
            (await (await page.request.get(`/api/v1/issues/${seeded.key}/references`)).json())
              .members ?? []
          ).length,
        { message: "the issue's references hold no document of another issue" }
      )
      .toBeGreaterThan(0);
    await gotoIssue(page, presetPath(seeded.key, "documents"));
    await documentLink(page, cited.name).click();
    const versionList = openedArtifact(page).getByRole("region", {
      name: `${FILE_WORDS.versions_for} ${cited.name}`,
    });
    const newestDownload = `${CONTROL_LABELS.download_version} ${newestOfNotes?.number}`;
    await expect(
      versionList.getByRole("link", { exact: true, name: newestDownload }),
      `an unnamed version is not drawn: version ${newestOfNotes?.number}`
    ).toBeVisible();
    await expect(
      openedArtifact(page).getByRole("button", { name: "Show all versions" }),
      "the opened document draws a control that hides versions"
    ).toHaveCount(0);
    await expect(
      versionList.getByRole("listitem"),
      "the versions are not drawn 20 at a time"
    ).toHaveCount(PAGE_SIZE);
    await expect(showMoreControl(versionList)).toHaveText(
      showMoreName(versions.length - PAGE_SIZE)
    );
    await showMoreControl(versionList).click();
    await expect(
      versionList.getByRole("listitem"),
      "Show more does not draw the versions left"
    ).toHaveCount(versions.length);
    await expect(showMoreControl(versionList)).toHaveCount(0);
    // The list alone: `versionList` also finds the comparison, "Compare versions for <name>".
    await expectDownloadsDrawnWhole(
      openedArtifact(page).getByRole("region", {
        exact: true,
        name: `${FILE_WORDS.versions_for} ${cited.name}`,
      }),
      `in ${cited.name}'s versions at ${DESKTOP.width} px`
    );
    const downloads = new RegExp(`^${CONTROL_LABELS.download_version} \\d+$`, "u");
    const drawn = (await versionList.getByRole("link", { name: downloads }).allInnerTexts()).map(
      (text) => Number(text.replace(/\D+/gu, ""))
    );
    expect(
      versions.map((one) => one.number).filter((number) => !drawn.includes(number)),
      "an unnamed version is not drawn: these versions are missing from the list"
    ).toEqual([]);
    // What references the document and what the issue's documents reference are drawn open,
    // under their own headings, with no control that opens either.
    const referencedBy = openedArtifact(page).getByRole("region", {
      name: PROPERTY_LABELS.referenced_by,
    });
    await expect(referencedBy, "the opened document draws no 'Referenced by'").toBeVisible();
    await expect(
      referencedBy.getByRole("listitem").first(),
      "the opened document's 'Referenced by' is drawn shut"
    ).toBeVisible();
    await expect(
      openedArtifact(page).getByRole("button", { name: PROPERTY_LABELS.referenced_by }),
      "'Referenced by' has a control that opens it"
    ).toHaveCount(0);
    const references = openedArtifact(page).getByRole("region", { name: "References" });
    await expect(
      references.getByRole("listitem").first(),
      "what the issue's documents reference is drawn shut"
    ).toBeVisible();

    // An artifact's version history and a version's download are reachable from the artifact
    // itself: its own address draws its versions, each with its download, and the version
    // control beside the views picks among them, behind its small control (R3, R4). The image
    // draws its picture at its own address.
    await gotoIssue(page, `/issues/${seeded.key}/artifacts/${seeded.documents.cited}`);
    await openVersionControl(page);
    await expect(versionPicker(page), "the document's versions are not reachable").toHaveCount(1);
    // The panel shuts by its own control, as a reader shuts it.
    await versionControlButton(page).click();
    await expect(versionControl(page)).toBeHidden();
    await gotoIssue(page, `/issues/${seeded.key}/artifacts/${seeded.documents.image}`);
    await expect(
      page.locator('main img[src*="/versions/"]').first(),
      "the image draws no picture at its own address"
    ).toBeVisible();

    // Nothing is named Artifacts: on the issue's own address, Documents', and a document's.
    for (const address of [
      `/issues/${seeded.key}`,
      `/issues/${seeded.key}/documents`,
      `/issues/${seeded.key}/artifacts`,
      `/issues/${seeded.key}/artifacts/${seeded.documents.cited}`,
    ]) {
      await gotoIssue(page, address);
      for (const role of ["region", "tab", "button", "link", "menuitem"] as const) {
        expect(
          await page.getByRole(role, { exact: true, name: "Artifacts" }).count(),
          `${address} draws a ${role} named Artifacts`
        ).toBe(0);
      }
    }

    // A slug the issue does not hold draws the page's one line for it: not the slug, and not the
    // old tab's word (R2).
    const unheld = "no-such-document";
    await gotoIssue(page, `/issues/${seeded.key}/artifacts/${unheld}`);
    await expect(
      page.getByTestId("opened-artifact-missing"),
      "a slug the issue does not hold draws other than the page's line"
    ).toHaveText(EMPTY_STATE_LINES.document_missing);
    await expect(issuePage(page), "the page draws the slug its address wrote").not.toContainText(
      unheld
    );

    // While a document is open, Details holds its comments, as today's margin does (R2): the
    // spec's comment anchored to its second requirement.
    await gotoIssue(page, await specAddress(seeded.key));
    await expect(openedEditor(page), "the spec's address opens no editor").toBeVisible();
    await openDetails(page);
    await expect(
      marginShell(page)
        .locator("[data-margin-item]")
        .filter({ hasText: "This requirement is the one the tree reads first." }),
      "Details does not hold the comment of the open document"
    ).toHaveCount(1);
    await closeDetails(page);

    // The two readings of the checkpoint's "the spec is a preset over the tree and an approval
    // still names it" that part J's row leaves to this part (R3): under the Spec view the
    // version control beside the views reads the spec, and it carries no approval, which is the
    // header's, while an approval of the spec waits on the reader.
    await requestApproval(seeded.specArtifactId, { summary: "The spec as the tree draws it." });
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    await expectIssuePageDrawn(page);
    await expect(
      identityBlock(page).locator("[data-approval-artifact]").first(),
      "the header draws no approval of the spec"
    ).toBeVisible();
    await expect(
      versionControl(page),
      "the Spec filter draws no version control beside the filters"
    ).toHaveCount(1);
    await openVersionControl(page);
    expect(
      await versionControl(page)
        .getByRole("button", { name: /^Approve/ })
        .count(),
      "the version control beside the filters carries an approval control"
    ).toBe(0);

    // Documents' list draws 20 rows at a time, with a control that says how many are left, on
    // a seed of 25 documents. Its control draws the next 20.
    const held = (await getIssue(seeded.key)).artifacts?.length ?? 0;
    for (let extra = held; extra < DOCUMENTS_SEEDED; extra += 1) {
      await createIssueArtifact(seeded.key, {
        content: `# Extra ${extra}\n\nA document the seed adds.\n`,
        name: `extra-${extra}.md`,
      });
    }
    const seededCount = (await getIssue(seeded.key)).artifacts?.length;
    expect(seededCount, "the seed does not hold 25 documents").toBe(DOCUMENTS_SEEDED);
    await gotoIssue(page, presetPath(seeded.key, "documents"));
    await expect(
      documentsRows(page),
      "Documents' list does not draw 20 rows and the count of the rest on 25 documents"
    ).toHaveCount(PAGE_SIZE);
    await expect(showMoreControl(documentsList(page))).toHaveText(
      showMoreName(DOCUMENTS_SEEDED - PAGE_SIZE)
    );
    await showMoreControl(documentsList(page)).click();
    await expect(documentsRows(page), "the control does not draw the next 20").toHaveCount(
      DOCUMENTS_SEEDED
    );
    await expect(showMoreControl(documentsList(page))).toHaveCount(0);
  });
});

// c-reflow, and part N's R9 over INV-2's reflow states (`REFLOW_STATES`): each control of the view
// row on, Documents' list among them, a document open and the Outline sheet open, at seven widths.
test("the page never scrolls in two dimensions @phone", async ({ browser }) => {
  // Ten states at seven widths: one cold load of each state at the project's width (1440 px on
  // chromium, 390 px on iphone) and the other six widths by a resize with rule 3's settle
  // (`settleAfterResize`), with the clipping walk over a view's rows read in one round trip
  // (`assertEachFitsItsBox`), plus the page's own fit, Documents' list's, the open document's,
  // the sheet's and the panel's. The bound stays at the earlier cold-load figure for a slow leg.
  test.setTimeout(420_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const projectWidth = test.info().project.name === "iphone" ? PHONE.width : DESKTOP.width;
    const reflowReading = (state: PageState, width: number) => () => {
      let scope = page.locator(":root").or(identityBlock(page)).or(presetRow(page));
      if (state.kind === "view" && state.preset === "documents") {
        scope = scope.or(documentsList(page));
      } else if (state.kind === "document") {
        scope = scope.or(openedArtifact(page));
      } else if (state.kind === "view" && state.preset === "dashboard") {
        scope = scope.or(dashboardView(page));
      } else if (state.kind === "view" && state.preset === "threads") {
        scope = scope.or(threadsView(page));
      } else if (state.kind === "outline-sheet") {
        scope = scope.or(width >= 1024 ? contentsPane(page) : outlineSheet(page));
        if (width >= 1024) scope = scope.or(drawnContentsEntries(contentsPane(page)));
      } else {
        scope = scope.or(nodeRows(page));
        if (state.kind === "view" && state.preset === "conversation") {
          scope = scope.or(iconRail(page)).or(nodeBodies(page));
        }
      }
      return scope.evaluateAll((elements) =>
        elements.map((element) => {
          const box = element.getBoundingClientRect();
          return [
            element.tagName,
            Math.round(box.left),
            Math.round(box.top),
            Math.round(box.width),
            Math.round(box.height),
            element.clientWidth,
            element.scrollWidth,
          ];
        })
      );
    };

    const measure = async (state: PageState, width: number) => {
      const at = `${stateName(state, width)} at ${width} px`;
      // In every state the page fits its viewport, with its header and its view row whole.
      await assertPageFits(page);
      await assertWhole(identityBlock(page));
      await assertWhole(presetRow(page));
      if (state.kind === "view" && state.preset === "documents") {
        // Documents' list, drawn in place of the outline - its filter, Upload, New document and
        // each row with its controls - scrolls down with the page and is read for a sideways clip
        // and a clamped line, as Details is.
        await assertWholeAcross(documentsList(page));
        return;
      }
      if (state.kind === "document") {
        // The open document - its head, its editor, its versions and what references it -
        // scrolls down and never sideways. Its editor scrolls down in a box of its own, and each
        // quote of what references it is clamped to three lines behind its own Show more (R2's
        // "folded"), so the reading is R9's own: nothing in it scrolls sideways.
        await assertNoSidewaysScroll(openedArtifact(page));
        expect(
          await scrollersOutsideAuthorText(page),
          `a code block, a table or a picture is drawn outside a node's own text with ${at}`
        ).toEqual([]);
        return;
      }
      if (state.kind === "view" && state.preset === "dashboard") {
        // Dashboard, drawn in place of the outline, draws no row of it for the walk below: what
        // it draws - its phase, what waits on the reader, its tiles and its agents - scrolls down
        // with the page, so the reading is R9's own, as for the open document: nothing in it
        // scrolls sideways.
        await assertNoSidewaysScroll(dashboardView(page));
        expect(
          await scrollersOutsideAuthorText(page),
          `a code block, a table or a picture is drawn outside a node's own text with ${at}`
        ).toEqual([]);
        return;
      }
      if (state.kind === "view" && state.preset === "threads") {
        // Threads, like Dashboard, draws no outline and so no row for the walk below: its own
        // view - its choices, its list and the record it opens - scrolls down with the page, so
        // the reading is R9's own, as for Dashboard: nothing in it scrolls sideways.
        await assertNoSidewaysScroll(threadsView(page));
        expect(
          await scrollersOutsideAuthorText(page),
          `a code block, a table or a picture is drawn outside a node's own text with ${at}`
        ).toEqual([]);
        return;
      }
      if (state.kind === "outline-sheet") {
        // From 1024 px the Contents pane stands at the outline's left: its list scrolls down by
        // design and is read for a sideways clip, and each of its one-line rows for a box that
        // reaches past its own. Below 1024 px the Outline control opened the same list in a
        // sheet over the Spec view, with the view row's small controls above it, which leaves
        // the page fitting its viewport.
        if (width >= 1024) {
          await assertWholeAcross(contentsPane(page));
          // The pane lists the tree whose rows the state's wait saw drawn, so one read finds its
          // entries, and a list still filling only checks fewer of them.
          const entries = await drawnContentsEntries(contentsPane(page)).all();
          expect(entries.length, `the Contents pane lists nothing at ${width} px`).toBeGreaterThan(
            0
          );
          for (const entry of entries) await assertFitsItsBox(entry);
        } else {
          await assertWholeAcross(outlineSheet(page));
          await page.keyboard.press("Escape");
          await expect(outlineSheet(page)).toHaveCount(0);
        }
        return;
      }
      // A view, or none. The walk is read against the rows it covers, so the count is an
      // assertion of its own: a walk over no row would pass every clipping check for want of
      // anything to measure.
      const walked = await rowIndicesWithoutAuthorScrollers(page);
      expect(
        walked.length,
        `the clipping walk covered no row with ${at}: the page draws none`
      ).toBeGreaterThan(0);
      // R17's reading of a row, which is of its box and not of its words: a row draws its
      // node's words whole, cut only where an agent's words run past six lines (R1), and a
      // folded branch draws its one line, so no row may reach past the box it is drawn in or
      // hold a box that scrolls inside it, which is what `assertEachFitsItsBox` reads in one
      // round trip (`e2e/unclipped.ts` has both readings and why a row takes the weaker one for
      // its box). c-tree reads the one line against R1.
      await assertEachFitsItsBox(nodeRows(page), walked);
      expect(
        await scrollersOutsideAuthorText(page),
        `a code block, a table or a picture is drawn outside a node's own text with ${at}`
      ).toEqual([]);
      if (state.kind !== "view" || state.preset !== "conversation") return;

      // With no view on, the frame (R14): the icon rail from 768 px up, 56 px of the width, and
      // none below it.
      if (width >= 768) {
        await expect(
          iconRail(page),
          `the issue page draws no icon rail at ${width} px`
        ).toHaveCount(1);
        expect((await iconRail(page).boundingBox())?.width, `the rail at ${width} px`).toBe(56);
      } else {
        await expect(iconRail(page), `a rail is drawn at ${width} px`).toHaveCount(0);
      }
      // The panel holds the properties, the focused node's facts and the whole conversation, so
      // it is taller than the screen and scrolls down by design; R18 bans two dimensions, not
      // one, so Details, open over the page, is read for a sideways clip and a clamped line
      // (`e2e/unclipped.ts`), with the page under it still fitting its viewport.
      await openDetails(page);
      await assertPageFits(page);
      await assertWholeAcross(marginSlot(page));
      await closeDetails(page);

      if (width >= 1024) return;
      // Below 1024 px the tree is read one node at a time (R16): the node it is on and one
      // level below it, with the paths the frontier holds open, and one body at most.
      expect(
        await nodeBodies(page).count(),
        `the narrow tree draws more than the one node's body at ${width} px`
      ).toBeLessThanOrEqual(1);
    };

    // The test sets the viewport and writes no width rule of its own: every measure is the page's.
    for (const { otherWidths, state } of statesByProjectWidth(REFLOW_STATES, projectWidth)) {
      await page.setViewportSize({
        height: projectWidth < 1024 ? PHONE.height : DESKTOP.height,
        width: projectWidth,
      });
      // Nothing below is measured until the state is drawn: a view's rows, Dashboard's list read,
      // the list's rows, the document's words (`openPageState`). `gotoIssue` waits for the head
      // alone, and the tree is drawn empty and fills as the reads land, so a measurement taken
      // then would read a page that holds no row - and a page that holds no row is a page that
      // fits, which is the first thing `assertPageFits` retries its way into passing on. What the
      // wait cannot say is that the last row has landed; the walk below reads the rows that are
      // drawn when it runs, and seven widths read them seven times.
      await openPageState(page, seeded.key, state);
      await measure(state, projectWidth);
      let onSpec = state.kind === "outline-sheet" && projectWidth < 1024;
      for (const width of otherWidths) {
        await page.setViewportSize({
          height: width < 1024 ? PHONE.height : DESKTOP.height,
          width,
        });
        if (state.kind === "outline-sheet") {
          onSpec = await openOutlineSheetAtWidth(page, width, onSpec);
        }
        await settleAfterResize(page, reflowReading(state, width));
        await measure(state, width);
      }
    }
  });
});

/** A table of sixteen columns, wider than a phone's screen, as an agent's report holds one. */
const WIDE_TABLE = [
  `| ${Array.from({ length: 16 }, (_, index) => `Column ${index + 1}`).join(" | ")} |`,
  `|${" --- |".repeat(16)}`,
  `| ${Array.from({ length: 16 }, (_, index) => `value ${index + 1}`).join(" | ")} |`,
].join("\n");

// Part N's R9 (spec v132): with Dashboard on, "at 320, 390, 768, 1024, 1280, 1440 and 1920 px no
// part of the page scrolls in two dimensions". The row above reads Dashboard on R7's seed, whose
// waiting threads hold no wide block. Here the reader's comment thread on Dashboard holds the
// planner's reply with a table of sixteen columns, as an agent's report does. A node's words
// scroll such a table inside themselves (`styles.css`, `[data-node-words]`); Dashboard's thread
// item draws the reply's words outside that rule (`dashboard/ThreadItem.tsx`), so the table runs
// past the item and the page.
// SLOW(>=2s): the whole issue seeded with a thread, then a load of Dashboard at two widths.
test("a wide table in a thread Dashboard lists scrolls inside itself, and the page does not @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(
    browser,
    async () => {
      const seeded = await seedWholeIssue();
      const root = await createComment(seeded.key, { body: "Which runs did the change pass?" });
      await createComment(
        seeded.key,
        { body: `The runs, one column each:\n\n${WIDE_TABLE}`, reply_to: root.id },
        asPlanner
      );
      return { ...seeded, threadId: root.id };
    },
    async (page, seeded) => {
      for (const width of [PHONE.width, 1440]) {
        await page.setViewportSize({
          height: width < 1024 ? PHONE.height : DESKTOP.height,
          width,
        });
        await openPageState(page, seeded.key, { kind: "view", preset: "dashboard" });
        await expect(
          dashboardView(page).getByTestId(`dashboard-item-thread-${seeded.threadId}`),
          `Dashboard lists no thread for the reader's comment at ${width} px`
        ).toBeVisible();
        await assertPageFits(page);
        await assertNoSidewaysScroll(dashboardView(page));
      }
    }
  );
});

// Part N's R9 (spec v134): with Threads on, as with every control of the row, "at 320, 390, 768,
// 1024, 1280, 1440 and 1920 px no part of the page scrolls in two dimensions". The row above
// reads Dashboard; here the same thread is opened in Threads (`/issues/<key>/threads/<id>`), where
// the record draws each comment's words (`threads/RecordEntry.tsx`, `li[data-thread-entry]`)
// outside the node words' rule that scrolls a wide table inside itself (`styles.css`,
// `[data-node-words]`), so the planner's table of sixteen columns runs past the record and the
// page.
// SLOW(>=2s): the whole issue seeded with a thread, then a load of its record at two widths.
test("a wide table in a reply that Threads draws scrolls inside itself, and the page does not @phone", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(
    browser,
    async () => {
      const seeded = await seedWholeIssue();
      const root = await createComment(seeded.key, { body: "Which runs did the change pass?" });
      const reply = await createComment(
        seeded.key,
        { body: `The runs, one column each:\n\n${WIDE_TABLE}`, reply_to: root.id },
        asPlanner
      );
      return { ...seeded, replyId: reply.id, threadId: root.id };
    },
    async (page, seeded) => {
      for (const width of [PHONE.width, 1440]) {
        await page.setViewportSize({
          height: width < 1024 ? PHONE.height : DESKTOP.height,
          width,
        });
        await gotoIssue(page, `/issues/${seeded.key}/threads/${seeded.threadId}`);
        await expect(
          openedRecord(page),
          `Threads opens no record for the reader's comment at ${width} px`
        ).toBeVisible();
        await expect(
          recordEntry(page, seeded.replyId).locator("table"),
          `the record draws no table in the planner's reply at ${width} px`
        ).toBeVisible();
        await assertPageFits(page);
        await assertNoSidewaysScroll(threadsView(page));
      }
    }
  );
});

/** The bound of the seed of the row below: R7's seed (`seedWholeIssue`) and a stored text with a
 *  wide table and a wide code block in each place a text can hold them (`seedStoredTexts`). */
const STORED_TEXT_SEED_MS = 120_000;

/** The bound of one place of the row below: a load of its view at 390 px, its panel or dialog
 *  opened, its text waited for, and one reading. */
const STORED_TEXT_READ_MS = 30_000;

/**
 * Unfolds every branch of the outline, and opens every deeper one, once the outline's reads have
 * settled, and asserts that it then draws `target`, as INV-13's row (`e2e/issue-page-n.e2e.ts`)
 * finds the row it focuses at 390 px.
 *
 * It waits for the page's own mark, not for a time: the tree reads `aria-busy` while a read its
 * rows come from has not answered (`IssueTree.tsx`'s `readsSettled`). It then presses each fold
 * control and each deeper branch's control once, since each press waits for its own branch to
 * open, and a settled tree draws no row after them.
 *
 * No `expect.poll` holds the presses: a poll over them outlives its timeout and goes on pressing.
 */
async function unfoldUntilDrawn(page: Page, target: Locator, message: string): Promise<void> {
  await expect(tree(page), `${message}: the outline's reads never settled`).not.toHaveAttribute(
    "aria-busy",
    "true"
  );
  await unfoldEveryBranch(page);
  await openEveryDeeperBranch(page);
  await expect(target, message).not.toHaveCount(0);
}

/**
 * Opens the view, the panel or the dialog that draws `place` on `seeded` (`StoredTextView`), as a
 * reader reaches it, and as INV-13's row and the two rows above reach theirs: the outline with
 * every branch unfolded until it draws the place; Dashboard with its next five items shown until
 * it draws the place's item; Details with, for its focused row's facts, the
 * reworded ask focused before and its earlier wording opened after, Referenced by opened in
 * References, or the handoff brought into the history's view; the spec's Pinned tab chosen in
 * Details; the spec's thread pressed in Details, which opens the phone's Thread dialog; and the
 * header's approval chip pressed, which opens its Reviews dialog.
 */
async function openStoredText(
  page: Page,
  seeded: StoredTextSeed,
  place: StoredTextPlace
): Promise<void> {
  switch (place.view) {
    case "conversation":
      await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
      await unfoldUntilDrawn(page, place.locate(page), `${place.what}: the outline never draws it`);
      return;
    case "dashboard":
      await openPageState(page, seeded.key, { kind: "view", preset: "dashboard" });
      // The seed writes some places' items before others, so the place's item can stand past
      // the five Dashboard draws first.
      await showDashboardItem(page, place.locate(page));
      return;
    case "decisions":
    case "plan":
    case "spec":
    case "verification":
      await openPageState(page, seeded.key, { kind: "view", preset: place.view });
      return;
    case "threads":
      await gotoIssue(page, `/issues/${seeded.key}/threads/${seeded.threadId}`);
      await expect(
        openedRecord(page),
        "Threads opens no record for the reader's comment"
      ).toBeVisible();
      return;
    case "details":
      await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
      if (place.id === "focused_ask_facts") {
        await unfoldUntilDrawn(
          page,
          nodeRow(page, seeded.editedAskId),
          `${place.what}: the reworded ask is never drawn in the outline`
        );
        await focusRow(page, seeded.editedAskId);
        await expect
          .poll(() => focusedNodeId(page), {
            message: `${place.what}: the reworded ask did not take the focus`,
          })
          .toBe(seeded.editedAskId);
      }
      await openDetails(page);
      if (place.id === "focused_ask_facts") {
        await expect(
          focusedNodeFacts(page),
          `${place.what}: Details' facts are not the reworded ask's`
        ).toHaveAttribute("data-focused-node", seeded.editedAskId);
        await focusedNodeFacts(page).locator("details > summary").click();
      } else if (place.id === "referenced_by") {
        await marginSection(page, "references")
          .getByRole("button", { name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u") })
          .click();
      } else if (place.id === "history_handoff") {
        const line = handoffLineOf(page, seeded.handoffId);
        await expect(line, `${place.what}: the handoff is not drawn in the history`).toBeVisible();
        await line.scrollIntoViewIfNeeded();
      }
      return;
    case "document":
    case "document-details":
    case "thread-dialog":
      await openPageState(page, seeded.key, { kind: "document" });
      if (place.view === "document") return;
      await openDetails(page);
      if (place.id === "document_pinned_tab") {
        await marginShell(page).getByRole("tab", { exact: true, name: "Pinned" }).click();
      } else if (place.view === "thread-dialog") {
        await marginShell(page)
          .locator('[data-testid^="margin-comment-"]')
          .filter({ hasText: STORED_TEXT_LEADS.documentThread })
          .locator('button[aria-expanded="false"]')
          .first()
          .click();
      }
      return;
    case "reviews":
      await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
      await expectHeaderDrawn(page);
      await approvalChip(page, seeded.specArtifactId).click();
      return;
  }
}

// Part N's R9 (spec v136): at 390 px every place of the new page that draws a stored text - a
// node's words, a comment's, a reply's, a question's, an answer's, a decision's, a handoff's or a
// reason's - keeps a wide table and a wide code block inside the page's width, so no view
// scrolls sideways. The two rows above read one such place each, Dashboard's thread and Threads'
// record; this row walks every place `STORED_TEXT_PLACES` lists (`e2e/stored-text-places.ts`),
// the ones inside a node's words, whose blocks `styles.css` holds to the words, among them as the
// control group. Each place holds a text whose first line is followed by a code block of one
// 300-character line and a table of sixteen columns (`seedStoredTexts`); a place whose renderer
// draws its text inline or as a one-line preview can draw neither, and is noted with its reason
// and not read. Each other place is opened as a reader opens it, from a new load at 390 by 844 px
// on both projects, and its text is read in one evaluation (`readWideBlocks`): how wide the page
// is against its window, and for each table and code block its box, how wide it is inside, its
// `display`, `overflow-x` and `max-width`, the box around it that scrolls sideways and the box
// around it that cuts it. Every place is read, and the row fails once, on every line
// `wideBlockFailures` writes and every place whose text was not drawn or holds neither block.
// SLOW(>=2s): R7's seed with a stored text holding both blocks in each place a text can hold
// them, then for each such place a load of its view at 390 px, its panel or dialog opened, and
// one reading.
test("every stored text the new page draws keeps a wide block inside the page, and the page never scrolls in two dimensions @phone", async ({
  browser,
}) => {
  // Dashboard's thread item draws only the replies the reader has not read (`unreadEntries` in
  // `ThreadItem.tsx`). Two other places mark the reader's thread read once it has stood on screen
  // for a second: Threads' record (`useMarkThreadRead` in `ThreadRecord.tsx`) and the outline's
  // row of the thread's newest entry (`ThreadReadMark` in `outline-thread-read.tsx`). Read after
  // either, Dashboard drew no reply. So Dashboard's places are read first, and every other place
  // after them in the list's order.
  const seedable = STORED_TEXT_PLACES.filter((place) => place.unseedableReason === undefined);
  const read = [
    ...seedable.filter((place) => place.view === "dashboard"),
    ...seedable.filter((place) => place.view !== "dashboard"),
  ];
  test.setTimeout(STORED_TEXT_SEED_MS + read.length * STORED_TEXT_READ_MS);
  for (const place of STORED_TEXT_PLACES) {
    if (place.unseedableReason === undefined) continue;
    test.info().annotations.push({
      description: `${place.what} (${place.source}): ${place.unseedableReason}`,
      type: "unseedable",
    });
  }
  await phase(browser, seedStoredTexts, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    // Every place is read, so one run names each place whose block widens a view, not only the
    // first: a place that fails is kept as its lines, and the row fails on the list.
    const failures: string[] = [];
    for (const place of read) {
      await test.step(`${place.what} (${place.id})`, async () => {
        const text = place.locate(page).first();
        try {
          await openStoredText(page, seeded, place);
          await expect(text).toBeVisible();
        } catch (error) {
          const why = error instanceof Error ? error.message.split("\n")[0] : String(error);
          failures.push(`${place.what}: its text was not drawn (${why})`);
          return;
        }
        // A body paints its blocks with its words, so a short wait tells a text drawn with no
        // block from one that is still being painted.
        try {
          await expect.poll(() => text.locator("table, pre").count()).toBeGreaterThan(0);
        } catch {
          failures.push(`${place.what}: its text holds no table and no pre`);
          return;
        }
        await nextFrames(page);
        const reading = await readWideBlocks(text);
        console.log(`stored text ${place.id}: ${JSON.stringify(reading)}`);
        failures.push(...wideBlockFailures(place.what, reading, PHONE.width));
      });
    }
    expect(
      failures,
      `${failures.length} lines: a stored text widens a view of the new page at ${PHONE.width} px`
    ).toEqual([]);
  });
});

/** The block id of the typed block each document of tasks here ends with - `addressSeed`'s, and
 *  decision 449's row's - and how many lines of the document stand before it. */
const TASKS_BLOCK = "t-far";
const TASKS_BEFORE_THE_BLOCK = 60;

/** The records INV-1's addresses are written with (`AddressSeed`): the whole issue's, and an
 *  agents' comment, a twin comment, a comment of another issue, an approval request, a document
 *  of tasks, a message of the Legion daemon, a handoff and a run of the issue's steps, which the
 *  whole issue records none of, written here beside it. */
async function addressSeed(seeded: WholeIssueSeed): Promise<AddressSeed> {
  const issue = await getIssue(seeded.key);
  const artifacts = issue.artifacts ?? [];
  const slugOf = (id: string): string => {
    const artifact = artifacts.find((one) => one.id === id);
    if (artifact === undefined) throw new Error(`${seeded.key} holds no document ${id}`);
    return artifact.slug;
  };
  const notes = artifacts.find((artifact) => artifact.slug === seeded.documents.cited);
  if (notes === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
  const notesWords = "The measurements behind the first requirement.";
  const [{ markdown }, blocks] = await Promise.all([
    getArtifactText(notes.id),
    getArtifactBlocks(notes.id),
  ]);
  const paragraph = blocks.find((block) =>
    markdown.slice(block.from, block.to).includes(notesWords)
  );
  if (paragraph === undefined) throw new Error(`${notes.slug} holds no paragraph of its words`);
  const specSlug = slugOf(seeded.specArtifactId);
  const planSlug = slugOf(seeded.planArtifactId);
  const agentsOnly = await createComment(
    seeded.key,
    { body: "Planner to reviewer, outside every thread a person wrote in." },
    asPlanner
  );
  const [thread = ""] = seeded.comments.threads;
  const twin = await twinComment(thread, "The second comment the prefix names.");
  const otherWords = "A comment its own issue holds.";
  const other = await createComment(seeded.parentKey, { body: otherWords });
  const approval = withOpenedAsk(await requestApproval(seeded.specArtifactId, {}, asPlanner));
  // A document of tasks that is no plan of the issue (decision 449): ordinary, so the outline
  // draws no node of it, with its one typed block after so many lines that the block is off
  // screen until a link to it scrolls there.
  const taskWords = "Draw the last step of the tasks.";
  const tasks = await createIssueArtifact(seeded.key, {
    content: `${[
      "# Tasks",
      ...Array.from(
        { length: TASKS_BEFORE_THE_BLOCK },
        (_, index) => `Step ${index + 1} of the tasks, in a line of its own.`
      ),
      `:::plan_task{#${TASKS_BLOCK}}\n${taskWords}\n:::`,
    ].join("\n\n")}\n`,
    name: "plan-one-plan.md",
  });
  // A message the Legion daemon of the issue's project wrote with no target, and a handoff.
  const daemonWords = "The daemon handed the build to its next step.";
  const daemon = await createMessage(
    seeded.key,
    { body: daemonWords },
    daemonOf(seeded.key.slice(0, seeded.key.indexOf("-")))
  );
  const handoff = await createHandoff(
    seeded.key,
    "plan",
    { phase: "plan", schemaVersion: 1 },
    plannerActor
  );
  // The run `/steps` and `t e` open Details at: the issue's steps are the runs in its history.
  const newestRun = await putNewestRun(seeded.key);
  return {
    agentsOnly: agentsOnly.id,
    approval: { artifactId: seeded.specArtifactId, askId: approval.ask.id },
    comment: {
      id: seeded.comments.anchored,
      short: seeded.comments.anchored.slice(0, SHORT_ID),
      words: "This requirement is the one the tree reads first.",
    },
    daemon: { id: daemon.id, words: daemonWords },
    goneAsk: "00000000-0000-4000-8000-000000000000",
    handoff: handoff.id,
    key: seeded.key,
    message: { id: seeded.messages.root, words: "The tree is folded to the frontier." },
    newestRun,
    notes: { paragraph: paragraph.id, slug: notes.slug, words: notesWords },
    openQuestion: {
      askId: seeded.openQuestion.askId,
      node: blockNodeId(specSlug, OPEN_QUESTION_BLOCK_ID),
      short: seeded.openQuestion.askId.slice(0, SHORT_ID),
      words: "At which width does the identity block condense?",
    },
    otherIssue: { comment: other.id, key: seeded.parentKey, words: otherWords },
    planTask: {
      block: planTaskBlockId(9),
      node: blockNodeId(planSlug, planTaskBlockId(9)),
    },
    spec: { slug: specSlug, words: requirementText(2) },
    tasks: { block: TASKS_BLOCK, slug: tasks.artifact.slug, words: taskWords },
    twins: { ids: [thread, twin], prefix: thread.slice(0, SHORT_ID) },
  };
}

/** Reads that the page at `address`, its form `form` (the address after the issue's own), opens
 *  `content` (INV-1's `AddressContent`), failing with the form and what it does not open. */
async function expectAddressOpens(
  page: Page,
  address: string,
  form: string,
  content: AddressContent
): Promise<void> {
  const editors = page.getByRole("region", { name: "Document editor" });
  switch (content.kind) {
    case "view": {
      await expectIssuePageDrawn(page);
      await expect
        .poll(() => activePreset(page), {
          message: `${form} does not open ${PRESET_NAMES[content.preset]}`,
        })
        .toBe(PRESET_NAMES[content.preset]);
      await expect(editors, `${form} opens a document in place of the outline`).toHaveCount(0);
      if (content.preset === "conversation") {
        await expect(historyPanel(page), `${form} opens the history`).toHaveCount(0);
      }
      return;
    }
    case "documents": {
      await expect(documentsList(page), `${form} does not open Documents`).toBeVisible();
      await expect
        .poll(() => activePreset(page), { message: `${form} does not open Documents` })
        .toBe(PRESET_NAMES.documents);
      await expect(tree(page), `${form} draws the outline beside Documents' list`).toHaveCount(0);
      return;
    }
    case "document": {
      await expect(openedEditor(page), `${form} opens no document's editor`).toBeVisible();
      await expect(openedArtifact(page), `${form} does not open that document`).toContainText(
        content.words
      );
      await expect(tree(page), `${form} draws the outline beside the document`).toHaveCount(0);
      await expect(
        documentsList(page),
        `${form} draws Documents' list beside the document`
      ).toHaveCount(0);
      return;
    }
    case "document-block": {
      await expect(openedEditor(page), `${form} opens no document's editor`).toBeVisible();
      await expect(
        openedEditor(page).locator(`[data-block-id="${content.block}"]`),
        `${form} does not open its document at the block`
      ).toBeInViewport();
      await expect(openedEditor(page)).toContainText(content.words);
      await expect(
        documentsList(page),
        `${form} draws Documents' list in place of the document`
      ).toHaveCount(0);
      return;
    }
    case "document-item": {
      await expect(openedEditor(page), `${form} opens no document's editor`).toBeVisible();
      await expect(page, `${form} leaves its address`).toHaveURL(address);
      await expect(
        page.locator(`[data-margin-item="${content.id}"]`),
        `${form} does not mark its item beside the document`
      ).toHaveAttribute("aria-current", "true");
      return;
    }
    case "version": {
      await expectIssuePageDrawn(page);
      await openVersionControl(page);
      // The picker's trigger shows the row of the version it holds, "Version 2 · 5 Nov", and
      // "Current version" where none is pinned.
      await expect(versionPicker(page), `${form} does not open that version`).toHaveText(
        new RegExp(`^${CONTROL_LABELS.version} ${content.version}(?: |$)`, "u")
      );
      return;
    }
    case "words": {
      await expectIssuePageDrawn(page);
      await openFilterBox(page);
      await expect(filterBox(page), `${form} does not fill the filter by words`).toHaveValue(
        content.words
      );
      return;
    }
    case "node": {
      await expectIssuePageDrawn(page);
      await expect
        .poll(() => focusedNodeId(page), { message: `${form} focuses no node for it` })
        .toBe(content.node);
      await expect
        .poll(() => onScreen(nodeRow(page, content.node).first()), {
          message: `${form} leaves its node off screen`,
        })
        .toBe(true);
      if (content.words !== undefined) {
        await expect(
          nodeRow(page, content.node).first(),
          `${form} does not draw its node's text`
        ).toContainText(content.words);
      }
      await expect(editors, `${form} opens a document in place of the outline`).toHaveCount(0);
      return;
    }
    case "children": {
      await expectIssuePageDrawn(page);
      await expect(childRows(page).first(), `${form} draws no row a child`).toBeVisible();
      const first = await childRows(page).first().getAttribute("data-node-id");
      await expect
        .poll(() => focusedNodeId(page), {
          message: `${form} does not focus the group's first row`,
        })
        .toBe(first);
      expect(
        await onScreen(childRows(page).first()),
        `${form} leaves the group's first row off screen`
      ).toBe(true);
      return;
    }
    case "details": {
      await expectIssuePageDrawn(page);
      await expect(marginShell(page), `${form} does not open Details`).toBeVisible();
      if (content.part === "history") {
        await expect(
          historyPanel(page),
          `${form} does not open Details at its history`
        ).toBeVisible();
      } else if (content.part === "collaborators") {
        await expect(
          marginShell(page)
            .locator('[data-details-row="collaborators"]')
            .getByRole("button", { exact: true, name: PROPERTY_LABELS.collaborators }),
          `${form} does not open Details at the collaborators`
        ).toBeFocused();
      } else {
        // The steps are the runs in the history (`history-runs.ts`): Details opens at the newest,
        // its head wholly in Details' view, with the focus on it.
        const newestHead = stepRun(page, content.run).locator('[data-step-field="task"]');
        await expect(newestHead, `${form} does not draw the newest run`).toHaveCount(1);
        await expect
          .poll(() => whollyInHistoryView(newestHead), {
            message: `${form} does not open Details at its steps`,
          })
          .toBe(true);
        await expect
          .poll(() => focusInside(stepRun(page, content.run)), {
            message: `${form} does not put the focus on the steps`,
          })
          .toBe(true);
      }
      return;
    }
    case "history-turn": {
      await expect(
        historyItem(page, content.id),
        `${form} marks no turn of the history`
      ).toHaveAttribute("aria-current", "true");
      await expect(historyItem(page, content.id)).toContainText(content.words);
      expect(await nodeRow(page, content.id).count(), `${form} draws the turn as a row`).toBe(0);
      return;
    }
    case "approval": {
      await expect(
        identityBlock(page).locator(`[data-approval-artifact="${content.artifact}"]`),
        `${form} does not focus the approval the header draws`
      ).toBeFocused();
      await expect(page, `${form} leaves its address`).toHaveURL(address);
      return;
    }
    case "matches": {
      await expect(
        page.getByRole("heading", { name: "Several items match that link" }),
        `${form} lists no items`
      ).toBeVisible();
      for (const id of content.ids) {
        await expect(
          page.locator(`a[href$="/comments/${id}"]`),
          `${form} does not list ${id}`
        ).toHaveCount(1);
      }
      await expect(page, `${form} leaves its address`).toHaveURL(address);
      return;
    }
    case "not-found": {
      await expect(
        page.getByRole("heading", { exact: true, name: content.heading }),
        `${form} does not say "${content.heading}"`
      ).toBeVisible();
      return;
    }
    case "retry": {
      await expect(
        page.getByRole("button", { name: CONTROL_LABELS.retry }),
        `${form} offers no Retry for its failed lookup`
      ).toBeVisible();
      return;
    }
    case "control": {
      await expect(issuePage(page), `${form} draws no page`).toHaveCount(1);
      await expect
        .poll(() => activePreset(page), { message: `${form} does not open ${content.name}` })
        .toBe(content.name);
      return;
    }
    case "handoff": {
      await expectIssuePageDrawn(page);
      await expect(page, `${form} leaves its address`).toHaveURL(address);
      await expect(
        page.getByRole("heading", { name: /not found/iu }),
        `${form} refuses the handoff`
      ).toHaveCount(0);
      await expect(marginShell(page), `${form} does not open Details`).toBeVisible();
      await expect(
        historyPanel(page).locator(`[data-history-entry="handoff:${content.id}"]`),
        `${form} does not open Details at the entry that holds the handoff`
      ).toHaveAttribute("aria-current", "true");
      return;
    }
    case "replaced": {
      await expect(page, `${form} is not replaced by ${content.to}`).toHaveURL(content.to);
      await expectAddressOpens(page, content.to, form, content.lands);
      return;
    }
  }
}

// c-urls; c-addresses (1): INV-1, every address of today's page and each that root R20 adds, and
// what it opens, at the project's width: 1440 px on chromium and 390 px on iphone. The addresses
// of the views other parts build are read only where the page draws that part
// (`PART_ADDRESSES`); the rest are named as not read.
test("every address of the old page still resolves and each new one opens its view @phone", async ({
  browser,
}) => {
  // About forty cold loads of the issue page, each one a navigation and its reads: the source's
  // eighteen took 28 s. Its slowest run under four workers on 4 CPUs was 222 s, on iphone, in
  // builds Job `e2e-rows-z9bpp`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(450_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const seed = await addressSeed(seeded);
    const desktopProject = test.info().project.name !== "iphone";
    await page.setViewportSize(viewportAt(desktopProject ? DESKTOP.width : IPHONE_13.width));
    // Every address is read before the row fails, so one run names each one that does not
    // resolve, with the first line of what it does not open.
    const unresolved: string[] = [];
    const resolves = async (form: string, read: () => Promise<void>) => {
      try {
        await read();
      } catch (error) {
        unresolved.push(error instanceof Error ? (error.message.split("\n")[0] ?? form) : form);
      }
    };
    for (const one of [...Object.values(OLD_PAGE_ADDRESSES).flat(), ...PART_ADDRESSES]) {
      const address = one.address(seed);
      const form = address.slice(`/issues/${seed.key}`.length) || `/issues/${seed.key}`;
      if (one.builtBy !== undefined && !drawsPart(one.builtBy)) {
        // The page draws no part that builds this view: the address is named as not read.
        test.info().annotations.push({ description: `${form} (${one.builtBy})`, type: "not-read" });
        continue;
      }
      const unreadable = one.unreadable?.(seed);
      const failing = (url: URL) => unreadable?.(url) === true;
      if (unreadable !== undefined) {
        await page.route(failing, (route) =>
          route.fulfill({ json: { code: "SERVER_ERROR", error: "unreadable" }, status: 500 })
        );
      }
      await resolves(form, async () => {
        await gotoIssue(page, address);
        await expectAddressOpens(page, address, form, one.opens(seed));
      });
      if (unreadable !== undefined) await page.unroute(failing);
    }

    // `t e`, the Steps tab's chord, opens Details at its steps as `/steps` does (answer A).
    await resolves("t e", async () => {
      await gotoIssue(page, `/issues/${seed.key}/conversation`);
      await expectOpeningLanded(page);
      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press("e");
      await expect(page, "t e does not open the steps' address").toHaveURL(
        `/issues/${seed.key}/steps`
      );
      await expectAddressOpens(page, `/issues/${seed.key}/steps`, "t e", {
        kind: "details",
        part: "steps",
        run: seed.newestRun,
      });
    });
    expect(unresolved, `these addresses do not resolve:\n${unresolved.join("\n")}`).toEqual([]);
  });
});

/** The slug of `key`'s primary document, which the server named when it made it. */
async function primarySlug(key: string): Promise<string> {
  const primary = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  expect(primary, `${key} carries no primary document`).toBeDefined();
  return primary?.slug ?? "";
}

/** The load the budget is read against actually happened, and the page drew what its reads
 *  carry. A ceiling is only a budget while the page loaded: a page whose reads all failed sends
 *  few requests and would pass the ceiling for the opposite of the reason this check exists,
 *  which is a page that reads too much. `expectIssuePageDrawn` does not answer that question —
 *  the tree element is drawn before its rows are — so every requirement the seed wrote has a
 *  row of its own here, by the slug of its primary document (`primarySlug`), and the caller
 *  reads the load's settle after them. */
async function expectTheSeedIsDrawn(page: Page, seeded: BaselineSeed, slug: string): Promise<void> {
  // No row for the issue itself: the outline draws none (ruling 5, part N's c-addresses (4)).
  for (const requirement of seeded.requirements) {
    await expect(
      nodeRow(page, blockNodeId(slug, requirement)).first(),
      `the tree draws no row for ${requirement}, so the page did not load what the count is of`
    ).toBeVisible();
  }
}

/** A document of an issue, by its id and its name. */
interface SeededDocument {
  readonly id: string;
  readonly name: string;
}

/** How many typed blocks the row's document that no view reads holds (part N's R8). */
const LONG_DOCUMENT_BLOCKS = 500;

/** Writes `key` a document of `LONG_DOCUMENT_BLOCKS` requirements that is none of the spec, the
 *  Verification, the plan and the decisions documents, whose blocks no load may read until the
 *  reader opens it from Documents (part N's R8). A typed block is what the tree draws a node of,
 *  so a page that built its tree out of every document's blocks would read these on every first
 *  load. */
async function seedLongDocument(key: string): Promise<SeededDocument> {
  const blocks = Array.from(
    { length: LONG_DOCUMENT_BLOCKS },
    (_, index) =>
      `:::requirement{#r-inventory-${index + 1}}\nEntry ${index + 1} of the inventory.\n:::`
  );
  const { artifact } = await createIssueArtifact(key, {
    content: `# Inventory\n\n${blocks.join("\n\n")}\n`,
    name: "inventory.md",
  });
  const issue = await getIssue(key);
  expect(
    [
      issue.primary_artifact_id,
      issue.plan_artifact_id,
      issue.verification_artifact_id,
      issue.decisions_artifact_id,
    ],
    `${artifact.name} is a document a view reads, so its blocks prove nothing of R8`
  ).not.toContain(artifact.id);
  expect(
    (await getArtifactBlocks(artifact.id)).filter((block) => block.type === "requirement"),
    `${artifact.name} does not hold ${LONG_DOCUMENT_BLOCKS} typed blocks`
  ).toHaveLength(LONG_DOCUMENT_BLOCKS);
  // The planner's statistics for what the seed wrote, as the scale seed takes them
  // (`analyzeWhatTheSeedWrote`, `scale-seed.ts`): a stack's tables are never analysed, and with no
  // statistics the issue read's count of references to asks can read every block tuple.
  await sql("ANALYZE");
  return { id: artifact.id, name: artifact.name };
}

/** `seed`'s issue, with the document of 500 typed blocks beside its own (`seedLongDocument`). */
function withLongDocument(
  seed: () => Promise<BaselineSeed>
): () => Promise<BaselineSeed & { readonly long: SeededDocument }> {
  return async () => {
    const seeded = await seed();
    return { ...seeded, long: await seedLongDocument(seeded.key) };
  };
}

/** Each read of `document`'s blocks (`GET /api/v1/artifacts/{id}/blocks`) that `traffic` holds. */
function blocksReadsOf(traffic: ApiRequests, document: SeededDocument): string[] {
  const blocks = `/api/v1/artifacts/${document.id}/blocks`;
  return traffic.requests
    .filter((request) => request.path.split("?")[0] === blocks)
    .map((request) => `${request.method} ${request.path}`);
}

// c-requests.
test("the first load stays inside its request budget", async ({ browser }) => {
  // Its slowest run under four workers on 4 CPUs was 60 s, on chromium, in builds Job
  // `e2e-rows-tphw7`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(120_000);
  let baseline: { byRoute: string; total: number } | null = null;

  await phase(browser, withLongDocument(seedRequestBaseline), async (page, seeded) => {
    const slug = await primarySlug(seeded.key);
    const traffic = watchApiRequests(page);
    traffic.reset();
    // Conversation's own address, whose load reads the tree: the bare address draws Dashboard,
    // whose own cold load is read below.
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectTheSeedIsDrawn(page, seeded, slug);
    await expectLoadSettled(traffic);
    const byRoute = JSON.stringify(traffic.byRoute());

    // No reference read for each pointer: the Spec tab sent 3 of them today and the Plan tab 14.
    const perPointer = traffic.requests.filter(
      (request) => request.route === "/api/v1/references"
    ).length;
    expect(
      perPointer,
      `the page read /api/v1/references ${perPointer} times, one for each pointer: ${byRoute}`
    ).toBe(0);

    // No read of any document's text before a document is opened (R21). `GET
    // /artifacts/{id}/text` is that read and the only one: `GET /artifacts/{id}/blocks` answers
    // `ArtifactBlock`s, which carry a block's id, type, byte offsets, token, reference counts,
    // attributes and a table's cells and no prose at all (`packages/contracts/src/
    // dispatch-api.ts`, `ArtifactBlock`), so it is not a text read and naming it here would ban
    // the one listing the tree is built from. The head draws its sentences out of the summary
    // node's own text, which the tree already carries (`IssueThreeThings.tsx`), and the version
    // control beside the filters reads the versions the issue's own read carries
    // (`VersionControl.tsx`), so nothing on this address reads the spec's text either.
    const textReads = () =>
      traffic.requests
        .filter((request) => /\/text(\?|$)/.test(request.path))
        .map((request) => request.path);
    expect(textReads(), "the first load read the stored text of a document").toEqual([]);

    // The tree is built from the blocks of the spec, the Verification, the plan and the
    // decisions documents alone (`treeDocumentIds`), so the 500 blocks of a document none of
    // them is are read once the reader opens it, and on no load before.
    expect(
      blocksReadsOf(traffic, seeded.long),
      `the first load of /conversation read the blocks of ${seeded.long.name}, a document of ${LONG_DOCUMENT_BLOCKS} typed blocks, before it was opened from Documents`
    ).toEqual([]);

    // The ceiling and a floor together, because a ceiling alone passes a page that read
    // nothing: the baseline's own load is 37 reads, so a count in single figures is a page
    // that failed rather than a page that improved, and it has to be looked at either way.
    expect(
      traffic.total(),
      `the first load sent ${traffic.total()} requests under /api/: ${byRoute}`
    ).toBeLessThanOrEqual(40);
    expect(
      traffic.total(),
      `the first load sent only ${traffic.total()} requests under /api/, too few to be a load of this issue: ${byRoute}`
    ).toBeGreaterThanOrEqual(20);
    baseline = { byRoute, total: traffic.total() };

    // The Spec view's own cold load, within the same ceiling.
    traffic.reset();
    await gotoIssue(page, presetPath(seeded.key, "spec"));
    await expectIssuePageDrawn(page);
    await expectTheSeedIsDrawn(page, seeded, slug);
    await expectLoadSettled(traffic);
    const specByRoute = JSON.stringify(traffic.byRoute());
    expect(
      blocksReadsOf(traffic, seeded.long),
      `the first load of /spec read the blocks of ${seeded.long.name}, a document of ${LONG_DOCUMENT_BLOCKS} typed blocks, before it was opened from Documents`
    ).toEqual([]);
    expect(
      traffic.total(),
      `the first load of /spec sent ${traffic.total()} requests under /api/: ${specByRoute}`
    ).toBeLessThanOrEqual(40);

    // The bare address's own cold load, which draws Dashboard, within the same ceiling, and no
    // read of the long document's blocks there either.
    traffic.reset();
    await gotoIssue(page, `/issues/${seeded.key}`);
    await expectDashboardDrawn(page, "the bare address");
    await expectLoadSettled(traffic);
    const bareByRoute = JSON.stringify(traffic.byRoute());
    expect(
      blocksReadsOf(traffic, seeded.long),
      `the first load of the bare address read the blocks of ${seeded.long.name}, a document of ${LONG_DOCUMENT_BLOCKS} typed blocks, before it was opened from Documents`
    ).toEqual([]);
    expect(
      traffic.total(),
      `the first load of the bare address sent ${traffic.total()} requests under /api/: ${bareByRoute}`
    ).toBeLessThanOrEqual(40);

    // Opening the document from Documents reads its text and its blocks.
    await pickPreset(page, PRESET_NAMES.documents);
    await documentsList(page).getByRole("link", { exact: true, name: seeded.long.name }).click();
    await expect(openedEditor(page)).toBeVisible();
    await expect
      .poll(textReads, { message: `opening ${seeded.long.name} read no text of it` })
      .toContainEqual(expect.stringContaining(seeded.long.id));
    await expect
      .poll(() => blocksReadsOf(traffic, seeded.long).length, {
        message: `opening ${seeded.long.name} from Documents read none of its blocks`,
      })
      .toBeGreaterThan(0);
  });

  // No request for each node: twice the nodes, the same count. The issue carries the same
  // document of 500 typed blocks, so the nodes are all that differs.
  await phase(browser, withLongDocument(seedTwiceTheNodes), async (page, seeded) => {
    const slug = await primarySlug(seeded.key);
    const traffic = watchApiRequests(page);
    traffic.reset();
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectTheSeedIsDrawn(page, seeded, slug);
    await expectLoadSettled(traffic);
    const byRoute = JSON.stringify(traffic.byRoute());
    expect(
      traffic.total(),
      `twice the nodes cost ${traffic.total()} requests where the baseline cost ${baseline?.total}: ${byRoute} against ${baseline?.byRoute}`
    ).toBe(baseline?.total);
  });
});

// The not-found page (`deep-links.e2e.ts:1170` on main reads "Ask not found"): the page's word for
// an ask is "question" (R34), and the article follows the noun.
test("an address naming a question the issue does not hold says so in the page's own words", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page, seeded) => {
    await page.goto(`/issues/${seeded.key}/asks/00000000-0000-4000-8000-000000000000`);
    await expect(
      page.getByRole("heading", { exact: true, name: "Question not found" }),
      "the page does not say the question was not found"
    ).toBeVisible();
    const said = (await page.locator("main").innerText()).replace(/\s+/g, " ");
    expect(said, "the page says 'an question'").not.toMatch(/\ban question\b/iu);
    expect(said, "the page calls the question an ask").not.toMatch(/\bask\b/iu);
  });
});

// Decision 413 (R6, c-addresses (6)): an address moves the focus once, onto where it lands. Each
// of the three rows keeps a log of every element the focus moves to from the first moment the
// document exists (`logFocusMoves`, an init script) and fails on any move before the last,
// naming the element that took the focus first. A view's tab stop and the outline's opening on
// its first row take the focus before a read the address waits for has answered, which is what
// the rows catch. Each load holds one such read back until the view has drawn its rows
// (`holdTheMessagesRead`), so the rows are on the page while the landing is undecided on every
// load, and not only on a load whose reads happened to answer in that order.

/** A row any of the three views draws: a statement of the Spec view, a check of the
 *  Verification view, a task of the Plan view. */
const VIEW_ROW = ["spec", "verification", "plan"]
  .map((view) => `[data-${view}-body] [data-node-row]`)
  .join(", ");

/** How long the held read waits for the view to draw a row before it is let go, so a view that
 *  draws none fails the row's own check of the hold (`expectAddressLandsOnce`) and not its
 *  deadline. */
const HOLD_LIMIT = 10_000;

/** The hold of one read on each load of an address (`holdTheMessagesRead`). */
interface LandingHold {
  /** Holds the next read, the one of the load about to start. */
  readonly arm: () => void;
  /** Whether the view drew a row while the last read held was out; undefined while no read
   *  was held since `arm`. */
  readonly drewWhileHeld: () => boolean | undefined;
}

/**
 * Holds the issue's messages read of each load (`arm`) until the view the address opens has
 * drawn a row. The messages are one of the reads the landing waits on - `useOutlineReads`'
 * `readsSettled`, which a view waits for before it tells the stage whether it draws the node the
 * address names, and which `SpecFilterBody` waits for before it makes the named row its tab
 * stop - and none of the reads a view draws its rows from. Unheld, a view most often draws its
 * rows in the commit that decides the landing, with the named row already its tab stop, so a
 * take of the view's first row before the landing is decided finds nothing to take. Held, every
 * load draws the view's rows, its tab stop on its first row, while the landing is undecided.
 */
async function holdTheMessagesRead(page: Page, key: string): Promise<LandingHold> {
  let armed = false;
  let drew: boolean | undefined;
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${key}/messages`,
    async (route) => {
      if (!armed) return route.continue();
      armed = false;
      drew = await page
        .locator(VIEW_ROW)
        .first()
        .waitFor({ state: "attached", timeout: HOLD_LIMIT })
        .then(
          () => true,
          () => false
        );
      return route.continue();
    }
  );
  return {
    arm: () => {
      armed = true;
      drew = undefined;
    },
    drewWhileHeld: () => drew,
  };
}

/** Opens `path`, its messages read held until the view draws its rows (`hold`), and fails unless
 *  the focus moves once, onto `lands`, and unless the view drew its rows while the read was held. */
async function expectAddressLandsOnce(
  page: Page,
  traffic: ApiRequests,
  hold: LandingHold,
  path: string,
  lands: Locator,
  what: string
): Promise<void> {
  hold.arm();
  await gotoIssue(page, path);
  await expectFocusLandedOnce(page, traffic, lands, what);
  expect(
    hold.drewWhileHeld(),
    `${what}: the view drew no row while the issue's messages read was held, so the load never stood undecided with the view's rows drawn`
  ).toBe(true);
}

test("an address lands the focus once on a node the view draws", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;
    await logFocusMoves(page);
    const hold = await holdTheMessagesRead(page, seeded.key);
    const traffic = watchApiRequests(page);
    // The second statement and the second check: the views' tab stops start on the first.
    const requirement = requirementBlockId(2);
    const check = checkBlockId(2);
    await expectAddressLandsOnce(
      page,
      traffic,
      hold,
      `${presetPath(seeded.key, "spec")}#b-${requirement}`,
      page.locator(`[data-spec-body] ${rowSelector(blockNodeId(specSlug, requirement))}`),
      `the address of ${requirement} under ${PRESET_NAMES.spec}`
    );
    await expectAddressLandsOnce(
      page,
      traffic,
      hold,
      `${presetPath(seeded.key, "verification")}#b-${check}`,
      page.locator(`[data-verification-body] ${rowSelector(blockNodeId(verificationSlug, check))}`),
      `the address of ${check} under ${PRESET_NAMES.verification}`
    );
  });
});

test("an address lands the focus once on a node beside the view", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    await logFocusMoves(page);
    const hold = await holdTheMessagesRead(page, seeded.key);
    const traffic = watchApiRequests(page);
    // A plan task is no row of the Verification view, and a comment none of the Plan view: each
    // tells the stage so, which draws the outline in its place. The Spec view draws every node
    // an address names, so none stands beside it.
    const task = blockNodeId(planSlug, planTaskBlockId(1));
    await expectAddressLandsOnce(
      page,
      traffic,
      hold,
      `${presetPath(seeded.key, "verification")}#b-${planTaskBlockId(1)}`,
      page.locator(`[data-issue-body] ${rowSelector(task)}`),
      `the address of ${planTaskBlockId(1)} under ${PRESET_NAMES.verification}`
    );
    const [thread = ""] = seeded.comments.threads;
    await expectAddressLandsOnce(
      page,
      traffic,
      hold,
      `${presetPath(seeded.key, "plan")}?comment=${thread}`,
      page.locator(`[data-issue-body] ${rowSelector(thread)}`),
      `the address of a comment under ${PRESET_NAMES.plan}`
    );
  });
});

test("an address lands the focus once on a gone node", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await logFocusMoves(page);
    const hold = await holdTheMessagesRead(page, seeded.key);
    const traffic = watchApiRequests(page);
    // The page's line that the comment is not found takes the focus, once its own read answers.
    for (const preset of ["spec", "verification"] as const) {
      await expectAddressLandsOnce(
        page,
        traffic,
        hold,
        `${presetPath(seeded.key, preset)}?comment=${GONE_COMMENT}`,
        issuePage(page).getByRole("heading", {
          exact: true,
          name: FALLBACK_LINES.comment(seeded.key).heading,
        }),
        `the address of a gone comment under ${PRESET_NAMES[preset]}`
      );
    }
  });
});

// R14 (INV-4, `VIEWS_FOCUS`): under every view the row that holds the focus is part F's focused
// node, as the outline's row is, so Escape or `t c` turns the view off and leaves that node
// focused in the outline, wherever `j` and `k` moved the focus in the view.
// SLOW(>=2s): eight loads of the issue at 1440 px, one for each of the four views and each of the
// two ways it is left, with three moves of the focus in each.
test("Escape and t c turn a view off and leave the node the reader was on focused in the outline", async ({
  browser,
}) => {
  // Its slowest run under four workers on 4 CPUs was 52.2 s, on chromium, in builds Job
  // `e2e-rows-z9bpp`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(110_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    for (const preset of VIEWS_FOCUS) {
      for (const leave of ["Escape", "t c"] as const) {
        const view = `the ${PRESET_NAMES[preset]} view, left by ${leave}`;
        await gotoIssue(page, presetPath(seeded.key, preset));
        await expectActiveControl(page, preset);
        await expect
          .poll(() => nodeRows(page).count(), { message: `${view} draws too few rows` })
          .toBeGreaterThan(3);
        await page.locator('[data-node-row][tabindex="0"]').first().focus();
        let at = await focusedNodeId(page);
        for (const key of ["j", "j", "k"]) {
          const from = at;
          await page.keyboard.press(key);
          await expect
            .poll(
              async () => {
                at = await focusedNodeId(page);
                return at !== null && at !== from;
              },
              { message: `${view}: ${key} did not move the focus to another row` }
            )
            .toBe(true);
        }
        if (leave === "Escape") {
          await page.keyboard.press("Escape");
        } else {
          await page.keyboard.press("t");
          await page.keyboard.press("c");
        }
        await expect(
          page.locator(`[data-issue-body] ${rowSelector(at ?? "")}`).first(),
          `${leave} from ${view} leaves no row of ${at} focused in the outline`
        ).toBeFocused();
      }
    }
  });
});

// ---- from 750e2716:packages/dispatch/e2e/live.e2e.ts

/** A person writing on the issue, whose message is a node of the outline (the root spec's R1): an
 *  agent's message no person took part in is the history's, in Details (R15). */
const carol = { login: "carol" };

test("live: a fresh page load opens the socket at the current head and stays within a bounded request budget", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Budget target" });
  for (let index = 0; index < 5; index += 1) {
    await createMessage(issue.key, { body: `Backlog message ${index}` }, carol);
  }

  const alice = await asReader(browser, "alice");
  try {
    const page = await alice.newPage();
    const apiRequestPaths: string[] = [];
    // What says the load is over: nothing in flight for the recorded baseline's window
    // (`expectLoadSettled`), counting every request the page makes and not only these.
    const settling = watchApiRequests(page);
    page.on("request", (request) => {
      // Called for every request of a cold load this row measures, so the cheap string test comes
      // first: a path under /api/v1/ or /auth/ always shows in the raw URL.
      const raw = request.url();
      if (!(raw.includes("/api/v1/") || raw.includes("/auth/"))) return;
      const url = new URL(raw);
      if (url.pathname.startsWith("/api/v1/") || url.pathname.startsWith("/auth/")) {
        apiRequestPaths.push(url.pathname + url.search);
      }
    });

    const socketOpened = page.waitForEvent(
      "websocket",
      (socket) => new URL(socket.url()).pathname === "/ws/live"
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(tree(page).getByText("Backlog message 4")).toBeVisible();
    await socketOpened;

    // The socket is outside the HTTP request budget, and the sign-in check carries its event head.
    expect(apiRequestPaths.filter((path) => path.split("?")[0] === "/api/v1/events")).toEqual([]);

    // Exactly these addresses on a fresh load, and nothing else. A set rather than a count, and
    // waited for rather than read at an instant: the page issues the last requests of its first
    // load within a few milliseconds of painting the message this row waits for, so a count
    // taken the moment that message appears can be one request short. The wait ends on the set
    // itself, so a panel that starts eagerly fetching before its own address is ever opened still
    // trips this immediately instead of only breaking some looser upper bound, and a failure names
    // the address that is missing or extra instead of leaving a reader to work out which of a
    // count of N dropped.
    // The page pages no event log at all on this address: the history is Details', and it is
    // drawn only once Details opens at it (the root spec's R15).
    //
    // It is the set of addresses, not the list of requests: the page reads an address it has
    // already read when a query of the shell's invalidates, which is that query's business and
    // not this budget's. What this holds is that no surface reads an address the page has no
    // reason to read on a first load.
    //
    // The last reads of the set are the one tree the page's body is, which every preset is a
    // query over and which therefore draws on every address (the root spec's R1, R3): the
    // issue's coverage, its decisions, its check results, its references and the blocks of each
    // of its documents - this issue carries one, whose nodes the tree draws - and the one batched
    // read of every `dispatch://` address the tree holds. That read is one request and not one
    // per read that lands: the tree grows as each of its reads answers, so the batch waits until
    // all of them have (`features/issue-page/useIssueTree.ts`). The tree's asks, comments and
    // messages are read under the keys the margin already owns, so they are shared rather than
    // asked twice and are the entries already here.
    //
    // It is the source's set (`750e2716`'s `e2e/live.e2e.ts`) less one address and with two
    // more, and no part on `main` adds one to this load. Part L's three are in it, as in the
    // source: the head read and the reader's state, which the read mark at the outline's end
    // writes, and the active-sessions read, which the box at the foot makes (`slots/foot.tsx`).
    // The one less, the repository mappings, `main`'s page no longer reads. The two more are the
    // reads of Dashboard's list of what waits on the reader, a part this branch holds, which the
    // header's count counts (R5). Each is named where it stood or stands.
    const firstLoad = [
      "/auth/whoami",
      // The project sidebar's Inbox query, which the margin's open-ask count shares rather than
      // fetching again.
      "/api/v1/inbox",
      // The Projects query. The sidebar's Pinned list and its Priorities badge
      // (`/api/v1/issues?pinned=true`, `/api/v1/priorities?summary=true`) are not read here: on
      // the issue page the navigation is the icon rail, which draws neither, and the full list
      // that does is read once the rail's foot control opens it (the root spec's R14).
      "/api/v1/projects",
      "/api/v1/me/state",
      // The issue's detail.
      `/api/v1/issues/${issue.key}`,
      // The active-sessions read of the box at the foot of the page, whose mention picker lists
      // the live agents (`conversation/MentionComposer.tsx`'s `useAgents`, part L's
      // `IssueComposer.tsx`).
      "/api/v1/agents",
      // The primary artifact's comments, which the margin and the tree share rather than fetching
      // again.
      `/api/v1/issues/${issue.key}/comments`,
      // The margin's own list of the issue's asks, which the tree shares. The panel's conversation
      // list asked the same route for each ask's thread (`?thread=1`) as a request of its own; the
      // outline draws an ask's replies from the comments above, and that list is gone (R14).
      `/api/v1/issues/${issue.key}/asks?state=all`,
      // The issue's open asks, one of the two reads of Dashboard's list of what waits on the
      // reader (`features/dashboard/useWaitingItems.ts`), whose items the header's count counts
      // on every view (`IssuePropertiesRow.tsx`, R5): its questions and approval requests.
      `/api/v1/issues/${issue.key}/asks?state=open`,
      // The issue's message threads, which the tree shares.
      `/api/v1/issues/${issue.key}/messages`,
      // The issue's head, which the read mark at the outline's end writes when the reader has
      // seen it (`IssueReadMark.tsx`, part L's R9).
      `/api/v1/issues/${issue.key}/events?limit=1&order=desc`,
      // The live-agent query.
      `/api/v1/issues/${issue.key}/subscribers`,
      // The header's read of the project's architecture sources: the `Components:` line offers
      // its picker only when the project has one. The component tree itself,
      // `/api/v1/projects/CORE/architecture`, is fetched only once the picker opens, never on
      // load, which is why it is absent from this set.
      "/api/v1/projects/CORE/architecture-sources",
      // No read of the repository mappings (`/api/v1/settings/repo-projects`): the page makes
      // none, and the header's `Repository:` item reads the project's default repository from
      // the Projects query above.
      // me/agents/state, whose unread replies the Agents badge counts on every page (the
      // sidebar's on desktop, the compact header's on phone).
      "/api/v1/me/agents/state",
      // The credential requests waiting on the viewer, which the Inbox count adds up on every
      // page.
      "/api/v1/credential-requests?approver=me",
      // `me/replies?kind=reply,agent&limit=1`, whose total is the other half of that one Inbox
      // number (the sidebar's on desktop, the compact header's on phone).
      "/api/v1/me/replies?kind=reply%2Cagent&limit=1",
      // The reader's unread threads of the issue, the other read of Dashboard's list behind the
      // header's count (R5).
      `/api/v1/me/replies?issue=${issue.key}&state=unread`,
      // No list of the issue's phase handoffs: the list drew them beside the messages, and they
      // are lines of the history now, read with its log.
      // The read mark's write of the reader's own state on this issue
      // (`PUT /api/v1/me/issues/<key>/state`), sent once the outline's end has been on screen for
      // a second, through the head read above (`IssueReadMark.tsx`'s `last_read_seq`): the
      // seed's five messages are carol's, so the issue is unread for alice, and its short outline
      // ends on her first screen.
      `/api/v1/me/issues/${issue.key}/state`,
      // The tree's own reads, and the blocks of the one document the issue carries, which are
      // the nodes the tree draws of it. The document's *text* is no read of a first load:
      // nothing on load parses stored markdown any more (the root spec's R20). The head's
      // three sentences were read out of the spec's own text at the summary block's span, and
      // R20 replaced both reads with the summary node the tree already carries
      // (`features/issue-page/IssueThreeThings.tsx`); the editor that reads a document's text is
      // mounted only where a document preset is open, which this address is not. The issue's
      // own reference closure (`references?own=1`) is no read either: it placed a document under
      // the block citing it, and a document is no row of the outline (R1, be70b3383a).
      `/api/v1/issues/${issue.key}/coverage`,
      `/api/v1/issues/${issue.key}/decisions`,
      `/api/v1/issues/${issue.key}/results`,
      `/api/v1/artifacts/${issue.primary_artifact_id}/blocks`,
      // The one batched read of every `dispatch://` address the tree holds. Its query is that
      // list, which is what the issue's own text holds rather than a fact about the budget, so
      // this set names the read and `seen` drops the query.
      "/api/v1/reference-targets",
    ].sort();
    // The list of references the batched read names is not a fact of the budget, so it is dropped
    // here.
    const seen = () =>
      [
        ...new Set(
          apiRequestPaths.map((path) =>
            path.replace(/^\/api\/v1\/reference-targets\?.*$/, "/api/v1/reference-targets")
          )
        ),
      ].sort();
    await expect.poll(seen).toEqual(firstLoad);

    // The batch is one request, which the set above cannot say: it holds the address once
    // however many times the page asked for it. The tree waits for all of its reads before it
    // asks (`features/issue-page/useIssueTree.ts`), so the count is the assertion that rule needs.
    // It is counted once the page has gone quiet, not at the moment the set above first matched:
    // that moment is the first batch's own, so a second batch sent after the reads answer would
    // land after it and never be counted.
    await expectLoadSettled(settling);
    // The set again, once quiet: an address first read after the set above matched is no less a
    // read of the first load.
    expect(seen(), "the first load read another address once its set had matched").toEqual(
      firstLoad
    );
    expect(
      apiRequestPaths.filter((path) => path.split("?")[0] === "/api/v1/reference-targets"),
      "the page read /api/v1/reference-targets more than once on a first load"
    ).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// R16 (decision 259): a Rebuild that succeeds draws the rebuilt document, takes the Rebuild offer
// away, and puts the focus on the opened document's heading, never on the page's body. The
// document's stored history cannot load for the page until its rebuild lands: its text read
// answers the unloadable refusal and its rebuild answers as a rebuilt one would, since the
// server refuses to rebuild a document that loads.
test("a Rebuild by keyboard keeps the focus in the opened document", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const issue = await getIssue(seeded.key);
    const notes = (issue.artifacts ?? []).find((one) => one.slug === seeded.documents.cited);
    if (notes === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
    const unloadable = {
      code: "DOCUMENT_UNLOADABLE",
      error:
        "the document's stored history cannot load. A rebuild from the latest saved version discards every edit made after that version. A person decides whether to rebuild the document",
    };
    const history = { loads: false };
    await page.route(`**/api/v1/artifacts/${notes.id}/text*`, (route) =>
      history.loads
        ? route.continue()
        : route.fulfill({
            body: JSON.stringify(unloadable),
            contentType: "application/json",
            status: 409,
          })
    );
    await page.route(`**/api/v1/artifacts/${notes.id}/rebuild`, (route) => {
      history.loads = true;
      return route.fulfill({
        body: JSON.stringify({
          head: 1,
          removed_checkpoints: 0,
          removed_snapshots: 0,
          source_version: 1,
        }),
        contentType: "application/json",
        status: 200,
      });
    });
    const rebuild = page.getByRole("button", { name: "Rebuild from the latest version" });
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      history.loads = false;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, presetPath(seeded.key, "documents"));
      await expect(
        documentLink(page, notes.name),
        `Documents' list draws no ${notes.name}`
      ).toBeVisible();
      await documentLink(page, notes.name).click();
      await expect(rebuild, `no Rebuild is offered ${where}`).toBeVisible();
      // The rebuild asks the reader to confirm, and the reader does.
      page.once("dialog", (dialog) => dialog.accept());
      await rebuild.focus();
      await page.keyboard.press("Enter");
      await expect(rebuild, `the Rebuild offer stays ${where}`).toHaveCount(0);
      await expect(openedEditor(page), `the rebuilt document is not drawn ${where}`).toContainText(
        "The measurements behind the first requirement."
      );
      await expect(
        openedArtifact(page).getByRole("heading", { exact: true, level: 2, name: notes.name }),
        `the focus is not on the opened document's heading ${where}`
      ).toBeFocused();
      await expect(
        page.locator("body"),
        `the focus is on the page's body ${where}`
      ).not.toBeFocused();
    }
  });
});

// The parts' decision 449 (c-reference-block): a reference to a block of a document the outline
// does not draw opens that document on the block.
// The issue holds `plan-one-plan.md`, a document of tasks uploaded as an ordinary document and not
// as the issue's plan, so the outline places none of its tasks (`tree-drafts.ts`'
// `servePlacements` places the tasks of the plan alone); its one task, far down its text, serves a
// requirement of the spec, which the outline draws. From the requirement's row, part M's "What
// references this row" lists the task, named by the first line of its words (part M's decision
// 560), and the task's row opens the address of its block: the document in the main column with
// its head, and the task's block on screen, at 1440 px and at 390 px. A block of a document the
// outline draws is part M's own check.
// At 1440 px the row follows the same reference from the Spec view, which draws the requirement
// the task serves, and leaves the document by Escape alone: Escape leaves the caret, shuts
// Details and closes the document, which returns to Documents' list (R1); Escape on the list then
// returns to the view the reader came from, the Spec view, since the list is not the first view
// of the load (R2).
// SLOW(>=2s): a load of the issue at each width, with Details and its list opened, and the
// document opened from the list; at 1440 px one more load, of the Spec view, and its Escapes.
test("a reference to a block of a document the outline does not draw opens that document on the block @phone", async ({
  browser,
}) => {
  // Three loads on chromium, each with Details and its list opened and a document opened from it,
  // and after the last up to four Escapes, each waited out for up to 2 s: near the 60 s default,
  // so the bound is twice that, for a slow leg.
  test.setTimeout(120_000);
  const taskWords = "Draw the task that a reference to it opens on.";
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        spec: ":::requirement{#r-served}\nA reference to a task opens on the task.\n:::\n",
        title: "A task of a document that is no plan",
      });
      const served = `dispatch://${issue.key}/spec#b-r-served`;
      const lines = [
        "# Tasks",
        ...Array.from(
          { length: TASKS_BEFORE_THE_BLOCK },
          (_, index) => `Step ${index + 1} of the tasks, in a line of its own.`
        ),
        `:::plan_task{#${TASKS_BLOCK} serves="${served}"}\n${taskWords}\n:::`,
      ];
      const tasks = await createIssueArtifact(issue.key, {
        content: `${lines.join("\n\n")}\n`,
        name: "plan-one-plan.md",
      });
      const spec = await getArtifact(issue.primary_artifact_id ?? "");
      return {
        address: `/issues/${issue.key}/artifacts/${tasks.artifact.slug}#b-${TASKS_BLOCK}`,
        key: issue.key,
        name: tasks.artifact.name,
        statement: blockNodeId(spec.slug, "r-served"),
        task: blockNodeId(tasks.artifact.slug, TASKS_BLOCK),
      };
    },
    async (page, seeded) => {
      const desktopProject = test.info().project.name !== "iphone";
      const opened = page.getByTestId("issue-column").getByTestId("opened-artifact");
      for (const size of desktopProject ? [DESKTOP, PHONE] : [PHONE]) {
        const where = `at ${size.width} px`;
        await page.setViewportSize({ height: size.height, width: size.width });
        const facts = await rowFacts(page, seeded.key, seeded.statement);
        await expect(
          nodeRow(page, seeded.task),
          `the outline draws a row of the task, so its document is one the outline draws ${where}`
        ).toHaveCount(0);
        const references = facts.locator("[data-node-references]");
        await references
          .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
          .click();
        const task = references.getByRole("link", { exact: true, name: taskWords });
        await expect(
          task,
          `what references the requirement draws no row of the task that serves it ${where}`
        ).toHaveAttribute("href", seeded.address);
        await task.click();
        await expect(
          page,
          `the task's row does not open the address of its block in its document ${where}`
        ).toHaveURL(seeded.address);
        const block = openedEditor(page).locator(`[data-block-id="${TASKS_BLOCK}"]`);
        await expect(
          block,
          `the document did not open on the referenced block ${where}`
        ).toBeInViewport();
        // R6 (decision 449): the document opens with the focus on that block: on the block or
        // inside it, or on the editor with its selection inside the block. 2 s: the block is on
        // screen here, so its editor is drawn and the focus has nothing left to wait for.
        await expect(async () => {
          const holder = await page.evaluate((id) => {
            const opened = document.querySelector(
              `[data-testid="opened-artifact"] [data-block-id="${id}"]`
            );
            const active = document.activeElement;
            const anchor = window.getSelection()?.anchorNode ?? null;
            if (opened !== null && active !== null) {
              if (opened.contains(active)) return "the block";
              if (active.contains(opened) && anchor !== null && opened.contains(anchor)) {
                return "the block";
              }
            }
            if (active === null) return "nothing";
            const role = active.getAttribute("role");
            const words = (active.getAttribute("aria-label") ?? active.textContent ?? "")
              .replace(/\s+/g, " ")
              .trim()
              .slice(0, 60);
            return `${active.tagName.toLowerCase()}${role === null ? "" : ` role="${role}"`} "${words}"`;
          }, TASKS_BLOCK);
          expect(
            holder,
            `the focus is not on the referenced block ${where}: ${holder} holds it`
          ).toBe("the block");
        }).toPass({ timeout: 2_000 });
        await expect(
          block,
          `the block the document opened on does not hold the task's words ${where}`
        ).toContainText(taskWords);
        await expect(
          opened.getByRole("heading", { exact: true, level: 2, name: seeded.name }),
          `the main column draws the document with no head naming it ${where}`
        ).toBeVisible();
        await expect(
          documentsList(page),
          `Documents' list is drawn in place of the document ${where}`
        ).toHaveCount(0);
        await expect(
          tree(page),
          `the outline is drawn beside the document the task's row opened ${where}`
        ).toHaveCount(0);
        // Spec version 112's R4: a document a reference opened is Documents', as every document
        // drawn in place of the outline is but one a chip opened, so Documents is the row's
        // active control and no Filter is drawn beside it: none held on the row or in More's
        // menu, no words box, and no Outline sheet, which holds the box below 1024 px.
        await expectActiveControl(page, "documents");
        await expect(
          heldFilterControl(page),
          `a Filter is drawn beside the document the task's row opened ${where}`
        ).toHaveCount(0);
        await expect(
          filterBox(page),
          `the words box is drawn beside the document the task's row opened ${where}`
        ).toHaveCount(0);
        await expect(
          outlineControl(page),
          `an Outline sheet, which holds a Filter, is drawn beside the document the task's row opened ${where}`
        ).toHaveCount(0);
      }
      if (desktopProject) {
        const where = `at ${DESKTOP.width} px`;
        await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
        await gotoIssue(page, presetPath(seeded.key, "spec"));
        const statement = page.locator(`[data-spec-body] ${rowSelector(seeded.statement)}`);
        await expect(
          statement,
          `the Spec view draws no row of the requirement the task serves ${where}`
        ).toBeVisible();
        await statement.focus();
        await expect
          .poll(() => focusedNodeId(page), {
            message: `the requirement's row in the Spec view did not take the focus ${where}`,
          })
          .toBe(seeded.statement);
        await openDetails(page);
        const facts = focusedNodeFacts(page);
        await expect(facts).toHaveAttribute("data-focused-node", seeded.statement);
        const references = facts.locator("[data-node-references]");
        await references
          .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
          .click();
        await references.getByRole("link", { exact: true, name: taskWords }).click();
        await expect(
          page,
          `the task's row, pressed over the Spec view, does not open the address of its block ${where}`
        ).toHaveURL(seeded.address);
        await expect(
          openedEditor(page).locator(`[data-block-id="${TASKS_BLOCK}"]`),
          `the document did not open on the referenced block from the Spec view ${where}`
        ).toBeInViewport();
        await expect
          .poll(
            () =>
              page.evaluate(
                () =>
                  (document.activeElement?.closest('[data-testid="opened-artifact"]') ?? null) !==
                  null
              ),
            {
              message: `the focus is not in the document a reference opened from the Spec view ${where}`,
            }
          )
          .toBe(true);
        // Escape until Documents' list is drawn: one for the caret, one for Details and one for
        // the document, each waited out before the next, and one to spare. No press is made once
        // the list is drawn.
        for (let press = 0; press < 4 && !(await documentsList(page).isVisible()); press += 1) {
          await page.keyboard.press("Escape");
          await documentsList(page)
            .waitFor({ state: "visible", timeout: 2_000 })
            .catch(() => undefined);
        }
        await expect(
          documentsList(page),
          `Escape did not draw Documents' list from the document a reference opened from the Spec view ${where}`
        ).toBeVisible();
        await page.keyboard.press("Escape");
        await expect
          .poll(() => activePreset(page), {
            message: `Escape on Documents' list, reached from a reference followed from the Spec view, does not return to the Spec view ${where}`,
          })
          .toBe(PRESET_NAMES.spec);
        await expect(
          page,
          `Escape on Documents' list, reached from a reference followed from the Spec view, does not return to the Spec view's address ${where}`
        ).toHaveURL(new RegExp(`/issues/${seeded.key}/spec(?:[?#]|$)`, "u"));
      }
    }
  );
});

/** What the row of INV-10's ways reads them on (`seedEveryOpening`). */
interface OpeningsSeed {
  /** The words of the comment anchored to words of the spec that later changed. */
  readonly comment: string;
  readonly key: string;
  /** The document made and then renamed in the issue's history: the name it was made under,
   *  which its history's line names, its name now and its slug. */
  readonly notes: { readonly made: string; readonly name: string; readonly slug: string };
  /** The picture uploaded, which the history's run of uploads links. */
  readonly picture: { readonly name: string; readonly slug: string };
  /** The spec's own address, which draws it as a document, and its id and slug. */
  readonly spec: { readonly address: string; readonly id: string; readonly slug: string };
  /** The node of the spec's one requirement. */
  readonly statement: string;
  /** The document of tasks no plan holds (decision 449's): its name, its own address, and the
   *  words of the task that serves the requirement. */
  readonly tasks: { readonly address: string; readonly name: string; readonly words: string };
}

/**
 * c-reference-block's issue - a requirement of the spec, and a document of tasks uploaded as an
 * ordinary document, one task of which serves the requirement - with what each of INV-10's ways
 * opens a document from: the tasks' version named, which the version control picks; notes made
 * and then renamed in the issue's history; a picture uploaded, which the history's run of uploads
 * links; the spec's version named, which a pinned address names and a gate waits on; a comment
 * anchored to words of the requirement that then change, so its card offers "View original
 * text"; the requirement citing the notes, which its row draws as a chip; and the Legion state of
 * a gate wait on the spec's named version.
 */
async function seedEveryOpening(): Promise<OpeningsSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r-served}\nA reference to a task opens on the task.\n:::\n",
    title: "Every way a document opens",
  });
  const served = buildDispatchReference({
    block: { id: "r-served" },
    key: issue.key,
    kind: "spec",
  });
  const taskWords = "Draw the task that a reference to it opens on.";
  const lines = [
    "# Tasks",
    ...Array.from(
      { length: TASKS_BEFORE_THE_BLOCK },
      (_, index) => `Step ${index + 1} of the tasks, in a line of its own.`
    ),
    `:::plan_task{#${TASKS_BLOCK} serves="${served}"}\n${taskWords}\n:::`,
  ];
  const tasks = await createIssueArtifact(issue.key, {
    content: `${lines.join("\n\n")}\n`,
    name: "plan-one-plan.md",
  });
  await createNamedVersion(tasks.artifact.id, "The tasks as uploaded");
  const notes = await createIssueArtifact(issue.key, {
    content: "# Notes\n\nThe notes.\n",
    name: "notes.md",
  });
  const renamed = "renamed-notes.md";
  const correction = await fetch(new URL(`/api/v1/artifacts/${notes.artifact.id}`, baseUrl), {
    body: JSON.stringify({ name: renamed }),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "PATCH",
  });
  if (!correction.ok) throw new Error(`the notes were not renamed: ${correction.status}`);
  const picture = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  await createNamedVersion(spec.id, "The first draft");
  const comment = "Which task does it open on?";
  const anchored = await createComment(issue.key, {
    anchor: { artifact: spec.slug, quote: "opens on the task" },
    body: comment,
  });
  const notesReference = buildDispatchReference({
    key: issue.key,
    kind: "artifact",
    slug: notes.artifact.slug,
  });
  await editArtifact(spec.id, {
    ops: [
      {
        find: "A reference to a task opens on the task.",
        op: "replace",
        with: `A reference to a task lands on the task the notes name, ${notesReference}.`,
      },
    ],
  });
  await expect
    .poll(
      async () =>
        (await listComments(issue.key, spec.id)).find((one) => one.id === anchored.id)?.anchor
          ?.orphaned,
      { message: "the comment's anchor stayed on words of the spec that changed" }
    )
    .toBe(true);
  await seedLegionState(issue.key, {
    phase: "awaiting_person",
    waitingOn: { artifactId: spec.id, gateVersion: 1, kind: "gate" },
  });
  return {
    comment,
    key: issue.key,
    notes: { made: "notes.md", name: renamed, slug: notes.artifact.slug },
    picture: { name: picture.artifact.name, slug: picture.artifact.slug },
    spec: { address: `/issues/${issue.key}/artifacts/${spec.slug}`, id: spec.id, slug: spec.slug },
    statement: blockNodeId(spec.slug, "r-served"),
    tasks: {
      address: `/issues/${issue.key}/artifacts/${tasks.artifact.slug}`,
      name: tasks.artifact.name,
      words: taskWords,
    },
  };
}

// Spec version 112's R4, with R1 and R2, over INV-10 (`DOCUMENT_OPENINGS`): every way a document
// of the issue opens in place of the outline but a chip's makes Documents the view row's active
// control, and no Filter is drawn beside the document - none held on the row or in More's menu,
// no words box, and no Outline sheet, which holds the box below 1024 px. Escape closes the
// document to Documents' list, and Escape on the list returns to the address the way was taken
// at: the Spec view for each way taken under it, the version (13) pinned included, Conversation
// after a cold load (2), and the document the link stood in for a comment card's "View original
// text" (6). A chip's document (14) keeps the control that was on, and Escape returns to the
// chip's row with the focus on the chip. An opened document's "References" region is no way of
// the list: its links land on another page (`web/src/__tests__/document-openings.ts`). At 1440 px
// on chromium and at 390 px on iphone.
// SLOW(>=2s): thirteen ways at the project's width, each a load of the page or two and up to
// five Escapes, each waited out for up to 2 s.
test("every way a document opens but a chip's makes Documents the active control @phone", async ({
  browser,
}) => {
  // Thirteen ways, each about the red row's one reference opened and left by Escape: the bound
  // is the red row's 120 s for each four of them.
  test.setTimeout(420_000);
  await phase(browser, seedEveryOpening, async (page, seeded) => {
    const size = test.info().project.name === "iphone" ? PHONE : DESKTOP;
    await page.setViewportSize({ height: size.height, width: size.width });
    const spec = presetPath(seeded.key, "spec");
    const notes = `/issues/${seeded.key}/artifacts/${seeded.notes.slug}`;
    const statement = page.locator(`[data-spec-body] ${rowSelector(seeded.statement)}`);
    const underSpec = async (address = spec) => {
      await gotoIssue(page, address);
      await expectIssuePageDrawn(page);
    };
    // The task's row of the requirement's "What references this row", in Details, over the
    // Spec view (3), which (9) and (10) open their document by too.
    const fromWhatReferences = async () => {
      await underSpec();
      await expect(statement, "the Spec view draws no row of the requirement").toBeVisible();
      await statement.focus();
      await expect
        .poll(() => focusedNodeId(page), { message: "the requirement's row took no focus" })
        .toBe(seeded.statement);
      await openDetails(page);
      const references = focusedNodeFacts(page).locator("[data-node-references]");
      await references
        .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
        .click();
      await references.getByRole("link", { exact: true, name: seeded.tasks.words }).click();
      await expect(page, "the task's row does not open its document").toHaveURL(
        (url) => url.pathname === seeded.tasks.address
      );
    };
    // Names a version in the editor the version control's own Name version asks, which opens
    // the document at the version it makes.
    const nameVersion = async (summary: string) => {
      await openVersionControl(page);
      await versionControl(page)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.name_version })
        .click();
      const naming = page.getByRole("dialog", { name: "Name this version" });
      await naming.getByRole("textbox", { name: "What changed?" }).fill(summary);
      await naming.getByRole("button", { name: /^Save/u }).click();
    };
    // Each way of INV-10 taken as the reader takes it, answering the address Escape on
    // Documents' list returns to: one for each way of the shared list, by its number, which the
    // typecheck holds to that list (`OpeningWay`).
    const takes: Readonly<Record<OpeningWay, () => Promise<string>>> = {
      1: async () => {
        await underSpec();
        await openDocuments(page);
        await documentLink(page, seeded.notes.name).click();
        return spec;
      },
      2: async () => {
        await gotoIssue(page, notes);
        return presetPath(seeded.key, "conversation");
      },
      3: async () => {
        await fromWhatReferences();
        return spec;
      },
      4: async () => {
        await underSpec();
        await openDetails(page);
        await marginSection(page, "references")
          .getByRole("link")
          .filter({ hasText: seeded.notes.name })
          .first()
          .click();
        return spec;
      },
      5: async () => {
        await underSpec();
        await openDetails(page);
        await historyPanel(page)
          .locator("[data-history-uploads]")
          .getByRole("link", { exact: true, name: seeded.picture.name })
          .click();
        return spec;
      },
      6: async () => {
        // The spec drawn as a document, whose comments Details holds beside it.
        await gotoIssue(page, seeded.spec.address);
        await expect(openedEditor(page), "the spec's address opens no editor").toBeVisible();
        await openDetails(page);
        const card = marginShell(page)
          .locator("[data-margin-item]")
          .filter({ hasText: seeded.comment });
        const original = card.getByRole("link", { exact: true, name: "View original text" });
        const shut = card.locator('button[aria-expanded="false"]').first();
        if (
          (await settledState("the comment's card", [
            ["open", original],
            ["shut", shut],
          ])) === "shut"
        ) {
          await shut.click();
        }
        await original.click();
        return seeded.spec.address;
      },
      8: async () => {
        await underSpec();
        await openDetails(page);
        await legionLine(page, "place").getByRole("link").click();
        return spec;
      },
      9: async () => {
        await fromWhatReferences();
        await closeDetails(page);
        await openVersionControl(page);
        await versionPicker(page).click();
        await page
          .getByRole("listbox", { name: `${CONTROL_LABELS.version} options` })
          .getByRole("option", { name: /^Version 1(?: |$)/u })
          .click();
        await expect(page, "the version picked does not open").toHaveURL(
          (url) => url.pathname === seeded.tasks.address && url.search === "?v=1"
        );
        return spec;
      },
      10: async () => {
        await fromWhatReferences();
        await closeDetails(page);
        await nameVersion("Named in the opened tasks");
        await expect(page, "the version named does not open").toHaveURL(
          (url) => url.pathname === seeded.tasks.address && /^\?v=\d+$/u.test(url.search)
        );
        return spec;
      },
      11: async () => {
        await underSpec();
        await expect(statement, "the Spec view draws no row of the requirement").toBeVisible();
        await statement.focus();
        await page.keyboard.press("Enter");
        await expect
          .poll(
            () =>
              page.evaluate(
                (row) => {
                  const active = document.activeElement;
                  return active instanceof HTMLElement && active.isContentEditable
                    ? active.closest(row) !== null
                    : false;
                },
                `[data-spec-body] ${rowSelector(seeded.statement)}`
              ),
            { message: "Enter did not put the caret in the requirement's row" }
          )
          .toBe(true);
        await nameVersion("Named in the requirement's row");
        await expect(page, "the version named in the row does not open the spec").toHaveURL(
          (url) => url.pathname === seeded.spec.address && /^\?v=\d+$/u.test(url.search)
        );
        return spec;
      },
      12: async () => {
        await underSpec();
        await openDetails(page);
        await historyPanel(page)
          .getByRole("link", { exact: true, name: seeded.notes.made })
          .first()
          .click();
        return spec;
      },
      13: async () => {
        await underSpec(`${spec}?v=1`);
        await openVersionControl(page);
        await versionControl(page)
          .getByRole("button", { exact: true, name: CONTROL_LABELS.diff_vs_current })
          .click();
        return `${spec}?v=1`;
      },
    };
    // One way of the list as the reader takes it, with its readings: soft, so a reading that fails
    // leaves the way's other readings to be read.
    const readWay = async (opening: (typeof DOCUMENT_OPENINGS)[number], where: string) => {
      if (opening.back === "chip") {
        await underSpec();
        const chip = statement.locator(`a[data-row-chip][href="${notes}"]`);
        await chip.click();
        await expect
          .soft(page, `${where} does not open the notes`)
          .toHaveURL((url) => url.pathname === notes);
        await expectActiveControl(page, "spec");
        // Escape until the chip's row is drawn again: one for a caret the document took, one
        // for the document, each waited out before the next, and one to spare.
        for (let press = 0; press < 3 && (await statement.count()) === 0; press += 1) {
          await page.keyboard.press("Escape");
          await statement.waitFor({ state: "visible", timeout: 2_000 }).catch(() => undefined);
        }
        await expect
          .soft(page, `${where}: Escape does not return to the chip's address`)
          .toHaveURL((url) => `${url.pathname}${url.search}` === spec);
        await expect.soft(chip, `${where}: Escape leaves the focus off the chip`).toBeFocused();
        return;
      }
      const taken = await takes[opening.way]();
      await expect
        .soft(openedArtifact(page), `${where} opens no document in place of the outline`)
        .toBeVisible();
      await expect
        .soft(tree(page), `${where}: the outline is drawn beside the document`)
        .toHaveCount(0);
      await expectActiveControl(page, "documents");
      await expect.soft(heldFilterControl(page), `${where}: a Filter is drawn`).toHaveCount(0);
      await expect.soft(filterBox(page), `${where}: the words box is drawn`).toHaveCount(0);
      await expect
        .soft(outlineControl(page), `${where}: an Outline sheet, which holds a Filter, is drawn`)
        .toHaveCount(0);
      // Escape until Documents' list is drawn: one for a caret the document took, one for
      // Details or the version control where either is open, and one for the document, each
      // waited out before the next, and one to spare. No press is made once the list is drawn.
      for (let press = 0; press < 4 && !(await documentsList(page).isVisible()); press += 1) {
        await page.keyboard.press("Escape");
        await documentsList(page)
          .waitFor({ state: "visible", timeout: 2_000 })
          .catch(() => undefined);
      }
      await expect
        .soft(documentsList(page), `${where}: Escape does not draw Documents' list`)
        .toBeVisible();
      await page.keyboard.press("Escape");
      await expect
        .soft(page, `${where}: Escape on Documents' list does not return where the way was taken`)
        .toHaveURL((url) => `${url.pathname}${url.search}` === taken);
      await expectActiveControl(
        page,
        opening.back === "conversation"
          ? "conversation"
          : opening.back === "document"
            ? "documents"
            : "spec"
      );
    };
    // Each way is a step of its own, so a way that fails does not stop the row, and a negative
    // control's failures name every way it reaches. A press or a shared helper's reading
    // (`expectActiveControl`) that throws ends its own way alone, and is recorded as that way's
    // soft failure.
    for (const opening of DOCUMENT_OPENINGS) {
      const where = `INV-10's (${opening.way}), ${opening.name}, at ${size.width} px`;
      await test.step(where, async () => {
        try {
          await readWay(opening, where);
        } catch (error) {
          expect
            .soft(() => {
              throw error;
            }, `${where} stopped`)
            .not.toThrow();
        }
      });
    }
  });
});

// Part N's R2 and R25: Details at 1440 px holds an opened document's comments as today's margin
// does, each card beside its anchor, and a press on a card scrolls the document to the card's
// anchor. Today's page then holds the focus in the card's Reply box on screen, and so must the
// new page, since a reader types into the box the press focuses.
test("a press on an opened document's thread card in Details leaves the focus in its Reply box on screen", async ({
  browser,
}) => {
  await phase(browser, seedRequestBaseline, async (page, seeded) => {
    const entries = Array.from(
      { length: 400 },
      (_, index) => `Entry ${index + 1} of the far notes.`
    );
    const { artifact } = await createIssueArtifact(seeded.key, {
      content: `# Far notes\n\n${entries.join("\n\n")}\n`,
      name: "far-notes.md",
    });
    const anchored = await createComment(seeded.key, {
      anchor: { artifact: artifact.slug, quote: "Entry 390 of the far notes." },
      body: "The entry far down the notes.",
    });
    await gotoIssue(page, `/issues/${seeded.key}/artifacts/${artifact.slug}`);
    await openDetails(page);
    const card = marginShell(page).locator(`[data-margin-item="${anchored.id}"]`);
    await expect(card, "Details draws no card of the comment").toHaveCount(1);
    // A press on the card itself, away from its controls, as a reader presses it.
    await card.click({ position: { x: 12, y: 8 } });
    const reply = card.getByRole("textbox", { exact: true, name: "Reply" });
    await expect(reply, "the press does not focus the card's Reply box").toBeFocused();
    const height = page.viewportSize()?.height ?? DESKTOP.height;
    await expect
      .poll(
        async () => {
          const box = await reply.boundingBox();
          if (box === null) return "drawn nowhere";
          return box.y >= 0 && box.y + box.height <= height
            ? "on screen"
            : `at y ${Math.round(box.y)} in a screen ${height} px tall`;
        },
        { message: "the focused Reply box of the pressed card is off the screen" }
      )
      .toBe("on screen");
  });
});

// Part N's R2 and R25, where the document holds a picture: the page loads a picture lazily, so a
// picture a little above the card's anchor is drawn only once the press scrolls the document to
// the anchor, and then moves the anchor down by its height. Today's page keeps the pressed card's
// Reply box on screen through that move, and so must the new page.
test("a press on a document's thread card in Details leaves its Reply box on screen when a picture above its anchor loads after the press", async ({
  browser,
}) => {
  await phase(browser, seedRequestBaseline, async (page, seeded) => {
    // A picture 1,200 px tall, painted by the browser itself.
    const painter = await page.context().newPage();
    await painter.setViewportSize({ height: 1200, width: 600 });
    await painter.setContent('<body style="margin:0;background:#94a3b8"></body>');
    const bytes = new Uint8Array(await painter.screenshot());
    await painter.close();
    const picture = await uploadIssueFile(seeded.key, {
      bytes,
      contentType: "image/png",
      name: "tall.png",
    });
    const entries = Array.from(
      { length: 400 },
      (_, index) => `Entry ${index + 1} of the far notes.`
    );
    entries.splice(
      370,
      0,
      `![A tall picture](dispatch://${seeded.key}/artifact/${picture.artifact.slug}@v1)`
    );
    const { artifact } = await createIssueArtifact(seeded.key, {
      content: `# Far notes\n\n${entries.join("\n\n")}\n`,
      name: "far-notes.md",
    });
    const anchored = await createComment(seeded.key, {
      anchor: { artifact: artifact.slug, quote: "Entry 390 of the far notes." },
      body: "The entry below the picture.",
    });
    await gotoIssue(page, `/issues/${seeded.key}/artifacts/${artifact.slug}`);
    await openDetails(page);
    const card = marginShell(page).locator(`[data-margin-item="${anchored.id}"]`);
    await expect(card, "Details draws no card of the comment").toHaveCount(1);
    // A press on the card itself, away from its controls, as a reader presses it.
    await card.click({ position: { x: 12, y: 8 } });
    const reply = card.getByRole("textbox", { exact: true, name: "Reply" });
    await expect(reply, "the press does not focus the card's Reply box").toBeFocused();
    await expect(
      page.getByRole("img", { name: "A tall picture" }),
      "the picture above the anchor is not drawn after the press"
    ).toHaveJSProperty("complete", true);
    const height = page.viewportSize()?.height ?? DESKTOP.height;
    await expect
      .poll(
        async () => {
          const box = await reply.boundingBox();
          if (box === null) return "drawn nowhere";
          return box.y >= 0 && box.y + box.height <= height
            ? "on screen"
            : `at y ${Math.round(box.y)} in a screen ${height} px tall`;
        },
        { message: "the focused Reply box of the pressed card is off the screen" }
      )
      .toBe("on screen");
  });
});
