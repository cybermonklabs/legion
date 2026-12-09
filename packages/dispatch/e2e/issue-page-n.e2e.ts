/** the rows upload documents and files, name their versions and read the references the server
 *  indexes, then read back what the server stored; the history's live feed and an opened
 *  document's live socket carry the server's own frames
 *  @stack real the server stores uploads and versions, indexes references, sends live frames */

/*
 * Part N of the root issue: the rows that only the whole new issue page can pass, read with the
 * new page turned on (`withIssuePage`, through `phase` or each row's own context). Each row is its
 * source's, under its source's title: the checkpoint 29111db16c41's `e2e/issue-layout.e2e.ts`,
 * `e2e/artifacts.e2e.ts` and `e2e/keyboard-issue.e2e.ts`, and `750e2716`'s copies of today's rows
 * that the checkpoint put back to `main`'s text. `main`'s files of those rows do not change: they
 * read today's page.
 */

import { readFile, writeFile } from "node:fs/promises";
import { ISSUE_LABEL_MAX } from "@legion/contracts";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type { ArtifactUploadResponse } from "../web/src/api/types";
import { ASK_DECLINE_WORDS, ASK_RECORD_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { conversationItemId, eventItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { FOOT_HEIGHT_PROPERTY } from "../web/src/features/issue-page/identity-block";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  FILE_WORDS,
  NODE_REFERENCES_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { VIEW_LOADING } from "../web/src/features/issue-page/view-loading-line";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { CATCH_UP_READS_MS } from "../web/src/features/steps/StepsTab";
import { livePath } from "./agent-name";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createNamedVersion,
  createProject,
  dashboardOrigin,
  deleteComment,
  documentBase,
  editArtifact,
  editAsk,
  followAsk,
  getArtifact,
  getArtifactBlocks,
  getArtifactText,
  getArtifactVersion,
  getAsk,
  getIssue,
  getIssueEvents,
  getMessage,
  getMyState,
  listComments,
  listIssueArtifacts,
  markThreadRead,
  patchIssue,
  putIssueState,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  rotateLiveSockets,
  setGatedSteps,
} from "./api";
import { openAskRecipients, pressMenuItem } from "./ask-card";
import {
  countDocumentSockets,
  documentEditor,
  openDocumentSockets,
  selectTextIn,
  typeAtEnd,
} from "./editor";
import { listTrigger } from "./filters";
import { nextFrames } from "./frames";
import {
  type AdvancingIssueSeed,
  seedReplyNesting,
  seedWholeIssue,
  seedWholeIssueAdvancing,
  type WholeIssueSeed,
} from "./issue-layout-seed";
import { asPlanner, awaitBlockAsk } from "./issue-layout-seed-support";
import { requirementBlockId, requirementText } from "./issue-layout-seed-text";
import {
  closeDetails,
  filterRow,
  gotoIssue,
  issuePage,
  issueRead,
  marginShell,
  openDetails,
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
  presetChooser,
  presetToggle,
  presetToggles,
  presetToolbar,
} from "./issue-page";
import {
  DESKTOP,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  focusThePage,
  nodeRow,
  PHONE,
  parentOfRow,
  READER,
  rowAct,
  rowWords,
  tree,
  unfoldEveryBranch,
} from "./issue-page-g";
import { marginSection, marginSlot } from "./issue-page-h";
import {
  activePreset,
  caretInNode,
  childRows,
  expectActivePreset,
  focusedNodeId,
  focusInside,
  onScreen,
  openEveryDeeperBranch,
  treeActiveDescendant,
} from "./issue-page-i";
import {
  composer,
  composerField,
  composerTarget,
  seedHistoryTurns,
  sendFromComposer,
} from "./issue-page-l";
import {
  daemonOf,
  focusedNodeFacts,
  focusedRowFacts,
  handoffLineOf,
  historyEntries,
  historyItem,
  historyPanel,
  rowFacts,
  stepRun,
  whollyInHistoryView,
} from "./issue-page-m";
import {
  ACT_VIEWPORT_HEIGHT,
  ACT_WIDTHS,
  COLOUR_STATE_PARTS,
  type COLOUR_STATES,
  COUNT_AFTER_FIRST_CHIP,
  DETAILS_TEXT_PLACES,
  type DetailsTextPlaceId,
  describeActiveElement,
  expectDocumentConnected,
  type FirstLabelReading,
  firstLabelReading,
  headerSize,
  heldLineParagraphs,
  heldLinePlace,
  hitAtActCentre,
  holdReads,
  LAST_LINE_LINK,
  lineParagraphs,
  linkedLineParagraphs,
  OUTLINE_SHEET_ACTS,
  type OutlineSheetLayer,
  type OutlineSheetPlace,
  openIssueAddress,
  openSpecDocument,
  outlineSheetAct,
  pageOffThePalette,
  RECIPIENTS_POPOVER,
  REPLY_INSIDE_BOX,
  ROW_ACTS,
  ROW_COPIED_WORD,
  readAgainstHeldLine,
  readDrawnRowActs,
  readLastLineProbe,
  readReplyProbe,
  readTallRowRoom,
  recordClickAtAct,
  replySizing,
  settledControlBox,
  TALL_QUESTION_OPTIONS,
  TALL_ROW_CLEARANCE,
  tallQuestionText,
  UNNAMED_QUESTION_TARGET,
  zoomCrumbs,
} from "./issue-page-n";
import {
  documentLink,
  documentRow,
  documentsList,
  documentsRows,
  expectActiveControl,
  expectDashboardDrawn,
  expectRowToolOffered,
  filterBox,
  firstDocumentLink,
  moreControl,
  openedArtifact,
  openedEditor,
  openPageState,
  putNewestRun,
  specAddress,
  twinComment,
  uploadInDocuments,
} from "./issue-page-n-documents";
import { withIssuePage } from "./issue-page-option";
import {
  approvalChip,
  approvalEntry,
  expectHeaderDrawn,
  IPHONE_13,
  identityBand,
  labelsAgainstTheCount,
  MEASURED_TITLE,
  propertiesLine,
  TWENTY_LABELS,
  viewportAt,
} from "./issue-page-p";
import { decisionsBody, decisionsPartRows } from "./issue-page-q";
import { runClockUntil } from "./keyed-writes";
import { connect, isLiveSocket, type LiveSockets, watchLiveSockets } from "./live-socket-watch";
import { commentWithBody } from "./margin-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { pauseClock } from "./page-clock";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import {
  ANCHOR,
  REFERENCE_AGENT_TITLE,
  type ReferenceWorld,
  referenceAgent,
  seedReferenceWorld,
} from "./reference-surfaces";
import { navigateInApp } from "./sends";
import { settledState, settledValue } from "./settled";
import {
  type Browser,
  type BrowserContext,
  test as dispatchTest,
  expect,
  type Locator,
  type Page,
  type Request,
  type Route,
  type TestInfo,
  type WebSocketRoute,
} from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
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

/** How many characters of an id an address writes short: the fewest the server resolves. */
const SHORT_ID = 8;

// ---- from 29111db16c41:packages/dispatch/e2e/artifacts.e2e.ts

// The files a row uploads are written in that row's own output directory, which Playwright gives
// each row of each worker (`testInfo.outputPath`): two workers running these rows at once would
// otherwise write one path in the checkout, and a run must leave no file changed under e2e/.
async function diagramFile(testInfo: TestInfo): Promise<string> {
  const path = testInfo.outputPath("diagram.png");
  await writeFile(path, Buffer.from(ONE_PIXEL_PNG, "base64"));
  return path;
}

async function notesFile(testInfo: TestInfo): Promise<string> {
  const path = testInfo.outputPath("notes.md");
  await writeFile(path, "# Review notes\n\nThese notes replace the initial spec.\n");
  return path;
}

/** Opens the issue's Documents' list at its own address by a move inside the page, closing
 *  Details first where it covers a phone's page (the root spec's R14). The list took the
 *  Artifacts tab's list (part N's R2): each row carries what the tab's row offered beside the
 *  file - the link that opens it, its copy control, its latest version's download and, for a
 *  document the issue can drop, Remove - and the file's versions, its picture and what references
 *  it are on its own page, which the row's link opens. */
async function openDocumentsList(page: Page, isPhone: boolean) {
  if (isPhone) await closeDetails(page);
  await openIssueAddress(page, "documents");
  await expect(documentsList(page), "Documents' list did not open").toBeVisible();
}

// Choosing a file only stages it; the row then shows a Summary field plus a confirming
// "Upload" button (or "Cancel" to discard the pick) before it actually creates the version.
async function confirmUpload(page: Page): Promise<void> {
  await page.getByRole("button", { exact: true, name: CONTROL_LABELS.upload }).click();
}

// `page.request` sends the page's session cookie and no `Origin`, and the server refuses a
// cookie-authenticated write whose `Origin` is not the dashboard's (enforceCookieOrigin).
function postAsPage(page: Page, path: string, data?: object) {
  return page.request.post(path, { data, headers: { Origin: dashboardOrigin } });
}

// SLOW(>=2s): three real uploads with the versions they build, the artifact page's version list
// and comparison, and the references and phone layout read after them.
// Off the pull-request lane: `main`'s source row in `artifacts.e2e.ts` runs there, and the lane's
// real-stack budget (`e2e/__tests__/pull-request-lane.test.ts`) has no room for this copy.
test("artifacts upload, version, references, and phone layout @phone", async ({
  page,
}, testInfo) => {
  const sockets = countDocumentSockets(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Initial spec\n\nThe original document.",
    title: "Artifact review",
  });
  await createAsk(issue.key, { question: "Can this ship?" });

  const specPath = await specAddress(issue.key);
  await page.goto(specPath);
  await expect(documentEditor(page)).toContainText("The original document.");
  await expect.poll(sockets).toBe(1);
  await openDocumentsList(page, testInfo.project.name === "iphone");

  // Documents' list's upload stages the picked file, with its Summary, Upload and Cancel.
  const upload = page.getByLabel(CONTROL_LABELS.upload_file);
  const diagramUpload = await diagramFile(testInfo);
  await upload.setInputFiles(diagramUpload);
  await confirmUpload(page);
  const diagram = documentRow(page, "diagram.png");
  await expect(diagram).toBeVisible();
  await expect(
    diagram.getByRole("link", { name: `${CONTROL_LABELS.download_version} 1` })
  ).toBeVisible();

  await upload.setInputFiles(diagramUpload);
  await confirmUpload(page);
  await expect(
    diagram.getByRole("link", { name: `${CONTROL_LABELS.download_version} 2` })
  ).toHaveAttribute("download", "");
  // The list's row is compact: the versions, their count, the picture, the compare and the
  // references live on the artifact's own page, not under every row.
  await expect(diagram.getByRole("button", { name: "Show all versions" })).toHaveCount(0);
  await expect(page.getByLabel(CONTROL_LABELS.filter_files)).toBeVisible();

  await navigateInApp(page, `/issues/${issue.key}/artifacts/diagram-png`);
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/diagram-png`);
  await expect(page.getByTestId("artifact-header")).toContainText("diagram.png");
  await expect(page.getByRole("img", { name: "diagram.png version 2" })).toBeVisible();
  expect(sockets()).toBe(1);
  // Every version is drawn open under the file, with no control that hides any (part N's R2), so
  // the list is read with nothing pressed.
  const versions = page.getByRole("region", {
    exact: true,
    name: `${FILE_WORDS.versions_for} diagram.png`,
  });
  await expect(versions).toContainText("Version 1");
  await expect(versions).toContainText("Version 2");
  await expect(versions).not.toContainText("Version 3");
  await expect(versions).toContainText("SHA-256");
  await expect(
    versions.getByRole("link", { name: `${CONTROL_LABELS.download_version} 2` })
  ).toHaveAttribute("download", "");
  const compare = page.getByRole("region", {
    name: `${CONTROL_LABELS.compare_versions_for} diagram.png`,
  });
  await expect(compare).toBeVisible();
  await expect(compare).not.toContainText("From · Version");
  await compare.getByRole("button", { name: CONTROL_LABELS.show_comparison }).click();
  await expect(compare).toContainText("From · Version");
  await expect(compare).toContainText("To · Version");

  await navigateInApp(page, `/issues/${issue.key}`);
  await openDocumentsList(page, testInfo.project.name === "iphone");

  await upload.setInputFiles(await notesFile(testInfo));
  await confirmUpload(page);
  const notes = documentRow(page, "notes.md");
  await expect(notes).toBeVisible();
  await expect(notes.getByRole("button", { name: /make primary/i })).toHaveCount(0);
  await navigateInApp(page, specPath);
  await expect(documentEditor(page)).toContainText("The original document.");

  const notesCitation = await createComment(issue.key, {
    body: `See dispatch://${issue.key}/artifact/notes-md@v1 before deciding.`,
  });

  const diagramCitation = await createComment(issue.key, {
    body: `See dispatch://${issue.key}/artifact/diagram-png before deciding.`,
  });
  // No reload: both citations reach the open page on its event feed, and the panel below reads
  // what the feed left.
  await openDocumentsList(page, testInfo.project.name === "iphone");

  await documentLink(page, "diagram.png").click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/diagram-png`);
  // The panel names the record that cites this artifact and quotes it; its link goes to that
  // source, not back to the artifact the reader is already on. What references the opened
  // artifact is drawn open, in the page's own words (part N's R2, R12): a comment of the issue's
  // own is named by its words, beside the page's word for a comment, with no issue named, and the
  // words name the document they cite by the name the page's one batched read gave it, its file
  // name, as a plain line reads a link to it (main's one reference framework); the page's
  // word for a document stands only until that read answers.
  const diagramWords = "See diagram.png before deciding.";
  const diagramRow = openedArtifact(page)
    .getByRole("region", { name: PROPERTY_LABELS.referenced_by })
    .getByRole("listitem")
    .filter({ has: page.getByRole("link", { exact: true, name: diagramWords }) });
  const diagramSource = diagramRow.getByRole("link", { exact: true, name: diagramWords });
  await expect(diagramSource).toHaveAttribute(
    "href",
    `/issues/${issue.key}/comments/${diagramCitation.id}`
  );
  await expect(diagramRow).toContainText(NODE_REFERENCES_WORDS.kinds.comment);
  await diagramSource.click();
  await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/comments/`));

  // One cold load, so the notes.md panel below is read by a page that cached nothing.
  await page.goto(`/issues/${issue.key}`);
  await openDocumentsList(page, testInfo.project.name === "iphone");
  await documentLink(page, "notes.md").click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/notes-md`);
  const notesWords = "See notes.md before deciding.";
  const notesRow = openedArtifact(page)
    .getByRole("region", { name: PROPERTY_LABELS.referenced_by })
    .getByRole("listitem")
    .filter({ has: page.getByRole("link", { exact: true, name: notesWords }) });
  await expect(notesRow.getByRole("link", { exact: true, name: notesWords })).toHaveAttribute(
    "href",
    `/issues/${issue.key}/comments/${notesCitation.id}`
  );
  await expect(notesRow).toContainText(NODE_REFERENCES_WORDS.kinds.comment);
  await navigateInApp(page, `/issues/${issue.key}`);
  await openDocumentsList(page, testInfo.project.name === "iphone");
  await page.screenshot({ path: testInfo.outputPath("artifacts-tab.png"), fullPage: true });

  if (testInfo.project.name === "iphone") {
    await page.goto("/");
    // A phone's Inbox lists short rows; the question reads on its row's first line.
    await expect(page.locator("[data-inbox-row]").first()).toContainText("Can this ship?");
    await page.screenshot({ path: testInfo.outputPath("iphone-inbox.png"), fullPage: true });

    const openNavigation = page.getByRole("button", { name: "Open navigation" });
    await expect(openNavigation).toBeVisible();
    await openNavigation.click();
    await expect(page.getByRole("navigation", { name: "Navigation" })).toBeVisible();
    await page.getByRole("button", { name: "Close navigation" }).click();
    await navigateInApp(page, `/issues/${issue.key}`);
    // On the issue page the panel is Details, which the header's control opens over the page,
    // the phone's sheet the whole width (the root spec's R14). The header's controls -
    // Open navigation and Details among them - take WCAG 2.2's 24 px target, not the 44 px floor
    // of today's page: the header at 390 px is held to eight lines and 250 px (ruling 8,
    // decision 47, the header's rule in `styles.css`).
    const openMargin = page
      .locator("header[data-issue-header]")
      .getByRole("button", { exact: true, name: CONTROL_LABELS.details });
    const [navigationBox, marginBox] = await Promise.all([
      openNavigation.boundingBox(),
      openMargin.boundingBox(),
    ]);
    expect(navigationBox?.width).toBeGreaterThanOrEqual(24);
    expect(navigationBox?.height).toBeGreaterThanOrEqual(24);
    expect(marginBox?.width).toBeGreaterThanOrEqual(24);
    expect(marginBox?.height).toBeGreaterThanOrEqual(24);
    await openMargin.click();
    await expect(
      page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.details })
    ).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("iphone-details.png"), fullPage: true });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    ).toBe(true);
  }
});

// The From/To compare of a document shows what changed as the change view, word by word. Every
// artifact's own page draws `ArtifactDetails` - the version history and this compare - the spec's
// as much as any other (`ArtifactRoutePanel`); the row compares a second document so the spec's
// own text stays out of the comparison.
test("the version history compares two versions of a document with the change view", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Lease handover\n\nThe spec itself is the primary document.\n",
    title: "Version compare",
  });
  const notes = await createIssueArtifact(issue.key, {
    content: "# Review notes\n\nThe ledger keeps three leases.\n",
    name: "notes.md",
  });
  await editArtifact(
    notes.artifact.id,
    {
      ops: [
        {
          find: "The ledger keeps three leases.",
          op: "replace",
          with: "The ledger keeps seven leases.",
        },
      ],
      summary: "Seven leases",
    },
    { as: "agent" }
  );

  await page.goto(`/issues/${issue.key}/artifacts/notes-md`);
  const compare = page.getByRole("region", {
    name: `${CONTROL_LABELS.compare_versions_for} notes.md`,
  });
  await compare.getByRole("button", { name: CONTROL_LABELS.show_comparison }).click();
  await compare.getByLabel("Compare notes.md from").selectOption("1");
  await compare.getByLabel("Compare notes.md to").selectOption("2");
  const changed = compare.getByTestId("change-view").locator('[data-change="changed"]');
  await expect(changed).toHaveCount(1);
  await expect(changed.locator("del")).toHaveText(["three"]);
  await expect(changed.locator("ins")).toHaveText(["seven"]);
});

test("the node menu's filter narrows its files by name and kind", async ({ page }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Artifact filtering" });
  await page.goto(`/issues/${issue.key}`);
  await openDocumentsList(page, false);

  const upload = page.getByLabel(CONTROL_LABELS.upload_file);
  const diagram = documentRow(page, "diagram.png");
  const notes = documentRow(page, "notes.md");
  await upload.setInputFiles(await diagramFile(testInfo));
  await confirmUpload(page);
  await expect(diagram).toBeVisible();
  await upload.setInputFiles(await notesFile(testInfo));
  await confirmUpload(page);
  await expect(notes).toBeVisible();

  const filter = page.getByLabel(CONTROL_LABELS.filter_files);
  await filter.fill("notes");
  await expect(notes).toBeVisible();
  await expect(diagram).toHaveCount(0);

  await filter.fill("image");
  await expect(diagram).toBeVisible();
  await expect(notes).toHaveCount(0);

  await filter.fill("");
  await expect(diagram).toBeVisible();
  await expect(notes).toBeVisible();
});

// Documents' list's upload stages a picked file as the Artifacts list's did (the root spec's R19,
// "nothing lost"; part N's R2): the file's name, an optional Summary for the version it makes, and
// Upload and Cancel. Cancel sends nothing; Upload sends the file with its summary.
test("the node menu's upload stages a file with a Summary for its version, and Cancel sends nothing", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Staged upload" });
  const held = (await listIssueArtifacts(issue.key)).length;
  await page.goto(`/issues/${issue.key}/documents`);

  const upload = page.getByLabel(CONTROL_LABELS.upload_file);
  const summary = page.getByRole("textbox", { name: "Summary (optional)" });
  await upload.setInputFiles(await notesFile(testInfo));
  await expect(page.getByText("notes.md", { exact: true })).toBeVisible();
  await expect(summary).toBeVisible();
  await page.getByRole("button", { exact: true, name: "Cancel" }).click();
  await expect(summary).toHaveCount(0);
  expect(await listIssueArtifacts(issue.key)).toHaveLength(held);

  await upload.setInputFiles(await notesFile(testInfo));
  await summary.fill("First review notes");
  await confirmUpload(page);
  await expect(documentRow(page, "notes.md")).toBeVisible();
  const notes = (await listIssueArtifacts(issue.key)).find((one) => one.name === "notes.md");
  expect(notes?.versions?.map((version) => version.summary)).toEqual(["First review notes"]);
});

// SLOW(>=2s): a real upload the history links, and the keyboard tour of the seven presets with
// each tab's box measured, at 1440 px and at 390 px.
//
// The page draws no tabs (the root spec's R3): the row is the views' controls, Documents among
// them (part N's R4), and how many artifacts an issue carries is Documents' list's, not a tab's
// badge. That the live feed refreshes the page's own counts without a reload is proved here on
// the history, in Details.
//
// It is not tagged `@phone`: the row sets 390 px itself, so the iphone project would run the
// same assertions a second time, and no browser row runs twice.
test("an uploaded document is linked from the history and the presets fit every width", async ({
  page,
}, testInfo) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({ project: "OPS", title: "Customer update" });
  await page.goto(`/issues/${issue.key}/activity`);

  // The history is drawn before the upload, so the line below is one the live feed brought and
  // not one the first read already held: without this the upload can land before that read
  // answers, and the row would pass with the feed disconnected. This is what the retired
  // `Artifacts 1` badge reading proved - that the page's own counts move without a reload.
  const rows = historyEntries(page);
  await expect(rows.filter({ hasText: "created the issue" })).toHaveCount(1);

  const name = "cu-update-2026-09-15.md";
  const added = rows.filter({ hasText: `added ${name}` });
  await expect(added).toHaveCount(0);
  const upload = await createIssueArtifact(issue.key, {
    content: "# Draft\n\nHi team, here is this week's update.\n",
    name,
  });

  // The live event feed puts the upload on the open history without a reload.
  await expect(added).toHaveCount(1);
  await page.screenshot({ path: testInfo.outputPath("activity-added-artifact.png") });

  // A second upload under the same name is a new version of the document. A document's versions
  // are its own toolbar's, and the history draws no line for one (the root spec's R15,
  // c-conversation-state), where the Activity list drew `saved <name> v2`: read afresh once
  // Dispatch holds the version, the history still names the document on its one line. It
  // replaces the whole document, so it names the token of the version it replaces.
  await createIssueArtifact(issue.key, {
    content: "# Draft\n\nRevised.\n",
    name,
    precondition: await documentBase(upload.artifact.id),
  });
  await expect
    .poll(
      async () =>
        (await listIssueArtifacts(issue.key)).find((one) => one.name === name)?.versions?.length
    )
    .toBe(2);
  await page.reload();
  await expect(rows.filter({ hasText: "created the issue" })).toHaveCount(1);
  await expect(rows.filter({ hasText: name })).toHaveCount(1);
  await expect(added).toHaveCount(1);

  const viewport = page.viewportSize();
  await page.setViewportSize({ height: viewport?.height ?? 800, width: 1440 });
  const toolbar = presetToolbar(page);
  const toggles = presetToggles(page);
  await expect(toggles).toHaveCount(PRESET_ORDER.length);
  const insideToolbar = async (toggle: Locator) => {
    const [rowBox, box] = await Promise.all([toolbar.boundingBox(), toggle.boundingBox()]);
    expect(rowBox).not.toBeNull();
    expect(box).not.toBeNull();
    expect(box?.x).toBeGreaterThanOrEqual(rowBox?.x ?? 0);
    expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(
      (rowBox?.x ?? 0) + (rowBox?.width ?? 0) + 0.5
    );
  };
  // What the row promises at 1440 px, which is a pointer's width: each toggle is the
  // prototype's tab, 35 px tall (`web/src/features/issue/IssuePresets.tsx`), and no taller than
  // the row it shares. The touch target is read below at the width a finger is what reaches the
  // filters: these seven are not drawn there at all, because below 1280 px the row is one
  // control instead, and that control carries the target.
  const fitsTheRow = async (toggle: Locator, label: string) => {
    const height = (await toggle.boundingBox())?.height ?? 0;
    expect(
      height,
      `the ${label} toggle is ${height} px tall, under the prototype's tab`
    ).toBeGreaterThanOrEqual(32);
    expect(
      height,
      `the ${label} toggle is ${height} px tall, taller than the row of seven`
    ).toBeLessThanOrEqual(48);
  };
  // Every control is reachable from the keyboard, each is inside the row as it takes focus, and
  // each is drawn at the height the row gives it. From 1280 px the row keeps the controls that
  // fit and moves the rest, from its end, into More (part N's R4, root R2); Details, opened here
  // by the history's address, is drawn over the row's end, so the toggles under it stand in More.
  // So the arrow keys walk the toggles drawn on the row, and every other toggle is an item of
  // More's menu, in the row's order. Toggles leave the row from its end, so Documents, its last,
  // drawn on the row means none is in More.
  const shape = await settledState("whether More holds toggles", [
    ["every toggle on the row", presetToggle(page, PRESET_ORDER[PRESET_ORDER.length - 1])],
    ["some toggles in More", moreControl(page)],
  ]);
  let inMore: string[] = [];
  if (shape === "some toggles in More") {
    await moreControl(page).click();
    // Each toggle in it is an item named by its view's word, before the small controls More holds
    // after them in the row's order (`IssuePresets.tsx`'s `ROW_ORDER`), which are items too.
    const items = openMenu(page).getByRole("menuitem");
    await expect(items.first(), "More's menu draws no toggle").toBeVisible();
    // The menu was opened above and draws its items at once, so this list is the menu's.
    inMore = (await items.allTextContents())
      .map((words) => words.replace(/[●\s]+/gu, " ").trim())
      .filter((item) => PRESET_ORDER.some((preset) => item.split(" ")[0] === PRESET_NAMES[preset]));
    await page.keyboard.press("Escape");
    await expect(openMenu(page), "Escape leaves More's menu open").toHaveCount(0);
  }
  const onRow = PRESET_ORDER.filter(
    (preset) => !inMore.some((item) => item.split(" ")[0] === PRESET_NAMES[preset])
  );
  expect(
    [...onRow, ...PRESET_ORDER.filter((preset) => !onRow.includes(preset))],
    "the toggles on the row and then in More's menu are not the row's toggles in their order"
  ).toEqual([...PRESET_ORDER]);
  expect(
    inMore.map((item) => item.split(" ")[0]),
    "More's menu does not hold every toggle the row leaves out"
  ).toEqual(PRESET_ORDER.filter((preset) => !onRow.includes(preset)).map((p) => PRESET_NAMES[p]));
  const [head, ...rest] = onRow;
  const first = presetToggle(page, head);
  await first.focus();
  for (const preset of rest) {
    await page.keyboard.press("ArrowRight");
    const toggle = presetToggle(page, preset);
    await expect(toggle).toBeFocused();
    await insideToolbar(toggle);
    await fitsTheRow(toggle, PRESET_NAMES[preset]);
  }
  await page.keyboard.press("Home");
  await expect(first).toBeFocused();
  await insideToolbar(first);
  await fitsTheRow(first, PRESET_NAMES[head]);

  // At 390 px the row is one control naming the one on, which opens the rest. This is the
  // width a finger is what reaches the filters, so this is where the touch target is read: the
  // one control a reader presses there carries it, and the row fails if it ever loses it. The
  // target is WCAG 2.2's 24 px (2.5.8), not the 44 px floor of today's tabs: the view row is one
  // line at most 51 px tall below 1280 px, 8 px above and below its controls, and each of them
  // is at least 24 px tall (part N's R4, ruling 5, the filter row's rule in `styles.css`).
  await page.setViewportSize({ height: viewport?.height ?? 800, width: 390 });
  // The history is in Details, which its address opens (the root spec's R15) and which on
  // a phone is a sheet over the whole page, so a reader closes it to reach the filters.
  await closeDetails(page);
  await expect(toggles).toHaveCount(0);
  const chooser = presetChooser(page);
  await expect(chooser).toBeVisible();
  const chooserHeight = (await chooser.boundingBox())?.height ?? 0;
  expect(
    chooserHeight,
    `the preset control is ${chooserHeight} px tall at 390 px, under the 24 px a touch needs`
  ).toBeGreaterThanOrEqual(24);
  await chooser.click();
  // Each view's control is a radio of the shared display menu, the one on checked (part D's
  // `IssuePresets.tsx`, `DisplayMenu`), Documents among them (part N's R4).
  await expect(openMenu(page).getByRole("radio")).toHaveCount(PRESET_ORDER.length);
  await page.keyboard.press("Escape");
  await page.setViewportSize({ height: viewport?.height ?? 800, width: viewport?.width ?? 1280 });

  // The upload is a line of the history and nothing else: a document is never a row of the
  // outline (R3), which draws no row naming it. The issue holds nothing else, so the outline is
  // drawn empty, with the page's line saying so once its reads have answered.
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(tree(page)).toHaveCount(1);
  await expect(
    issuePage(page).getByText(EMPTY_STATE_LINES.conversation, { exact: true })
  ).toBeVisible();
  await expect(tree(page).getByText(name)).toHaveCount(0);
  await page.goto(`/issues/${issue.key}/activity`);

  await added.getByRole("link", { name }).click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/${upload.artifact.slug}`);
  await expect(page.getByTestId("artifact-header")).toContainText(name);
});

// The Artifacts tab's badge and its rows' detail lines went with the tab (the root spec's R3):
// Documents' list holds one row per file, whose name is never cut, and a file's versions are
// drawn open on its own page (part N's R2).
test("the node menu lists every file of the issue, and an item's name is not truncated @phone", async ({
  page,
}) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({
    project: "OPS",
    spec: "# Spec\n\nThe issue's own document.\n",
    title: "Counted tab",
  });
  await createIssueArtifact(issue.key, { content: "# Audit\n\nOne more.\n", name: "audit.md" });

  await page.goto(`/issues/${issue.key}/documents`);
  const files = documentsRows(page).filter({
    has: page.getByRole("link", { name: new RegExp(`^${CONTROL_LABELS.download_version}`) }),
  });
  await expect(files).toHaveCount(2);

  // Every row shows its whole name: it wraps where it must rather than truncating. The count of
  // two above waited for both rows, so one read lists them.
  for (const file of await files.all()) {
    const name = file.getByRole("link").first();
    expect(await name.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  }
  await documentLink(page, "audit.md").click();
  // Every version is drawn open, with no control that hides any (part N's R2).
  await expect(
    page.getByRole("region", { exact: true, name: `${FILE_WORDS.versions_for} audit.md` })
  ).toContainText("Version 1");
});

// The reader leaves the document and opens it again without a page load, so the page still holds
// the text it read on the first visit. The second admission reads the text afresh and shows the
// repair; connecting on the cached text would open a socket into a tree outside the schema. The
// count is this document's sockets alone: the issue's own spec holds a socket of its own.
test("an out-of-schema document does not reconnect from cached text", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Do not reconnect from stale text" });
  const upload = await createIssueArtifact(issue.key, {
    content: "before\n",
    name: "cached-repair.md",
  });
  const sockets = countDocumentSockets(page, upload.artifact.id);
  const row = documentRow(page, "cached-repair.md");
  const openDocument = () => documentLink(page, "cached-repair.md").click();

  await page.goto(`/issues/${issue.key}`);
  await openDocumentsList(page, false);
  // A page load would drop this marker, and the page's cached reads with it.
  await page.evaluate(() => Object.assign(window, { __e2eNavMarker: true }));
  await openDocument();
  await expect(documentEditor(page)).toContainText("before");
  await expect.poll(sockets).toBe(1);

  await page.goBack();
  await expect(row).toBeVisible();
  const corrupted = await postAsPage(
    page,
    `/api/v1/artifacts/${upload.artifact.id}/_test/outside-schema`
  );
  expect(corrupted.status()).toBe(204);
  await openDocument();

  await expect(page.getByText("A person decides whether to replace the document")).toBeVisible();
  await expect(documentEditor(page)).toBeHidden();
  expect(await page.evaluate(() => "__e2eNavMarker" in window)).toBe(true);
  expect(sockets()).toBe(1);
});

// ---- from 29111db16c41:packages/dispatch/e2e/keyboard-issue.e2e.ts

test("the issue scope reaches the header controls and the tab chords, and ? lists them under Issue", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keyboard issue" });
  // `t h` is the outline's own chord here, offered where the tree holds a child and no key at
  // all where it holds none (part I's `useTreeKeymap.ts`, its row "the children are one group of
  // rows of the outline"), where the source bound it in the issue's scope from anywhere: so the
  // issue the chord is read on carries a child.
  await createIssue({ parent: issue.key, project: "CORE", title: "A child to move to" });
  const context = await asReader(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    // Conversation's own address, where the outline and its opening are: the issue's own draws
    // Dashboard, which draws no outline. The keymap binds only once sign-in resolves, so the
    // header's title is waited for before a key is pressed.
    await page.goto(presetPath(issue.key, "conversation"));
    await expect(
      page.getByTestId("issue-header").getByRole("heading", { level: 1, name: "Keyboard issue" })
    ).toBeVisible();
    await page.locator("body").focus();
    // The outline opens with the focus on a row of its own and takes it back from whatever holds
    // the page while nothing does, until the reader acts (`IssueTree.tsx`'s opening): so the
    // opening is waited out and the reader acts first - a Shift, which no key of the page binds -
    // and every press below starts from the page itself.
    await expectOpeningLanded(page);
    await page.keyboard.press("Shift");
    await focusThePage(page);
    const header = page.getByTestId("issue-header");
    const priority = listTrigger(page, `Priority of ${issue.key}`);
    const status = listTrigger(header, "Status");

    // p and s reach their own control: two assertions, so a p that focused Status fails.
    await page.keyboard.press("p");
    await expect(priority).toBeFocused();
    await focusThePage(page);
    await page.keyboard.press("s");
    await expect(status).toBeFocused();
    await focusThePage(page);

    // A digit sets P0–P3 through the same write the picker uses, and Shift+P pins through the
    // header's own control. Both are optimistic, so each write is waited for rather than raced,
    // and one reload below carries both: a second one would prove nothing the first does not.
    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await page.keyboard.press("2");
    expect((await patch).postDataJSON()).toEqual({ priority: 2 });
    await expect(priority).toHaveAccessibleName(`Priority of ${issue.key} P2`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 2 });
    await focusThePage(page);

    const pinned = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        new URL(response.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
    );
    await page.keyboard.press("Shift+P");
    // The pin is the overflow menu's action, pressed while the menu is shut (R13).
    await expect(header.locator('[data-issue-action="pin"]')).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect((await pinned).ok()).toBe(true);
    await focusThePage(page);

    await page.reload();
    await expect(priority).toHaveAccessibleName(`Priority of ${issue.key} P2`);
    await expect(header.locator('[data-issue-action="pin"]')).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    // The new load opens the outline on a row of its own again (decision 399), and the reader
    // acts before the focus leaves for the page, as above.
    await expectOpeningLanded(page);
    await page.keyboard.press("Shift");
    await focusThePage(page);

    // l opens the labels popover in Details' Labels row - the listbox itself, not just its
    // trigger (R13).
    await page.keyboard.press("l");
    await expect(page.getByRole("listbox", { name: "Labels options" })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Search or create label" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox", { name: "Labels options" })).toHaveCount(0);
    await focusThePage(page);

    // e edits the title, where every single key is text again: typing "sp0" neither focused
    // Status or the priority nor set P0, and Escape discards the edit.
    await page.keyboard.press("e");
    const titleInput = page.getByLabel("Issue title");
    await expect(titleInput).toBeFocused();
    await page.keyboard.type("sp0");
    await expect(titleInput).toBeFocused();
    await expect(titleInput).toHaveValue(/sp0/);
    await page.keyboard.press("Escape");
    await expect(
      page.getByTestId("issue-header").getByRole("heading", { level: 1, name: "Keyboard issue" })
    ).toBeVisible();
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        priority: 2,
        title: "Keyboard issue",
      });
    await focusThePage(page);

    // t is a chord: the indicator shows it waiting, then the second key picks its target. c is a
    // global shortcut on its own (the create dialog), and completing the chord is not it: `t c`
    // is the conversation, the page with every filter off (the key table). The chord's second
    // key must follow within the keymap's 1000 ms window, so nothing slow sits between the two.
    await page.keyboard.press("t");
    const indicator = page.getByTestId("chord-indicator");
    await expect(indicator).toHaveText(/t/);
    await page.keyboard.press("c");
    await expect(indicator).toHaveCount(0);
    await expect(page.getByRole("dialog", { name: "Create issue" })).toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/conversation$`));
    await expectActivePreset(page, PRESET_NAMES.conversation);
    await page.screenshot({
      path: testInfo.outputPath(`issue-tab-conversation-${testInfo.project.name}.png`),
    });

    // Every chord of the key table opens its target's address (R11, R20): a filter's chord
    // turns it on from any other view and off from its own, `t c` turns every filter off, and
    // the rest open the steps, Documents' list, the history and the collaborators.
    for (const [key, address] of [
      ["k", "verification"],
      ["p", "plan"],
      ["e", "steps"],
      ["d", "decisions"],
      ["a", "documents"],
      ["v", "activity"],
      ["o", "collaborators"],
      ["s", "spec"],
    ] as const) {
      await page.keyboard.press("t");
      await page.keyboard.press(key);
      await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/${address}$`));
    }
    // Pressed from its own filter, the chord turns it off.
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/conversation$`));
    await page.keyboard.press("t");
    await page.keyboard.press("p");
    await page.keyboard.press("t");
    await page.keyboard.press("c");
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/conversation$`));

    // `t h` is the outline's own chord (part I's `useTreeKeymap.ts`), so it is pressed with the
    // outline drawn - every filter off, as it is now - where the source pressed it from the
    // Decisions filter, which draws a tree of its own.
    await page.keyboard.press("t");
    await page.keyboard.press("h");
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/children$`));

    // ? lists the scope as "Issue"; the digits collapse to one 0 – 3 row.
    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog).toBeVisible();
    const issueSection = dialog.getByRole("region", { name: "Issue", exact: true });
    await expect(issueSection).toContainText("Set priority P0–P3");
    await expect(issueSection).toContainText("Focus the status");
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Set priority P0–P3" }).locator("kbd")
    ).toHaveText(["0", "3"]);
    // Each chord is listed under what it does on this page, not under a tab the page no longer
    // has (`web/src/features/issue/useIssueKeymap.ts`'s `CHORDS`): the filters by the row's own
    // names, and the panel, the children and Documents' list as the page names them.
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: `${PRESET_NAMES.conversation}: turn every filter off` })
        .locator("kbd")
    ).toHaveText(["t", "c"]);
    // `t v` is the activity and `t c` the conversation, so Verification takes `k`.
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: `Turn the ${PRESET_NAMES.verification} filter on or off` })
        .locator("kbd")
    ).toHaveText(["t", "k"]);
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: `Turn the ${PRESET_NAMES.plan} filter on or off` })
        .locator("kbd")
    ).toHaveText(["t", "p"]);
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: CONTROL_LABELS.open_steps })
        .locator("kbd")
    ).toHaveText(["t", "e"]);
    // The history takes `t v`, since `t a` opens Documents' list and `l` the labels. Its words
    // are the page's own (`useIssueKeymap.ts`): `/activity` opens Details at the issue's history
    // (R15), as the user docs' address table has it.
    await expect(issueSection).toContainText("Open the issue's history in Details");
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: "Open the issue's history in Details" })
        .locator("kbd")
    ).toHaveText(["t", "v"]);
    await expect(
      issueSection
        .getByRole("listitem")
        .filter({ hasText: "Open the issue's collaborators in Details" })
        .locator("kbd")
    ).toHaveText(["t", "o"]);
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: /\bTree\b/ }),
      "the help still names a Tree"
    ).toHaveCount(0);
    // No row of the help names a tab this page does not have (R21).
    for (const gone of ["Verification tab", "Children tab", "Artifacts tab", "Collaborators tab"]) {
      await expect(
        issueSection.getByRole("listitem").filter({ hasText: gone }),
        `the help still lists "${gone}", which this page has no such thing for`
      ).toHaveCount(0);
    }
    await page.screenshot({
      path: testInfo.outputPath(`issue-shortcut-help-${testInfo.project.name}.png`),
    });
  } finally {
    await context.close();
  }
});

interface OpenedTree {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly seeded: WholeIssueSeed;
}

/** The whole issue seeded, and one signed-in reader's page at 1280 × 900 px that has loaded
 *  nothing yet: for a row whose first load is an address of its own. */
async function seedTreeContext(browser: Browser): Promise<OpenedTree> {
  const seeded = await seedWholeIssue();
  const context = await asReader(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width: 1280 });
  return { context, page, seeded };
}

/** The whole issue, opened by one signed-in reader with the focus on the page itself, which is
 *  where reading mode is. A key pressed before this returns reaches no handler, because the
 *  keymap binds only once sign-in resolves. It asserts only that the page's opening put the focus
 *  on a row of its own and that the focus then left for the page itself (`expectOpeningLanded`,
 *  `focusThePage`): each row below asserts the key or the tree property it is about first, and
 *  `expectTreeDrawn` after it. */
async function openTree(browser: Browser): Promise<OpenedTree> {
  const opened = await seedTreeContext(browser);
  await gotoIssue(opened.page, `/issues/${opened.seeded.key}/conversation`);
  await expectOpeningLanded(opened.page);
  await focusThePage(opened.page);
  return opened;
}

/** The redesigned page and its tree are on the screen, which every row asserts after its own
 *  subject: a page that answers a key but draws no tree fails here. */
async function expectTreeDrawn(page: Page): Promise<void> {
  expect(
    await issuePage(page).count(),
    "the page draws no [data-issue-page] root, so this is not the redesigned issue page"
  ).toBe(1);
  expect(await tree(page).count(), 'the page draws no role="tree" named "Issue tree"').toBe(1);
}

/** The ids of the rows a reader can see, in the order the keys move through them. */
async function visibleIds(page: Page): Promise<string[]> {
  return (await drawnRows(page)).filter((row) => row.visible).map((row) => row.id ?? "<no id>");
}

/** Where the keys have left the reader: the row holding the focus, or the one the tree names with
 *  `aria-activedescendant`. */
async function focusedRow(page: Page): Promise<string | null> {
  // Where the keys left the reader at this instant is what this answers, by the focus or else
  // by the row the tree names: a caller that waits for a row polls this whole function.
  return (await focusedNodeId(page)) ?? (await treeActiveDescendant(page));
}

test("every chord the page bound before the redesign brings a target on screen with the focus in it", async ({
  browser,
}) => {
  // Its slowest run under four workers on 4 CPUs was 35.5 s, on chromium, in builds Job
  // `e2e-rows-slqr6`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(80_000);
  const { context, page, seeded } = await seedTreeContext(browser);
  try {
    // The run `t e` opens Details at, recorded before the page's first load: the issue's steps
    // are the runs in its history, and the whole issue records none. Then the page is opened as
    // `openTree` opens it.
    const newestRun = await putNewestRun(seeded.key);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await focusThePage(page);

    // The filter chords of the key table: `t d`, `t k`, `t s` and `t p`, each turning its filter
    // on from the one before it, and `t c`, which turns every filter off. Each leaves the focus
    // in the outline.
    const chords = [
      { preset: PRESET_NAMES.decisions, second: "d" },
      { preset: PRESET_NAMES.verification, second: "k" },
      { preset: PRESET_NAMES.spec, second: "s" },
      { preset: PRESET_NAMES.plan, second: "p" },
      { preset: PRESET_NAMES.conversation, second: "c" },
    ] as const;
    for (const chord of chords) {
      await focusThePage(page);
      await page.keyboard.press("t");
      await expect(page.getByTestId("chord-indicator")).toHaveText(/t/);
      await page.keyboard.press(chord.second);
      await expect
        .poll(() => activePreset(page), {
          message: `t ${chord.second} does not open ${chord.preset}`,
        })
        .toBe(chord.preset);
      await expectTreeDrawn(page);
      // The tree is a column of its own and may be taller than the screen, which no reading of
      // "every pixel on screen" could pass; the page shows the control it leaves the reader on
      // where a part does not fit (`useIssueKeymap.ts`'s `showPart`), and that control is the
      // tree's one tab stop, so the row it lands on is what is read.
      await expect.poll(() => focusedRow(page)).not.toBeNull();
      const landed = await focusedRow(page);
      expect(
        await onScreen(nodeRow(page, landed ?? "").first()),
        `t ${chord.second} does not bring the row it lands on on screen`
      ).toBe(true);
      expect(
        await focusInside(tree(page)),
        `t ${chord.second} does not put the focus in the outline`
      ).toBe(true);
    }

    // The history, in Details: `t v` opens Details at it and puts the focus in it. The panel it
    // is drawn in is a full-height column, taller than the screen by construction, so what the
    // chord has to bring on screen is the history's own head, where it leaves the focus.
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("v");
    await expect(historyPanel(page)).toBeVisible();
    await expect
      .poll(() => focusInside(historyPanel(page)), {
        message: "t v does not put the focus in the history",
      })
      .toBe(true);
    expect(
      await onScreen(historyPanel(page).getByRole("heading").first()),
      "t v leaves the history off screen"
    ).toBe(true);
    expect(await focusInside(marginSlot(page)), "t v does not put the focus in the panel").toBe(
      true
    );
    await page.keyboard.press("Escape");
    await expect(marginShell(page), "Escape does not close Details").toBeHidden();

    // The steps, in Details: `t e`, the Steps tab's chord on today's page (answer A), opens
    // Details at the issue's steps, the runs in its history, at the newest, which the history
    // brings wholly into Details' view, and puts the focus on it.
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("e");
    await expect(marginShell(page), "t e does not open Details").toBeVisible();
    const newestHead = stepRun(page, newestRun).locator('[data-step-field="task"]');
    await expect(newestHead, "t e does not draw the newest run").toHaveCount(1);
    await expect
      .poll(() => focusInside(stepRun(page, newestRun)), {
        message: "t e does not put the focus in the steps",
      })
      .toBe(true);
    await expect
      .poll(() => whollyInHistoryView(newestHead), {
        message: "t e leaves the steps off screen",
      })
      .toBe(true);
    await page.keyboard.press("Escape");
    await expect(marginShell(page), "Escape does not close Details").toBeHidden();

    // The collaborators, in Details: `t o`. Details is a layer over the page, the identity block
    // included, with a scroll box of its own, so the chord scrolls that box to the row and leaves
    // the page under it where the reader had it.
    await focusThePage(page);
    await page.evaluate(() => window.scrollTo(0, 300));
    const pageTop = await page.evaluate(() => window.scrollY);
    expect(pageTop, "the seeded page is too short to be scrolled under Details").toBeGreaterThan(0);
    await page.keyboard.press("t");
    await page.keyboard.press("o");
    const collaborators = marginSlot(page).locator('[data-details-row="collaborators"]');
    await expect
      .poll(() => focusInside(collaborators), { message: "t o does not put the focus on them" })
      .toBe(true);
    expect(await onScreen(collaborators), "t o leaves the collaborators off screen").toBe(true);
    expect(
      await page.evaluate(() => window.scrollY),
      "t o scrolls the page under Details, which cannot move the row"
    ).toBe(pageTop);
    // Details is the layer over the page, which Escape closes before the page's own Escape
    // does anything else; the chords below are read on the page under it.
    await page.keyboard.press("Escape");
    await expect(marginShell(page), "Escape does not close Details").toBeHidden();

    // The children's group of rows in the outline: `t h` puts the focus on its first row (R12).
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("h");
    await expect
      .poll(
        () =>
          childRows(page)
            .first()
            .evaluate((row) => row === document.activeElement),
        {
          message: "t h does not put the focus on the first row of the children's group",
        }
      )
      .toBe(true);
    expect(await onScreen(childRows(page).first()), "t h leaves the children off screen").toBe(
      true
    );

    // The children's address takes the focus back from whatever holds the page while nothing
    // does, until the reader acts (`IssueTree.tsx`'s landing), so the reader acts first - a
    // Shift, which no key of the page binds - and the focus then leaves for the page for good.
    await page.keyboard.press("Shift");

    // Documents' list: `t a`, the Artifacts tab's chord on today's page, opens it with the
    // focus on its first row, on screen (part N's R4).
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("a");
    await expect(documentsList(page), "t a opens no Documents' list").toBeVisible();
    await expect(
      firstDocumentLink(page),
      "t a does not put the focus on Documents' first row"
    ).toBeFocused();
    expect(
      await onScreen(firstDocumentLink(page)),
      "t a leaves Documents' first row off screen"
    ).toBe(true);
    await expectActiveControl(page, "documents");
    const firstName = await firstDocumentLink(page).innerText();

    // From the row `t a` left the focus on, Enter opens its document in place of the list and of
    // the outline, and Escape - the key table's step after leaving a caret - closes it, back to
    // the list with the focus on that row (part N's R2); Escape on the list then draws the
    // outline again.
    await page.keyboard.press("Enter");
    await expect(
      openedArtifact(page),
      "Enter on Documents' first row opens no document"
    ).toHaveCount(1);
    expect(
      await tree(page).count(),
      "the opened document is not drawn in place of the outline"
    ).toBe(0);
    await page.keyboard.press("Escape");
    await expect(documentsList(page), "Escape does not close the opened document").toBeVisible();
    expect(await openedArtifact(page).count(), "Escape leaves the document drawn").toBe(0);
    await expect(
      documentLink(page, firstName),
      "Escape leaves the focus off the document's row"
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(
      tree(page),
      "Escape on Documents' list does not draw the outline again"
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

test("Escape leaves the caret, then closes a document, then clears the words, then turns every filter off, then leaves the outline", async ({
  browser,
}) => {
  const { context, page, seeded } = await seedTreeContext(browser);
  try {
    const spec = await getArtifact(seeded.specArtifactId);
    const words = "Requirement";
    await gotoIssue(page, `/issues/${seeded.key}/spec?q=${words}`);
    await expectActivePreset(page, PRESET_NAMES.spec);
    await expect(filterBox(page)).toHaveValue(words);

    // A document opened from a chip of the Spec view, with the caret in its text: the caret is
    // left first, and the next Escape closes the document, back to the view and the words the
    // chip was pressed under (part N's R2: a chip's document goes back to the chip).
    const chip = issuePage(page).locator(
      `a[data-row-chip][data-row-reference="dispatch://${seeded.key}/artifact/${seeded.documents.cited}"]`
    );
    await expect(chip, "the Spec view draws no chip for the cited document").toHaveCount(1);
    await chip.click();
    await expect(page).toHaveURL(
      new RegExp(`/issues/${seeded.key}/artifacts/${seeded.documents.cited}$`)
    );
    await expect(openedArtifact(page)).toHaveCount(1);
    const editor = openedArtifact(page).getByRole("textbox", { name: "Document editor" });
    await editor.click();
    await expect
      .poll(() => editor.evaluate((box) => box.contains(document.activeElement)))
      .toBe(true);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => editor.evaluate((box) => box.contains(document.activeElement)))
      .toBe(false);
    await expect(openedArtifact(page), "Escape closed the document with the caret").toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(openedArtifact(page), "Escape does not close the document").toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/spec\\?q=${words}$`));

    // The caret step of the key table is read in the outline, with the words still on: part J's
    // Spec view draws each statement and edits none - Enter on a row of it goes to that node in
    // the conversation (`spec-filter/SpecFilterBody.tsx`) - and the outline is where this page
    // puts a caret in a row (part I's `useTreeKeymap.ts`). What the step proves is the order:
    // Escape takes the caret before it clears the words.
    await gotoIssue(page, `/issues/${seeded.key}?q=${words}`);
    await expectOpeningLanded(page);
    const outlineRow = nodeRow(page, blockNodeId(spec.slug, requirementBlockId(2))).first();
    await outlineRow.focus();
    const caretRow = await focusedRow(page);
    expect(caretRow, "the words draw no row to stand on").not.toBeNull();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the row" })
      .toBe(true);
    await page.keyboard.press("Escape");
    expect(await caretInNode(page), "Escape did not leave the caret").toBe(false);
    expect(await focusedRow(page)).toBe(caretRow);

    // Back to the view with the words on, for the three steps below, standing on a row of it.
    await gotoIssue(page, `/issues/${seeded.key}/spec?q=${words}`);
    await expectActivePreset(page, PRESET_NAMES.spec);
    const row = nodeRow(page, blockNodeId(spec.slug, requirementBlockId(2))).first();
    await row.focus();
    const on = await focusedRow(page);
    expect(on, "the filter draws no row to stand on").not.toBeNull();

    // Then the words: the filter stays on, and the reader stays in the outline.
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/spec$`));
    // The box shuts into its Filter control as its words go (part N's R4: it is drawn while it
    // holds words or has the caret), where the source's box stayed drawn and empty. The control is
    // offered where R4 puts it: on the row, or, at this project's 1280 px where the row does not
    // hold it with the Spec view on, in More's menu, which the reading opens and shuts again by an
    // Escape that is the menu's own.
    await expect(filterBox(page), "the words box is drawn with no words in it").toHaveCount(0);
    await expectRowToolOffered(
      page,
      "filter",
      "the emptied box did not shut into its Filter control, on the row or in More's menu"
    );
    // An Escape that shut More's menu turned nothing off, and left the focus on More: the focus
    // goes back to the row the reader stood on, which the next Escape reads.
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/spec$`));
    await row.focus();
    expect(await focusedRow(page), "the reader is not back on the row they stood on").toBe(on);
    await expectActivePreset(page, PRESET_NAMES.spec);

    // Then the filter: every filter off, with the reader on the same node of the outline, at
    // Conversation's own address (`escape-order.ts`): the issue's own draws Dashboard.
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation$`));
    await expectActivePreset(page, PRESET_NAMES.conversation);
    await expect.poll(() => focusedRow(page), { message: "the reader left the outline" }).toBe(on);

    // Then the outline itself.
    await page.keyboard.press("Escape");
    await expect
      .poll(() => focusedRow(page), { message: "Escape did not leave the outline" })
      .toBe(null);
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation$`));
  } finally {
    await context.close();
  }
});

test("t f filters inside the preset, $mod+Alt+m comments on a selection, and / stays the global search", async ({
  browser,
}) => {
  const { context, page, seeded } = await openTree(browser);
  try {
    // t f filters inside the preset: the filter takes the focus and narrows the rows.
    const before = await visibleIds(page);
    await page.keyboard.press("t");
    await page.keyboard.press("f");
    expect(await filterBox(page).count(), "t f opens no filter").toBe(1);
    await expectTreeDrawn(page);
    expect(await focusInside(filterBox(page)), "t f does not put the focus in the filter").toBe(
      true
    );
    await page.keyboard.type("Requirement 2");
    await expect.poll(async () => (await visibleIds(page)).length).toBeLessThan(before.length);
    const narrowed = (await drawnRows(page)).filter((row) => row.visible && !row.context);
    expect(
      narrowed.filter((row) => !row.text.includes("Requirement 2")).map((row) => row.id),
      "the filter kept rows that do not match what was typed"
    ).toEqual([]);
    // A filter that hides every row meets that, and meets the count above too, so what is left
    // is asserted as well: the row the words name is still drawn.
    expect(
      narrowed.map((row) => row.id),
      "the filter hid every row of the tree, matches included"
    ).not.toEqual([]);

    // `/` is the application's global search, which this page does not shadow.
    await page.keyboard.press("Escape");
    await focusThePage(page);
    await page.keyboard.press("/");
    await expect(page.getByRole("dialog", { name: /search/i })).toBeVisible();
    await page.keyboard.press("Escape");

    // $mod+Alt+m still comments on a selection inside a node's own text, which the editor takes
    // the place of in the row's words (`NodeRow.tsx`'s stage).
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const requirement = nodeRow(page, blockNodeId(specSlug, requirementBlockId(2))).first();
    await requirement.focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the node" })
      .toBe(true);
    await selectTextIn(page, rowWords(requirement), "requirement");
    await page.keyboard.press("ControlOrMeta+Alt+m");
    // What the chord does with part L's box on the page: it marks the selection as a comment in
    // the row's own editor, which is this page's proof of R30 of the root spec. The box at the
    // foot is aimed only by a Reply or an Edit (`IssueComposer.tsx`), never by the editor: it
    // stays as it was, drawn and writing on the issue, with no target line and the issue's own
    // placeholder, and the chord puts no caret in it.
    await expect(
      rowWords(requirement).locator(".mark-comment"),
      "$mod+Alt+m marked no selection in the row's editor"
    ).toHaveCount(1);
    await expect(composer(page), "the box at the foot is not drawn after the chord").toBeVisible();
    await expect(
      composerTarget(page),
      "$mod+Alt+m aimed the box at the foot at the selection"
    ).toHaveCount(0);
    await expect(
      composerField(page),
      "the box at the foot no longer writes on the issue after the chord"
    ).toHaveAttribute("placeholder", CONTROL_LABELS.issue_placeholder);
    await expect(
      composerField(page),
      "$mod+Alt+m put the caret in the box at the foot"
    ).not.toBeFocused();
  } finally {
    await context.close();
  }
});

/**
 * Part L's `seedHistoryTurns` issue, which holds a comment of the reader's own, with a message the
 * Legion daemon of the issue's project writes with no target: it begins a thread the history holds
 * whole, whoever writes in it (`agents-only.ts`). The seed's own `daemon` writes as the session
 * `legion-daemon`, which is no project's daemon (`legion-daemon:<PROJECT>`), so the history holds
 * no turn of it.
 */
async function seedDaemonTurnAndOwnComment() {
  const seeded = await seedHistoryTurns();
  const words = "The daemon moved the review to its next round.";
  const message = await createMessage(
    seeded.key,
    { body: words },
    daemonOf(seeded.key.slice(0, seeded.key.indexOf("-")))
  );
  return { ...seeded, legion: { id: message.id, words } };
}

// Part N's R10 (c-carried; new, for part M): a reply from the history and an edit from a node's
// facts go through part L's box. The Reply of a turn of the thread the Legion daemon began, in
// Details' history (`history-entries.tsx`), aims the box at that turn, and what the box sends is
// Dispatch's reply to the turn, drawn in the history under it. The Edit of Details' facts of the
// row of a comment the reader wrote (`FocusedNodeFacts.tsx`) opens the comment's words in the box,
// and the words the box saves are the comment's new body in Dispatch and in its row.
// SLOW(>=2s): a project, an issue and four posts written, two loads of the issue with Details open,
// and a reply and an edit sent from the box, each read back from Dispatch and from the page.
test("a reply from the history and an edit from a node's facts go through the box", async ({
  browser,
}) => {
  // Not measured in a browser yet: two loads, at the 1.7 s a load that "the filter row is one
  // line at every width" measured (27 loads in 47.0 s), Details opened after each, and two writes
  // from the box each read back from Dispatch; the bound is several times that, for a slow leg.
  test.setTimeout(90_000);
  await phase(browser, seedDaemonTurnAndOwnComment, async (page, seeded) => {
    // A reply from the history: the Reply of the daemon's turn aims the box at the turn.
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await openDetails(page);
    const turn = historyItem(page, seeded.legion.id);
    await expect(
      turn,
      "the history draws no turn of the thread the Legion daemon began"
    ).toContainText(seeded.legion.words);
    await turn.getByRole("button", { exact: true, name: CONTROL_LABELS.reply }).click();
    await expect(
      composerTarget(page),
      "the Reply of the daemon's turn in the history draws no target line in the box"
    ).toContainText(CONTROL_LABELS.replying_to);
    const replyWords = "A reply to the daemon's turn, sent from the box.";
    await sendFromComposer(page, replyWords);
    await expect
      .poll(
        async () =>
          ((await getMessage(seeded.key, seeded.legion.id)).replies ?? [])
            .filter((one) => one.body === replyWords)
            .map((one) => [one.in_reply_to, one.author.kind, one.author.id]),
        {
          message:
            "Dispatch holds the box's words as no reply of the reader's to the daemon's turn",
        }
      )
      .toEqual([[seeded.legion.id, "user", READER]]);
    const sent = ((await getMessage(seeded.key, seeded.legion.id)).replies ?? []).find(
      (one) => one.body === replyWords
    );
    if (sent === undefined) throw new Error("Dispatch holds no reply of the box's words");
    // The thread's replies stand in its list under its first turn (`history-entries.tsx`'s
    // `Entry`).
    const drawn = historyPanel(page)
      .locator(`[data-history-entry="thread:${seeded.legion.id}"]`)
      .locator(`ol [data-history-item="${sent.id}"]`);
    await expect(
      drawn,
      "the history does not draw the reply under the daemon's turn"
    ).toBeVisible();
    await expect(
      drawn,
      "the reply the history draws under the daemon's turn is not the box's words"
    ).toContainText(replyWords);

    // An edit from a node's facts: the Edit of the row of the reader's own comment opens its words
    // in the box, and the box saves the words it is given in their place.
    const facts = await rowFacts(page, seeded.key, seeded.own.id);
    await facts
      .locator("[data-focused-controls]")
      .getByRole("button", { exact: true, name: CONTROL_LABELS.edit })
      .click();
    await expect(
      composerTarget(page),
      "the Edit of the facts of the reader's comment draws no editing line in the box"
    ).toContainText(CONTROL_LABELS.editing);
    await expect(
      composerField(page),
      "the box does not hold the words of the comment whose Edit was pressed"
    ).toHaveValue(seeded.own.words);
    const edited = "The reader's comment, as its writer rewrote it in the box.";
    await sendFromComposer(page, edited);
    await expect
      .poll(
        async () =>
          (await listComments(seeded.key))
            .filter((one) => one.body === edited)
            .map((one) => one.id),
        { message: "Dispatch does not hold the saved words as the reader's comment's body alone" }
      )
      .toEqual([seeded.own.id]);
    await expect(
      rowWords(nodeRow(page, seeded.own.id).first()),
      "the row of the reader's comment does not draw its new words"
    ).toHaveText(edited);
  });
});

// ---- from 750e2716:packages/dispatch/e2e/live-socket.e2e.ts

const bob = { actor: { id: "bob", kind: "session" as const }, as: "agent" as const };

/** Waits until the page holds one open live socket and its event feed has started on it. */
async function untilFeedStarts(sockets: LiveSockets): Promise<void> {
  await expect.poll(() => sockets.open.size).toBe(1);
  await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
}

function trackApiRequests(page: Page): Set<Request> {
  const pending = new Set<Request>();
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.startsWith("/api/")) pending.add(request);
  });
  const settled = (request: Request) => pending.delete(request);
  page.on("requestfailed", settled);
  page.on("requestfinished", settled);
  return pending;
}

async function waitForReads(pending: ReadonlySet<Request>): Promise<void> {
  await expect.poll(() => pending.size).toBe(0);
}

/** What a recorded read path carries in place of the issue's key, so that two pages, each
 *  reading an issue of its own, compare as lists. */
const ISSUE_PATH = "/api/v1/issues/<issue>";

/** The reads the issue page makes for itself at its first load. A window that counts
 *  what an event costs a page opens only after these have gone out, since they are the page's
 *  own lazy first reads and not the event's doing. */
const FIRST_ISSUE_READS = [`${ISSUE_PATH}/comments`, `${ISSUE_PATH}/asks`, `${ISSUE_PATH}/events`];

/** Every read the page makes of the one issue `key` names, in order, as the request's pathname
 *  with that key replaced by `<issue>`. Reads of anything else are left out: the agent list, the
 *  inbox and the reader's own state are not what a comment on this issue invalidates, so a
 *  periodic one of those landing inside one page's window and outside another's would make two
 *  equal pages count differently. The query string is dropped because it names the page's own
 *  issue's rows - an incremental event read asks for the ids it is missing - which differ
 *  between two pages by construction and would read as different reads. */
function trackIssueReads(page: Page, key: string): string[] {
  const reads: string[] = [];
  const prefix = `/api/v1/issues/${key}`;
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (pathname === prefix || pathname.startsWith(`${prefix}/`)) {
      reads.push(`${ISSUE_PATH}${pathname.slice(prefix.length)}`);
    }
  });
  return reads;
}

/** Leaves the page in the state a counting window needs: its own first reads of the issue have
 *  gone out, and nothing it started is still in flight. */
async function untilIssueReadsSettle(
  reads: readonly string[],
  pending: ReadonlySet<Request>
): Promise<void> {
  for (const read of FIRST_ISSUE_READS) await expect.poll(() => reads).toContain(read);
  await waitForReads(pending);
}

/** How many of `CATCH_UP_READS_MS` a counting window holds. The Steps section's catch-up
 *  (`useCatchUp` in `StepsTab.tsx`, whose times these are, read rather than copied) reads the
 *  issue's `/steps` at once and again at each of those times after its start: reads the page
 *  makes anyway, so both windows hold the same ones. Each window opens after the read at once and
 *  before the first timed read (`untilCatchUpStarts`), holds the reads at the first two times
 *  (`untilCatchUpReadsPass`), and closes before the third can go out. Those times pass on the
 *  page's own clock, which the row holds from before the page loads (`holdClock`) and moves
 *  itself, so where a window opens and closes does not hang on how long the page takes to load or
 *  Dispatch takes to answer. */
const CATCH_UP_READS_WAITED = 2;

/** How far `runClockUntil` runs a held clock at each of its turns while the page draws what an
 *  event brought into an open window: a frame, which fires TanStack's zero-delay delivery and the
 *  frame a draw waits on, and passes the event feed's batch (`BATCH_WINDOW_MS`) in seven turns.
 *  A turn takes at least `REAL_STEP_MS` of real time (`keyed-writes.ts`), so a draw that takes
 *  the whole of an expect's 15 s spends at most 2.4 s of the page's clock, and the window still
 *  closes before the catch-up's third read. */
const HELD_DRAW_STEP_MS = 16;

/** How far the row moves a page's held clock at each turn of its load until History is drawn
 *  (`untilCatchUpStarts`): it passes React's 300 ms hold of a Suspense boundary's reveal, where
 *  that hold applies, in six turns, and it is a small part of the catch-up's first time, which is
 *  the most a turn taken after the catch-up's start can spend of it. Each turn waits twice this in
 *  real time, so through the load the page's clock runs at most half as fast as real time: a
 *  deadline the page keeps on it is never shorter than its own length in real time, and
 *  `HISTORY_MOUNT_BOUND_MS` of it takes at least twice as long in real time. */
const LOAD_STEP_MS = 50;

/** How much of the page's clock its load may spend before History is drawn: past it the row
 *  fails there, and says so, rather than at a wait further on. */
const HISTORY_MOUNT_BOUND_MS = 5_000;

/** Holds the page's clock still from before it loads: call it before the page's `goto`.
 *  `install` fakes the page's timers and leaves them running at real speed (`Clock` in
 *  playwright-core's `types.d.ts`), and `pauseClock` stops them, here on the blank page before the
 *  load, where no timer is armed for its second's lead to fire. Playwright's clock is the
 *  context's, and the document the `goto` loads replays every call made on it, so the page starts
 *  with its clock standing still: no page timer fires but those the row's `runFor` reaches. */
async function holdClock(page: Page): Promise<void> {
  await page.clock.install();
  await pauseClock(page);
}

/** Where a counting window opens: the page's own time then, on its held clock, and the index in
 *  the page's reads of the first read of the issue the window holds. */
interface CountingWindow {
  readonly at: number;
  readonly from: number;
}

/** Moves the page's held clock (`holdClock`) through its load, and opens a counting window once
 *  the page has loaded (`loaded`, the row's own waits), its first reads of the issue have settled
 *  and its catch-up's read at once has answered. A held clock fires no timer of its own accord,
 *  and the load can wait on page timers: React can hold a Suspense boundary's reveal until 300 ms
 *  of the page's clock after its fallback showed (`FALLBACK_THROTTLE_MS` in react-dom), and
 *  the issue page loads behind one, in two lazy modules (`IssuePage` in `app.tsx`, and
 *  `IssueOutlinePage` in `features/issue-page/IssuePage.tsx`). So the clock moves `LOAD_STEP_MS`
 *  at a turn until History is drawn, and a History not drawn within `HISTORY_MOUNT_BOUND_MS`
 *  fails the row. The catch-up is History's (`useCatchUp` in `IssueHistory.tsx`) and arms no timer
 *  before History renders; but History renders into a stage of its own, which joins the page a
 *  commit or more later (`DetailsSlot` in `slots/details.tsx`), so those turns also end once the
 *  catch-up's read at once reaches this process. Both are looked for before each turn, so only
 *  the turns taken between the catch-up's start and the look that sees it spend its first time,
 *  and spending it would take forty of them, each a tenth of a second or more of real time. From
 *  there the clock moves a millisecond at a turn (`runClockUntil`), which fires TanStack's
 *  zero-delay delivery of each answer (`systemSetTimeoutZero` in query-core's
 *  `timeoutManager.js`): a page that takes thirty turns to settle has spent 30 ms. The window
 *  opens with the clock standing still, where the count of `/steps` reads says whether the
 *  catch-up's first timed read is out. */
async function untilCatchUpStarts(
  page: Page,
  reads: readonly string[],
  pending: ReadonlySet<Request>,
  loaded: () => Promise<void>
): Promise<CountingWindow> {
  const steps = () => reads.filter((read) => read === `${ISSUE_PATH}/steps`).length;
  for (let spent = 0; ; spent += LOAD_STEP_MS) {
    // One instant's answer is what this look reads, and either answer is safe: a History not yet
    // drawn costs one more turn, and one drawn, or a catch-up already started, ends the turns.
    if (steps() > 0 || (await historyPanel(page).count()) > 0) break;
    expect(
      spent,
      `the History panel was not drawn within ${HISTORY_MOUNT_BOUND_MS} ms of the page's clock`
    ).toBeLessThan(HISTORY_MOUNT_BOUND_MS);
    await page.clock.runFor(LOAD_STEP_MS);
    // Real time between turns, so the page's main thread runs what the turn fired before the next
    // look, and the held clock never runs ahead of the page that reads it.
    await page.waitForTimeout(2 * LOAD_STEP_MS);
  }
  await runClockUntil(
    page,
    (async () => {
      await loaded();
      await untilIssueReadsSettle(reads, pending);
      await expect
        .poll(steps, { message: "the Steps section's catch-up made no read at once" })
        .toBeGreaterThanOrEqual(1);
      await waitForReads(pending);
    })(),
    1
  );
  expect(steps(), "the Steps section's catch-up read again before the window opened").toBe(1);
  return { at: await page.evaluate(() => Date.now()), from: reads.length };
}

/** Runs the page's held clock from the window's opening to each of the first
 *  `CATCH_UP_READS_WAITED` of `CATCH_UP_READS_MS` in turn, and waits at each until the catch-up's
 *  read at that time has gone out and answered, running the clock a millisecond at a time while
 *  it waits for a read the refresh scheduler sends only once the read before it has settled
 *  (`ownQuery` in `api/query-refresh.ts`). The catch-up started before the window opened, so each
 *  run reaches its timer; and its first timed read was not out when the window opened, so it
 *  started less than the first of those times before. Answers the page time the window must close
 *  before: the earliest the read after the last one waited for can go out. */
async function untilCatchUpReadsPass(
  page: Page,
  reads: readonly string[],
  pending: ReadonlySet<Request>,
  opened: CountingWindow
): Promise<number> {
  const steps = () =>
    reads.slice(opened.from).filter((read) => read === `${ISSUE_PATH}/steps`).length;
  for (const [index, ms] of CATCH_UP_READS_MS.slice(0, CATCH_UP_READS_WAITED).entries()) {
    await page.clock.runFor(opened.at + ms - (await page.evaluate(() => Date.now())));
    await runClockUntil(
      page,
      (async () => {
        await expect
          .poll(steps, { message: `the Steps section's catch-up made no read at ${ms} ms` })
          .toBeGreaterThan(index);
        await waitForReads(pending);
      })(),
      1
    );
  }
  return opened.at + CATCH_UP_READS_MS[CATCH_UP_READS_WAITED] - CATCH_UP_READS_MS[0];
}

/** The quiet that ends a counting window, the same on both pages: 1.5 s of the page's held clock
 *  once the event's change is drawn, through every frame and timer a read the event still owes
 *  can wait on - such a read goes out in the frame after the event, or once the event feed's
 *  batch and the refresh scheduler's hold of at most `MIN_REFETCH_INTERVAL_MS`
 *  (`api/query-refresh.ts`) have passed - and then half a second of real time for a request sent
 *  in that run to reach this process, which the page's clock cannot carry it to. */
async function untilWindowQuiet(page: Page): Promise<void> {
  await page.clock.runFor(1_500);
  // Real time for a request the page sent in that run to reach this process, which the page's
  // held clock cannot carry it to: the window's reads are counted as they reach it.
  await page.waitForTimeout(500);
}

/** Every document the page fetched for itself, in order: its first load and every reload after
 *  it. The `load` event is not that count - Playwright's Firefox fires one for the page's initial
 *  `about:blank`, Chromium none - while a reload is a navigation request of the main frame in
 *  every engine. */
function trackDocumentLoads(page: Page): string[] {
  const loaded: string[] = [];
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      loaded.push(request.url());
    }
  });
  return loaded;
}

// The page rotates before it has seen any event, so its event feed resumes from the sign-in
// check's head: the change committed while the next socket waits arrives on it, and the
// rotation costs no read of the issue beyond what that change costs a page with no rotation
// (the control). Reads of the issue are what the title claims and all this row counts; a
// request to any other route is outside both.
// Each window counts that page's reads of its own issue, by path: a count of every `/api/`
// request counts two different things, since the control's window holds its own lazy first reads
// of `/comments` and `/asks?state=all` and a periodic `/api/v1/agents`, which no comment event
// invalidates, while the rotating page made those reads long before its own window opened. So
// both windows open only once that page's own first reads have gone out and settled, and the two
// lists are compared read for read.
// The rotating page's window opens at the rotation's close, so every read of the issue the
// rotation causes is in it, those the page makes while its next socket is held among them. The
// catch-up reads of the history's runs - Details is open at `/activity` - are no extra read, and
// both windows hold the same ones (`CATCH_UP_READS_WAITED`). The rotating page rotates at once,
// before it has seen any event, the page's own read mark among them. A `/steps` read that a
// rotation or an event starts - a History drawn again at the rotation's close or at the next
// socket's open, a catch-up started again - is one more in its window, so the row fails on it.
// SLOW(>=2s): two pages load, each on a held clock the row moves through the load, and each holds
// a counting window open while Dispatch answers the catch-up's reads and carries a comment to it.
// The catch-up's seconds are run on the page's clock rather than waited out, but the loads and
// those answers take real time.
// Both tags in the title are what select this row: `@phone` puts it in `iphone`, and `@firefox`
// in `firefox`, which takes rows by title tag rather than by file name. The rotation's faults
// this row reads are those of these two projects, so the row keeps both.
test("a rotation loses no event and makes no extra read of the issue @phone @firefox", async ({
  browser,
}) => {
  // The row moves each page's held clock through its load in steps, so its real time is the
  // steps' and Dispatch's, not the page's. Its slowest run measured alone on 2 CPUs took 40.5 s.
  // Its slowest run under four workers on 4 CPUs was 66 s, on firefox, in builds Job
  // `e2e-rows-6bw2n`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(140_000);
  await createProject({ key: "CORE", name: "Core" });
  const baselineIssue = await createIssue({ project: "CORE", title: "Comment request control" });

  const alice = await asReader(browser, "alice");
  try {
    const control = await alice.newPage();
    const controlPending = trackApiRequests(control);
    const controlReads = trackIssueReads(control, baselineIssue.key);
    const controlSocket = control.waitForEvent("websocket", isLiveSocket);
    await holdClock(control);
    await control.goto(`/issues/${baselineIssue.key}/activity`);
    // Opened as the rotating page's window is below, so both hold the reads the page makes anyway.
    const controlWindow = await untilCatchUpStarts(
      control,
      controlReads,
      controlPending,
      async () => {
        // The title is drawn as the page's heading and again as a fact of the focused node
        // (the root spec's R12): the page has loaded when its heading says it.
        await expect(
          control.getByRole("heading", { exact: true, name: "Comment request control" })
        ).toBeVisible();
        await controlSocket;
      }
    );
    const controlCatchUpDue = await untilCatchUpReadsPass(
      control,
      controlReads,
      controlPending,
      controlWindow
    );
    const controlComment = await createComment(
      baselineIssue.key,
      { body: "Control comment request count" },
      bob
    );
    await runClockUntil(
      control,
      expect(
        control.locator(`a[href="/issues/${baselineIssue.key}/comments/${controlComment.id}"]`)
      ).toBeVisible(),
      HELD_DRAW_STEP_MS
    );
    await untilWindowQuiet(control);
    expect(
      await control.evaluate(() => Date.now()),
      "the control's window closed after the Steps catch-up's next read"
    ).toBeLessThan(controlCatchUpDue);
    const expectedReads = controlReads.slice(controlWindow.from).sort();
    await control.close();

    const issue = await createIssue({ project: "CORE", title: "Rotation target" });
    const page = await alice.newPage();
    const pending = trackApiRequests(page);
    const reads = trackIssueReads(page, issue.key);
    const sockets = watchLiveSockets(page);
    let holdReconnect = false;
    let held: WebSocketRoute | undefined;
    const reconnectReleased = Promise.withResolvers<void>();
    await page.routeWebSocket(
      (url) => url.pathname === "/ws/live",
      async (route) => {
        if (holdReconnect) {
          held = route;
          await reconnectReleased.promise;
          connect(route);
          return;
        }
        connect(route);
      }
    );
    await holdClock(page);
    const first = page.waitForEvent("websocket", isLiveSocket);
    await page.goto(`/issues/${issue.key}/activity`);
    const rotationWindow = await untilCatchUpStarts(page, reads, pending, async () => {
      await expect(
        page.getByRole("heading", { exact: true, name: "Rotation target" })
      ).toBeVisible();
      await expect(historyPanel(page)).toBeVisible();
      await first;
      await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
    });

    expect(sockets.received).not.toContain("event");
    holdReconnect = true;
    await rotateLiveSockets();
    // A rotation's close opens the next socket at once, on no page timer (`lost` in
    // `api/live-socket.ts`), so the held clock does not hold it.
    await expect.poll(() => held !== undefined).toBe(true);
    const catchUpDue = await untilCatchUpReadsPass(page, reads, pending, rotationWindow);
    const comment = await createComment(issue.key, { body: "Committed while rotation waits" }, bob);
    await expect(page.getByTestId("connection-pill")).toHaveCount(0);

    reconnectReleased.resolve();
    await expect.poll(() => sockets.received).toContain("event");
    await runClockUntil(
      page,
      expect(page.locator(`a[href="/issues/${issue.key}/comments/${comment.id}"]`)).toBeVisible(),
      HELD_DRAW_STEP_MS
    );
    await expect(page.getByTestId("connection-pill")).toHaveCount(0);
    await untilWindowQuiet(page);
    expect(
      await page.evaluate(() => Date.now()),
      "the rotation's window closed after the Steps catch-up's next read"
    ).toBeLessThan(catchUpDue);
    // Read for read, sorted, so a failure names the read that differs rather than a count.
    expect(reads.slice(rotationWindow.from).sort()).toEqual(expectedReads);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a cold load in WebKit and in Firefox with the page's first live socket held open
// through it, which each engine then has to replay the missed change on.
// Off the pull-request lane: `main`'s source row in `live-socket.e2e.ts` runs there, and the
// lane's real-stack budget (`e2e/__tests__/pull-request-lane.test.ts`) has no room for this copy.
test("a change committed while the page loads is shown without a reload", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Before the page load" });

  const alice = await asReader(browser, "alice");
  try {
    const page = await alice.newPage();
    const pending = trackApiRequests(page);
    let held: WebSocketRoute | undefined;
    const firstSocketReleased = Promise.withResolvers<void>();
    const loaded = trackDocumentLoads(page);
    await page.routeWebSocket(
      (url) => url.pathname === "/ws/live",
      async (route) => {
        held = route;
        await firstSocketReleased.promise;
        connect(route);
      }
    );

    await page.goto(`/issues/${issue.key}/conversation`);
    // The title is the page's heading; the focused node's facts draw it a second time.
    await expect(
      page.getByRole("heading", { exact: true, name: "Before the page load" })
    ).toBeVisible();
    await expect.poll(() => held !== undefined).toBe(true);
    await waitForReads(pending);

    await patchIssue(issue.key, { title: "Committed during the page load" }, bob);
    const opened = page.waitForEvent("websocket", isLiveSocket);
    firstSocketReleased.resolve();
    await opened;

    await expect(
      page.getByRole("heading", { exact: true, name: "Committed during the page load" })
    ).toBeVisible({ timeout: 5_000 });
    expect(loaded).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("a first live socket opening without a change makes no API request", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Quiet page load" });
  // The reader has read this issue through its head already. The outline's end is on screen the
  // moment an empty issue loads, and a second there writes an unread issue's read mark
  // (`IssueReadMark.tsx`): a change of the reader's state, whose own event the opening socket
  // then delivers and the page reads the state back for. That is the reader reading, not the
  // socket's open, so the seed leaves the mark nothing to write, and the open is the one thing
  // left that could cause a request.
  const [head] = await getIssueEvents(issue.key, { limit: 1, order: "desc" });
  await putIssueState(issue.key, { last_read_seq: head?.seq ?? 0 }, { login: "alice" });

  const alice = await asReader(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchApiRequests(page);
    const sockets = watchLiveSockets(page);
    let held: WebSocketRoute | undefined;
    const firstSocketReleased = Promise.withResolvers<void>();
    await page.routeWebSocket(
      (url) => url.pathname === "/ws/live",
      async (route) => {
        held = route;
        await firstSocketReleased.promise;
        connect(route);
      }
    );
    // Nothing writes the reader's state on this load: a mark written here would be a change.
    const stateWrites: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PUT" &&
        new URL(request.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
      ) {
        stateWrites.push(request.postData() ?? "");
      }
    });

    await page.goto(`/issues/${issue.key}/conversation`);
    // The title is the page's heading; the focused node's facts draw it a second time.
    await expect(page.getByRole("heading", { exact: true, name: "Quiet page load" })).toBeVisible();
    await expect.poll(() => held !== undefined).toBe(true);
    // The load is over once nothing has been in flight for the recorded baseline's window, not at
    // the first moment nothing is: the outline's one batched read of the names its references
    // cite goes out only after each of the tree's reads has answered (`useIssueTree.ts`), so the
    // reads can all be in for a moment before it is sent, and a count started then would take it
    // for the open's own (`reference-targets?ref=dispatch://CORE-1`).
    await expectLoadSettled(traffic);
    traffic.reset();
    firstSocketReleased.resolve();
    // The socket opened and the feed started on it, so the quiet below is the open's own.
    await untilFeedStarts(sockets);
    // One second of real quiet. A read the open itself causes goes out in the same tick as the
    // `events_start` awaited above, so this window is many frames past it. The page's clock
    // cannot stand in for it: a jump long enough to be worth making also fires the shell's own
    // credential poll (15 s, `features/credentials/pending.ts`), a read on a cadence of its own
    // that this row does not count.
    await page.waitForTimeout(1_000);
    expect(stateWrites, "the load wrote the reader's state of an issue they had read").toEqual([]);
    expect(
      traffic.requests.map(({ method, path }) => `${method} ${path}`),
      "the first live socket's open sent requests under /api/"
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

// ---- from 750e2716:packages/dispatch/e2e/live.e2e.ts

/** A person writing on the issue, whose message is a node of the outline (the root spec's R1): an
 *  agent's message no person took part in is the history's, in Details (R15). */
const carol = { login: "carol" };

// ---- from 750e2716:packages/dispatch/e2e/phone-landing.e2e.ts

const session = {
  actor: { kind: "session" as const, id: "e2e-phone-landing" },
  as: "agent" as const,
};

// The panel's list of the conversation, which these rows held to opening on its newest message
// whichever of its reads answered last, is gone (the root spec's R14): the conversation is the
// outline, read from the same three reads, and what a phone reader must have on the first screen
// of it is the question that waits on them (R6), clear of the line to write in at the foot (R16).
// These rows hold that landing to the same three orders and the same failure and absence the
// list's rows held its own landing to. The issue's own read carries its open questions
// (`tree-drafts.ts`'s `addAsks`), so a question waiting on the reader is drawn even while the
// asks read has failed or not answered, and the reader lands on it then too.

/** Seeds project CORE and an issue titled `title` whose conversation holds an open question
 *  waiting on its person, a root comment a person wrote, and nine messages an agent wrote. */
async function seedConversation(title: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title });
  const question = await createAsk(
    issue.key,
    { question: "Which landing should the reader get?" },
    session
  );
  await createComment(issue.key, { body: "A root comment under the ask" });
  for (let index = 0; index < 9; index += 1) {
    await createMessage(issue.key, { body: `Agent message ${index}` }, session);
  }
  return { issue, question };
}

/** The three reads the outline's conversation is built from, under the keys the page reads them
 *  by: the asks, the comments, the messages. */
const READS = ["asks", "comments", "messages"] as const;

/** Matches the outline's read `read` for `issueKey`. */
function conversationRead(issueKey: string, read: (typeof READS)[number]): (url: URL) => boolean {
  return (url) => url.pathname === `/api/v1/issues/${issueKey}/${read}`;
}

/** The question's row in the outline. */
function questionRow(page: Page, askId: string): Locator {
  return nodeRow(page, askId).first();
}

/** A new page in `context` at the iPhone 13 viewport the landing fault was measured at
 *  (`IPHONE_13`), below the 390x844 `phone` layout `phone-conversation.e2e.ts` uses. */
async function openPhonePage(context: BrowserContext): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize(IPHONE_13);
  return page;
}

/** Waits until `row` has finished rendering: visible, then its rect unchanged over 10 consecutive
 *  frames, sampled in the page. It only samples: nothing here scrolls, focuses, taps or hovers,
 *  so where the page put the row is where it is measured. */
async function settle(row: Locator, label: string): Promise<void> {
  await expect(row, `${label}: the question's row`).toBeVisible({ timeout: 20_000 });
  // The page function waits in the page until the row holds still or its deadline passes, so
  // the answer is that wait's own verdict.
  const never = await row.evaluate((element) => {
    const { promise, resolve } = Promise.withResolvers<string | null>();
    const deadline = Date.now() + 20_000;
    let last = "";
    let unchanged = 0;
    const sample = () => {
      const rect = JSON.stringify(element.getBoundingClientRect());
      unchanged = rect === last ? unchanged + 1 : 0;
      last = rect;
      if (unchanged >= 10) resolve(null);
      else if (Date.now() > deadline) resolve(last);
      else requestAnimationFrame(sample);
    };
    sample();
    return promise;
  });
  if (never !== null) {
    throw new Error(`${label}: the question's row never held still within 20 s (last ${never})`);
  }
}

/** One-shot: the question's row starts inside the first screen and ends at or above the top of
 *  the box at the foot of the screen, part L's line to write in (`IssueComposer.tsx`), so the box
 *  covers none of it: its source's measure against that line, read as L's `clearOfBox` reads a
 *  row against the box, to the top of its `section` as it is drawn now. */
async function expectQuestionInView(page: Page, row: Locator, label: string): Promise<void> {
  // Every caller settled the row first, visible and still, so its card is drawn and has a box.
  const box = await row.locator("[data-node-card]").first().boundingBox();
  // Every caller stands on Conversation's address, where the box at the foot is drawn at rest
  // (`useComposerShown`), so it has a box once the row has one.
  const foot = await composer(page).boundingBox();
  const view = await page.evaluate(() => ({ height: window.innerHeight, scrollY: window.scrollY }));
  if (box === null) throw new Error(`${label}: expected the question's row to have a box`);
  if (foot === null) throw new Error(`${label}: expected the box at the foot to have a box`);
  const where = `the question at ${JSON.stringify(box)}, the box at the foot at ${JSON.stringify(foot)}, the viewport ${view.height} tall at window.scrollY ${view.scrollY}`;
  expect(
    box.y >= 0 && box.y < view.height,
    `${label}: the question is off the first screen: ${where}`
  ).toBe(true);
  expect(
    box.y + box.height <= foot.y + 1,
    `${label}: the question ends under the top of the box at the foot: ${where}`
  ).toBe(true);
}

/** Opens the conversation on a fresh page with `last` held until the other two reads have
 *  answered and the page has had time to draw what they brought, then lets `last` answer. */
async function openWithReadLast(
  context: BrowserContext,
  issueKey: string,
  last: (typeof READS)[number]
): Promise<Page> {
  const page = await openPhonePage(context);
  const held: Route[] = [];
  let released = false;
  const heldRead = conversationRead(issueKey, last);
  const hold = async (route: Route) => {
    if (released) await route.continue();
    else held.push(route);
  };
  await page.route(heldRead, hold);
  const answered = READS.filter((read) => read !== last).map((read) =>
    page.waitForEvent("requestfinished", {
      predicate: (request) => conversationRead(issueKey, read)(new URL(request.url())),
    })
  );
  await page.goto(`/issues/${issueKey}/conversation`);
  await Promise.all(answered);
  await expect.poll(() => held.length).toBeGreaterThanOrEqual(1);
  // No in-page signal says the page has drawn the partial data, so this fixed margin - two
  // macrotasks, two frames and 300 ms - is the defended choice.
  await page.evaluate(async () => {
    for (let i = 0; i < 2; i++) {
      const turn = Promise.withResolvers<void>();
      setTimeout(turn.resolve, 0);
      await turn.promise;
    }
    for (let i = 0; i < 2; i++) {
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await frame.promise;
    }
    const margin = Promise.withResolvers<void>();
    setTimeout(margin.resolve, 300);
    await margin.promise;
  });
  // The held reads answer before the handler goes, which would otherwise hand them on itself.
  released = true;
  for (const route of held) await route.continue();
  await page.unroute(heldRead, hold);
  return page;
}

// SLOW(>=2s): three opens, each a fresh page, each holding the 300 ms margin the partial-data
// state has no in-page signal for.
// Off the pull-request lane: `main`'s source row in `phone-landing.e2e.ts` runs there, and the
// lane's real-stack budget (`e2e/__tests__/pull-request-lane.test.ts`) has no room for this copy.
test("on a phone, the conversation opens with its open question in view whichever read answers last @phone", async ({
  browser,
}) => {
  const { issue, question } = await seedConversation("Landing on the open question");
  const alice = await asReader(browser, "alice");

  try {
    let page: Page | undefined;
    for (const last of READS) {
      const label = `${last} answering last`;
      await page?.close();
      page = await openWithReadLast(alice, issue.key, last);
      await settle(questionRow(page, question.id), label);
      await expectQuestionInView(page, questionRow(page, question.id), label);
    }
  } finally {
    await alice.close();
  }
});

// A failed asks read leaves the question the issue's own read carries, and the reader lands on it;
// a refetch that then brings the asks keeps them there. The refetch is TanStack Query's own on
// focus: the `visibilitychange` this row dispatches on `document` bubbles to `window`, where its
// focusManager listens, and a read in error holds no data, so it is fetched again.
test("on a phone, a conversation whose asks read failed opens on its open question, and a refetch keeps it there @phone", async ({
  browser,
}) => {
  const { issue, question } = await seedConversation("Landing after a failed read");
  const alice = await asReader(browser, "alice");

  try {
    const page = await openPhonePage(alice);
    const asksRead = conversationRead(issue.key, "asks");
    let failing = true;
    let failed = 0;
    await page.route(asksRead, async (route) => {
      if (!failing) {
        await route.continue();
        return;
      }
      failed += 1;
      await route.fulfill({
        body: JSON.stringify({ code: "SERVER_ERROR", error: "boom" }),
        contentType: "application/json",
        status: 500,
      });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(tree(page)).toBeVisible();
    // The app's own retries of the asks read fail too before the page settles on its failure.
    await expect.poll(() => failed, { timeout: 15_000 }).toBeGreaterThanOrEqual(3);
    await settle(questionRow(page, question.id), "with the asks read failed");
    await expectQuestionInView(page, questionRow(page, question.id), "with the asks read failed");

    failing = false;
    const answered = page.waitForResponse(
      (response) => asksRead(new URL(response.url())) && response.status() === 200
    );
    await page.evaluate(() =>
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
    );
    await answered;
    await settle(questionRow(page, question.id), "after the refetch");
    await expectQuestionInView(page, questionRow(page, question.id), "after the refetch");
  } finally {
    await alice.close();
  }
});

// A reader who leaves the conversation while it is still being read was never in it, so coming
// back is a first open, not a return to a place: they land on the question, which they had on the
// first screen before the asks read answered too.
test("on a phone, a reader who leaves the conversation while it loads lands on its open question when they come back @phone", async ({
  browser,
}) => {
  const { issue, question } = await seedConversation("Leaving while it loads");
  const alice = await asReader(browser, "alice");

  try {
    const page = await openPhonePage(alice);
    const asksRead = conversationRead(issue.key, "asks");
    const held: Route[] = [];
    await page.route(asksRead, (route) => {
      held.push(route);
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect.poll(() => held.length).toBeGreaterThanOrEqual(1);
    await settle(questionRow(page, question.id), "before the asks read answers");
    await expectQuestionInView(
      page,
      questionRow(page, question.id),
      "before the asks read answers"
    );

    await openIssueAddress(page, "activity");
    const answered = page.waitForResponse(
      (response) => asksRead(new URL(response.url())) && response.status() === 200
    );
    for (const route of held) await route.continue();
    await page.unroute(asksRead);
    await answered;

    await openIssueAddress(page, "conversation");
    await settle(questionRow(page, question.id), "back on the conversation");
    await expectQuestionInView(page, questionRow(page, question.id), "back on the conversation");
  } finally {
    await alice.close();
  }
});

// ---- from 750e2716:packages/dispatch/e2e/ask-part-references.e2e.ts

/** The session the asks are written as, its write carrying its title, which names it in a
 *  citation of a part it made on every surface alike. */
const AGENT_TITLE = "Ask planner";
const agent = {
  actor: { id: "e2e-ask-parts", kind: "session" as const, origin: { session_title: AGENT_TITLE } },
  as: "agent" as const,
};

/** Opens the hover card of `link` from the keyboard, which every project can do (the phone
 *  project has no hover), and answers the card. No Escape first: the link may be in Details,
 *  which Escape closes, and no card is open before this. */
async function openCard(page: Page, link: Locator): Promise<Locator> {
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await link.focus();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  return card;
}

// Reads as its twin, `ask-part-references.e2e.ts`'s row of this title, does.
// Off the pull-request lane: `main`'s source row in `ask-part-references.e2e.ts` runs there, and
// the lane's real-stack budget (`e2e/__tests__/pull-request-lane.test.ts`) has no room for this
// copy.
test("a reference to an ask's option in a comment is a link that opens the ask at that part", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ask part references" });
  const ask = await createAsk(
    issue.key,
    {
      options: [
        { description: "Ship at the start of the week.", label: "Monday" },
        { description: "Ship once the review lands.", label: "Tuesday" },
      ],
      question:
        "The release train ships the reference graph. Monday ships it before the week's reviews " +
        "and holds nothing; Tuesday waits on the review that lands Monday evening. Which day " +
        "does it ship on? Recommendation: Monday, so a reader has the graph for the reviews.",
    },
    agent
  );
  // A write's own answer carries no part id: the ask's own read is what names the part each of
  // its options is stored as.
  const read = await getAsk(ask.id);
  const option = (read.ask.options ?? [])[1];
  expect(
    option?.id,
    "the ask's read names the part each of its options is stored as"
  ).toBeDefined();
  const part = option?.id ?? "";
  // A part's text is what the server stores for it: an option is its label, an em dash and its
  // description.
  const optionText = "Tuesday — Ship once the review lands.";
  const reference = `dispatch://${issue.key}/ask/${ask.id}#b-${part}`;
  const comment = await createComment(issue.key, { body: `We take ${reference}.` }, agent);

  // An agent wrote the comment, in a thread no person wrote in, so it is a turn of the history,
  // in Details, which `/activity` opens (the root spec's R15).
  await page.goto(`/issues/${issue.key}/activity`);
  const turns = historyItem(page, comment.id);
  // The link's text is the option's citation: its issue's key, "question", since an option is a
  // part of the question as it was asked, and its maker, the asker. The part's own text is its
  // peek's.
  const link = turns.getByRole("link", { name: `${issue.key} · question by ${AGENT_TITLE}` });
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("data-dispatch-ref", reference);
  await expect(link).toHaveAttribute(
    "href",
    `/issues/${issue.key}/asks/${ask.id}#b-${encodeURIComponent(part)}`
  );

  // The card the link opens heads with the ask the part belongs to, where a block of a document
  // heads with its document, and shows the part's text.
  const card = await openCard(page, link);
  await expect(card).toContainText(`${issue.key} · Ask`);
  await expect(card).toContainText(optionText);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip")).toHaveCount(0);

  // Following it opens the ask at that part: the ask's node of the outline takes the focus, on
  // screen (R20).
  await link.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/asks/${ask.id}#b-${encodeURIComponent(part)}`);
  await expect.poll(() => focusedNodeId(page)).toBe(ask.id);
  const turn = nodeRow(page, ask.id).first();
  await expect(turn).toBeVisible();
  await expect(turn).toBeInViewport();
  // The ask shows an option as its label and its description, which the part's stored text joins
  // with an em dash: the part the link named is the option the reader lands on.
  await expect(turn).toContainText("Tuesday");
  await expect(turn).toContainText("Ship once the review lands.");
});

test("the backlink an ask's option writes names the ask as its source, not an artifact", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Target of an option's link" });
  const source = await createIssue({ project: "CORE", title: "Asking issue" });
  const ask = await createAsk(
    source.key,
    {
      options: [
        { description: "Ship the reference graph now.", label: "Ship" },
        { description: `Hold until dispatch://${target.key} ships.`, label: "Wait" },
      ],
      question:
        "The reference graph ships this week, and the issue it depends on has not landed. Ship " +
        "now and backfill, or wait for it? Recommendation: ship now, so the graph is readable " +
        "while the reviews run.",
    },
    agent
  );
  // The option's stored text, which the panel shows as the row's excerpt: its label, an em dash
  // and its description, drawn by the renderer, so the address in it reads as the issue's status
  // mark and its key. The mark is an image with no text, so the words read the key alone.
  const optionText = `Wait — Hold until ${target.key} ships.`;

  await page.goto(`/issues/${target.key}`);
  // The backlink panel is the References section of the issue page's one panel, Details, where
  // what references the issue is one of its properties (the root spec's R12, R14).
  await openDetails(page);
  const panel = page.locator('[data-margin-section="references"]');
  await panel
    .getByRole("button", { name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`) })
    .click();
  const references = panel.getByRole("region", { name: PROPERTY_LABELS.referenced_by });

  // The source is the ask the part belongs to, as a block of a comment reads as its comment, and
  // it links to the ask at that part. A part of an ask is no document, so nothing here reads
  // "Artifact", the label a block of a document carries - linked or as the plain text a build
  // that cannot place the part's reference writes.
  const askSource = references.getByRole("link", { name: `Ask · ${source.key}` });
  await expect(askSource).toBeVisible();
  await expect(references.getByText(/^Artifact · /)).toHaveCount(0);
  await expect(references.locator(".dispatch-markdown")).toHaveText(optionText);
  // One row, not two: an ask's own links are its question's, so the option's citation is the
  // part's edge alone.
  await expect(askSource).toHaveCount(1);

  // It opens the ask at the part the option is stored as, which the ask's own read names.
  const read = await getAsk(ask.id);
  const option = (read.ask.options ?? [])[1];
  expect(
    option?.id,
    "the ask's read names the part each of its options is stored as"
  ).toBeDefined();
  await expect(askSource).toHaveAttribute(
    "href",
    `/issues/${source.key}/asks/${ask.id}#b-${encodeURIComponent(option?.id ?? "")}`
  );
});

// ---- from 750e2716:packages/dispatch/e2e/address-links.e2e.ts

const entry = fixture("bare-addresses-each-with-its-own-host");

/** The links the engine reads in the entry's nine address paragraphs, one list per paragraph, in
 *  the order of the paragraphs after the corpus file's opening sentence. Taken from the entry's
 *  `pm_json` link marks, which `pmdoc/gen/differential.ts` recorded from the engine; a host per
 *  paragraph keeps every link name unique on the page, since a reader tells two links apart by
 *  their accessible names. The engine's two readers end the last two addresses differently: its
 *  tokenizer drops a trailing `_` after `;`, its transform keeps it after an escaped colon. */
const links: { href: string; name: string }[][] = [
  [{ href: "http://lower.test", name: "http://lower.test" }],
  [{ href: "https://semi.test", name: "https://semi.test" }],
  [{ href: "https://hash.test", name: "https://hash.test" }],
  [{ href: "https://amp.test", name: "https://amp.test" }],
  [{ href: "https://star.test", name: "https://star.test" }],
  [
    { href: "http://www.a.test/?u=", name: "www.a.test/?u=" },
    { href: "https://b.test", name: "https://b.test" },
  ],
  [{ href: "https://quote.test", name: "https://quote.test" }],
  [{ href: "https://a.test/a", name: "https://a.test/a" }],
  [{ href: "http://b.test/a_", name: "http://b.test/a_" }],
];

test.describe("a bare web address is a link in a document written through the API, as in a comment", () => {
  // SLOW(>=2s): 3,811 ms in a four-worker CI report of this head, 2,545 ms at the merge base.
  // Nine paragraphs, each a bare address, asserted twice - once in the comment's row of the
  // outline and once in the document editor - which is ten link lookups per surface.
  // Off the pull-request lane: `main`'s source row in `address-links.e2e.ts` runs there, and the
  // lane's real-stack budget (`e2e/__tests__/pull-request-lane.test.ts`) has no room for this copy.
  test("after punctuation or an escaped scheme colon", async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: entry.markdown,
      title: "Address links",
    });
    const comment = await createComment(issue.key, { body: entry.markdown });

    const context = await asReader(browser, "alice");
    try {
      const page = await context.newPage();
      // The corpus file's opening sentence holds no address; the nine paragraphs after it are the
      // rows, each paired with its own links.
      const rows = links.map((row, index) => ({
        links: row,
        text: entry.reading.paragraphs[index + 1].text,
      }));

      /** Asserts `root` shows every row's text and the name and href of every link in it. */
      const expectRows = async (root: Locator): Promise<void> => {
        for (const row of rows) {
          await expect(root).toContainText(row.text);
          for (const link of row.links) {
            await expect(root.getByRole("link", { name: link.name, exact: true })).toHaveAttribute(
              "href",
              link.href
            );
          }
        }
      };

      // A person's comment is a node of the outline, drawn with its words in full
      // (the root spec's R1, ruling 1).
      await page.goto(`/issues/${issue.key}/conversation`);
      await expectRows(nodeRow(page, comment.id).first());

      // Each row's text is asserted before its links, so a row Go read as text fails as "text
      // present, no link".
      await openSpecDocument(page, issue.key, rows[0].text);
      await expectRows(documentEditor(page));

      expect((await getArtifactText(issue.primary_artifact_id)).markdown).not.toContain("\\:");
    } finally {
      await context.close();
    }
  });
});

// ---- from 750e2716:packages/dispatch/e2e/download-names.e2e.ts

/** A file to upload, in the shape Playwright's multipart writes and file inputs take. */
interface UploadFile {
  buffer: Buffer;
  mimeType: string;
  name: string;
}

/** A file the server stores as a file and not a picture: `%PDF-` is no picture's signature. */
function pdf(name: string, text: string): UploadFile {
  return { buffer: Buffer.from(`%PDF-1.4\n% ${text}\n`), mimeType: "application/pdf", name };
}

/** Uploads `file` as the signed-in page through `path`, an owner's artifacts route, as a multipart
 *  write. `page.request` sends the page's session cookie and no `Origin`, and the server refuses a
 *  cookie-authenticated write whose `Origin` is not the dashboard's (enforceCookieOrigin). */
async function upload(
  page: Page,
  path: string,
  file: UploadFile
): Promise<ArtifactUploadResponse["artifact"]> {
  const answer = await page.request.post(path, {
    headers: { Origin: dashboardOrigin },
    multipart: { file, name: file.name },
  });
  expect(answer.status(), await answer.text()).toBeLessThan(300);
  return ((await answer.json()) as ArtifactUploadResponse).artifact;
}

/** The download `link` starts when it is clicked: the name the browser saves it under, the
 *  address it came from and, once it has finished, the file it wrote. */
async function saveFrom(page: Page, link: Locator) {
  const saved = page.waitForEvent("download");
  await link.click();
  return saved;
}

/** The path a link or a picture names for version `number`: the download address with
 *  `download`, the version address a picture is drawn from without it. */
function versionAddress(id: string, number: number, download = false): string {
  return `/api/v1/artifacts/${id}/versions/${number}${download ? "?download=true" : ""}`;
}

/** Opens the issue's Documents' list by a load of its own address: the list took the Artifacts
 *  tab's list (part N's R2), one row per file with the download of its latest version, and the
 *  file's versions and picture are on its own page, which the row's link opens. */
async function loadDocumentsList(page: Page, issueKey: string): Promise<void> {
  await page.goto(`/issues/${issueKey}/documents`);
  await expect(documentsList(page), "Documents' list did not open").toBeVisible();
}

// SLOW(>=2s): a cold load of the issue's Documents' list, then the artifact's page and its whole
// version list, each link and picture read where it is drawn.
// @webkit @firefox: the address the engine follows for a download and the one it draws a picture
// from, which the rows below read the saved names of.
test("each Download version link names the download address and each picture the version address @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Download addresses" });
  const picture = {
    buffer: Buffer.from(ONE_PIXEL_PNG, "base64"),
    mimeType: "image/png",
    name: "diagram.png",
  };
  const diagram = await upload(page, `/api/v1/issues/${issue.key}/artifacts`, picture);
  await upload(page, `/api/v1/issues/${issue.key}/artifacts`, picture);

  await loadDocumentsList(page, issue.key);
  // The row draws no picture: the file's picture is on its own page, read below.
  const item = documentRow(page, "diagram.png");
  await expect(item.getByRole("link", { name: "Download version 2" })).toHaveAttribute(
    "href",
    versionAddress(diagram.id, 2, true)
  );

  await documentLink(page, "diagram.png").click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/diagram-png`);
  const shown = page.getByRole("region", { exact: true, name: "diagram.png version 2" });
  await expect(shown.getByRole("img", { name: "diagram.png version 2" })).toHaveAttribute(
    "src",
    versionAddress(diagram.id, 2)
  );
  await expect(shown.getByRole("link", { name: "Download version 2" })).toHaveAttribute(
    "href",
    versionAddress(diagram.id, 2, true)
  );
  // Every version is drawn open, with no control that hides any (part N's R2).
  const versions = page.getByRole("region", { exact: true, name: "Versions for diagram.png" });
  for (const number of [1, 2]) {
    await expect(
      versions.getByRole("link", { name: `Download version ${number}` })
    ).toHaveAttribute("href", versionAddress(diagram.id, number, true));
  }
});

// SLOW(>=2s): two uploads through Documents' list, each written and listed, and four downloads
// the browser saves from the list, the artifact's page and its version list.
// @webkit @firefox: the name the engine saves from `filename*` and `filename`, and whether it asks
// the server again for a download address it already followed: version 1's address saves a new
// name once version 2 exists.
test("a file saves under its own name, and its older version under its number once a newer one exists @webkit @firefox", async ({
  page,
}) => {
  // Its slowest run under four workers on 4 CPUs was 33.7 s, on firefox, in builds Job
  // `e2e-rows-6bw2n`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(70_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Report downloads" });
  await loadDocumentsList(page, issue.key);
  const item = documentRow(page, "report.pdf");

  await uploadInDocuments(page, pdf("report.pdf", "first draft"));
  const first = await saveFrom(page, item.getByRole("link", { name: "Download version 1" }));
  expect(first.suggestedFilename()).toBe("report.pdf");

  await uploadInDocuments(page, pdf("report.pdf", "second draft"));
  await expect(item.getByRole("link", { name: "Download version 2" })).toBeVisible();
  await documentLink(page, "report.pdf").click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/report-pdf`);
  const shown = page.getByRole("region", { exact: true, name: "report.pdf version 2" });
  const current = await saveFrom(page, shown.getByRole("link", { name: "Download version 2" }));
  expect(current.suggestedFilename()).toBe("report.pdf");

  // Every version is drawn open, with no control that hides any (part N's R2).
  const versions = page.getByRole("region", { exact: true, name: "Versions for report.pdf" });
  const older = await saveFrom(page, versions.getByRole("link", { name: "Download version 1" }));
  expect(older.url()).toBe(first.url());
  expect(older.suggestedFilename()).toBe("report-v1.pdf");
  const newest = await saveFrom(page, versions.getByRole("link", { name: "Download version 2" }));
  expect(newest.suggestedFilename()).toBe("report.pdf");
});

// SLOW(>=2s): a cold load of the issue's Documents' list, an upload through it, and the download
// the browser saves.
// @webkit @firefox: the name the engine saves from `filename*` where the name holds spaces and a
// character outside ASCII, which the ASCII `filename` beside it cannot carry, and WebKit's own
// rule of writing each space of the name it read as `_`.
test("a file whose name holds spaces and a character outside ASCII saves under that name @webkit @firefox", async ({
  page,
  browserName,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Accented downloads" });
  await loadDocumentsList(page, issue.key);

  const name = "Q3 final résumé.pdf";
  await uploadInDocuments(page, pdf(name, "the quarter"));
  const saved = await saveFrom(
    page,
    documentRow(page, name).getByRole("link", { name: "Download version 1" })
  );
  // WebKit reads `filename*`, since the `é` stays where the ASCII `filename` has `_`, and then
  // writes each space as `_` (CI run 43750246861). Chromium and Firefox save the name exactly.
  const expected = browserName === "webkit" ? "Q3_final_résumé.pdf" : name;
  expect(saved.suggestedFilename()).toBe(expected);
});

// SLOW(>=2s): a cold load of the issue's Documents' list, and a download the browser saves and
// the row reads back from disk.
// @webkit @firefox: the name the engine saves a document's Markdown under, and the bytes it writes.
test("the spec saves as spec.md holding its Markdown @webkit @firefox", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch plan\n\nEvery download keeps its own name.\n",
    title: "Spec download",
  });
  const specName = (await getArtifact(issue.primary_artifact_id)).name;
  await loadDocumentsList(page, issue.key);

  const item = documentRow(page, specName);
  const saved = await saveFrom(page, item.getByRole("link", { name: "Download version 1" }));
  expect(saved.suggestedFilename()).toBe("spec.md");
  const spec = await getArtifactVersion(issue.primary_artifact_id, 1);
  expect(spec.markdown).toContain("Every download keeps its own name.");
  expect(await readFile(await saved.path(), "utf8")).toBe(spec.markdown);
});

// ---- from 750e2716:packages/dispatch/e2e/prefix-links.e2e.ts

/** `id` as an address writes it short (`SHORT_ID`). */
function short(id: string): string {
  return id.slice(0, SHORT_ID);
}

/** The id of the last filler paragraph of the host's spec, which stands below the fold. */
async function blockBelowTheFold(world: ReferenceWorld): Promise<string> {
  const { markdown } = await getArtifactText(world.host.primary_artifact_id);
  const blocks = await getArtifactBlocks(world.host.primary_artifact_id);
  const filler = blocks.filter((block) =>
    markdown.slice(block.from, block.to).startsWith("Filler paragraph ")
  );
  const last = filler.at(-1);
  if (last === undefined) {
    throw new Error("setup: the host's spec holds no filler paragraph");
  }
  return last.id;
}

// A `/spec` address naming a comment by `?comment=` opens the issue page on that comment, not the
// spec it quotes (the root spec's R20); written short, the id is resolved first and the address
// replaced by the whole one. The comment is on the spec's text, which part M's history in Details
// holds no turn of: the page draws it as a node, and the address focuses that node, on screen,
// with its text (part N's R6), as today's page opened its item in the margin. Threads lands a
// comment on text once its part is on `main`.
test("a spec address that writes an anchored comment's id short opens it and is replaced by the whole id", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const anchored = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body: "Anchored on the first line." },
    referenceAgent
  );
  expect(anchored.anchor?.quote).toBe(ANCHOR);

  const context = await asReader(browser, "alice");
  try {
    const page = await context.newPage();
    const address = `/issues/${world.host.key}/spec?comment=`;
    await page.goto(`${address}${short(anchored.id)}`);
    await expect(page).toHaveURL(`${address}${anchored.id}`);
    await expect
      .poll(() => focusedNodeId(page), { message: "the address does not focus the comment" })
      .toBe(anchored.id);
    const turn = nodeRow(page, anchored.id).first();
    await expect(turn).toBeInViewport();
    await expect(turn).toContainText("Anchored on the first line.");
  } finally {
    await context.close();
  }
});

test("a document address whose block fragment writes the block's id short opens the document at that block", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const block = await blockBelowTheFold(world);

  const context = await asReader(browser, "alice");
  try {
    const page = await context.newPage();
    const address = `${await specAddress(world.host.key)}#b-`;
    await page.goto(`${address}${short(block)}`);
    await expectDocumentConnected(page);
    await expect(documentEditor(page).locator(`[data-block-id="${block}"]`)).toBeInViewport();
    await expect(page).toHaveURL(`${address}${block}`);
  } finally {
    await context.close();
  }
});

// Part N's R6, as INV-1's walker reads `?mark=` (`issue-page-n-documents.e2e.ts`): a document's
// address whose `?mark=` writes short an id two comments share names neither, so the opened
// document lists the two over it, each linked to its comment's own address, as today's page lists
// the matches of an ambiguous `?comment=` (`ItemMatchList`), and the address stays as written. A
// press on a match follows its link: the address names the comment whole, and the page lands on
// its node, as the comment's own address does. At the project's width: 1440 px on chromium and
// 390 px on iphone.
// SLOW(>=2s): the whole issue seeded, a twin comment written into Postgres, and two loads.
test("a document address whose ?mark= two comments share lists both, and a press on one lands on it @phone", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const [thread = ""] = seeded.comments.threads;
    const twin = await twinComment(thread, "The second comment the prefix names.");
    const desktopProject = test.info().project.name !== "iphone";
    await page.setViewportSize(viewportAt(desktopProject ? DESKTOP.width : IPHONE_13.width));
    const address = `${await specAddress(seeded.key)}?mark=${short(thread)}`;
    await gotoIssue(page, address);
    await expect(openedEditor(page), "the address opens no document").toBeVisible();
    const heading = page.getByRole("heading", { name: "Several items match that link" });
    await expect(heading, "the document lists no matches").toBeVisible();
    // The list's own box, the heading's parent (`ItemMatches`' `section`).
    const matches = heading.locator("..");
    await expect(matches.getByRole("listitem"), "the list is not one entry per match").toHaveCount(
      2
    );
    for (const id of [thread, twin]) {
      await expect(
        matches.locator(`a[href="/issues/${seeded.key}/comments/${id}"]`),
        `the list does not link ${id}`
      ).toHaveCount(1);
    }
    await expect(page, "the list replaces the address").toHaveURL(address);

    await matches.locator(`a[href="/issues/${seeded.key}/comments/${thread}"]`).click();
    await expect(page, "the press does not name the comment whole").toHaveURL(
      `/issues/${seeded.key}/comments/${thread}`
    );
    await expectIssuePageDrawn(page);
    await expect
      .poll(() => focusedNodeId(page), { message: "the press lands on no node of the comment" })
      .toBe(thread);
    await expect
      .poll(() => onScreen(nodeRow(page, thread).first()), {
        message: "the press leaves the comment's node off screen",
      })
      .toBe(true);
    await expect(nodeRow(page, thread).first()).toContainText("Thread 1 opens here.");
  });
});

// Reads as its twin, `prefix-links.e2e.ts`'s row of this title, does.
// The ask a short id names reads as its citation - its issue's key, "question" and its asker -
// which an edit of the question leaves as it is; the question is the peek's, which follows the
// edit with no reload.
test("a comment that writes an ask's id short reads as the ask's citation, opens it, and its peek follows an edit of the question with no reload", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const ask = world.items.ask;
  const reference = `dispatch://${world.host.key}/ask/${short(ask.id)}`;
  const comment = await createComment(
    world.host.key,
    { body: `Settled in ${reference} already.` },
    referenceAgent
  );

  const context = await asReader(browser, "alice");
  try {
    const page = await context.newPage();
    // An agent wrote this comment, in a thread no person wrote in, so it is a turn of the
    // history, in Details, which `/activity` opens (the root spec's R15), marked by part M's
    // `data-history-item`.
    await page.goto(`/issues/${world.host.key}/activity`);
    const link = historyItem(page, comment.id).locator(
      `a[data-dispatch-ref="${world.items.ask.reference}"]`
    );
    const citation = `${world.host.key} · question by ${REFERENCE_AGENT_TITLE}`;
    await expect(link).toHaveText(citation);
    // A reload would drop this mark.
    await page.evaluate(() => {
      document.documentElement.dataset.e2eNoReload = "kept";
    });
    await editAsk(ask.id, { question: "Which cache backs the rollout now?" }, referenceAgent);
    // The new page's frame opens no card on hover (R6): the keyboard opens it (`openCard`).
    const card = await openCard(page, link);
    await expect(card).toContainText("Which cache backs the rollout now?");
    await expect(link).toHaveText(citation);
    await expect(page.locator("html")).toHaveAttribute("data-e2e-no-reload", "kept");

    await link.click();
    await expect(page).toHaveURL(`/issues/${world.host.key}/asks/${ask.id}`);
    // The question is a node of the outline (the root spec's R1), its row the turn today's page
    // drew.
    await expect(nodeRow(page, ask.id).first()).toContainText("Which cache backs the rollout now?");
  } finally {
    await context.close();
  }
});

// ---- from 750e2716:packages/dispatch/e2e/doc.e2e.ts

test("round-trips through the filters leave one open document connection and the typed text", async ({
  browser,
}) => {
  await createProject({ key: "TABS", name: "Tabs" });
  const issue = await createIssue({
    project: "TABS",
    spec: "# Keep this document",
    title: "Mounted panels",
  });
  for (let index = 0; index < 30; index += 1) {
    await createMessage(issue.key, { body: `Existing message ${index}` }, carol);
  }

  const alice = await asReader(browser, "alice");
  try {
    const page = await alice.newPage();
    // Open connections, not connections ever opened: a document opened in place of the outline
    // is unmounted when the reader leaves it for a filter (the root spec's R3), which
    // closes its socket, and coming back opens one again. What must never happen is a tab that
    // accumulates live rooms.
    const sockets = openDocumentSockets(page);
    const specPath = await specAddress(issue.key);
    await page.goto(specPath);
    const editor = documentEditor(page);
    await typeAtEnd(page, "stay mounted");
    await expect(editor).toContainText("stay mounted");
    await expect.poll(sockets).toBe(1);

    // The conversation is the outline, at its own address, reached by a move inside the page as
    // the Conversation tab was (the root spec's R1, R20): a fresh load of the address
    // would open a second document connection by itself and prove nothing.
    await navigateInApp(page, `/issues/${issue.key}/conversation`);
    await expect(tree(page).getByText("Existing message 29")).toBeVisible();
    // The outline drawn again opens with the focus on its first row (`IssueTree.tsx`'s opening),
    // which brings that row on screen: the reader's scroll is made after it, as a reader's is.
    await expectOpeningLanded(page);

    // A round-trip through the filter row: the Spec filter on, then every filter off again with
    // Conversation (the root spec's R2), the outline drawn again at the end of it where the
    // reader left it (part N's R1). It is made at 390 px, where the view row stays at the top of
    // the screen as the page scrolls, so the reader presses it where they stand. At 1440 px the
    // view row scrolls away with the header, so a press there comes after the reader has scrolled
    // back up to it, and the place they leave the outline at is the one they pressed from. Below
    // 1280 px the seven toggles are one control whose menu holds them (part D's
    // `IssuePresets.tsx`), so each press is that control's and then its item's, and the view on is
    // read from the control's name (`expectActiveControl`), where the source read each toggle's
    // `aria-pressed`.
    //
    // The reader leaves the outline's row for the page before they scroll, as the source's reader
    // left the focus on the Conversation tab: the focused row draws its body, which closes as the
    // focus goes to the view row's control, and the browser's scroll anchoring then moves the page
    // by that body's height to keep what the reader sees, so the place they left would no longer
    // be the number they scrolled to.
    const wide = page.viewportSize();
    await page.setViewportSize({ height: 844, width: 390 });
    await focusThePage(page);
    await page.evaluate(() => window.scrollTo(0, 500));
    const scrollPosition = await page.evaluate(() => window.scrollY);
    expect(scrollPosition).toBeGreaterThan(0);
    for (const preset of ["spec", "conversation"] as const) {
      await presetChooser(page).click();
      await openMenu(page)
        .getByRole("radio", { name: new RegExp(`^${PRESET_NAMES[preset]}( |$)`) })
        .click();
      await expectActiveControl(page, preset);
    }
    await expect(tree(page).getByText("Existing message 29")).toBeVisible();
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(scrollPosition);

    // The same round-trip by the key table's chords, at the row's own width: `t s` turns the
    // Spec filter on, and `t c` turns every filter off (part N's R1). The reader stands on a row
    // the page shows, as one who moves by keys does, and goes to it as the keys go, the page
    // bringing it on screen. The outline is drawn again at that place with that row focused
    // (`stage-landing.tsx`'s `ViewNodeKeeper`), and `t c`, which puts the focus on the outline's
    // one tab stop, leaves the row where it stands (`useIssueKeymap.ts`'s `showPart`).
    if (wide !== null) await page.setViewportSize(wide);
    const spec = page.getByRole("button", { exact: true, name: PRESET_NAMES.spec });
    const conversation = page.getByRole("button", {
      exact: true,
      name: PRESET_NAMES.conversation,
    });
    const standing = tree(page).getByRole("treeitem").filter({ hasText: "Existing message 20" });
    await standing.focus();
    await expect(standing).toBeInViewport();
    const chordPosition = await page.evaluate(() => window.scrollY);
    expect(chordPosition).toBeGreaterThan(0);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(spec).toHaveAttribute("aria-pressed", "true");
    await page.keyboard.press("t");
    await page.keyboard.press("c");
    await expect(conversation).toHaveAttribute("aria-pressed", "true");
    await expect(tree(page).getByText("Existing message 29")).toBeVisible();
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(chordPosition);

    // Back to the document, with the text typed into it and one connection open, not two.
    await navigateInApp(page, specPath);
    await expect(editor).toContainText("stay mounted");
    await expect.poll(sockets).toBe(1);
  } finally {
    await alice.close();
  }
});

// Method names survive minification where class and import names do not: `getXmlFragment(`
// as a definition (not a `.getXmlFragment(` call) is Yjs's `Doc`, and `permissionDeniedHandler`
// is the Hocuspocus provider. Dispatch's own host code calls these; only the libraries define them.
const editorTransportMarkers = [/[^.\w$]getXmlFragment\(/u, /permissionDeniedHandler/u];

test("the conversation downloads no editor transport; a document loads it on demand", async ({
  browser,
}) => {
  await createProject({ key: "LAZY", name: "Lazy" });
  const issue = await createIssue({
    project: "LAZY",
    spec: "# Lazy\n\nUse SQLite\n",
    title: "Transport on demand",
  });
  await createMessage(issue.key, { body: "A message, no document" }, carol);

  const alice = await asReader(browser, "alice");
  try {
    const page = await alice.newPage();
    const scripts = new Set<string>();
    page.on("request", (request) => {
      if (/\/assets\/.*\.js(\?|$)/u.test(request.url())) {
        scripts.add(request.url());
      }
    });
    const transportChunks = async () => {
      const chunks: string[] = [];
      for (const url of scripts) {
        const body = await (await page.request.get(url)).text();
        if (editorTransportMarkers.some((marker) => marker.test(body))) {
          chunks.push(url);
        }
      }
      return chunks;
    };

    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(tree(page).getByText("A message, no document")).toBeVisible();
    expect(scripts.size).toBeGreaterThan(1);
    expect(await transportChunks()).toEqual([]);

    await navigateInApp(page, await specAddress(issue.key));
    await expect(documentEditor(page)).toContainText("Use SQLite");
    expect((await transportChunks()).length).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// Decision 396 (3): from an act of a focused row, Copy reference, Ctrl+K and then Escape give the
// focus back to the row that held the act, which went with the focus when the palette took it.
test("a dialog opened from a row's act gives the focus back to the row", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await unfoldEveryBranch(page);
    const [thread = ""] = seeded.comments.threads;
    const row = await focusRow(page, thread);
    const copy = row.locator("[data-row-copy]");
    await expect(copy, "the focused row draws no Copy reference").toBeVisible();
    await copy.focus();
    await page.keyboard.press("ControlOrMeta+k");
    await expect(page.getByRole("dialog"), "Ctrl+K opens no dialog").toBeVisible();
    await expect(copy, "the act stayed drawn once the row lost the focus").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog"), "Escape leaves the dialog open").toHaveCount(0);
    await expect(
      row,
      "the dialog's close left the focus off the row that held the act"
    ).toBeFocused();
  });
});

/** Holds the Verification view's reads (`slots/view-verification.tsx`: what serves each
 *  statement, the checks' results and the Verification document's blocks), as c-view-waiting's
 *  row holds them (`holdReads`), so the view draws its loading line in their place, until the
 *  function it answers lets them go. */
async function holdVerificationReads(
  page: Page,
  seeded: WholeIssueSeed
): Promise<() => Promise<void>> {
  const issue = `/api/v1/issues/${seeded.key}`;
  const held = await holdReads(page, [
    `${issue}/coverage`,
    `${issue}/results`,
    `/api/v1/artifacts/${seeded.verificationArtifactId}/blocks`,
  ]);
  return held.release;
}

/** How long the colours row waits for a row of the outline before it opens Details at the row's
 *  facts: under four workers on 4 CPUs the outline's questions can arrive after the 15 s that
 *  `focusedRowFacts` waits (one run of the Conversation part in sixteen, in builds Job
 *  `e2e-rows-cllw8`), so it waits as part G's check that the seed is drawn does, 30 s. */
const COLOUR_ROW_DRAWN_MS = 30_000;

/** Opens the issue's conversation and Details at node `id`'s facts, as `rowFacts` does, once the
 *  node's row is drawn within `COLOUR_ROW_DRAWN_MS`, each folded branch opened again on the way,
 *  as `focusedRowFacts` opens them. */
async function colourRowFacts(page: Page, issueKey: string, id: string): Promise<Locator> {
  await gotoIssue(page, `/issues/${issueKey}/conversation`);
  await expect
    .poll(
      async () => {
        await unfoldEveryBranch(page);
        await openEveryDeeperBranch(page);
        return nodeRow(page, id).count();
      },
      { message: `${id} is never drawn as a row of the outline`, timeout: COLOUR_ROW_DRAWN_MS }
    )
    .toBeGreaterThan(0);
  return focusedRowFacts(page, id);
}

/**
 * Opens `state` of `COLOUR_STATES` on R7's seed and waits until it is drawn whole (part N's R13):
 * Conversation, at `/conversation`, with Details open at the facts of the answered question and
 * what references it, its people's two lists, its Referenced by list, which holds the issue's
 * children, and its history; Dashboard, at the issue's bare address; Documents' list; the
 * Verification view, whose reads the caller holds (`holdVerificationReads`), with its loading line;
 * the document a spec block cites, opened from Documents' list, with its heading and its editor's
 * words; the spec at the address whose `?mark=` is the short id of the first thread and of its twin
 * (`seedColourStates`), with the page's list of the two over the editor (`ItemMatches`); that spec
 * with its question card's Decline to answer dialog open over the page, pressed open as a reader
 * opens it and drawn inside the page's root; that spec with the settled question's card drawing
 * its reply, Write a reply, its earlier wording and its Referenced by, opened on the comment that
 * cites it, and with the asker's popover of the open question open, its Reaches list holding bob
 * as its one follower, its colours read in both schemes while it is open (`expectPageColours`),
 * and then bob's Unfollow confirmation open over the page, inside that popover, not confirmed;
 * Conversation with Details at the facts of the settled question's row, its earlier wording
 * opened; the issue's address of a comment with that short id, with the same list in the
 * outline's place; and each of the four views and Threads at its address (`openPageState`), a
 * view with no loading line left. Answers the portals the state leaves open, which each reading
 * of its colours reads too (`pageOffThePalette`): the open question's popover
 * (`RECIPIENTS_POPOVER`) in `settled-question`, and none in any other state.
 */
async function openColourState(
  page: Page,
  seeded: ColourSeed,
  state: (typeof COLOUR_STATES)[number],
  where: string
): Promise<readonly string[]> {
  if (state === "dashboard") {
    await gotoIssue(page, `/issues/${seeded.key}`);
    await expectDashboardDrawn(page, where);
    return [];
  }
  if (state === "documents") {
    await gotoIssue(page, presetPath(seeded.key, "documents"));
    await expect(
      documentsRows(page).first(),
      `${where} draws no row of Documents' list`
    ).toBeVisible();
    return [];
  }
  if (state === "document") {
    const issue = await getIssue(seeded.key);
    const cited = (issue.artifacts ?? []).find((one) => one.slug === seeded.documents.cited);
    if (cited === undefined) throw new Error(`${seeded.key} holds no ${seeded.documents.cited}`);
    await gotoIssue(page, presetPath(seeded.key, "documents"));
    await documentLink(page, cited.name).click();
    await expect(
      openedArtifact(page).getByRole("heading", { exact: true, level: 2, name: cited.name }),
      `${where} draws no heading of the opened document`
    ).toBeVisible();
    await expect(
      openedEditor(page),
      `${where}: the opened document's editor draws none of its words`
    ).toContainText("The measurements behind the first requirement.");
    return [];
  }
  if (state === "document-matches" || state === "item-matches") {
    await openPageState(page, seeded.key, { kind: state });
    return [];
  }
  if (state === "decline-dialog") {
    await openPageState(page, seeded.key, { kind: "document-matches" });
    const card = openedArtifact(page).getByTestId(`ask-${seeded.openQuestion.askId}`);
    await pressMenuItem(card, "decline");
    await expect(
      page.getByRole("dialog", { exact: true, name: ASK_DECLINE_WORDS.decline }),
      `${where} draws no Decline to answer dialog`
    ).toBeVisible();
    // The dialog is drawn in the card, in no portal, so the page's root, which the readings of
    // the page's colours read, holds it.
    await expect(
      issuePage(page).getByRole("dialog", { exact: true, name: ASK_DECLINE_WORDS.decline }),
      `${where}: the Decline to answer dialog is drawn outside the page's root`
    ).toBeVisible();
    return [];
  }
  if (state === "settled-question") {
    await gotoIssue(page, await specAddress(seeded.key));
    await expect(openedEditor(page), `${where}: no editor`).toBeVisible();
    // The settled question's block draws its reworded question, and under it its record with the
    // question's earlier wording, its Referenced by, opened on the comment that cites it, and its
    // thread (`thread-<id>`): its replies, one deleted, the fold over the oldest, and
    // "Write a reply", the one in the document, since the open question takes none. The asker's
    // popover of the open question draws its Reaches list, opened as a reader opens it, on the
    // page's body, outside the page's root (`RECIPIENTS_POPOVER`): its colours are read while it
    // is open, and Unfollow on bob's chip there then opens its confirmation inside it, which
    // stays open, with the popover, for the state's readings.
    const document = openedArtifact(page);
    await expect(
      openedEditor(page),
      `${where}: the settled question's block draws no reworded question`
    ).toContainText(SETTLED_QUESTION_REWORDED);
    const thread = document.getByTestId(`thread-${seeded.settledQuestion}`);
    await expect(
      document.getByRole("button", { exact: true, name: "Write a reply" }),
      `${where}: the settled question draws no Write a reply`
    ).toBeVisible();
    await expect(
      thread.getByText(SETTLED_REPLY),
      `${where}: the settled question draws no reply`
    ).toBeVisible();
    await expect(
      thread.locator("[data-post-deleted]"),
      `${where}: the settled question draws no deleted reply`
    ).toBeVisible();
    // The fold opened, so the oldest reply is read too.
    await thread.getByRole("button", { exact: true, name: "Show 1 earlier reply" }).click();
    await expect(
      thread.getByText("The prototype's own face is the one to keep."),
      `${where}: the settled question's fold opens on no reply`
    ).toBeVisible();
    await openEarlierWording(document, where);
    // The record's test id (`ask-<id>`) is the record's alone: the card draws Referenced by beside
    // it, in the block (`AskCard`).
    const settled = document.locator(`[data-dispatch-ask-block="${SETTLED_QUESTION_BLOCK}"]`);
    await settled.getByRole("button", { name: /^Referenced by/u }).click();
    const citing = settled.getByRole("region", { exact: true, name: "Referenced by" });
    await expect(
      citing,
      `${where}: the settled question's Referenced by lists no comment that cites it`
    ).toContainText(SETTLED_CITATION);
    const recipients = await openAskRecipients(
      document.getByTestId(`ask-${seeded.openQuestion.askId}`)
    );
    await expect(
      recipients.getByRole("list").first(),
      `${where}: the open question's Reaches list does not open`
    ).toBeVisible();
    // The open question's one follower is bob. The fake Envoy lists no session bob and his writes
    // stamp no title, so the chip names him by the page's word for an agent nothing names
    // (`CONTROL_LABELS.unnamed_author`), with no title (`NoTooltips`): the chip's link, to his live
    // conversation, is what says it is bob's.
    const follower = recipients
      .getByRole("list", { exact: true, name: "Followers" })
      .getByRole("listitem");
    await expect(
      follower,
      `${where}: the open question's Reaches list does not hold exactly one follower`
    ).toHaveCount(1);
    await expect(
      follower.getByRole("link"),
      `${where}: the open question's one follower is not ${bob.actor.id}`
    ).toHaveAttribute("href", livePath(bob.actor.id));
    await expectPageColours(page, `${where} with the Reaches list open`, [RECIPIENTS_POPOVER]);
    await follower.getByRole("button", { exact: true, name: "Unfollow" }).click();
    await expect(
      page.getByRole("dialog", { exact: true, name: "Unfollow" }),
      `${where}: Unfollow on the open question's follower opens no confirmation`
    ).toBeVisible();
    return [RECIPIENTS_POPOVER];
  }
  if (state === "reworded-facts") {
    const slug = (await getArtifact(seeded.specArtifactId)).slug;
    const facts = await colourRowFacts(page, seeded.key, blockNodeId(slug, SETTLED_QUESTION_BLOCK));
    await openEarlierWording(facts, where);
    return [];
  }
  if (state === "loading") {
    await gotoIssue(page, presetPath(seeded.key, "verification"));
    const body = issuePage(page).locator("[data-verification-body]");
    await expect(
      body.getByRole("status").and(body.locator(VIEW_LOADING)),
      `${where} draws no loading line while the view's reads are out`
    ).toBeVisible();
    return [];
  }
  if (state !== "conversation") {
    await openPageState(page, seeded.key, { kind: "view", preset: state });
    await expect(
      issuePage(page).locator(VIEW_LOADING),
      `${where} still draws a loading line`
    ).toHaveCount(0);
    return [];
  }
  const facts = await colourRowFacts(page, seeded.key, seeded.answeredAskId);
  const references = facts.locator("[data-node-references]");
  await references
    .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
    .click();
  await expect(
    references
      .getByRole("listitem")
      .or(references.getByText(CONTROL_LABELS.none, { exact: true }))
      .first(),
    `${where}: what references the answered question is never drawn`
  ).toBeVisible();
  const people = marginSection(page, "people");
  await people
    .getByRole("button", { name: new RegExp(`^${PROPERTY_LABELS.subscribers}`, "u") })
    .click();
  await expect(
    people.getByRole("region", { exact: true, name: "Subscribed agents" }),
    `${where}: Details draws no subscribed agent`
  ).toBeVisible();
  await people.getByRole("button", { exact: true, name: PROPERTY_LABELS.collaborators }).click();
  await expect(
    people.getByRole("region", { exact: true, name: PROPERTY_LABELS.collaborators }),
    `${where}: Details draws no list of collaborators`
  ).toBeVisible();
  const referencedBy = marginSection(page, "references").getByRole("button", {
    name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u"),
  });
  await referencedBy.click();
  await expect(
    page
      .locator(`[id="${await referencedBy.getAttribute("aria-controls")}"]`)
      .getByRole("listitem")
      .first(),
    `${where}: Referenced by lists none of the issue's children`
  ).toBeVisible();
  await expect(
    historyEntries(page).first(),
    `${where}: Details draws no entry of the history`
  ).toBeVisible();
  return [];
}

/** Opens the earlier wording of the reworded question `within` draws (`AskEditHistory`), so its
 *  words and the agent that reworded it are read too. */
async function openEarlierWording(within: Locator, where: string): Promise<void> {
  await within.getByText(ASK_RECORD_WORDS.previous_version, { exact: true }).click();
  await expect(
    within.getByText(SETTLED_QUESTION, { exact: true }),
    `${where}: the question's earlier wording is never drawn`
  ).toBeVisible();
}

/** R7's seed and the id of the question `seedColourStates` settles in its spec. */
interface ColourSeed extends AdvancingIssueSeed {
  readonly settledQuestion: string;
}

/** The spec's second question block, which `seedColourStates` settles. */
const SETTLED_QUESTION_BLOCK = "q-settled";

/** The newest of the settled question's three replies. */
const SETTLED_REPLY = "The page's own face, as the prototype draws it.";

/** The words of the comment that cites the settled question, before its reference: the
 *  question's opened "Referenced by" draws them (`settled-question`). */
const SETTLED_CITATION = "The labels keep the page's face, as settled in";

/** That question as its asker first wrote it, and as it reworded it once: Details' facts of its
 *  row draw the edit history too (`reworded-facts`). */
const SETTLED_QUESTION = "Which face does the page draw its labels in?";
const SETTLED_QUESTION_REWORDED = "Which face does the page draw its labels in, at every width?";

/** R7's seed (`seedWholeIssueAdvancing`), a second comment whose id shares its first eight
 *  characters with the first thread's (`twinComment`), so the spec's address with that short id
 *  under `?mark=` lists both over the document (`document-matches` of `COLOUR_STATES`), and the
 *  issue's address of a comment with that short id lists both in the outline's place
 *  (`item-matches`), and a second question block in the spec (`settled-question`): its asker
 *  reworded it once, a person answered it, another session replied under it three times and took
 *  the second reply back, and alice read the thread, so its record draws its edit history and its
 *  thread with the oldest reply folded, a deleted reply and "Write a reply"; that session wrote
 *  a comment that cites the question, so its "Referenced by" lists it (a deleted comment's
 *  citations leave the graph with it, so that list draws no deleted one); and that session follows
 *  the open question, so its card's Reaches list holds a follower, whose Unfollow asks to be
 *  confirmed. */
async function seedColourStates(): Promise<ColourSeed> {
  const seeded = await seedWholeIssueAdvancing();
  const [thread = ""] = seeded.comments.threads;
  await twinComment(thread, "The second comment the prefix names.");
  await editArtifact(
    seeded.specArtifactId,
    {
      ops: [
        {
          after: `block:${seeded.openQuestion.blockId}`,
          markdown: [
            `:::ask{#${SETTLED_QUESTION_BLOCK} urgency="low"}`,
            SETTLED_QUESTION,
            "",
            "- Own face: the page's typeface.",
            "- System face: the reader's own.",
            ":::",
          ].join("\n"),
          op: "insert",
        },
      ],
    },
    asPlanner
  );
  const askId = await awaitBlockAsk(seeded.key, SETTLED_QUESTION_BLOCK);
  await editAsk(askId, { question: SETTLED_QUESTION_REWORDED }, asPlanner);
  const { ask: reworded } = await getAsk(askId);
  await answerAsk(
    askId,
    { expected_edited_at: reworded.edited_at ?? null, selected: ["Own face"] },
    { login: "alice" }
  );
  await createComment(
    seeded.key,
    { ask_id: askId, body: "The prototype's own face is the one to keep." },
    bob
  );
  const takenBack = await createComment(
    seeded.key,
    { ask_id: askId, body: "A reply its author took back." },
    bob
  );
  const newest = await createComment(seeded.key, { ask_id: askId, body: SETTLED_REPLY }, bob);
  await deleteComment(takenBack.id, bob);
  // alice has read the thread through its newest reply, so its oldest folds behind the control.
  await markThreadRead(askId, newest.created_at, { login: "alice" });
  await createComment(
    seeded.key,
    { body: `${SETTLED_CITATION} dispatch://${seeded.key}/ask/${askId}.` },
    bob
  );
  await followAsk(seeded.openQuestion.askId, bob.actor.id, bob.actor);
  return { ...seeded, settledQuestion: askId };
}

/** Each part's bound keeps a margin of two against its slowest run under four workers on 4 CPUs:
 *  each part ran four times at once beside the other parts' runs, sixteen runs on four workers, in
 *  builds Job `e2e-rows-js9b6` on this part's tree with the colours row's wait for a row of the
 *  outline (`colourRowFacts`), every run passing. The runner reports a run to the tenth of a
 *  minute, so each bound is at least twice the most that its part's slowest run there can be. */
const COLOUR_PART_BOUNDS: Readonly<Record<(typeof COLOUR_STATE_PARTS)[number]["name"], number>> = {
  // Its slowest run there: 1.8 min, at most 111 s.
  "Conversation with Details open": 230_000,
  // Its slowest run there: 1.0 min, at most 63 s.
  "Dashboard, Documents' list, a view's loading line and an item address's matches": 130_000,
  // Its slowest run there: 1.3 min, at most 81 s.
  "an opened document, its short marks and its questions": 170_000,
  // Its slowest run there: 1.1 min, at most 69 s.
  "the four views and Threads": 140_000,
};

/** Reads every colour of the page, of Details and of each of `portals` (`pageOffThePalette`), in
 *  light and then in dark, each reading soft, so one run names every element and colour off the
 *  palette. `styles.css` eases a control's colours over 150 ms, so transitions are turned off
 *  before the scheme changes, as `e2e/accessibility.e2e.ts` does, and the pointer rests in the
 *  window's top left corner, so no element is read in its hover colours. The page is left in the
 *  dark scheme. */
async function expectPageColours(
  page: Page,
  where: string,
  portals: readonly string[]
): Promise<void> {
  await page.addStyleTag({
    content: "*, *::before, *::after { transition: none !important; }",
  });
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await nextFrames(page);
    await page.mouse.move(0, 0);
    expect
      .soft(
        await pageOffThePalette(page, scheme, portals),
        `${where} in the ${scheme} scheme draws a colour that is no page colour`
      )
      .toEqual([]);
  }
}

// R13 (c-page-colours, INV-3): every colour an element of the new page or of Details computes -
// its text, its ground and each border it draws - is one of B's `PAGE_COLORS` in the scheme
// drawn, a transparent one, or one a person or an agent chose (`CHOSEN_COLOURS`, none), on R7's
// seed with the header's pull request link and a twin of a comment (`seedColourStates`), in each
// of `COLOUR_STATES` at 1440 px and at 390 px, in light and in dark (`pageOffThePalette`), and so
// is every colour of each popover a state leaves open on the page's body, outside the page's root
// (the portals `openColourState` answers), read while it is open. Each reading is soft, so one run
// names every element and colour off the palette in every state.
// The row is in four parts (`COLOUR_STATE_PARTS`), each a row titled by its part's name, on a
// seed of its own, that reads its part's states at both widths, so that each stays well inside
// its bound beside a shard's other workers; together the parts read every state once, which
// `e2e/__tests__/colour-state-parts.test.ts` holds.
// SLOW(>=2s): R7's seed in each part, and in each a load of every state of its part at both
// widths, Details' lists opened where its states open them, and two readings of every element
// of the page, of Details and of each popover its state leaves open after each load, with two
// more in `settled-question` while its Reaches list is open.
test.describe("every colour of the page and of Details is a page colour", () => {
  for (const part of COLOUR_STATE_PARTS) {
    test(part.name, async ({ browser }) => {
      test.setTimeout(COLOUR_PART_BOUNDS[part.name]);
      await phase(browser, seedColourStates, async (page, seeded) => {
        await writePullRequestHead({
          event: "2026-11-10T10:00:00Z",
          issue: seeded.key,
          number: 101,
          state: "open",
          url: `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/101`,
        });
        for (const size of [DESKTOP, PHONE]) {
          await page.setViewportSize({ height: size.height, width: size.width });
          for (const state of part.states) {
            const where = `${state} at ${size.width} px`;
            const release =
              state === "loading" ? await holdVerificationReads(page, seeded) : undefined;
            try {
              const portals = await openColourState(page, seeded, state, where);
              await expect(
                page.getByTestId("issue-pull-request"),
                `${where}: the header draws no pull request link`
              ).toBeVisible();
              await expectPageColours(page, where, portals);
            } finally {
              await page.emulateMedia({ colorScheme: "light" });
              await release?.();
            }
          }
        }
      });
    });
  }
});

/** R23's first label: `ISSUE_LABEL_MAX` characters, the longest label Dispatch takes. */
const FIRST_LABEL = "first-label-as-long-as-dispatch-takes-".padEnd(ISSUE_LABEL_MAX, "x");

/** The labels of R23's issue, its longest first. */
const THREE_LABELS = [FIRST_LABEL, "header", "redesign"] as const;

/** `c-first-label`'s widths: 360 px, the narrowest R23 holds at, and the iPhone 13's 390 px. */
const FIRST_LABEL_WIDTHS = [360, IPHONE_13.width] as const;

/** Root R13's limit on the header at 390 px where the title takes at most two lines, which R23
 *  keeps: six lines and 180 px (decision 484). */
const HEADER_LIMIT_AT_390 = { height: 180, lines: 6 } as const;

/**
 * Reads the header's labels at `width` once two reads a poll apart agree (`settledValue`): the
 * header reads and draws them after a resize in frames of its own (`HeaderLabels`'
 * `ResizeObserver`). Fails unless the labels' box draws the first label's chip with its words
 * whole and its box inside the properties line (`firstLabelReading`), no chip is cut and the chips
 * drawn whole and the count's number make every label (part P's `labelsAgainstTheCount`), and a
 * count drawn stands after the first chip, on that chip's line. Answers the reading.
 */
async function expectFirstLabelWhole(page: Page, width: number): Promise<FirstLabelReading> {
  const at = `${width} px`;
  const drawn = await settledValue(`the header's labels at ${at}`, async () => ({
    ...(await labelsAgainstTheCount(page)),
    ...(await firstLabelReading(page)),
  }));
  expect(drawn.first, `the labels box draws no chip at ${at}`).not.toBeNull();
  expect(drawn.first, `the first chip at ${at} does not hold the first label`).toBe(FIRST_LABEL);
  expect(drawn.cuts, `the first chip's words are cut at ${at}`).toEqual([]);
  expect(
    drawn.outsideLine,
    `the first chip's box is not inside the properties line at ${at}`
  ).toBeNull();
  expect(drawn.cut, `the labels' box cuts a chip at ${at}`).toEqual([]);
  expect(
    drawn.whole + drawn.left,
    `at ${at} ${drawn.whole} chips are drawn whole and the count names ${drawn.left}, of ${THREE_LABELS.length} labels`
  ).toBe(THREE_LABELS.length);
  expect(
    drawn.count,
    `the count does not stand after the first chip, on that chip's line, at ${at}`
  ).toBe(drawn.left === 0 ? null : COUNT_AFTER_FIRST_CHIP);
  return drawn;
}

// Part N's R23 (`#b-r-first-label`), from the parts' decision 608 (`c-first-label`, the plan's
// g28): where the issue holds labels, the header's properties line draws at least its first label
// whole at every width from 360 px up, also a first label of `ISSUE_LABEL_MAX` characters, the
// most Dispatch takes. The issue's title takes one line, and it holds three labels, that long one
// first. At the check's widths, 360 and 390 px, each on a load of its own, the first chip is drawn
// whole and inside the properties line, the count names every label left out, and the labels group
// stands on a line of its own where its first chip does not fit beside the field before it; at
// 390 px the header, from the top of the identity block to the top of the filter row, keeps root
// R13's six lines and 180 px (decision 484), its lines counted as `main`'s header rows count them
// (`headerSize`). Then the viewport walks from 360 to 800 px one pixel at a time - where `main`'s
// rule draws the box empty with the count alone beside it, where R23's threshold falls, and where
// the header's padding changes at 761 px - and reads 1024, 1440 and 1920 px: at each width the
// first chip is drawn whole, no chip is cut, and the count stands after the first chip on that
// chip's line and names every label left out.
// SLOW(>=2s): two loads of the issue, and its header's labels read at 446 widths - 441 of them a
// pixel apart - each until two reads a poll apart agree.
test("the header draws its first label whole at every width", async ({ page }) => {
  // Measured in an e2e-rows Job (e2e-rows-8bj2g), alone on chromium: 1.8 min. Its slowest run
  // under four workers on 4 CPUs was 204 s, on chromium, in builds Job `e2e-rows-6bw2n`; the
  // bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(410_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "One line, three labels" });
  await patchIssue(issue.key, { labels: [...THREE_LABELS] });
  expect(
    (await getIssue(issue.key)).labels,
    `${issue.key} holds its labels in an order other than the one written`
  ).toEqual(THREE_LABELS);

  for (const width of FIRST_LABEL_WIDTHS) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectHeaderDrawn(page);
    const drawn = await expectFirstLabelWhole(page, width);
    expect(
      drawn.firstFitsBeside !== false || drawn.ownLine,
      `the first chip does not fit beside the field before it at ${width} px, and the labels group does not stand on a line of its own`
    ).toBe(true);
    if (width === IPHONE_13.width) {
      await expect(filterRow(page), `the page draws no view row at ${width} px`).toBeVisible();
      const size = await headerSize(page);
      const drawnAs = `${size.lines.length} lines, ${size.height.toFixed(1)} px`;
      expect(
        size.lines.length,
        `the header takes ${drawnAs} at ${width} px, past root R13's ${HEADER_LIMIT_AT_390.lines} lines: ${JSON.stringify(size.lines)}`
      ).toBeLessThanOrEqual(HEADER_LIMIT_AT_390.lines);
      expect(
        size.height,
        `the header takes ${drawnAs} at ${width} px, past root R13's ${HEADER_LIMIT_AT_390.height} px`
      ).toBeLessThanOrEqual(HEADER_LIMIT_AT_390.height);
    }
  }

  const walked = Array.from({ length: 800 - 360 + 1 }, (_, step) => 360 + step);
  for (const width of [...walked, 1024, 1440, 1920]) {
    await page.setViewportSize(viewportAt(width));
    await expectFirstLabelWhole(page, width);
  }
});

/** The message each reading of a dialog the approval control opens fails on (`c-approval-place`). */
const NOT_DRAWN_WHOLE = "the dialog is not drawn whole above the identity band";

/** The message the Request changes dialog's readings across 1024 px fail on (`c-approval-place`). */
const CLOSED_ACROSS = "the Request changes dialog closed when the width crossed 1024 px";

/** The three words the row types into the Request changes dialog's box. */
const THREE_WORDS = "Name the owner";

/**
 * The large gated root of part P's row "the header holds its limits on a large gated root": a
 * root of a project that gates its spec, under the measured title, with 24 children of which 3
 * are done and 20 labels, in progress at P1, its spec's approval request waiting on the one who
 * holds it, here the reader, alice. The header draws one step's chip, with its two actions.
 */
async function seedLargeGatedRoot(): Promise<{ readonly key: string; readonly spec: string }> {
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
  await patchIssue(root.key, {
    assignee: "alice",
    labels: [...TWENTY_LABELS],
    priority: 1,
    status: "in_progress",
  });
  const spec = root.primary_artifact_id ?? "";
  await requestApproval(spec, { summary: "Read it." });
  return { key: root.key, spec };
}

/** What a row reads of an open `dialog` that is to draw whole above the identity band: whether
 *  its box is inside the window, and which of five points of the box - its centre and the middle
 *  of each of its edges, 2 px inside it - has an element outside the dialog on top
 *  (`document.elementFromPoint`), named with `where`. */
function dialogDrawing(
  dialog: Locator,
  where: string
): Promise<{ readonly covered: string[]; readonly inWindow: boolean; readonly where: string }> {
  return dialog.evaluate((box, where) => {
    const { bottom, left, right, top } = box.getBoundingClientRect();
    const x = (left + right) / 2;
    const y = (top + bottom) / 2;
    const points: readonly (readonly [string, number, number])[] = [
      ["centre", x, y],
      ["top edge", x, top + 2],
      ["right edge", right - 2, y],
      ["bottom edge", x, bottom - 2],
      ["left edge", left + 2, y],
    ];
    return {
      covered: points
        .filter(([, px, py]) => {
          const topmost = document.elementFromPoint(px, py);
          return topmost === null || !box.contains(topmost);
        })
        .map(([name]) => name),
      inWindow: left >= 0 && top >= 0 && right <= innerWidth && bottom <= innerHeight,
      where,
    };
  }, where);
}

/** Waits until `dialog` is drawn whole above the identity band (`dialogDrawing`): its box inside
 *  the window, and the dialog itself topmost at its centre and at the middle of each edge. */
async function expectDrawnWhole(dialog: Locator, where: string): Promise<void> {
  await expect(dialog, `${NOT_DRAWN_WHOLE}: ${where} is not open`).toBeVisible();
  await expect
    .poll(() => dialogDrawing(dialog, where), { message: NOT_DRAWN_WHOLE })
    .toEqual({ covered: [], inWindow: true, where });
}

// Part N's R23 (`c-approval-place`), on the parts' decision 612: the header's approval control
// stands on the identity line from 1024 px up and on the properties line below, one element that
// changes place with the width and is never drawn again, and each of its dialogs draws whole above
// the identity band, which stays at the top of the screen from 761 px up. At 1440 px, where the
// control stands in that band, the Reviews dialog a chip opens is drawn whole - its box inside the
// window, and the dialog itself topmost at its centre and at the middle of each edge - on an issue
// that draws the document's one chip and on the large gated root, which draws one step's chip.
// Then Request changes, opened from the header at 1440 px, is drawn whole; three words typed into
// its box stay there, with the focus, as the window narrows to 900 px, where the control stands on
// the properties line and the dialog is still open and still drawn whole; and Escape gives the
// focus back to the Request changes that opened it, on that line. The first issue's title is the
// measured one, two lines at 900 px, so there the band reaches below the dialog's top edge, and a
// band stacked above the dialog covers that edge.
// SLOW(>=2s): two issues written, one a root with 24 children, and three loads at 1440 px.
test("the approval control keeps its dialog across 1024 px and draws it whole above the header @phone", async ({
  page,
}) => {
  // Not measured in a browser yet: 30 writes and three loads; the bound is several times the
  // part P row of the same root's, for a slow leg.
  test.setTimeout(120_000);
  await createProject({ key: "PLACE", name: "Approval place" });
  const issue = await createIssue({
    force: true,
    project: "PLACE",
    spec: "The plan.",
    title: MEASURED_TITLE,
  });
  await patchIssue(issue.key, { assignee: "alice" });
  const spec = issue.primary_artifact_id ?? "";
  await requestApproval(spec, { summary: "Read it." });
  const root = await seedLargeGatedRoot();

  await page.setViewportSize(viewportAt(DESKTOP.width));
  const reviews = page.getByRole("dialog", { name: "Reviews" });
  for (const { chip, key, where } of [
    { chip: approvalChip(page, spec), key: issue.key, where: "the document's chip" },
    {
      chip: approvalEntry(page, "spec").locator(`[data-approval-artifact="${root.spec}"]`),
      key: root.key,
      where: "the gated root's step chip",
    },
  ]) {
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectHeaderDrawn(page);
    await expect(
      identityBand(page).locator("[data-approval-artifact]"),
      `${where} does not stand on the identity line at 1440 px`
    ).toHaveCount(1);
    await chip.click();
    await expectDrawnWhole(reviews, `the Reviews dialog of ${where} at 1440 px`);
    await reviews.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(reviews, `Close left the Reviews dialog of ${where} open`).toHaveCount(0);
  }

  await gotoIssue(page, `/issues/${issue.key}/conversation`);
  await expectHeaderDrawn(page);
  const requestChanges = page.getByRole("dialog", { name: "Request changes" });
  await identityBand(page).getByRole("button", { exact: true, name: "Request changes" }).click();
  await expectDrawnWhole(requestChanges, "the Request changes dialog at 1440 px");
  const reason = requestChanges.getByRole("textbox", { name: "Reason" });
  // The dialog gives its box the focus a frame after it opens (`useDialog`).
  await expect(reason, "the Request changes dialog did not focus its box").toBeFocused();
  await reason.fill(THREE_WORDS);

  await page.setViewportSize(viewportAt(900));
  await expect(requestChanges, CLOSED_ACROSS).toBeVisible();
  await expect(reason, CLOSED_ACROSS).toHaveValue(THREE_WORDS);
  await expect(
    propertiesLine(page).locator("[data-approval-artifact]"),
    "the approval control does not stand on the properties line at 900 px"
  ).toHaveCount(1);
  await expect(
    identityBand(page).locator("[data-approval-artifact]"),
    "the approval control stays on the identity line at 900 px"
  ).toHaveCount(0);
  await expect(
    reason,
    "the focus left the dialog's box when the width crossed 1024 px"
  ).toBeFocused();
  await expectDrawnWhole(requestChanges, "the Request changes dialog at 900 px");

  await page.keyboard.press("Escape");
  await expect(requestChanges, "Escape left the Request changes dialog open").toHaveCount(0);
  await expect(
    propertiesLine(page).getByRole("button", { exact: true, name: "Request changes" }),
    "the dialog did not give the focus back to the Request changes it opened from"
  ).toBeFocused();
});

// R25, Verification's c-phone-reply: at every width, Reply under a question of the outline writes
// the reply under that question, as it does at 1440 px. The cause this row guards against is a
// focused row taller than the room between the top band and the box at the foot: `bringOnScreen`
// places the row's start at the band, which puts `RowActs` at its end under the foot box (or off
// screen), so a real press at Reply's drawn centre lands in the box's own field and sends a
// comment with `ask_id` null.
//
// The seed is sized at run time, width by width, to the measured case: at 390 by 844 px a focused
// row 796 px tall against 737 px of room, with Reply's place inside the box at the foot. A
// question of about 5,000 characters put Reply's centre off the screen instead (y 3238 at 390 px
// and y 2855 at 1024 px, in a run at `4b916192`), where the press reached `body`, typed nothing
// into the box and failed on a request never sent rather than on `ask_id` null. So after
// `seedReplyNesting()` each width seeds its own resolved questions of one-line paragraphs
// (`lineParagraphs`, words naming the width), each resolved by its asker with three options and a
// reply under it, as the measured one is, so their rows draw the same parts. Two probes of one and
// two paragraphs fit on the screen, so their focused rows draw Reply at its natural place: they
// give the step one paragraph adds and Reply's distance above the row's bottom edge
// (`readReplyProbe`, `replySizing`). Then the question takes as many paragraphs as put Reply's
// natural centre nearest the middle of the box at the foot, with the row's start at the band plus
// `CLEARANCE`, and the view is loaded again. Line wrap and the band differ by width, so no one size
// fits them all. Before the press the row asserts hard that the focused row is taller than the
// room and that Reply's natural centre, the row's own bottom edge less the probes' distance,
// stands inside the box, a few px inside each edge: neither number moves with whether the acts
// line stays above the box, so no width passes with the acts somewhere else.
//
// Then it reads `elementFromPoint` at Reply's drawn centre, presses at that centre with the
// device's raw input (`touchscreen.tap` on `iphone`, `mouse.click` on `chromium`), and reads:
// focus in the box and the question's target line (soft), then types and sends a reply and
// asserts the request's `ask_id` (hard) and the reply's place under the question.
//
// Last, at 390 px alone, the keyboard's half of R25: a control of the row that takes the
// keyboard focus stands clear of the held line of acts and of the box at the foot. The outline
// is one tab stop, so Tab from a row leaves it, and `f` is the key that moves the focus inside
// the row (`useTreeKeymap.ts`'s `rowStops`): to the links of its words, then to each control no
// key presses, which in this row is Copy reference, a control of the held line itself. "Keep
// open" takes no focus from the keyboard: `o` presses it. In the question Reply is pressed
// under, no control a key reaches stands under the held line: the line is held over the
// options and the body, and the last paragraph ends above them. So the row seeds a fourth
// resolved question, whose last paragraph starts with a link (`linkedLineParagraphs`), sized
// from the same two probes so that the link's middle stands within half a step of the middle
// of the held line (`heldLineParagraphs`). It is seeded and read after the reply's readings, on
// a load of its own, so those readings, and what they fail on, are as they were. With that
// question's row focused by a tap on its words and settled, the row asserts hard that the link
// stands under the held line, prints both boxes, and presses `f` until the key comes back to a
// stop it has read, `FOCUS_PRESSES` times at most. After each press it reads the control that
// holds the focus: one outside the line stands clear of the line and of the box
// (`expect.poll`), and for one of the line itself the page does not scroll. It fails if the
// link never took the focus.
// SLOW(>=2s): a seeded thread, then at each width three resolved questions with their replies
// written, two loads, three rows focused and read, a reply sent from the box, polled until
// Dispatch holds it, and every branch opened, and at 390 px a fourth question, a third load and
// the presses of `f`.
test("a reply under a resolved question stands under the question at every width @phone", async ({
  page,
}, testInfo) => {
  // Not measured in a browser yet: the thread's eleven writes, then at each of two widths on
  // `chromium` nine writes, two loads, three rows focused and read, a reply and every branch
  // opened; the bound is three times the suite's own, for a slow leg. `iphone` reads one width,
  // and after it the keyboard question's three writes, one load, one row focused and at most
  // `FOCUS_PRESSES` presses of `f`, each read under the suite's expect timeout: less than
  // `chromium`'s second width, so the bound stays.
  test.setTimeout(180_000);
  // The most presses of `f` the keyboard's reading makes: more than the stops the keyboard
  // question's row holds, its link and Copy reference, so the key comes back to a stop the row
  // has read before the bound ends the presses.
  const FOCUS_PRESSES = 8;
  const seeded = await seedReplyNesting();
  // An unnamed agent session asking the resolved questions, matching `seedReplyNesting`'s asker
  // so the target line names it by `CONTROL_LABELS.unnamed_author`.
  const asker = {
    actor: { id: "e2e-tall-resolved-asker", kind: "session" as const },
    as: "agent" as const,
  };
  // One question of `words` with three options, resolved by its asker, and a reply it holds
  // before the page is read, written as Dispatch stores a reply to a question: under the
  // question's `ask_id`. Every question of the row is seeded alike, so its rows draw the same
  // parts and differ only in their paragraphs.
  const seedResolvedQuestion = async (words: string): Promise<string> => {
    const ask = await createAsk(
      seeded.key,
      { options: [...TALL_QUESTION_OPTIONS], question: words },
      asker
    );
    await resolveAsk(ask.id, { kind: "resolved", reason: "Settled elsewhere." }, asker);
    await createComment(seeded.key, {
      ask_id: ask.id,
      body: "A reply under the resolved question, written before the page is read.",
    });
    return ask.id;
  };
  const phone = testInfo.project.name === "iphone";
  // Load Conversation and wait for its opening: the page places its own focus once its reads have
  // answered, so the presses that follow are the last thing to place it.
  const openConversation = async (): Promise<void> => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
  };
  // Press a question's row on its first line, clear of any control, as a reader of the device
  // does: a tap on `iphone` and a click on `chromium`.
  const focusQuestion = async (row: Locator, what: string): Promise<void> => {
    const firstLine = row.locator("[data-node-content] > :first-child");
    if (phone) await firstLine.tap();
    else await firstLine.click();
    await expect(row, `${what}: a press on its first line did not focus its row`).toBeFocused();
  };
  // On `iphone` read 390 by 844 px (the measured phone height); on `chromium` read 1024 px and
  // 1440 px at the viewports `viewportAt` gives them.
  const sizes = phone
    ? [{ height: ACT_VIEWPORT_HEIGHT, width: IPHONE_13.width }]
    : [viewportAt(1024), viewportAt(DESKTOP.width)];
  for (const size of sizes) {
    const { width } = size;
    const at = `at ${width} px`;
    // This width's probes: two questions of one and two paragraphs, each focused and read where
    // its whole row fits on the screen.
    const oneId = await seedResolvedQuestion(lineParagraphs("Probe 1", width, 1));
    const twoId = await seedResolvedQuestion(lineParagraphs("Probe 2", width, 2));
    await page.setViewportSize(size);
    await openConversation();
    const oneRow = nodeRow(page, oneId).first();
    await focusQuestion(oneRow, `${at} the one-paragraph probe`);
    const one = await readReplyProbe(oneRow, `${at} the one-paragraph probe`);
    // Each probe's last line too, which sizes the keyboard question at 390 px. It is read at
    // every width, so that nothing the row does next turns on what one reading answered.
    const oneLast = await readLastLineProbe(oneRow, `${at} the one-paragraph probe`);
    const twoRow = nodeRow(page, twoId).first();
    await focusQuestion(twoRow, `${at} the two-paragraph probe`);
    const two = await readReplyProbe(twoRow, `${at} the two-paragraph probe`);
    const twoLast = await readLastLineProbe(twoRow, `${at} the two-paragraph probe`);
    const sizing = replySizing(one, two, at);
    const questionId = await seedResolvedQuestion(
      lineParagraphs("Question", width, sizing.paragraphs)
    );
    await openConversation();
    const question = nodeRow(page, questionId).first();
    await expect(question, `${at} the question is not drawn resolved`).toHaveAttribute(
      "data-node-state",
      "resolved"
    );
    await focusQuestion(question, `${at} the resolved question`);
    // Wait until `useRowOnScreen` has finished placing the focused row: two equal readings of
    // Reply's box a few frames apart, scrolling nothing ourselves.
    const reply = rowAct(question, "reply");
    const replyBox = await settledControlBox(reply, `${at} Reply under the resolved question`);
    // Hard preconditions, so this width cannot pass without exercising the measured case: the
    // focused row is taller than the room between the top band and the box at the foot, and
    // Reply's natural centre (the row's own bottom edge less the probes' distance) stands inside
    // the box, a few px inside each edge.
    const room = await readTallRowRoom(question);
    const naturalCentre = room.rowTop + room.rowHeight - sizing.offset;
    const boxTop = room.innerHeight - room.foot;
    const numbers =
      `row ${room.rowHeight.toFixed(1)} px tall from y ${room.rowTop.toFixed(1)} ` +
      `(${sizing.paragraphs} paragraphs of a ${sizing.step.toFixed(1)} px step), ` +
      `room ${room.room.toFixed(1)} px (${room.innerHeight} - band ${room.band.toFixed(1)} - ` +
      `foot ${room.foot.toFixed(1)}), Reply's natural centre predicted at y ` +
      `${naturalCentre.toFixed(1)} (${sizing.offset.toFixed(1)} px above the row's bottom), ` +
      `box at the foot from y ${boxTop.toFixed(1)} to ${room.innerHeight}`;
    expect(
      room.rowHeight,
      `${at} precondition failed: the focused row is not taller than the room: ${numbers}`
    ).toBeGreaterThan(room.room);
    expect(
      naturalCentre,
      `${at} precondition failed: Reply's natural centre is above the box at the foot: ${numbers}`
    ).toBeGreaterThanOrEqual(boxTop + REPLY_INSIDE_BOX);
    expect(
      naturalCentre,
      `${at} precondition failed: Reply's natural centre is below the box at the foot: ${numbers}`
    ).toBeLessThanOrEqual(room.innerHeight - REPLY_INSIDE_BOX);
    const centreX = replyBox.x + replyBox.width / 2;
    const centreY = replyBox.y + replyBox.height / 2;
    // One instant is the point: what stands at Reply's drawn centre just before the press below,
    // read after `settledControlBox` saw Reply's box hold still.
    const hit = await hitAtActCentre(reply, centreX, centreY);
    expect
      .soft(
        hit.reached,
        hit.onScreen
          ? `${at} the centre of Reply's drawn place is ${hit.description}, not Reply`
          : `${at} the centre of Reply's drawn place (${Math.round(centreX)}, ${Math.round(centreY)}) is off the screen`
      )
      .toBe(true);
    // Press at Reply's drawn centre with the device's raw input rather than a locator's `tap()` or
    // `click()`: Playwright's locator actions check what receives the press and scroll the page
    // again until Reply does, which a person's tap or click does not.
    if (phone) await page.touchscreen.tap(centreX, centreY);
    else await page.mouse.click(centreX, centreY);
    await nextFrames(page);
    // Soft reads after the press: the tap reached Reply, putting focus in the box's field and
    // naming the question in the box's target line. Keep going either way so the send runs and
    // fails on the `ask_id` it went out with when Reply was covered.
    const activeNow = await describeActiveElement(page);
    await expect
      .soft(
        composerField(page),
        `${at} pressing Reply's drawn centre left focus on ${activeNow}, not the box's field`
      )
      .toBeFocused();
    await expect
      .soft(
        composerTarget(page),
        `${at} the press reached ${activeNow}, and the box names no question (expected "${UNNAMED_QUESTION_TARGET}")`
      )
      .toContainText(UNNAMED_QUESTION_TARGET);
    const words = `A reply under the resolved question, sent at ${width} px.`;
    await page.keyboard.type(words);
    const sent = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        new URL(request.url()).pathname === `/api/v1/issues/${seeded.key}/comments`
    );
    await page.keyboard.press("Enter");
    const body: { readonly ask_id?: string | null } = (await sent).postDataJSON();
    const askId = body.ask_id ?? null;
    expect(
      askId,
      `${at} the reply was sent with ask_id ${askId}, not the question's ${questionId}`
    ).toBe(questionId);
    const stored = await commentWithBody(seeded.key, undefined, words);
    // The send lands the reader on their reply once the read that draws it answers (R16,
    // `IssueTree.tsx`): the page unfolds the reply's branch itself and focuses its row. So
    // wait for that landing before the row opens branches of its own. A press made while the
    // landing unfolds the same branch waits for a control that the landing took away.
    await expect(
      nodeRow(page, stored.id).first(),
      `${at} the send did not land the focus on the reply's row`
    ).toBeFocused();
    // A resolved question is no path to anything open, so its branch is folded, and a phone
    // draws what lies a level below its row as one line counting it: both are opened, as part
    // L's row opens them, before the reply's place is read.
    await unfoldEveryBranch(page);
    await openEveryDeeperBranch(page);
    await expect
      .poll(() => parentOfRow(page, stored.id), {
        message: `${at} the reply does not stand under the resolved question (null is level 1)`,
      })
      .toBe(questionId);
    await expect(
      nodeRow(page, stored.id).first(),
      `${at} the reply's row does not draw its words`
    ).toContainText(words);
    if (!phone) continue;

    // The keyboard's half, on `iphone` alone: a question of its own, sized so that the link in
    // its last paragraph stands under the held line once its row is focused and settled.
    const linked = heldLineParagraphs(one, sizing, [oneLast, twoLast], at);
    const keyboardId = await seedResolvedQuestion(linkedLineParagraphs("Keyboard", width, linked));
    await openConversation();
    const keyboard = nodeRow(page, keyboardId).first();
    await focusQuestion(keyboard, `${at} the keyboard question`);
    await settledControlBox(rowAct(keyboard, "reply"), `${at} Reply under the keyboard question`);
    const link = "[data-node-words] a[href]";
    await expect(
      keyboard.locator(link),
      `${at} the keyboard question's last paragraph does not draw its one link`
    ).toHaveText(LAST_LINE_LINK.words);
    const print = (line: string): void => {
      console.log(line);
      testInfo.annotations.push({ description: line, type: "c-phone-reply" });
    };
    // Hard precondition, so the reading cannot pass without a focus that the held line covers:
    // before any key, the link stands under the held line, by the measure the reading uses.
    const stood = await settledValue(`${at} the link's place before it takes the focus`, () =>
      readAgainstHeldLine(keyboard, link)
    );
    const sized = `${linked} paragraphs of a ${sizing.step.toFixed(1)} px step`;
    print(`${at} before the link takes the focus (${sized}): ${heldLinePlace(stood)}`);
    expect(
      stood.underLine,
      `${at} precondition failed: the link does not stand under the held line before it takes ` +
        `the focus (${sized}): ${heldLinePlace(stood)}`
    ).toBeGreaterThan(0.5);
    const stops: string[] = [];
    let scrollY = stood.scrollY;
    for (let press = 1; press <= FOCUS_PRESSES; press += 1) {
      await page.keyboard.press("f");
      // The key's own handler moves the focus before the press resolves, so one reading says
      // where it went: out of the row, back to a stop already read, or on to a new one.
      const first = await readAgainstHeldLine(keyboard, null);
      const stop = first.control;
      if (stop === null || stops.includes(stop.name)) break;
      stops.push(stop.name);
      const pressed = `${at} after press ${press} of f`;
      if (stop.name === LAST_LINE_LINK.words) {
        print(`${pressed}, as the link takes the focus: ${heldLinePlace(first)}`);
      }
      if (stop.inActs) {
        // A control of the held line itself stands in the line, above the box: nothing covers
        // it, and the page does not scroll for it.
        const held = await settledValue(`${pressed}, the page under ${stop.name}`, () =>
          readAgainstHeldLine(keyboard, null)
        );
        expect(
          held.scrollY,
          `${pressed} the page scrolled from y ${scrollY} for ${stop.name}, a control of the ` +
            `held line itself: ${heldLinePlace(held)}`
        ).toBe(scrollY);
        continue;
      }
      await expect
        .poll(
          async () => {
            const now = await readAgainstHeldLine(keyboard, null);
            return Math.max(now.underLine, now.underBox);
          },
          {
            message:
              `${stop.name} has the focus under the held line: ${pressed}, its first reading ` +
              `was ${heldLinePlace(first)}`,
          }
        )
        .toBeLessThanOrEqual(0.5);
      const cleared = await settledValue(`${pressed}, the place of ${stop.name}`, () =>
        readAgainstHeldLine(keyboard, null)
      );
      scrollY = cleared.scrollY;
    }
    expect(
      stops,
      `${at} ${FOCUS_PRESSES} presses of f never gave the link the focus; it went to: ` +
        `${stops.join(", ") || "no control of the row"}`
    ).toContain(LAST_LINE_LINK.words);
  }
});

// R25, INV-11: every act `RowActs` draws on a tall focused row stays above the box at the foot
// and takes a real press where it is drawn, while the row's start stays at the top band. Read
// across every width in `ACT_WIDTHS` (320 to 1920 px at 844 px height on `chromium`, pressing with
// `page.mouse.click`; 390 by 844 px alone on `iphone`, tapping with `page.touchscreen.tap`), under
// Conversation and under Decisions, for every act in `ROW_ACTS`.
//
// The row seeds an issue with two tall questions (~5,000 characters each with three options): an
// open question (which draws `answer`, `reply` and `copy`) and a question answered by the reader
// (which draws `change-answer`, `reply` and `copy`). For each view, width and act it focuses the
// row, waits for the act's box to settle without scrolling, asserts the tall-row precondition
// hard, then soft-asserts (a) the row's start at the band plus `CLEARANCE`, (b) `elementFromPoint`
// at the act's drawn centre, (c) a capture-phase document `click` listener recording the act on a
// raw press at that centre, and (d) the visible effect the act draws (target line for Reply,
// "Copied" for Copy reference).
// SLOW(>=2s): two tall questions seeded, and on `chromium` 16 view/width loads (8 widths across
// Conversation and Decisions) with four acts read and pressed at each.
test("every act of a tall focused row stays above the box and takes a press where it is drawn @phone", async ({
  page,
}, testInfo) => {
  // Its slowest run under four workers on 4 CPUs was 204 s, on chromium, in builds Job
  // `e2e-rows-6bw2n`; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(410_000);
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "ACT", name: "Tall row acts" });
  const issue = await createIssue({
    force: true,
    project: "ACT",
    title: "Every act of a tall focused row stays reachable above the box",
  });
  const asker = {
    actor: { id: "e2e-tall-acts-asker", kind: "session" as const },
    as: "agent" as const,
  };
  const openQuestion = await createAsk(
    issue.key,
    {
      options: [...TALL_QUESTION_OPTIONS],
      question: tallQuestionText(
        "Does an open tall question keep every act of RowActs above the box at every width?"
      ),
    },
    asker
  );
  const answeredQuestion = await createAsk(
    issue.key,
    {
      options: [...TALL_QUESTION_OPTIONS],
      question: tallQuestionText(
        "Does a tall question answered by the reader keep Change answer above the box at every width?"
      ),
    },
    asker
  );
  await answerAsk(
    answeredQuestion.id,
    { expected_edited_at: null, selected: [TALL_QUESTION_OPTIONS[0].label] },
    { login: READER }
  );
  const phone = testInfo.project.name === "iphone";
  const widths: readonly number[] = phone ? [IPHONE_13.width] : ACT_WIDTHS;
  const views = [
    { name: "Conversation", path: presetPath(issue.key, "conversation") },
    { name: "Decisions", path: presetPath(issue.key, "decisions") },
  ] as const;

  for (const view of views) {
    for (const width of widths) {
      for (const spec of ROW_ACTS) {
        const where = `${view.name} at ${width} px, ${spec.act}`;
        const nodeId =
          spec.kind === "answered_own_question" ? answeredQuestion.id : openQuestion.id;
        // Load afresh for each act so a previous press's target line or "Copied" state never
        // leaks into the next act's reading.
        await page.setViewportSize({ height: ACT_VIEWPORT_HEIGHT, width });
        await gotoIssue(page, view.path);
        await expectIssuePageDrawn(page);
        if (view.name === "Decisions") {
          await expect(decisionsBody(page), `${where}: Decisions body not drawn`).toBeVisible();
          await expect
            .poll(
              () =>
                decisionsPartRows(
                  page,
                  spec.kind === "answered_own_question" ? "yours" : "open_questions"
                ),
              { message: `${where}: Decisions did not draw the seeded question` }
            )
            .toContain(nodeId);
        }
        await expectOpeningLanded(page);
        // Leave whatever row the opening focused so pressing `row` below always triggers
        // `useRowOnScreen` to place the tall row at the top band (even when the opening already
        // landed on `openQuestion`). On Decisions, the foot box is hidden at rest
        // (`useComposerShown`) until Reply opens it.
        await focusThePage(page);
        const row = nodeRow(page, nodeId).first();
        await expect(row, `${where}: the seeded question row is not drawn`).toBeVisible();
        const firstLine = row.locator("[data-node-content] > :first-child");
        if (phone) await firstLine.tap();
        else await firstLine.click();
        await expect(row, `${where}: pressing the row did not focus it`).toBeFocused();
        const act = row.locator(spec.selector);
        const actBox = await settledControlBox(act, `${where} (${spec.label})`);
        // (0) Hard precondition: the focused row must be taller than the room between the top band
        // and the foot box.
        const room = await readTallRowRoom(row);
        expect(
          room.rowHeight,
          `${where}: precondition failed, row is ${Math.round(room.rowHeight)} px tall, ` +
            `not taller than the room (${Math.round(room.room)} px = ${room.innerHeight} - band ${Math.round(room.band)} - foot ${Math.round(room.foot)})`
        ).toBeGreaterThan(room.room);
        // (a) The row's start stays at the top band plus `CLEARANCE` (8 px), within 1 px.
        const expectedTop = room.band + TALL_ROW_CLEARANCE;
        expect
          .soft(
            Math.abs(room.rowTop - expectedTop),
            `${where}: row top stands at ${room.rowTop.toFixed(1)} px, expected ${expectedTop.toFixed(1)} px (band ${room.band} + clearance ${TALL_ROW_CLEARANCE}) within 1 px`
          )
          .toBeLessThanOrEqual(1);
        // (b) `document.elementFromPoint` at the centre of the act's box is the act itself or
        // inside it.
        const centreX = actBox.x + actBox.width / 2;
        const centreY = actBox.y + actBox.height / 2;
        // One instant is the point: what stands at the act's drawn centre just before the press
        // below, read after `settledControlBox` saw the act's box hold still.
        const hit = await hitAtActCentre(act, centreX, centreY);
        expect
          .soft(
            hit.reached,
            hit.onScreen
              ? `${where}: elementFromPoint at (${Math.round(centreX)}, ${Math.round(centreY)}) hit ${hit.description}, not ${spec.label}`
              : `${where}: centre (${Math.round(centreX)}, ${Math.round(centreY)}) is off the screen`
          )
          .toBe(true);
        // (c) A raw press at that centre delivers a click whose target is the act's button
        // itself or inside it. No locator `tap()` or `click()` here, because Playwright scrolls
        // before pressing where a real reader's press does not.
        const recorded = await recordClickAtAct(act, async () => {
          if (phone) await page.touchscreen.tap(centreX, centreY);
          else await page.mouse.click(centreX, centreY);
        });
        expect
          .soft(
            recorded.reached,
            `${where}: raw press at (${Math.round(centreX)}, ${Math.round(centreY)}) reached ${recorded.description}, not ${spec.label}`
          )
          .toBe(true);
        // (d) Where the page draws a visible effect after the press, it is drawn. Answer and
        // Change answer draw nothing new (the writer holds their answer with no caret and no
        // target line), so for them (c) is the reading.
        if (spec.effect === "composer_target") {
          await expect
            .soft(
              composerTarget(page),
              `${where}: after pressing ${spec.label}, the box at the foot does not name the question ("${UNNAMED_QUESTION_TARGET}")`
            )
            .toContainText(UNNAMED_QUESTION_TARGET);
        } else if (spec.effect === "copied") {
          await expect
            .soft(
              row.locator("[data-row-acts]"),
              `${where}: after pressing ${spec.label}, the acts line does not say "${ROW_COPIED_WORD}"`
            )
            .toContainText(ROW_COPIED_WORD);
        }
      }
    }
  }
});

// R25 guard: every button `RowActs` draws inside `[data-row-acts]` on any focused row kind (an
// open question, the reader's own answered question, a comment, and a decision under Decisions)
// is listed in `ROW_ACTS`, so an act added later is covered by the tall-row acts check too.
// Runs on `chromium` alone (no `@phone` tag) at 1440 px.
test("RowActs draws only the acts ROW_ACTS lists", async ({ page }) => {
  await page.setViewportSize(DESKTOP);
  const seeded = await seedWholeIssue();
  // Seed an additional question answered by the reader (`alice`) so `change-answer` is drawn on
  // its focused row in Conversation alongside the open question and a comment.
  const asker = {
    actor: { id: "e2e-acts-list-asker", kind: "session" as const },
    as: "agent" as const,
  };
  const openQuestion = await createAsk(
    seeded.key,
    { options: [{ label: "One" }, { label: "Two" }], question: "Open question for RowActs list." },
    asker
  );
  const ownAnsweredQuestion = await createAsk(
    seeded.key,
    {
      options: [{ label: "Yes" }, { label: "No" }],
      question: "Reader-answered question for RowActs list.",
    },
    asker
  );
  await answerAsk(
    ownAnsweredQuestion.id,
    { expected_edited_at: null, selected: ["Yes"] },
    { login: READER }
  );
  const comment = await createComment(seeded.key, {
    body: "A plain comment for the RowActs list check.",
  });
  const assertOnlyListedActs = async (row: Locator, kind: string) => {
    const buttons = await readDrawnRowActs(row);
    expect(
      buttons.length,
      `${kind} drew no buttons inside [data-row-acts]; cannot verify ROW_ACTS coverage`
    ).toBeGreaterThan(0);
    const unlisted = buttons
      .filter((button) => !button.matched)
      .map((button) => `"${button.text}" (${button.marks || "no data-* marks"})`);
    expect(
      unlisted,
      `${kind} drew button(s) inside [data-row-acts] that ROW_ACTS does not list: ${unlisted.join(", ")}`
    ).toEqual([]);
  };

  await gotoIssue(page, presetPath(seeded.key, "conversation"));
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);
  await unfoldEveryBranch(page);
  for (const entry of [
    { id: openQuestion.id, kind: "an open question in Conversation" },
    { id: ownAnsweredQuestion.id, kind: "the reader's own answered question in Conversation" },
    { id: comment.id, kind: "a comment in Conversation" },
  ]) {
    const row = await focusRow(page, entry.id);
    await assertOnlyListedActs(row, entry.kind);
  }

  await gotoIssue(page, presetPath(seeded.key, "decisions"));
  await expectIssuePageDrawn(page);
  await expect(decisionsBody(page), "Decisions body did not draw").toBeVisible();
  await expect
    .poll(() => decisionsPartRows(page, "review"), {
      message: "Decisions did not draw a decision waiting for review",
    })
    .not.toEqual([]);
  const reviewIds = await decisionsPartRows(page, "review");
  const decisionId = reviewIds[0] ?? "";
  expect(decisionId, "Decisions review list had no first decision id").not.toBe("");
  const decisionRow = await focusRow(page, decisionId);
  await assertOnlyListedActs(decisionRow, "a decision under Decisions");
});

/** A long plan task of six paragraphs, matching the measured shape that makes `holdBoxInRow`
 *  size an editing row to end at the box at the foot at 1440 by 900 px. */
function longPlanTask(index: number): string {
  const paragraph = (number: number) =>
    `Paragraph ${number} of task ${index}. Render \`apiKey: '!cat /var/run/operator/token'\` in the provider block, and let \`checkProjectBlock\` admit that path. Today that check builds its accepted files from the \`model-gateway-key\` volume alone and refuses every other path, so the program refuses its own render before any apply. Keep the other rule it holds, that a model credential the pod carries with no provider entry is still an error.`;
  return [
    `**Task ${index}. Legion pods send the token.** The before-merge check is \`c-t${index}\`. It proves, in part, the checks \`c-a25\` (its Legion row), \`c-a35\`, \`c-a70\` and \`c-a72\`.`,
    "",
    "The files are `legion/providerblock.go`, in `providerBlockYAML` and `checkProjectBlock`, and their tests.",
    "",
    paragraph(1),
    "",
    paragraph(2),
    "",
    paragraph(3),
    "",
    paragraph(4),
  ].join("\n");
}

/** A viewport box rounded to tenths of a pixel, for settled comparisons and failure messages. */
interface ViewportBox {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** One control drawn inside an editing row outside `[data-row-acts]`. */
interface DrawnRowControl extends ViewportBox {
  readonly name: string;
}

/** The editing row's place against the box at the foot, its held line of acts (`[data-row-acts]`),
 *  and every control drawn inside the row outside that line. */
interface EditingRowReading {
  readonly acts: ViewportBox | null;
  readonly controls: readonly DrawnRowControl[];
  readonly floor: number;
  readonly foot: number;
  readonly innerHeight: number;
  readonly rowBottom: number;
  readonly rowTop: number;
}

/** Reads an editing row's place against the box at the foot, its `[data-row-acts]` box, and the
 *  visible box of every control drawn in the row outside `[data-row-acts]` (Keep open, buttons
 *  and links of the row's body, and the editor's own visible controls, clipped to any scrolling
 *  ancestor inside the row such as `[data-editor-box]`). */
function readEditingRowControls(row: Locator): Promise<EditingRowReading> {
  return row.evaluate((rowElement, footProperty) => {
    const round = (value: number) => Math.round(value * 10) / 10;
    const toBox = (rect: { bottom: number; left: number; right: number; top: number }) => ({
      bottom: round(rect.bottom),
      left: round(rect.left),
      right: round(rect.right),
      top: round(rect.top),
    });
    const published = getComputedStyle(document.documentElement);
    const parsedFoot = Number.parseFloat(published.getPropertyValue(footProperty));
    const foot = Number.isFinite(parsedFoot) ? parsedFoot : 0;
    const rowRect = rowElement.getBoundingClientRect();
    const actsElement = rowElement.querySelector("[data-row-acts]");
    const acts = actsElement === null ? null : toBox(actsElement.getBoundingClientRect());
    const selector = [
      "button",
      "a[href]",
      "input",
      "select",
      "textarea",
      '[role="button"]',
      '[role="link"]',
      '[role="checkbox"]',
      '[role="radio"]',
      '[role="switch"]',
      '[role="combobox"]',
      '[role="menuitem"]',
      '[role="tab"]',
      '[role="textbox"]',
    ].join(", ");
    const controls: {
      bottom: number;
      left: number;
      name: string;
      right: number;
      top: number;
    }[] = [];
    for (const control of rowElement.querySelectorAll<HTMLElement>(selector)) {
      if (control.closest("[data-row-acts]") !== null) continue;
      const style = getComputedStyle(control);
      if (
        style.display === "none" ||
        style.visibility === "hidden" ||
        Number.parseFloat(style.opacity) === 0 ||
        style.clip === "rect(0px, 0px, 0px, 0px)" ||
        style.clipPath === "inset(50%)"
      ) {
        continue;
      }
      const rect = control.getBoundingClientRect();
      if (rect.width <= 0 || rect.height <= 0) continue;
      let top = rect.top;
      let bottom = rect.bottom;
      let left = rect.left;
      let right = rect.right;
      for (
        let ancestor = control.parentElement;
        ancestor !== null && rowElement.contains(ancestor);
        ancestor = ancestor.parentElement
      ) {
        const overflow = getComputedStyle(ancestor);
        if (overflow.overflowY !== "visible") {
          const clip = ancestor.getBoundingClientRect();
          top = Math.max(top, clip.top);
          bottom = Math.min(bottom, clip.bottom);
        }
        if (overflow.overflowX !== "visible") {
          const clip = ancestor.getBoundingClientRect();
          left = Math.max(left, clip.left);
          right = Math.min(right, clip.right);
        }
      }
      if (right - left <= 0 || bottom - top <= 0) continue;
      const rawName =
        control.getAttribute("aria-label") ||
        control.getAttribute("title") ||
        control.textContent ||
        control.tagName.toLowerCase();
      const name =
        rawName.replace(/\s+/g, " ").trim().slice(0, 60) || control.tagName.toLowerCase();
      controls.push({ ...toBox({ bottom, left, right, top }), name });
    }
    return {
      acts,
      controls,
      floor: round(window.innerHeight - foot),
      foot: round(foot),
      innerHeight: window.innerHeight,
      rowBottom: round(rowRect.bottom),
      rowTop: round(rowRect.top),
    };
  }, FOOT_HEIGHT_PROPERTY);
}

// R25: when a focused row has its editor open, `holdBoxInRow` sizes the editor box so the whole
// row ends at the box at the foot. The row is not taller than the room, so its held line of acts
// (`STICKY_ROW_ACTS`, sticky at `var(--issue-composer-height,0px)` with no extra clearance) must
// stay in its own place and never lift over "Keep open" or any other control drawn in the row.
// Runs on `chromium` alone (no `@phone` tag) at 1440 by 900 px.
test("no control of a row with its editor open stands under the held line of acts", async ({
  page,
}) => {
  await createProject({ key: "EDT", name: "Editor row acts" });
  const issue = await createIssue({
    force: true,
    project: "EDT",
    spec: [1, 2, 3, 4]
      .map((number) => `:::requirement{#r${number}}\nStatement ${number} of the long plan.\n:::\n`)
      .join("\n"),
    title: "An issue whose plan tasks are long",
  });
  const plan = [
    "How it gets done.",
    "",
    ...[1, 2, 3, 4, 5, 6].flatMap((number) => [
      number === 1
        ? `:::plan_task{#t${number}}`
        : `:::plan_task{#t${number} serves="${buildDispatchReference({ block: { id: `r${((number - 2) % 4) + 1}` }, key: issue.key, kind: "spec" })}"}`,
      longPlanTask(number),
      ":::",
      "",
    ]),
  ].join("\n");
  const created = await createIssueArtifact(issue.key, { content: plan, name: "plan.md" });
  const taskId = blockNodeId(created.artifact.slug, "t1");

  await page.setViewportSize(viewportAt(DESKTOP.width));
  await gotoIssue(page, presetPath(issue.key, "conversation"));
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);

  const row = nodeRow(page, taskId).first();
  await expect
    .poll(
      async () => {
        await unfoldEveryBranch(page);
        return row.count();
      },
      { message: "Task 1's row is not drawn" }
    )
    .toBe(1);

  const firstLine = row.locator("[data-node-content] > :first-child");
  await firstLine.scrollIntoViewIfNeeded();
  await firstLine.click();
  await expect(row, "clicking Task 1's first line did not focus its row").toBeFocused();
  await settledControlBox(row.locator("[data-row-acts]"), "Task 1's line of acts");

  await page.keyboard.press("Enter");
  await expect
    .poll(() => caretInNode(page), { message: "Enter did not put the caret in Task 1" })
    .toBe(true);
  await expect
    .poll(
      () =>
        row.locator("[data-editor-box]").evaluate((box) => (box as HTMLElement).style.maxHeight),
      { message: "holdBoxInRow did not cap Task 1's editor box height" }
    )
    .not.toBe("");
  await settledControlBox(row.locator("[data-row-acts]"), "Task 1's held line of acts");

  const reading = await settledValue("Task 1's editing row and controls", () =>
    readEditingRowControls(row)
  );
  // Hard precondition: `holdBoxInRow` sized the editing row so it ends at the box at the foot,
  // within 1 px.
  expect(
    reading.foot,
    `precondition failed: the box at the foot has height ${reading.foot} px (expected > 0)`
  ).toBeGreaterThan(0);
  expect(
    Math.abs(reading.rowBottom - reading.floor),
    `precondition failed: the row ends at ${reading.rowBottom} px ` +
      `(row ${reading.rowTop}-${reading.rowBottom} px), not within 1 px of the box at the foot ` +
      `at ${reading.floor} px (${reading.innerHeight} - foot ${reading.foot} px)`
  ).toBeLessThanOrEqual(1);
  if (reading.acts === null) throw new Error("Task 1 drew no [data-row-acts]");
  expect(
    reading.controls.map((control) => control.name),
    "Task 1 did not draw Keep open outside [data-row-acts]"
  ).toContain(CONTROL_LABELS.keep_open);

  for (const control of reading.controls) {
    const overlapX =
      Math.min(control.right, reading.acts.right) - Math.max(control.left, reading.acts.left);
    const overlapY =
      Math.min(control.bottom, reading.acts.bottom) - Math.max(control.top, reading.acts.top);
    const overlap = Math.min(overlapX, overlapY);
    expect
      .soft(
        overlap,
        `"${control.name}" (${control.top}-${control.bottom} px) stands under the held line of acts (${reading.acts.top}-${reading.acts.bottom} px)`
      )
      .toBeLessThanOrEqual(0.5);
  }
});

// ---- c-details-link: a link pressed in phone Details

/** The bound of R7's seed (`seedWholeIssue`) in the row below. */
const DETAILS_LINK_SEED_MS = 90_000;

/** The bound of one press in the row below: a load of the issue with Details opened and its
 *  links read, and the move or the load that the press makes. */
const DETAILS_LINK_PRESS_MS = 30_000;

/** A link's place in the open sheet: its `href` as the page writes it, and its index among the
 *  sheet's links with that `href`, in document order, so a fresh open finds the link again. */
interface SheetPlace {
  readonly href: string;
  readonly index: number;
}

/** A link of the open sheet that `closeOnLink` acts on, at its place, with its name. */
interface SheetLink extends SheetPlace {
  /** Its accessible name: its `aria-label`, else its text, with the white space collapsed. */
  readonly name: string;
}

/** One press of the row below: what the row calls the link, its name, and how a fresh open of the
 *  sheet finds it. */
interface SheetPress {
  /** Optional step run after opening Details and before finding the link (e.g. expanding a list,
   *  switching to Pinned, or scrolling a lazy handoff into view). */
  readonly afterOpen?: (page: Page) => Promise<void>;
  /** Optional step run after `gotoIssue` and before opening Details (e.g. focusing a row or
   *  waiting for an opened document's editor). */
  readonly beforeOpen?: (page: Page) => Promise<void>;
  readonly find: (page: Page) => Locator;
  readonly name: string;
  /** The place a link of the INV-12 walk was read at, which must again be a place
   *  `closeOnLink` acts on at the link's own open; `undefined` for the two named links. */
  readonly place?: SheetPlace;
  readonly what: string;
}

/** Every link of the open sheet that `closeOnLink` of `web/src/features/margin/Margin.tsx` acts on,
 *  in document order: an `a[href]` with no `download` attribute, no `target`, and with no
 *  `KEEPS_DETAILS_ATTRIBUTE` on the link or on an element around it. The attribute is written
 *  here as the page writes it (`data-keeps-details`), because `Margin.tsx` is a React module that
 *  the browser rows do not import. Only the links that the page draws are read: a link with no
 *  box is no link that a reader can press. */
function readSheetLinks(page: Page): Promise<SheetLink[]> {
  return marginShell(page)
    .locator("a[href]")
    .evaluateAll((anchors) => {
      const seen = new Map<string, number>();
      const links: { href: string; index: number; name: string }[] = [];
      for (const anchor of anchors) {
        const href = anchor.getAttribute("href") ?? "";
        const index = seen.get(href) ?? 0;
        seen.set(href, index + 1);
        if (
          anchor.hasAttribute("download") ||
          anchor.getAttribute("target") !== null ||
          anchor.closest("[data-keeps-details]") !== null ||
          anchor.getClientRects().length === 0
        ) {
          continue;
        }
        const name = anchor.getAttribute("aria-label") || anchor.textContent || "";
        links.push({ href, index, name: name.replace(/\s+/g, " ").trim() });
      }
      return links;
    });
}

/** The place of `link` in the open sheet (`SheetPlace`). */
function sheetPlace(link: Locator): Promise<SheetPlace> {
  return link.evaluate((anchor) => {
    const href = anchor.getAttribute("href") ?? "";
    const sheet = anchor.closest('[data-testid="desktop-margin-shell"]');
    const same = [...(sheet?.querySelectorAll("a[href]") ?? [])].filter(
      (other) => other.getAttribute("href") === href
    );
    return { href, index: same.indexOf(anchor) };
  });
}

/** The key React Router gave the location the page is at. A document's load opens its entry with
 *  no router state, which the router reads as `default`. Each move inside the page gives its
 *  entry a new key. */
function routerKey(page: Page): Promise<string> {
  return page.evaluate(() => (window.history.state as { key?: string } | null)?.key ?? "default");
}

/**
 * Opens the issue at `address` with a new load, opens Details' sheet, presses the link that
 * `press` finds as the device's reader presses it, and reads the three readings of
 * `c-details-link`. Each failure names the link by its name and `href`. `navigations` holds every
 * navigation request of the page's main frame.
 *
 * Before the press it scrolls the link into view. The scroll starts the reads of the handoffs it
 * brings near the sheet's view, and as each read answers, the handoff's fields replace its loading
 * line and push down what stands below it. So the press waits until no loading line stands
 * between the top of the sheet's view and the link, and then until two reads of the link's box
 * agree.
 *
 * The target is read first, because the next location can only be read when the press has
 * reached it: the URL's pathname and search are the `href`'s; at an issue's address, the new
 * page's root is drawn and its issue read has answered; at any other address of the app, the
 * app's `#root` has drawn content. Then the router key is read: it is not `default`. A press that
 * loads the document again opens the entry with `default`, as `goto` does. Then the navigations
 * are counted: the `goto` of this open made the one request of the main frame. A press that
 * loaded the document again made a second request, and the browser sent that request before the
 * URL changed to the target's.
 */
async function followSheetLink(
  page: Page,
  navigations: readonly string[],
  address: string,
  press: SheetPress
): Promise<void> {
  const from = navigations.length;
  await gotoIssue(page, address);
  // Noted for the messages below: a document's load opens its entry with the key `default`.
  const keyBefore = await routerKey(page);
  if (press.beforeOpen !== undefined) await press.beforeOpen(page);
  await openDetails(page);
  if (press.afterOpen !== undefined) await press.afterOpen(page);
  const link = press.find(page);
  await expect(link, `${press.what} "${press.name}" is not drawn in the open sheet`).toBeVisible();
  const place = press.place;
  if (place !== undefined) {
    await expect
      .poll(async () => (await readSheetLinks(page)).map(({ href, index }) => ({ href, index })), {
        message: `${press.what} "${press.name}" (${place.href}) is no link closeOnLink acts on at this open of the sheet`,
      })
      .toContainEqual({ href: place.href, index: place.index });
  }
  // The link is drawn, and the page writes its href when it draws it, so this is the address
  // the press follows.
  const href = (await link.getAttribute("href")) ?? "";
  const label = `${press.what} "${press.name}" (${href})`;
  const want = new URL(href, page.url());
  await link.scrollIntoViewIfNeeded();
  await expect
    .poll(
      () =>
        link.evaluate((anchor, loading) => {
          const sheet = document.querySelector('[data-testid="margin-sheet"]');
          if (sheet === null) throw new Error("the page draws no Details sheet");
          const viewTop = sheet.getBoundingClientRect().top;
          const linkTop = anchor.getBoundingClientRect().top;
          return [...sheet.querySelectorAll('[role="status"]')].filter((line) => {
            const box = line.getBoundingClientRect();
            return (
              line.textContent?.trim() === loading && box.bottom > viewTop && box.top < linkTop
            );
          }).length;
        }, ANSWER_LINES.loading_handoff),
      {
        message: `${label}: a handoff's loading line still stands between the top of the sheet's view and the link`,
      }
    )
    .toBe(0);
  await settledValue(`${label}: the link's box`, () => link.boundingBox());
  if (test.info().project.name === "iphone") await link.tap();
  else await link.click();

  await expect(page, `${label}: the press did not reach the link's address`).toHaveURL(
    (url) => url.pathname === want.pathname && url.search === want.search
  );
  if (want.pathname.startsWith("/issues/")) {
    await expect(issuePage(page), `${label}: its target drew no [data-issue-page]`).toHaveCount(1);
    await issueRead(page, label);
  } else {
    await expect(
      page.locator("#root > *").filter({ visible: true }).first(),
      `${label}: the app drew nothing at its target`
    ).toBeVisible();
  }
  await expect
    .poll(() => routerKey(page), {
      message: `${label}: the next location's key is "default", the key of a document's load (before the press it was "${keyBefore}"), so the press loaded the page again and did not move in it`,
    })
    .not.toBe("default");
  expect(
    navigations.slice(from),
    `${label}: the main frame made a navigation request other than the goto's, so the press loaded the document again`
  ).toHaveLength(1);
}

// Part N's R12 (spec v117), its check `c-details-link` (Verification v105) and INV-12 of the
// plan's g35 (v128): at 390 by 844 px, where Details is a sheet over the page, a link pressed in
// the open sheet is followed in the page. The sheet closes when a link in it is pressed
// (`closeOnLink` of `web/src/features/margin/Margin.tsx`). On `main` that close commits before
// the router's `<Link>` hears the click, so the link has gone, and the browser loads the link's
// `href` as a new document. The row sets the viewport itself, so it reads the sheet on either
// project. It presses each link from a new load, with the sheet open, as the device's reader does
// (a tap on `iphone`, a click on `chromium`), and `followSheetLink` makes the three readings.
// First it presses the history's file link and the history's line of a document made. Then it
// presses each other link that `closeOnLink` acts on in the open sheet on R7's seed
// (`seedWholeIssue`). It reads those links from the page (INV-12), so it also reads a link that a
// later part adds to the sheet. A link to another origin leaves the app by its nature, so
// "followed in the page" cannot apply to it, and a press would load a site outside the test
// stack: the row lists each such link by its name and `href`, in its printout and in its
// annotation, and does not press it.
// SLOW(>=2s): the whole issue seeded, then for each link a load of the issue with Details opened
// and read, and the move that the press makes.
test("a link pressed in phone Details is followed in the page @phone", async ({ browser }) => {
  // Its slowest run under four workers on 4 CPUs was 186 s, on iphone, in builds Job
  // `e2e-rows-6bw2n`; this first bound is at least twice that, rounded up to ten seconds. The
  // bound grows below, when the row knows how many links it presses.
  test.setTimeout(380_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.setViewportSize({ height: 844, width: 390 });
    const navigations: string[] = [];
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
        navigations.push(request.url());
      }
    });
    const address = `/issues/${seeded.key}/conversation`;
    const fileLink = (on: Page) =>
      historyPanel(on)
        .locator("[data-history-uploads]")
        .getByRole("link", { exact: true, name: "shot.png" });
    const documentLine = (on: Page) =>
      historyPanel(on).getByRole("link", { exact: true, name: "notes.md" }).first();
    const named: readonly SheetPress[] = [
      { find: fileLink, name: "shot.png", what: "the history's file link" },
      { find: documentLine, name: "notes.md", what: "the history's line of a document made" },
    ];
    for (const press of named) await followSheetLink(page, navigations, address, press);

    // INV-12: a new open of the sheet, with the history drawn, and every link of the sheet that
    // `closeOnLink` acts on, read when two reads agree, beside the places of the two named links.
    await gotoIssue(page, address);
    await openDetails(page);
    for (const press of named) {
      await expect(
        press.find(page),
        `${press.what} "${press.name}" is not drawn in the open sheet`
      ).toBeVisible();
    }
    const sheet = await settledValue("the open sheet's links", async () => ({
      links: await readSheetLinks(page),
      named: [await sheetPlace(fileLink(page)), await sheetPlace(documentLine(page))],
    }));
    const here = page.url();
    const origin = new URL(here).origin;
    const others = sheet.links.filter(
      (link) => !sheet.named.some((place) => place.href === link.href && place.index === link.index)
    );
    const walk = others.filter((link) => new URL(link.href, here).origin === origin);
    const elsewhere = others.filter((link) => new URL(link.href, here).origin !== origin);
    const listing =
      `c-details-link INV-12: the open sheet draws ${sheet.links.length} links that closeOnLink ` +
      `acts on; beside the two named links, ${walk.length} on this origin are pressed, and ` +
      `${elsewhere.length} on another origin are listed and not pressed: ` +
      `${elsewhere.map((link) => `"${link.name}" (${link.href})`).join("; ") || "none"}`;
    console.log(listing);
    test.info().annotations.push({ description: listing, type: "c-details-link" });
    test.setTimeout(DETAILS_LINK_SEED_MS + (3 + walk.length) * DETAILS_LINK_PRESS_MS);

    let pressed = 0;
    for (const [index, link] of walk.entries()) {
      await followSheetLink(page, navigations, address, {
        // The link at its place: the `href` quoted as a CSS string, and its index among the
        // sheet's links with that `href`.
        find: (on) =>
          marginShell(on)
            .locator(`a[href="${link.href.replace(/["\\]/g, "\\$&")}"]`)
            .nth(link.index),
        name: link.name,
        place: link,
        what: `the sheet's link ${index + 1} of ${walk.length}`,
      });
      pressed += 1;
    }
    const count = `c-details-link INV-12: pressed ${pressed} links of the open sheet beside the two named links`;
    console.log(count);
    test.info().annotations.push({ description: count, type: "c-details-link" });
    expect(
      pressed,
      "INV-12 pressed 2 links of the open sheet or fewer, so its read of the sheet's links found almost none"
    ).toBeGreaterThan(2);
  });
});

// Part N's R12 (spec v130): "At phone width, a link that a reader presses in the new page's
// Details sheet is followed inside the page". The row above presses the links R7's seed draws in
// the sheet, and that seed's history holds no turn whose words hold a link. Here the history holds
// an agents' comment (no anchor, no person in its thread: `agents-only.ts`) whose words link to a
// document of the issue, the link a Legion architect's comment draws, and the row presses that
// link in the open sheet as the device's reader does. A link that is not followed inside the
// page loads the whole page again, with a main-frame navigation.
// SLOW(>=2s): the whole issue seeded, a load with Details opened, and the move the press makes.
test("a link in the words of a history's turn in phone Details is followed in the page @phone", async ({
  browser,
}) => {
  test.setTimeout(DETAILS_LINK_SEED_MS + 2 * DETAILS_LINK_PRESS_MS);
  const words = "the measurements";
  await phase(
    browser,
    async () => {
      const seeded = await seedWholeIssue();
      await createComment(
        seeded.key,
        {
          body: `The order is in [${words}](/issues/${seeded.key}/artifacts/${seeded.documents.cited}).`,
        },
        asPlanner
      );
      return seeded;
    },
    async (page, seeded) => {
      await page.setViewportSize({ height: 844, width: 390 });
      const navigations: string[] = [];
      page.on("request", (request) => {
        if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
          navigations.push(request.url());
        }
      });
      await followSheetLink(page, navigations, `/issues/${seeded.key}/conversation`, {
        find: (on) =>
          historyPanel(on)
            .locator("[data-history-item] [data-node-words]")
            .getByRole("link", { exact: true, name: words }),
        name: words,
        what: "the link in the words of a history's turn",
      });
    }
  );
});

// Part N's R12 (spec v130) and INV-13 (plan v150's g38 (2)): every place in the new page's Details
// sheet that draws a stored text as HTML (`DETAILS_TEXT_PLACES`, `e2e/issue-page-n.ts`) follows a
// link to a document of this issue inside the page, at phone width (390 by 844 px) on both
// projects, with no main-frame navigation and a non-`default` router key (`followSheetLink`).
// Each place gets its own link words and a fresh load and sheet open; any place listed with
// `unseedableReason` is noted and skipped rather than pressed.
// SLOW(>=2s): the whole issue seeded with one link in every Details text place, plus one fresh
// load, sheet open and press per seeded place.
test("every place Details draws a stored text follows its links in the page @phone", async ({
  browser,
}) => {
  test.setTimeout(DETAILS_LINK_SEED_MS + (DETAILS_TEXT_PLACES.length + 1) * DETAILS_LINK_PRESS_MS);
  const placeLinks: Record<DetailsTextPlaceId, string> = {
    approval_reason: "the approval note",
    components: "the components note",
    document_ask_card: "the document ask note",
    document_decision_card: "the document decision note",
    document_pinned_tab: "the pinned tab note",
    document_thread_card: "the document thread note",
    focused_ask_facts: "the prior question note",
    history_event_line: "the approval request note",
    history_handoff: "the handoff note",
    history_turn: "the history turn note",
    pins_event_line: "the pinned event note",
    referenced_by: "the referencing note",
  };
  await phase(
    browser,
    async () => {
      const seeded = await seedWholeIssue();
      const targetHref = `/issues/${seeded.key}/artifacts/${seeded.documents.cited}`;
      const link = (id: DetailsTextPlaceId) => `[${placeLinks[id]}](${targetHref})`;

      // 1. Development's Components reason (`IssueComponentsLine.tsx:196`).
      await patchIssue(seeded.key, {
        components: { mode: "none", reason: `Components cite ${link("components")}.` },
      });

      // 6. History's event line (`history-entries.tsx:231` -> `ActivityLine` -> `SentenceParts`):
      //    seeded before `reviewArtifact` so the approval request's `ask.opened` event stays in
      //    History while `reviewArtifact` below sets the spec's approval state to
      //    `changes_requested` for place 2.
      await requestApproval(
        seeded.specArtifactId,
        { summary: `Approval request cites ${link("history_event_line")}.` },
        asPlanner
      );

      // 2. References' approval reason (`ApprovalSteps.tsx:195`).
      await reviewArtifact(
        seeded.specArtifactId,
        { reason: `Approval cites ${link("approval_reason")}.`, state: "changes_requested" },
        { login: "bob" }
      );

      // 3. References' Referenced by excerpt (`ReferencedBy.tsx:296`).
      await createComment(seeded.parentKey, {
        body: `Cites dispatch://${seeded.key} and ${link("referenced_by")}.`,
      });

      // 4. Focused row's facts: edited question's previous wording and options
      //    (`FocusedNodeFacts.tsx:278` -> `AskCompletionCard.tsx:126`, `AskOptionRow.tsx:77,87`).
      const editedAsk = await createAsk(
        seeded.key,
        {
          options: [
            {
              description: `Option detail cites ${link("focused_ask_facts")}.`,
              label: `Keep ${link("focused_ask_facts")}`,
            },
          ],
          question: `Original wording cites ${link("focused_ask_facts")}?`,
        },
        asPlanner
      );
      await editAsk(
        editedAsk.id,
        {
          options: [{ label: "Updated choice" }],
          question: "Reworded question for Details facts?",
        },
        asPlanner
      );

      // 7. History's thread turn (`history-entries.tsx:647`): agents-only comment.
      await createComment(
        seeded.key,
        { body: `History turn cites ${link("history_turn")}.` },
        asPlanner
      );

      // 8. History's handoff (`HistoryHandoff.tsx:264,300`).
      const handoff = await createHandoff(seeded.key, "implement", {
        summary: `Handoff cites ${link("history_handoff")}.`,
      });

      // 9. Document margin's ask card (`AskBody.tsx:672`, `AskThread.tsx:70`).
      await createAsk(
        seeded.key,
        {
          anchor: { artifact: "spec", quote: requirementText(1) },
          question: `Document ask cites ${link("document_ask_card")}?`,
        },
        asPlanner
      );

      // 10. Document margin's thread card (`ThreadCard.tsx:257,270,765`).
      await createComment(seeded.key, {
        anchor: { artifact: "spec", quote: requirementText(3) },
        body: `Document thread cites ${link("document_thread_card")}.`,
      });

      // 11. Document margin's decision card (`DecisionCard.tsx:62,122`).
      await editArtifact(seeded.specArtifactId, {
        ops: [
          {
            into: `block:${seeded.decisions[0]}`,
            markdown: `Decision passage cites ${link("document_decision_card")}.`,
            op: "insert",
          },
        ],
      });

      // 5 & 12. Pins' event line (`IssuePins.tsx:230` -> `SentenceParts.tsx:92`) and the document
      //         margin's Pinned tab (`PinnedTab.tsx:41,71` -> `PostBody` / `EventBody`).
      const pinnedEventComment = await createComment(seeded.key, {
        body: `Pinned event cites ${link("pins_event_line")}.`,
      });
      const pinnedTabComment = await createComment(seeded.key, {
        body: `Pinned tab cites ${link("document_pinned_tab")}.`,
      });
      const recentEvents = await getIssueEvents(seeded.key, { limit: 50, order: "desc" });
      const pinnedEvent = recentEvents.find(
        (event) => event.type === "comment.created" && event.payload.id === pinnedEventComment.id
      );
      if (pinnedEvent === undefined) {
        throw new Error(
          `${seeded.key} recorded no comment.created event for ${pinnedEventComment.id}`
        );
      }
      const state = (await getMyState("alice"))[seeded.key];
      await putIssueState(
        seeded.key,
        {
          dismissed: [
            pinnedItemMarker(eventItemId(pinnedEvent)),
            pinnedItemMarker(conversationItemId("comment", pinnedTabComment.id)),
          ],
          pinned: true,
          seq: (state?.seq ?? 0) + 1,
        },
        { login: "alice" }
      );

      const specPath = await specAddress(seeded.key);
      return {
        ...seeded,
        editedAskId: editedAsk.id,
        handoffId: handoff.id,
        specPath,
      };
    },
    async (page, seeded) => {
      await page.setViewportSize({ height: 844, width: 390 });
      const navigations: string[] = [];
      page.on("request", (request) => {
        if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
          navigations.push(request.url());
        }
      });
      const conversationPath = `/issues/${seeded.key}/conversation`;
      // Every place is pressed, so one run names each place whose link loads the page again, not
      // only the first: a failed press is kept with its message, and the row fails on the list.
      const failed: string[] = [];

      for (const place of DETAILS_TEXT_PLACES) {
        if (place.unseedableReason !== undefined) continue;
        const name = placeLinks[place.id];
        const address = place.surface === "document" ? seeded.specPath : conversationPath;
        const beforeOpen =
          place.id === "focused_ask_facts"
            ? async (on: Page) => {
                await expect
                  .poll(
                    async () => {
                      await unfoldEveryBranch(on);
                      await openEveryDeeperBranch(on);
                      return nodeRow(on, seeded.editedAskId).count();
                    },
                    {
                      message: `${place.what}: edited ask ${seeded.editedAskId} is never drawn in the outline`,
                    }
                  )
                  .toBeGreaterThan(0);
                await focusRow(on, seeded.editedAskId);
                await expect
                  .poll(() => focusedNodeId(on), {
                    message: `${place.what}: edited ask ${seeded.editedAskId} did not take the focus`,
                  })
                  .toBe(seeded.editedAskId);
              }
            : place.surface === "document"
              ? async (on: Page) => {
                  await expect(
                    openedEditor(on),
                    `${place.what}: the spec's address drew no editor`
                  ).toBeVisible();
                }
              : undefined;
        const afterOpen =
          place.id === "referenced_by"
            ? async (on: Page) => {
                await marginSection(on, "references")
                  .getByRole("button", {
                    name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u"),
                  })
                  .click();
              }
            : place.id === "focused_ask_facts"
              ? async (on: Page) => {
                  const facts = focusedNodeFacts(on);
                  await expect(
                    facts,
                    `${place.what}: focused node facts did not bind to ${seeded.editedAskId}`
                  ).toHaveAttribute("data-focused-node", seeded.editedAskId);
                  const summary = facts.locator("details > summary");
                  await expect(
                    summary,
                    `${place.what}: the previous version disclosure is not drawn`
                  ).toBeVisible();
                  await summary.click();
                }
              : place.id === "history_handoff"
                ? async (on: Page) => {
                    const line = handoffLineOf(on, seeded.handoffId);
                    await expect(
                      line,
                      `${place.what}: handoff ${seeded.handoffId} is not drawn in History`
                    ).toBeVisible();
                    await line.scrollIntoViewIfNeeded();
                  }
                : place.id === "document_pinned_tab"
                  ? async (on: Page) => {
                      await marginShell(on)
                        .getByRole("tab", { exact: true, name: "Pinned" })
                        .click();
                    }
                  : undefined;
        await test
          .step(place.what, () =>
            followSheetLink(page, navigations, address, {
              afterOpen,
              beforeOpen,
              // A collapsed thread card draws its preview inside `<button aria-expanded="false">`,
              // whose children are presentational in ARIA, so match the anchor element directly there.
              find: (on) =>
                place.id === "document_thread_card"
                  ? place.locate(on).locator("a[href]").filter({ hasText: name }).first()
                  : place.locate(on).getByRole("link", { exact: true, name }).first(),
              name,
              what: `${place.what} (${place.id})`,
            })
          )
          .catch((error: unknown) => {
            failed.push(error instanceof Error ? error.message.split("\n")[0] : String(error));
          });
      }
      expect(failed, `${failed.length} places of Details loaded the page again`).toEqual([]);
    }
  );
});

// Part N's R1, R3 and R4, and INV-17's (4) (`OUTLINE_SHEET_ACTS`, `e2e/issue-page-n.ts`): under the
// Spec view with a named version pinned (`?v=`), "Diff vs current" in the Outline sheet opens the
// spec at that version with its changes drawn, in place of the view (`view-row-tools.tsx:155-158`),
// and the sheet goes with the move (`contents-frame.tsx:109-112`). A document opened so is a new
// place, which the reader reads from its top, as a view that a press turns on opens at 0 px (R1).
// At the head the page keeps the place the view had, since the stage draws an opened document with
// no `useOpensAtTop` (`slots/stage.tsx:179`), and the sheet's dialog gives the focus back to the
// Outline control, which the view row no longer draws once a document is opened
// (`slots/view-row.tsx:68`), so the focus falls to the page's body (`useDialog.ts:391-395`).
//
// "The document's opening" is the name in the document's head: the heading `ArtifactHeader` draws
// (`features/artifacts/ArtifactHeader.tsx:196`, inside `[data-testid="artifact-header"]`, which
// `ArtifactRoutePanel.tsx:73` finds by the same selector). The opened document's region already
// gives a focus that it lost with no control left to take it to that heading, and makes the
// heading focusable to do so (`OpenedDocument.tsx:33-38`'s `headingOf`), and a screen reader names
// the document as the heading takes the focus. The region's own box (`OpenedDocument.tsx:120`) is
// not it: it holds the document's whole text, which a screen reader would read out whole.
// SLOW(>=2s): R7's seed with two named versions of the spec, then at 390 px a load of the Spec view
// at the first, the sheet opened, and the document that the press opens.
test("Diff vs current in the Outline sheet opens the document at the top with the focus on its opening @phone", async ({
  browser,
}) => {
  // Not measured in a browser yet: the bounds of the Details rows above, R7's seed and one for
  // each of the two loads, the view's and the document's.
  test.setTimeout(DETAILS_LINK_SEED_MS + 2 * DETAILS_LINK_PRESS_MS);
  const diff = CONTROL_LABELS.diff_vs_current;
  await phase(
    browser,
    async () => {
      const seeded = await seedWholeIssue();
      // Two named versions of the spec with an edit between them, so the first is a version the
      // address pins whose text differs from the spec as it stands.
      const pinned = await createNamedVersion(seeded.specArtifactId, "The spec as seeded");
      await editArtifact(seeded.specArtifactId, {
        ops: [
          {
            after: `block:${requirementBlockId(12)}`,
            markdown: "A closing note that the second named version adds.",
            op: "insert",
          },
        ],
      });
      await createNamedVersion(seeded.specArtifactId, "The spec with its closing note");
      return { ...seeded, pinned: pinned.number, specPath: await specAddress(seeded.key) };
    },
    async (page, seeded) => {
      const settling = watchApiRequests(page);
      await page.setViewportSize(PHONE);
      await gotoIssue(page, `${presetPath(seeded.key, "spec")}?v=${seeded.pinned}`);
      await expectIssuePageDrawn(page);
      await expectLoadSettled(settling);
      await page.evaluate(() => window.scrollTo(0, 900));
      const before = await settledValue("the Spec view's place", () =>
        page.evaluate(() => window.scrollY)
      );
      expect(before, "the Spec view on R7's seed is too short to scroll at 390 px").toBeGreaterThan(
        0
      );
      await outlineControl(page).click();
      await expect(
        outlineSheet(page),
        "the Outline control opens no sheet at 390 px"
      ).toBeVisible();
      const press = outlineSheetAct("diff_vs_current").control(page);
      await expect(
        press,
        `the Outline sheet draws no ${diff} under version ${seeded.pinned}`
      ).toBeVisible();
      await press.click();
      await expect(page, `${diff} does not open the spec`).toHaveURL(
        (url) => url.pathname === seeded.specPath
      );
      await expect(
        openedArtifact(page).getByTestId("change-view"),
        `${diff} draws no comparison of version ${seeded.pinned} with the spec as it stands`
      ).toBeVisible();
      await expectLoadSettled(settling);
      const opening = openedArtifact(page).locator('[data-testid="artifact-header"] h2');
      await expect(opening, "the opened spec draws no name in its head").toBeVisible();
      const landed = await settledValue(`where ${diff} left the page`, async () => {
        // settledValue reads this until two readings agree, so the focus it names has settled.
        const onBody = await page.evaluate(
          () => document.activeElement === null || document.activeElement === document.body
        );
        return {
          focus: onBody ? "the page's body (document.body)" : await describeActiveElement(page),
          onOpening: (await opening.and(page.locator(":focus")).count()) === 1,
          top: await page.evaluate(() => window.scrollY),
        };
      });
      expect(
        landed.top === 0 && landed.onOpening,
        `${diff} in the Outline sheet, pressed with the Spec view ${before} px down, opened the ` +
          `document ${landed.top} px down with the focus on ${landed.focus}: it should open at ` +
          "0 px with the focus on the document's opening, the name in its head"
      ).toBe(true);
    }
  );
});

// Part N's R4 and INV-17's (5) (`OUTLINE_SHEET_ACTS`): at 390 by 844 px the Outline sheet stands
// from 56 px under the top of the screen to its foot, over the page and with no backdrop
// (`contents-frame.tsx:139-148`, `fixed inset-x-0 top-14 bottom-0 z-50`), so the controls in the
// 56 px above it take a press. A control there that opens a layer - the view chooser's menu,
// Details, the issue's actions, the navigation, the title's editor - draws that layer above the
// sheet, or closes the sheet as it opens it. At the head each layer stands under the sheet (its
// `z-20` to `z-40` against the sheet's `z-50`, and the view row's `z-[19]` around the view
// chooser's menu), and the sheet, which none of these presses closes, covers it below its top
// edge.
//
// For each layer of INV-17, with the page at its top and again scrolled 900 px, the row loads
// Conversation afresh, opens the sheet, and presses the control by pointer at the centre of the
// part of it the sheet leaves on the screen above its top edge, which is the control's centre
// wherever the whole control stands there, and only where `hitAtActCentre` finds the control at
// that point. It then reads `document.elementFromPoint` at the centre of the layer's first control
// at or under the sheet's top edge (`OutlineSheetLayer.controls`): a control above that edge is on
// the screen whether or not the sheet covers the layer. That control must be what stands there, or
// the sheet must be gone. A control that the sheet leaves no part of at a place is not pressed
// there; one that INV-17 places above the sheet's top edge and the page does not is a failure.
// SLOW(>=2s): R7's seed, then at 390 px for each layer at each of two places a load of
// Conversation, the sheet opened, and a press.
test("a layer opened while the Outline sheet is open draws above the sheet or closes it first @phone", async ({
  browser,
}) => {
  const layers = OUTLINE_SHEET_ACTS.filter((act): act is OutlineSheetLayer => act.kind === "layer");
  const places: readonly {
    readonly place: OutlineSheetPlace;
    readonly top: number;
    readonly where: string;
  }[] = [
    { place: "top", top: 0, where: "with the page at its top" },
    { place: "scrolled", top: 900, where: "with the page scrolled 900 px" },
  ];
  // Not measured in a browser yet: the bounds of the Details rows above, R7's seed and one for
  // each load of Conversation with the sheet opened and its press.
  test.setTimeout(DETAILS_LINK_SEED_MS + layers.length * places.length * DETAILS_LINK_PRESS_MS);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(PHONE);
    // Where a press reaches `control` above the sheet's top edge at `edge`: the centre of the part
    // of it the sheet leaves on the screen, with its offset in the control's box, or why no press
    // reaches it.
    const pressPoint = async (
      control: Locator,
      edge: number
    ): Promise<
      { readonly dx: number; readonly dy: number; readonly x: number; readonly y: number } | string
    > => {
      // The sheet was read settled before this press, and the header and view row do not move under it.
      const box = await control.boundingBox();
      if (box === null) return "the control is not drawn";
      const highest = Math.max(box.y, 0);
      const lowest = Math.min(box.y + box.height, edge);
      if (lowest <= highest) {
        return (
          `the control stands from y ${Math.round(box.y)} to ${Math.round(box.y + box.height)} ` +
          `px, none of it on the screen above the sheet's top edge at y ${Math.round(edge)} px`
        );
      }
      const x = box.x + box.width / 2;
      const y = (highest + lowest) / 2;
      // The sheet was read settled before this, so one hit test at this point decides what stands over the control.
      const hit = await hitAtActCentre(control, x, y);
      if (!hit.reached) {
        return `${hit.description} stands over the control at (${Math.round(x)}, ${Math.round(y)}) px`;
      }
      return { dx: x - box.x, dy: y - box.y, x, y };
    };
    // Every layer is read at every place, so one run names each layer the sheet covers, not only
    // the first: a failed reading is kept with its message, and the row fails on the list.
    const failed: string[] = [];
    const readings: string[] = [];
    for (const layer of layers) {
      for (const { place, top, where } of places) {
        const at = `${layer.what} ${where}`;
        await test
          .step(at, async () => {
            await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
            await expectLoadSettled(settling);
            await expectOpeningLanded(page);
            await page.evaluate((y) => window.scrollTo(0, y), top);
            const scrolled = await settledValue(`Conversation's place ${where}`, () =>
              page.evaluate(() => window.scrollY)
            );
            if (top === 0) {
              expect(scrolled, "Conversation does not stay at its top").toBe(0);
            } else {
              expect(
                scrolled,
                "Conversation on R7's seed is too short to scroll at 390 px"
              ).toBeGreaterThan(0);
            }
            await outlineControl(page).click();
            await expect(
              outlineSheet(page),
              "the Outline control opens no sheet at 390 px"
            ).toBeVisible();
            const edge = (await settledControlBox(outlineSheet(page), "the Outline sheet")).y;
            const control = layer.control(page);
            const reach = await pressPoint(control, edge);
            if (typeof reach === "string") {
              readings.push(`${at}: not pressed, ${reach}`);
              if (layer.places.includes(place)) {
                failed.push(
                  `${at}: INV-17 places the control above the sheet's top edge, and ${reach}`
                );
              }
              return;
            }
            await control.click({ position: { x: reach.dx, y: reach.dy } });
            await expect(
              layer.layer(page),
              `${at}: the press opens no ${layer.opens}`
            ).toBeVisible();
            await nextFrames(page);
            // The layer was waited visible and two frames drawn, so whether the sheet is still drawn is settled.
            if ((await outlineSheet(page).count()) === 0) {
              readings.push(`${at}: the press closed the sheet`);
              return;
            }
            // The layer's first control whose centre stands on the screen at or under the sheet's
            // top edge, or, where the layer draws none there, its first control.
            let first:
              | { readonly control: Locator; readonly x: number; readonly y: number }
              | undefined;
            let under: typeof first;
            // The layer was waited visible and two frames drawn, so its controls are all drawn at their places.
            for (const one of await layer.controls(page).all()) {
              // Each control of the drawn layer holds its box once the layer has settled, two frames after it showed.
              const box = await one.boundingBox();
              if (box === null || box.width === 0 || box.height === 0) continue;
              const centre = { control: one, x: box.x + box.width / 2, y: box.y + box.height / 2 };
              first ??= centre;
              if (centre.y >= edge && centre.y < PHONE.height) {
                under = centre;
                break;
              }
            }
            const read = under ?? first;
            if (read === undefined) {
              failed.push(`${at}: the ${layer.opens} draws no control`);
              return;
            }
            const name = await read.control.evaluate((element) =>
              (element.getAttribute("aria-label") ?? element.textContent ?? "")
                .replace(/\s+/g, " ")
                .trim()
                .slice(0, 40)
            );
            // The layer and the sheet have both settled, so one hit test decides which of them stands above.
            const hit = await hitAtActCentre(read.control, read.x, read.y);
            const reading =
              `at the centre (${Math.round(read.x)}, ${Math.round(read.y)}) px of the ` +
              `${layer.opens}'s control "${name}" stands ${hit.description}`;
            readings.push(`${at}: ${reading}`);
            if (!hit.reached) {
              failed.push(
                `${at}: the sheet stays open, and ${reading}, so the ${layer.opens} is drawn under the sheet`
              );
            }
          })
          .catch((error: unknown) => {
            failed.push(
              `${at}: ${error instanceof Error ? error.message.split("\n")[0] : String(error)}`
            );
          });
      }
    }
    const listing = `INV-17 (5): ${readings.join("; ")}`;
    console.log(listing);
    test.info().annotations.push({ description: listing, type: "inv-17" });
    expect(
      failed,
      `${failed.length} readings of a layer opened over the Outline sheet failed`
    ).toEqual([]);
  });
});

// Part N's R4 and INV-17's (2) (`OUTLINE_SHEET_ACTS`): Focus branch in the Outline sheet zooms the
// outline to the branch of the Contents entry the reader is in, and leaves the sheet open
// (`slots/contents.tsx`). Its press must not put the focus on that entry's row in the outline
// (`IssueTree.tsx`'s `wanted`), which stands behind the sheet: the reader's focus would be on a
// row the sheet covers, outside the sheet whose dialog holds the focus in it only against Tab
// (`useDialog.ts`). The row focuses the open
// question on Conversation, an entry of the sheet's Contents, opens the sheet, presses Focus
// branch, and once the zoom is drawn reads the focused element (`document.activeElement`): it is
// not the page's body, and either `document.elementFromPoint` at its centre is it or inside it,
// so that nothing, the sheet included, covers it, or it is an element of the sheet while the
// sheet is still open.
// SLOW(>=2s): R7's seed, then at 390 px a load of Conversation, the sheet opened and one press.
test("Focus branch in the Outline sheet leaves the focus where the reader can see it @phone", async ({
  browser,
}) => {
  // Not measured in a browser yet: the bounds of the Details rows above, R7's seed and one for
  // the load with the sheet opened and its press, twice that for a slow leg.
  test.setTimeout(DETAILS_LINK_SEED_MS + 2 * DETAILS_LINK_PRESS_MS);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(PHONE);
    const question = blockNodeId(
      (await getArtifact(seeded.specArtifactId)).slug,
      seeded.openQuestion.blockId
    );
    await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
    await expectLoadSettled(settling);
    await expectOpeningLanded(page);
    await focusRow(page, question);
    await outlineControl(page).click();
    await expect(outlineSheet(page), "the Outline control opens no sheet at 390 px").toBeVisible();
    await expect(
      outlineSheet(page).locator(`[data-contents-entry="${question}"]`),
      "the Outline sheet does not list the open question the focus was on"
    ).toHaveCount(1);
    await outlineSheetAct("focus_branch").control(page).click();
    await expect(
      zoomCrumbs(page).first(),
      "Focus branch in the Outline sheet did not zoom the outline to the open question's branch"
    ).toBeAttached();
    const reading = await settledValue("where Focus branch left the focus", async () => {
      const sheetOpen = (await outlineSheet(page).count()) > 0;
      // settledValue reads this until two readings agree, so the focused element and its box have settled.
      const centre = await page.evaluate(() => {
        const active = document.activeElement;
        if (active === null || active === document.body) return null;
        const box = active.getBoundingClientRect();
        return { x: box.left + box.width / 2, y: box.top + box.height / 2 };
      });
      if (centre === null) {
        return {
          active: "the page's body",
          centre,
          inSheet: false,
          reached: false,
          seen: "",
          sheetOpen,
        };
      }
      const hit = await hitAtActCentre(page.locator(":focus"), centre.x, centre.y);
      return {
        active: await describeActiveElement(page),
        centre,
        inSheet: (await outlineSheet(page).and(page.locator(":focus-within")).count()) > 0,
        reached: hit.reached,
        seen: hit.description,
        sheetOpen,
      };
    });
    const where =
      reading.centre === null
        ? reading.active
        : `${reading.active}, at whose centre (${Math.round(reading.centre.x)}, ` +
          `${Math.round(reading.centre.y)}) px stands ${reading.seen}` +
          (reading.sheetOpen ? ", the sheet still open" : "");
    expect(
      reading.centre !== null && (reading.reached || reading.inSheet),
      `Focus branch in the Outline sheet left the focus on ${where}, where the reader cannot see it`
    ).toBe(true);
  });
});

// Part N's R25 focus rule in the Outline sheet: a press on the Outline control while the
// sheet is open closes the sheet, as a disclosure toggle, and leaves the focus on the control
// (`contents-frame.tsx`), so the next Tab goes on in the page. A press that kept the sheet open
// would leave the focus on the control, which stands in the view row above the sheet, outside
// the sheet's dialog, and the next Tab would go to the outline's rows that the sheet covers, a
// row nobody can see. The row opens the sheet from Conversation at
// 390 px, presses the Outline control, presses Tab, and reads the focused element as the row
// above reads it: it is not the page's body, and either nothing covers it or it is in the sheet.
// SLOW(>=2s): R7's seed, then at 390 px a load of Conversation, the sheet opened and two presses.
test("a press on the Outline control with the sheet open leaves the next Tab where the reader can see it @phone", async ({
  browser,
}) => {
  test.setTimeout(DETAILS_LINK_SEED_MS + 2 * DETAILS_LINK_PRESS_MS);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await page.setViewportSize(PHONE);
    await openPageState(page, seeded.key, { kind: "view", preset: "conversation" });
    await expectLoadSettled(settling);
    await expectOpeningLanded(page);
    await outlineControl(page).click();
    await expect(outlineSheet(page), "the Outline control opens no sheet at 390 px").toBeVisible();
    await outlineControl(page).click();
    await page.keyboard.press("Tab");
    const reading = await settledValue("where Tab took the focus", async () => {
      const sheetOpen = (await outlineSheet(page).count()) > 0;
      // settledValue reads this until two readings agree, so the focused element and its box have settled.
      const centre = await page.evaluate(() => {
        const active = document.activeElement;
        if (active === null || active === document.body) return null;
        const box = active.getBoundingClientRect();
        return { x: box.left + box.width / 2, y: box.top + box.height / 2 };
      });
      if (centre === null) {
        return {
          active: "the page's body",
          centre,
          inSheet: false,
          reached: false,
          seen: "",
          sheetOpen,
        };
      }
      const hit = await hitAtActCentre(page.locator(":focus"), centre.x, centre.y);
      return {
        active: await describeActiveElement(page),
        centre,
        inSheet: (await outlineSheet(page).and(page.locator(":focus-within")).count()) > 0,
        reached: hit.reached,
        seen: hit.description,
        sheetOpen,
      };
    });
    const where =
      reading.centre === null
        ? reading.active
        : `${reading.active}, at whose centre (${Math.round(reading.centre.x)}, ` +
          `${Math.round(reading.centre.y)}) px stands ${reading.seen}` +
          (reading.sheetOpen ? ", the sheet still open" : "");
    expect(
      reading.centre !== null && (reading.reached || reading.inSheet),
      `after a press on the Outline control with the sheet open, Tab took the focus to ${where}, where the reader cannot see it`
    ).toBe(true);
  });
});
