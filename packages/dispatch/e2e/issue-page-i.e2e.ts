/** @stack real the server's reads fold the outline; read marks and typed words persist */
import AxeBuilder from "@axe-core/playwright";
import type { Browser, BrowserContext, Locator, Page } from "@playwright/test";
import { KEPT_SCROLLER } from "../web/src/components/scroll-box-names";
import { SCROLLER_LABELS, STAGED_DOCUMENT_LABEL } from "../web/src/components/scroller-labels";
import { ownWords } from "../web/src/features/issue/decision-words";
import { firstLineOf } from "../web/src/features/issue-page/first-line";
import {
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
} from "../web/src/features/issue-page/identity-block";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { KEY_REPORTS } from "../web/src/features/issue-page/page-structure";
import {
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  DECLARED_WORDS,
  GLYPH_NAMES,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  type NodeType,
  nodeStateWords,
  PRESET_NAMES,
  PRESET_ORDER,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { blockNodeId, checkStanding } from "../web/src/features/issue-page/statement-rules";
import { DRAWN_LEVELS } from "../web/src/features/issue-page/tree-fold";
import { REF_PREVIEW_OPEN_DELAY_MS } from "../web/src/features/refs/ref-preview-timing";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { pageFocusedRow } from "../web/src/theme/classes";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  getArtifact,
  getArtifactText,
  getAsk,
  getIssue,
  getIssueCoverage,
  getIssueDecisions,
  getIssueResults,
  listComments,
  listIssueAsks,
  listIssueMessages,
  listMyReplies,
  patchIssue,
  recordCheckResult,
  renameArtifact,
  resolveComment,
  retractCheckResult,
} from "./api";
import { PRESS_SQUARE } from "./design-audits";
import {
  barAction,
  composer,
  countDocumentSockets,
  cursorLabel,
  holdFirstRequest,
  selectEditorText,
} from "./editor";
import {
  expectStillOnBody,
  nextFrames,
  openAt,
  paintedBox,
  scrollOffsets,
  settledPageHeight,
  settledScrollTop,
} from "./frames";
import { heldFrameCount, holdFrames, releaseFrames } from "./held-frames";
import { afterPress, holdEnter } from "./held-press";
import { asSession } from "./inbox-threads";
import {
  seedNoChildren,
  seedReplyNesting,
  seedSpineCases,
  seedUnbrokenChildTitle,
  seedUnbrokenWords,
  seedWholeIssue,
  seedWideCode,
  UNBROKEN_PATH,
  type WholeIssueSeed,
} from "./issue-layout-seed";
import { asPlanner, HEAD_SHA, PROJECT, recorderActor } from "./issue-layout-seed-support";
import {
  CITATION_BLOCK_ID,
  decisionClosingWords,
  OPEN_QUESTION_BLOCK_ID,
  planTaskBlockId,
  requirementBlockId,
  requirementText,
  SPINE_ANSWERED_QUESTION,
  SPINE_CHECK_BLOCK_ID,
  SPINE_REQUIREMENTS,
  SPINE_SPEC,
  specBlockRef,
} from "./issue-layout-seed-text";
import {
  closeDetails,
  detailsClose,
  filterRow,
  gotoIssue,
  issuePage,
  openDetails,
  phase,
  presetToggle,
} from "./issue-page";
import {
  DESKTOP,
  type DrawnRow,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  expectViewDrawn,
  focusRow,
  focusThePage,
  longWords,
  nodeRow,
  nodeRows,
  PHONE,
  parentOfRow,
  rowBody,
  rowLayouts,
  rowOf,
  rowWords,
  tree,
  unfoldEveryBranch,
  unfoldInPage,
} from "./issue-page-g";
import { detailsRow, footReferences, liveUpdateTakesTheParentLink } from "./issue-page-h";
import {
  branchMoreIndents,
  branchMoreRows,
  bulletBoxes,
  caretInNode,
  caretInRowBlock,
  childRow,
  childRows,
  childrenSection,
  drawnItems,
  FALLBACK_LINES,
  focusedNodeId,
  focusInside,
  GONE_COMMENT,
  gapKinds,
  identityBlockBottom,
  idsOf,
  keysListLines,
  nodeBodies,
  onScreen,
  outlineRows,
  pageStatus,
  pickPreset,
  pinnedBodies,
  placeInStage,
  rowGaps,
  rowReference,
  rowTags,
  SHAPE_CONTRAST,
  shapesPainted,
  standInControlBelow,
  standInFootBox,
  tabStopRow,
  tooltipTexts,
  treeActiveDescendant,
  treeText,
} from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { issueHeader } from "./issue-page-p";
import { onBody } from "./keyboard-issue";
import { expectIssueReference } from "./reference-surfaces";
import { rewriteScripts } from "./rewrite-scripts";
import { spendPageClock } from "./round-trips";
import {
  expectMarkedBoxIsNamedStop,
  expectNoUnnamedScrollStop,
  expectRunsPast,
  walkTabStops,
} from "./scroll-box-stops";
import { expect, test } from "./test";
import {
  type ApiRequests,
  expectNothingLater,
  expectQueriesSettled,
  watchApiRequests,
  watchLoad,
} from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

interface OpenedTree {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly seeded: WholeIssueSeed;
}

async function openTree(
  browser: Browser,
  beforeLoad?: (page: Page) => Promise<unknown>
): Promise<OpenedTree> {
  const seeded = await seedWholeIssue();
  const context = await asUser(browser, "alice");
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width: 1280 });
  await beforeLoad?.(page);
  await gotoIssue(page, `/issues/${seeded.key}/conversation`);
  await expectOpeningLanded(page);
  await focusThePage(page);
  return { context, page, seeded };
}

async function expectTreeDrawn(page: Page): Promise<void> {
  await expect(
    issuePage(page),
    "the page draws no [data-issue-page] root, so this is not the redesigned issue page"
  ).toHaveCount(1);
  await expect(tree(page), 'the page draws no role="tree" named "Issue tree"').toHaveCount(1);
}

async function visibleIds(page: Page): Promise<string[]> {
  return (await drawnRows(page)).filter((row) => row.visible).map((row) => row.id ?? "<no id>");
}

async function focusedRow(page: Page): Promise<string | null> {
  return (await focusedNodeId(page)) ?? (await treeActiveDescendant(page));
}

const holdNamesUntil = (names: Promise<void>) => (page: Page) =>
  page.route("**/api/v1/reference-targets?**", async (route) => {
    await names;
    await route.continue();
  });

async function stepWithJTo(page: Page, id: string): Promise<void> {
  await page.keyboard.press("Tab");
  const above = (await visibleIds(page)).indexOf(id);
  expect(above, `the tree draws no row ${id} under its first`).toBeGreaterThan(0);
  for (let step = 0; step < above; step += 1) await page.keyboard.press("j");
  expect(await focusedRow(page), `${above} moves with j did not reach ${id}`).toBe(id);
  await expectFocusedRowClear(page, `${above} moves with j`);
}

async function expectFocusedRowClear(page: Page, after: string): Promise<void> {
  const id = await focusedRow(page);
  expect(id, `${after} left the focus on no row`).not.toBeNull();
  const box = await paintedBox(nodeRow(page, id ?? "").first());
  expect(box, `${after} left the focus on a row with no box`).not.toBeNull();
  const header = (await identityBlockBottom(page)) ?? 0;
  expect(
    box?.y ?? -1,
    `after ${after} the focused row sits under the sticky header`
  ).toBeGreaterThanOrEqual(header - 1);
  const floor = await page.evaluate(
    (property) =>
      window.innerHeight -
      (Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue(property)) ||
        0),
    FOOT_HEIGHT_PROPERTY
  );
  expect(
    (box?.y ?? 0) + (box?.height ?? 0),
    `after ${after} the focused row is below the viewport or under the box at its foot`
  ).toBeLessThanOrEqual(floor);
}

async function expectFocusedRowOnScreen(page: Page, after: string, failure: string): Promise<void> {
  const id = await focusedRow(page);
  expect(id, `${after} left the focus on no row`).not.toBeNull();
  await expect
    .poll(() => onScreen(nodeRow(page, id ?? "").first()), { message: `${after} ${failure}` })
    .toBe(true);
}

function zoomMisplaced(page: Page): Promise<string[]> {
  return tree(page).evaluate(
    (element, { band, foot }) => {
      const published = getComputedStyle(document.documentElement);
      const top = Number.parseFloat(published.getPropertyValue(band)) || 0;
      const floor = window.innerHeight - (Number.parseFloat(published.getPropertyValue(foot)) || 0);
      const wrong: string[] = [];
      const line = element.parentElement
        ?.querySelector("[data-crumb]")
        ?.closest("p")
        ?.getBoundingClientRect();
      if (line === undefined) wrong.push("no crumb line is drawn");
      else if (line.top < top - 1) {
        wrong.push(
          `the crumb line stands at ${Math.round(line.top)} to ${Math.round(line.bottom)} px, under a band ${top} px tall`
        );
      }
      const row = document.activeElement?.closest("[data-node-row]")?.getBoundingClientRect();
      if (row === undefined) wrong.push("the focus is on no row");
      else if (row.top < top - 1 || row.top >= floor) {
        wrong.push(
          `the focused row's top stands at ${Math.round(row.top)} px, off the screen between ${top} and ${Math.round(floor)} px`
        );
      }
      return wrong;
    },
    { band: IDENTITY_HEIGHT_PROPERTY, foot: FOOT_HEIGHT_PROPERTY }
  );
}

async function expectZoomPlaced(page: Page, traffic: ApiRequests, after: string): Promise<void> {
  await expectQueriesSettled(page, traffic, () =>
    expect
      .poll(() => zoomMisplaced(page), {
        message: `${after} left the crumb line under the band or the focused row's top off the screen`,
      })
      .toEqual([])
  );
  await settledPageHeight(page);
  await settledScrollTop(page);
  expect(await zoomMisplaced(page), `${after}, after the body settled`).toEqual([]);
}

async function pressToOutlineEnd(page: Page, key: "End" | "Home"): Promise<void> {
  await page.keyboard.press(key);
  const ids = await visibleIds(page);
  const [end, row] = key === "End" ? ["last", ids.at(-1)] : ["first", ids[0]];
  expect(await focusedNodeId(page), `${key} did not move to the outline's ${end} row`).toBe(
    row ?? ""
  );
}

async function primarySlug(key: string): Promise<string> {
  const primary = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  expect(primary, `${key} carries no primary document`).toBeDefined();
  return primary?.slug ?? "";
}

async function storedMarkdown(artifactId: string): Promise<string> {
  return (await getArtifactText(artifactId)).markdown;
}

async function enterNode(
  page: Page,
  key: string,
  nodeId: string,
  what: string,
  { enter }: { readonly enter: boolean }
): Promise<void> {
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);
  await page.keyboard.press("End");
  await expect.poll(() => focusedRow(page), { message: `End did not reach ${what}` }).toBe(nodeId);
  if (!enter) return;
  await page.keyboard.press("Enter");
  await expect
    .poll(() => caretInNode(page), { message: `Enter did not put the caret in ${what}` })
    .toBe(true);
}

async function seedCitedDocuments(names: readonly string[]): Promise<string[]> {
  await createProject({ key: "CITED", name: "Cited documents" });
  const addresses: string[] = [];
  for (const [index, name] of names.entries()) {
    const { artifact } = await createProjectDocument("CITED", {
      content: `# Cited document ${index + 1}\n\nWhat it says.\n`,
      name: `d${index + 1}`,
    });
    await renameArtifact(artifact.id, { name });
    addresses.push(`dispatch://CITED/artifact/${artifact.slug}`);
  }
  return addresses;
}

async function seedCitedDocument(): Promise<string> {
  const [cited] = await seedCitedDocuments([
    "A cited document of another project, whose name runs past a phone's line",
  ]);
  if (cited === undefined) throw new Error("the seed wrote no cited document");
  return cited;
}

async function seedSixtyCitedDocuments(): Promise<string[]> {
  return seedCitedDocuments(
    Array.from(
      { length: 60 },
      (_, index) => `A cited document of another project, number ${index + 1}, whose name runs long`
    )
  );
}

async function seedLayoutProject(): Promise<void> {
  await createProject({ key: PROJECT, name: "Issue layout" });
}

const UNTYPED_KINDS: readonly string[] = ["comment", "message"];

function expectRowVocabulary(rows: readonly DrawnRow[], tags: ReadonlyMap<string, string>): void {
  for (const row of rows) {
    const type = row.type ?? "";
    expect(
      Object.keys(NODE_TYPE_NAMES),
      `row ${row.id} carries data-node-type "${type}", which the model does not name`
    ).toContain(type);
    const typeName = NODE_TYPE_NAMES[type as NodeType];
    const typeGlyph = GLYPH_TOKENS.types[type as NodeType];
    if (UNTYPED_KINDS.includes(type)) {
      expect(
        row.glyphs.map((glyph) => glyph.token),
        `row ${row.id} is a ${typeName}, which carries no tag, and draws its kind's shape`
      ).not.toContain(typeGlyph);
      expect(row.author, `row ${row.id} is a ${typeName} and names no author`).not.toBeNull();
    } else if (type === "child_issue") {
      expect(
        tags.get(row.id ?? ""),
        `row ${row.id} is a child issue whose tag is not its key`
      ).toBe(row.id);
    } else {
      expect(row.text.toLowerCase(), `row ${row.id} does not say it is a ${typeName}`).toContain(
        typeName
      );
      expect(
        row.glyphs.map((glyph) => glyph.token),
        `row ${row.id} draws no shape for its type (${typeGlyph})`
      ).toContain(typeGlyph);
    }
    for (const glyph of row.glyphs) {
      expect(glyph.name, `the ${glyph.token} shape on row ${row.id} has no accessible name`).toBe(
        GLYPH_NAMES[glyph.token]
      );
    }

    const states = nodeStateWords(type as NodeType);
    if (states === undefined) {
      expect(
        row.state,
        `row ${row.id} is a ${typeName}, which the model gives no state, and it carries data-node-state "${row.state}"`
      ).toBeNull();
      expect(row.stateWord, `row ${row.id} draws a state word for a ${typeName}`).toBeNull();
      continue;
    }
    const state = row.state ?? "";
    expect(
      Object.keys(states),
      `row ${row.id} is a ${typeName} carrying data-node-state "${state}", which is no state of that type`
    ).toContain(state);
    expect(row.stateWord, `row ${row.id} draws no word for its state ${state}`).toBe(states[state]);
    const stateGlyphs: Readonly<Record<string, Readonly<Record<string, string>>>> =
      GLYPH_TOKENS.states;
    const stateGlyph = stateGlyphs[type]?.[state];
    expect(
      row.glyphs.map((glyph) => glyph.token),
      `row ${row.id} draws no shape for its state (${stateGlyph})`
    ).toContain(stateGlyph);
  }
}

function statesDrawn(rows: readonly DrawnRow[]): Map<string, string> {
  const drawn = new Map<string, string>();
  for (const row of rows) {
    if (row.state === null) continue;
    const token = row.glyphs.map((glyph) => glyph.token).join("+");
    drawn.set(`${row.type}:${row.state}`, `${row.stateWord} ${token}`);
  }
  return drawn;
}

function cutsAWord(stored: string, drawn: string): boolean {
  const line = drawn.replace(/\s*(?:…|\.\.\.)$/u, "").trimEnd();
  if (!stored.startsWith(line) || stored === line) return false;
  return !/\s/.test(stored.charAt(line.length)) && !/[.!?]$/.test(line);
}

function chipsNaming(chips: readonly string[], words: string): string[] {
  return chips.filter((chip) => {
    const drawn = chip.replace(/\s*…$/u, "").trimEnd();
    return drawn !== "" && words.startsWith(drawn);
  });
}

function seededBlockWords(spec: string, id: string): string {
  const at = spec.indexOf(`{#${id}}\n`);
  expect(at, `the seeded spec holds no block ${id}`).not.toBe(-1);
  return spec.slice(at).split("\n")[1] ?? "";
}

function expectCutAtAWord(row: DrawnRow | undefined, stored: string, where: string): void {
  expect(row, `${where} draws no row`).toBeDefined();
  const drawn = row?.firstLine ?? "";
  const line = drawn.replace(/\s*…$/u, "").trimEnd();
  expect(line, `${where} draws none of its own words`).not.toBe("");
  expect(stored.startsWith(line), `${where} draws "${drawn}", which is not "${stored}"`).toBe(true);
  expect(cutsAWord(stored, drawn), `${where} cuts "${stored}" inside a word: "${drawn}"`).toBe(
    false
  );
  if (line !== stored) {
    expect(drawn.endsWith("…"), `${where} says nothing of the text "${drawn}" stops short of`).toBe(
      true
    );
  }
  const box = row?.firstLineBox;
  expect(
    box?.scroll,
    `${where} draws "${drawn}" as ${box?.scroll} px of text in a ${box?.client} px box, so the ` +
      "box hides its tail where no word boundary decided it"
  ).toBeLessThanOrEqual((box?.client ?? -2) + 1);
  const words = row?.wordsBox;
  expect(
    words?.scroll,
    `${where} lays its words out over ${words?.scroll} px in a ${words?.client} px box, so the ` +
      "row hides a word beside its first line"
  ).toBeLessThanOrEqual((words?.client ?? -2) + 1);
}

const NOT_CONVERSATION: readonly string[] = ["document", "handoff", "image"];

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

interface PlacedAsk {
  readonly artifact_id?: string | null;
  readonly block_artifact?: { readonly slug: string };
  readonly block_id?: string | null;
  readonly id: string;
}

function askNodeId(ask: PlacedAsk, slugOf: ReadonlyMap<string, string>): string {
  const slug = ask.block_artifact?.slug ?? slugOf.get(ask.artifact_id ?? "");
  return slug !== undefined && ask.block_id != null ? blockNodeId(slug, ask.block_id) : ask.id;
}

interface SeededOutline {
  readonly frontier: ReadonlySet<string>;
  readonly nodes: ReadonlySet<string>;
  readonly slugs: ReadonlySet<string>;
  readonly summary: string;
  readonly words: ReadonlyMap<string, string>;
}

async function seededOutline(seeded: WholeIssueSeed): Promise<SeededOutline> {
  const artifacts = (await getIssue(seeded.key)).artifacts ?? [];
  const slugOf = new Map(artifacts.map((artifact) => [artifact.id, artifact.slug]));
  const slug = (id: string) => slugOf.get(id) ?? "";
  const nodes = new Set<string>(seeded.children.keys);
  const frontier = new Set<string>();
  const words = new Map<string, string>();
  const add = (id: string, stored: string) => {
    nodes.add(id);
    words.set(id, stored);
  };
  for (const ask of await listIssueAsks(seeded.key)) {
    if (ask.kind !== "question") continue;
    add(askNodeId(ask, slugOf), ask.question);
    if (ask.state === "open") frontier.add(askNodeId(ask, slugOf));
  }
  for (const comment of await listComments(seeded.key)) add(comment.id, comment.body);
  for (const thread of await listIssueMessages(seeded.key)) {
    for (const message of [thread.message, ...(thread.replies ?? [])]) {
      add(message.id, message.body);
    }
  }
  for (const requirement of (await getIssueCoverage(seeded.key)).requirements ?? []) {
    const id = blockNodeId(slug(seeded.specArtifactId), requirement.block_id);
    add(id, requirement.text);
    if (requirement.checks === 0) frontier.add(id);
  }
  for (const entry of (await getIssueDecisions(seeded.key)).entries ?? []) {
    if (entry.document === null) continue;
    const id = blockNodeId(slug(entry.document.artifact_id), entry.document.block_id);
    add(id, ownWords(entry.text));
    if (entry.waiting_review) frontier.add(id);
  }
  for (const check of (await getIssueResults(seeded.key)).checks ?? []) {
    const id = blockNodeId(slug(check.artifact_id), check.block_id);
    add(id, check.text);
    if (checkStanding(check).state !== "passed") frontier.add(id);
    for (const result of check.results ?? []) nodes.add(result.id);
  }
  for (const task of seeded.planTasks) nodes.add(blockNodeId(slug(seeded.planArtifactId), task));
  return {
    frontier,
    nodes,
    slugs: new Set(artifacts.map((artifact) => artifact.slug)),
    summary: blockNodeId(slug(seeded.specArtifactId), seeded.summaryBlockId),
    words,
  };
}

function ancestorsIn(
  rows: readonly DrawnRow[],
  id: string,
  at: number = rows.findIndex((row) => row.id === id)
): string[] {
  const chain: string[] = [];
  let level = at === -1 ? 0 : Number(rows[at]?.level ?? 0);
  for (let index = at - 1; index >= 0 && level > 1; index -= 1) {
    const row = rows[index];
    if (Number(row?.level ?? 0) !== level - 1) continue;
    chain.unshift(row?.id ?? "");
    level -= 1;
  }
  return chain;
}

function heldIn(rows: readonly DrawnRow[], id: string): number {
  const at = rows.findIndex((row) => row.id === id);
  const level = Number(rows[at]?.level ?? 0);
  let held = 0;
  for (let index = at + 1; index < rows.length; index += 1) {
    if (Number(rows[index]?.level ?? 0) <= level) break;
    held += 1;
  }
  return held;
}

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

function rowsByKind(rows: readonly DrawnRow[]): Record<string, number> {
  const kinds: Record<string, number> = {};
  for (const row of rows) {
    const kind = row.type ?? "<no type>";
    kinds[kind] = (kinds[kind] ?? 0) + 1;
  }
  return kinds;
}

// SLOW(>=2s): the whole issue seeded and read back through seven API reads, one load waited out
test("with no filter the page is the conversation, each node edited once, folded to the frontier", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const cited = seeded.children.keys[0] ?? "";
    const citing = await createMessage(
      seeded.key,
      {
        body: `The child dispatch://${cited} is where the rows were first drawn.`,
        in_reply_to: seeded.messages.root,
      },
      asPlanner
    );
    const outline = await seededOutline(seeded);
    const specSlug = await primarySlug(seeded.key);
    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, async () => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
    });
    await expectOpeningLanded(page);

    const place = await placeInStage(tree(page));
    expect(place, "the tree stands in no stage").not.toBeNull();
    expect(
      place?.width ?? Number.POSITIVE_INFINITY,
      `the tree is ${place?.width} px wide, wider than the outline's 1000 px`
    ).toBeLessThanOrEqual(1000);
    expect(
      Math.abs((place?.left ?? 0) - (place?.right ?? Number.POSITIVE_INFINITY)),
      `the tree is not centred in the stage: ${place?.left} px at its left, ${place?.right} px at its right`
    ).toBeLessThanOrEqual(1);

    const folded = await drawnRows(page);
    expectNoIssueNodeRows(folded, outline.slugs, "the page as it opens");
    expect(
      folded.filter((row) => row.role !== "treeitem").map((row) => row.id),
      "these rows of the tree are no treeitem"
    ).toEqual([]);
    expectRowVocabulary(folded, await rowTags(page));

    expect(
      rowOf(folded, seeded.key),
      "the outline draws a row for the issue itself"
    ).toBeUndefined();
    const viewRow = await filterRow(page).boundingBox();
    expect(viewRow, "the page draws no view row").not.toBeNull();
    const firstTop = folded.find((row) => row.visible)?.box?.y ?? Number.POSITIVE_INFINITY;
    expect(
      firstTop - ((viewRow?.y ?? 0) + (viewRow?.height ?? 0)),
      "the outline's first row stands more than 15 px under the view row's foot"
    ).toBeLessThanOrEqual(15);

    expect(outline.frontier.size, "the seed holds nothing open and unanswered").toBeGreaterThan(0);
    for (const id of outline.frontier) {
      expect(
        rowOf(folded, id),
        `${id}, open and unanswered, draws no row as the page opens`
      ).toBeDefined();
      for (const above of ancestorsIn(folded, id)) {
        expect(
          rowOf(folded, above)?.expanded,
          `${above} is folded over ${id}, which is open and unanswered`
        ).toBe("true");
      }
    }
    const paths = new Set([...outline.frontier].flatMap((id) => ancestorsIn(folded, id)));
    expect(
      folded
        .filter((row) => row.expanded === "true" && !paths.has(row.id ?? ""))
        .map((row) => row.id),
      "a branch opens on load that holds nothing open and unanswered"
    ).toEqual([]);
    expect(
      rowOf(folded, blockNodeId(specSlug, requirementBlockId(1)))?.expanded,
      "the requirement whose check passed opens because a plan task serves it"
    ).toBe("false");

    await unfoldEveryBranch(page);
    const whole = await drawnRows(page);
    expectNoIssueNodeRows(whole, outline.slugs, "the page with every branch open");
    expect(idsOf(whole), "the memo callout is drawn as a row of the outline").not.toContain(
      outline.summary
    );
    expect(
      [...new Set(idsOf(whole))].sort(),
      "the rows of the outline are not the nodes of the issue's conversation"
    ).toEqual([...outline.nodes].sort());
    await expectIssueReference(
      rowReference(nodeRow(page, citing.id).first(), `dispatch://${cited}`),
      await getIssue(cited)
    );
    for (const child of seeded.children.keys) {
      expect(ancestorsIn(whole, child), `the child ${child} sits under another row`).toEqual([]);
    }

    for (const row of folded) {
      if (row.expanded !== "false") continue;
      expect(row.foldedCount, `the folded ${row.id} does not count the nodes under it`).toBe(
        String(heldIn(whole, row.id ?? ""))
      );
    }

    for (const id of new Set(idsOf(whole))) {
      const placed = whole.filter((row) => row.id === id);
      if (placed.length < 2) continue;
      for (const row of placed) {
        expect(row.text, `${id} is drawn twice and this row names no other parent`).toContain(
          CONTROL_LABELS.also_under
        );
      }
    }

    const stored = (await getAsk(seeded.answeredAskId)).ask.answer;
    const words = stored?.text ?? "";
    expect(words, "the seed's answered ask holds no answer").not.toBe("");
    const asked = rowOf(whole, seeded.answeredAskId);
    expect(asked?.answerLine ?? "", "the answered ask's row draws no answer").toContain(
      firstLineOf(words).line
    );
    expect(asked?.answerAuthor, "the answered ask's row does not name who answered").toBe(
      stored?.user
    );
    expect(
      whole
        .filter((row) => row.id !== seeded.answeredAskId && (row.words ?? row.firstLine) === words)
        .map((row) => row.id),
      "the answer is drawn as a row of its own"
    ).toEqual([]);

    const lines = folded.filter((row) => row.firstLine !== null);
    expect(lines.length, "the page as it opens draws no folded branch's line").toBeGreaterThan(0);
    for (const row of lines) {
      const line = (row.firstLine ?? "").replace(/\s*(?:…|\.\.\.)$/u, "").trimEnd();
      expect(
        line.length,
        `row ${row.id} draws a first line of ${line.length} characters`
      ).toBeLessThanOrEqual(100);
      const storedWords = outline.words.get(row.id ?? "");
      expect(
        storedWords,
        `the server's reads hold no words for the folded ${row.id}`
      ).toBeDefined();
      expect(line, `row ${row.id}'s first line is not the first line of its stored words`).toBe(
        firstLineOf(storedWords ?? "").line
      );
      expect(row.words, `the folded row ${row.id} draws its words whole as well`).toBeNull();
      expect(
        /[.!?]\s*(?:…|\.\.\.)$/u.test(row.firstLine ?? ""),
        `row ${row.id}'s first line "${row.firstLine}" ends with a sentence end and a mark`
      ).toBe(false);
      expect(row.firstLine ?? "", `row ${row.id}'s first line ends with three dots`).not.toMatch(
        /\.\.\.$/u
      );
    }
    const long = rowOf(folded, blockNodeId(specSlug, requirementBlockId(1)));
    expect(long?.firstLine, "the two-sentence requirement draws no folded line").not.toBeNull();
    expect(
      cutsAWord(requirementText(1), long?.firstLine ?? ""),
      `the first line "${long?.firstLine}" cuts the stored text inside a word`
    ).toBe(false);
    const first = nodeRow(page, blockNodeId(specSlug, requirementBlockId(1))).first();
    await first.focus();
    expect(await rowBody(first).count(), "the focused row draws no body").toBe(1);
    expect(
      (await rowWords(first).innerText()).replace(/\s+/g, " "),
      "the focused row does not draw the node's whole stored text"
    ).toContain(requirementText(1));
  });
});

const ONE_LINE_WIDTHS = [320, 390, 760, 761, 768] as const;

function branchMoreIndent(width: number): { readonly inset: number; readonly step: number } {
  return width <= 760 ? { inset: 40, step: 16 } : { inset: 44, step: 24 };
}

async function expectPhoneBulletGaps(page: Page, spec: string, where: string): Promise<void> {
  const layouts = await rowLayouts(page, spec);
  const bullets = await bulletBoxes(page);
  expect(
    bullets.map((bullet) => bullet.id),
    `${where}: the bullets were read off other rows than the rows' layouts`
  ).toEqual(layouts.map((row) => row.id));
  let leaves = 0;
  let holders = 0;
  for (const [at, row] of layouts.entries()) {
    const bullet = bullets[at];
    if (row.fold === null) {
      if (row.own) continue;
      leaves += 1;
      const gap = row.wordsLeft - (bullet?.right ?? Number.NEGATIVE_INFINITY);
      expect(
        gap,
        `${where}: the words of ${row.id} start ${gap} px right of its bullet column`
      ).toBeLessThanOrEqual(7);
      continue;
    }
    holders += 1;
    expect(
      bullet?.right ?? Number.POSITIVE_INFINITY,
      `${where}: the fold control of ${row.id} ends at ${bullet?.right} px, over its words, which start at ${row.wordsLeft} px`
    ).toBeLessThanOrEqual(row.wordsLeft);
    expect(
      bullet?.left ?? Number.NEGATIVE_INFINITY,
      `${where}: the fold control of ${row.id} reaches past the page's left edge, to ${bullet?.left} px`
    ).toBeGreaterThanOrEqual(0);
  }
  expect(leaves, `${where} draws no row of a node that holds no other`).toBeGreaterThan(0);
  expect(holders, `${where} draws no row of a node that holds others`).toBeGreaterThan(0);
}

// SLOW(>=2s): the whole issue seeded, then five cold loads at five widths, each read row by row
test("a folded branch's line is its first line, cut at a word @phone @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = await primarySlug(seeded.key);
    const nodeId = blockNodeId(specSlug, requirementBlockId(1));
    const questionId = blockNodeId(specSlug, OPEN_QUESTION_BLOCK_ID);
    const question = (await getAsk(seeded.openQuestion.askId)).ask.question;
    for (const width of ONE_LINE_WIDTHS) {
      const settling = await watchLoad(page);
      await expectNothingLater(page, settling, async () => {
        await openAt(
          page,
          { height: PHONE.height, width },
          `/issues/${seeded.key}/conversation`,
          true
        );
        await expectIssuePageDrawn(page);
      });
      await expect(
        nodeRow(page, questionId).first(),
        `the open question draws no row at ${width} px`
      ).toBeVisible();
      await expect(
        nodeRow(page, nodeId).first(),
        `the issue's own screen draws no row for its first requirement at ${width} px`
      ).toBeVisible();
      const rows = await drawnRows(page);

      const asked = rowOf(rows, questionId);
      expect(asked?.firstLine, `the open question is cut to one line at ${width} px`).toBeNull();
      expect(asked?.words, `the open question's row at ${width} px`).toContain(question);

      const required = rowOf(rows, nodeId);
      expect(required?.expanded, `the first requirement is not folded at ${width} px`).toBe(
        "false"
      );
      expect(
        required?.author,
        `the first requirement's row draws an author the model does not hold at ${width} px`
      ).toBeNull();
      expectCutAtAWord(
        required,
        requirementText(1),
        `the two-sentence requirement's line at ${width} px`
      );
      expect(required?.text, `the folded requirement counts nothing at ${width} px`).toContain(
        `${required?.foldedCount} ${CONTROL_LABELS.folded_rows}`
      );
      await assertPageFits(page);
      if (width === PHONE.width) {
        await expectPhoneBulletGaps(page, specSlug, `the page at ${width} px`);
      }

      if (width !== 760 && width !== 761) continue;
      await nodeRow(page, nodeId)
        .first()
        .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
        .click();
      await expect
        .poll(() => branchMoreRows(page).count(), {
          message: `opening the first requirement at ${width} px draws no deeper branch's line`,
        })
        .toBeGreaterThan(0);
      const { inset, step } = branchMoreIndent(width);
      for (const line of await branchMoreIndents(page)) {
        expect(
          line.padding,
          `a deeper branch's line at depth ${line.depth} is indented ${line.padding} px at ${width} px`
        ).toBe(line.depth * step + inset);
      }
      for (const line of await branchMoreRows(page).evaluateAll((lines) =>
        lines.map((one) => ({
          drawn: (one as HTMLElement).innerText.trim(),
          held: Number.parseInt(one.textContent ?? "", 10),
        }))
      )) {
        expect(
          line.drawn,
          `a deeper branch's line at ${width} px runs its count into its words`
        ).toBe(
          `${line.held} ${line.held === 1 ? CONTROL_LABELS.deeper_row : CONTROL_LABELS.deeper_rows}`
        );
      }
    }

    const opened = nodeRow(page, nodeId).first();
    await opened.focus();
    await expect
      .poll(async () => (await rowWords(opened).innerText()).replace(/\s+/g, " "), {
        message: "the focused row does not draw the node's whole stored text",
      })
      .toContain(requirementText(1));
    await expect(
      rowBody(opened).locator("[data-node-author]"),
      "the focused requirement's body does not say its author is unknown"
    ).toHaveText(CONTROL_LABELS.unknown_author);
  });
});

// SLOW(>=2s): three seeds, each loaded cold with its branches unfolded control by control, and
test("each node sits under the parent the model stores", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedSpineCases, async (page, seeded) => {
    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, async () => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
    });
    await expectOpeningLanded(page);
    await unfoldInPage(page);
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;
    const decision = blockNodeId(specSlug, seeded.decisionBlockId);
    const check = blockNodeId(verificationSlug, SPINE_CHECK_BLOCK_ID);

    const stored = ((await getIssueDecisions(seeded.key)).entries ?? []).find(
      (one) => one.document?.block_id === seeded.decisionBlockId
    );
    expect(stored?.from_ask, "the server holds no ask the decision answers").toEqual([
      seeded.answeredAskId,
    ]);
    expect(
      await parentOfRow(page, decision),
      "the decision is not drawn under the ask it answers"
    ).toBe(seeded.answeredAskId);
    expect(
      await parentOfRow(page, seeded.answeredAskId),
      "the answered ask is not drawn at the outline's top level"
    ).toBeNull();

    const unexplained = blockNodeId(specSlug, SPINE_REQUIREMENTS.unexplained);
    expect(
      await parentOfRow(page, unexplained),
      "the unexplained requirement is not drawn at the outline's top level"
    ).toBeNull();
    expect(
      await rowGaps(nodeRow(page, unexplained).first()).evaluateAll((drawn) =>
        drawn.map((gap) => gap.getAttribute("data-gap-kind"))
      ),
      "the requirement nothing explains draws a gap other than the one that tells it apart"
    ).toEqual(["no_check"]);
    expect(await gapKinds(page), "a gap the page draws names no kind").not.toContain("");

    const rows = await drawnRows(page);
    const typeOf = new Map(rows.map((row) => [row.id ?? "", row.type]));
    for (const requirement of Object.values(SPINE_REQUIREMENTS)) {
      const parent = await parentOfRow(page, blockNodeId(specSlug, requirement));
      expect(typeOf.get(parent ?? ""), `${requirement} is drawn under a decision`).not.toBe(
        "decision"
      );
      expect(parent, `${requirement} is not drawn at the outline's top level`).toBeNull();
    }

    const placed = rows.filter((row) => row.id === check);
    for (const row of placed) {
      expect(row.text, "a placement of the check does not name its other parent").toContain(
        CONTROL_LABELS.also_under
      );
    }
    expect(
      placed.map((row) => ancestorsIn(rows, check, rows.indexOf(row)).at(-1)),
      "the check is not under each of the two requirements it serves"
    ).toEqual([
      blockNodeId(specSlug, SPINE_REQUIREMENTS.servedTwiceA),
      blockNodeId(specSlug, SPINE_REQUIREMENTS.servedTwiceB),
    ]);
    const firstRow = nodeRow(page, check).nth(0);
    const secondRow = nodeRow(page, check).nth(1);
    await firstRow.focus();
    const fromFirstParent = (await rowBody(firstRow).innerText()).replace(/\s+/g, " ");
    await secondRow.focus();
    const fromSecondParent = (await rowBody(secondRow).innerText()).replace(/\s+/g, " ");
    expect(
      fromSecondParent,
      "the two parents open two copies of the block rather than the same block"
    ).toBe(fromFirstParent);

    await unfoldInPage(page);
    const chips = (await drawnRows(page)).flatMap((row) => row.chips);
    expect(
      chipsNaming(chips, seededBlockWords(SPINE_SPEC, SPINE_REQUIREMENTS.shapedElsewhere)).length,
      `the decision's link is not drawn once as a chip: ${JSON.stringify(chips)}`
    ).toBe(1);
    expect(
      chipsNaming(chips, SPINE_ANSWERED_QUESTION),
      "the ask the decision sits under is drawn as its chip as well"
    ).toEqual([]);
  });

  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    const slugs = new Set(((await getIssue(seeded.key)).artifacts ?? []).map((one) => one.slug));
    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, () =>
      gotoIssue(page, `/issues/${seeded.key}/conversation`)
    );
    await expectOpeningLanded(page);
    await unfoldInPage(page);
    const rows = await drawnRows(page);
    const parentOf = (id: string) => ancestorsIn(rows, id).at(-1);

    expect(
      parentOf(blockNodeId(specSlug, seeded.decisions[1] ?? "")),
      "the decision that answers the ask is not drawn under it"
    ).toBe(seeded.answeredAskId);

    for (const check of (await getIssueResults(seeded.key)).checks ?? []) {
      const id = blockNodeId(verificationSlug, check.block_id);
      const index = Number(check.block_id.slice(1));
      expect(parentOf(id), `${check.block_id} is not under the requirement it serves`).toBe(
        blockNodeId(specSlug, requirementBlockId(index))
      );
      for (const result of check.results ?? []) {
        expect(parentOf(result.id), `a result of ${check.block_id} is not under it`).toBe(id);
      }
    }
    seeded.planTasks.forEach((task, index) => {
      expect(
        parentOf(blockNodeId(planSlug, task)),
        `${task} is not under the requirement it serves`
      ).toBe(
        index === seeded.planTasks.length - 1
          ? undefined
          : blockNodeId(specSlug, requirementBlockId(index + 1))
      );
    });
    expect(parentOf(seeded.messages.reply), "the reply is not under its message").toBe(
      seeded.messages.root
    );
    expect(
      parentOf(seeded.messages.replyToReply),
      "the reply to a reply is not under the reply it answers"
    ).toBe(seeded.messages.reply);
    seeded.comments.replies.forEach((reply, index) => {
      expect(parentOf(reply), "a comment's reply is not under the comment it answers").toBe(
        seeded.comments.threads[index % seeded.comments.threads.length]
      );
    });

    expect(
      rows.some((row) => row.id === blockNodeId(specSlug, seeded.summaryBlockId)),
      "the summary callout is drawn as a row of the outline"
    ).toBe(false);
    for (const id of [
      blockNodeId(specSlug, seeded.openQuestion.blockId),
      ...seeded.requirements.map((requirement) => blockNodeId(specSlug, requirement)),
    ]) {
      expect(
        parentOf(id),
        `${id}, which the model gives no parent, is not at the outline's top level`
      ).toBeUndefined();
    }
    expect(
      rows.filter((row) => slugs.has(parentOf(row.id ?? "") ?? "")).map((row) => row.id),
      "a node is drawn under a document"
    ).toEqual([]);
    const typeOfRow = new Map(rows.map((row) => [row.id ?? "", row.type]));
    expect(
      rows
        .filter((row) => row.type === "requirement")
        .filter((row) => typeOfRow.get(parentOf(row.id ?? "") ?? "") === "decision")
        .map((row) => row.id),
      "a requirement is drawn under a decision"
    ).toEqual([]);
  });

  await phase(browser, seedReplyNesting, async (page, seeded) => {
    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, async () => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
    });
    await expectOpeningLanded(page);
    await expect(nodeRow(page, seeded.head), "the thread's head draws no row").toHaveCount(1);
    const folds = nodeRows(page).getByRole("button", { exact: true, name: CONTROL_LABELS.unfold });
    for (let pressed = 0; pressed < 20 && (await folds.count()) > 0; pressed += 1) {
      await folds.first().click();
    }
    await expect(folds, "a fold control of the thread is still shut").toHaveCount(0);
    await focusThePage(page);
    const rows = await drawnRows(page);
    for (const id of [seeded.head, seeded.first, seeded.second]) {
      expect(
        rowOf(rows, id),
        `${id}, of the thread's first three levels, draws no row`
      ).toBeDefined();
    }
    expect(
      rowOf(rows, seeded.third),
      "the thread's fourth level is drawn as a row before the reader opened it"
    ).toBeUndefined();
    await expect(branchMoreRows(page), "the thread's fourth level is not one line").toHaveCount(1);
    const items = await drawnItems(page);
    const second = items.findIndex((item) => item.id === seeded.second);
    expect(
      items[second + 1],
      "the line that counts the fourth level does not stand under its parent, counting it"
    ).toEqual({
      id: null,
      level: String(Number(items[second]?.level) + 1),
      more: `1 ${CONTROL_LABELS.deeper_row}`,
    });

    await branchMoreRows(page).getByRole("button").click();
    await expect(
      nodeRow(page, seeded.third),
      "pressing the line does not draw the fourth level"
    ).toHaveCount(1);
    await expect(branchMoreRows(page), "the line stays once its branch is open").toHaveCount(0);
    const opened = await drawnItems(page);
    const parent = opened.findIndex((item) => item.id === seeded.second);
    expect(opened[parent + 1], "the fourth level does not open in the line's place").toEqual({
      id: seeded.third,
      level: String(Number(opened[parent]?.level) + 1),
      more: null,
    });
  });
});

async function seedBranchUnder(length: "long" | "short"): Promise<{ away: string; key: string }> {
  await createProject({ key: "BRANCH", name: "Deep branches" });
  const { key } = await createIssue({ project: "BRANCH", title: "Replies to replies" });
  let above: string | undefined;
  for (let level = 1; level <= 4; level += 1) {
    const agents = level % 2 === 1;
    const made = await createComment(
      key,
      {
        body: agents && length === "long" ? longWords(`level${level}word`, 400) : `Level ${level}.`,
        ...(above === undefined ? {} : { reply_to: above }),
      },
      agents ? asSession() : {}
    );
    above = made.id;
  }
  return { away: (await createComment(key, { body: "Another thread." })).id, key };
}

for (const length of ["short", "long"] as const) {
  // SLOW(>=2s): a thread of four levels seeded, then a load for each way to press its line at two sizes.
  test(`the line that counts a deeper branch under a ${length} row gives its focus to the first row it opens, which is in the window`, async ({
    browser,
  }) => {
    await phase(
      browser,
      () => seedBranchUnder(length),
      async (page, { away, key }) => {
        const more = branchMoreRows(page);
        const button = more.getByRole("button");
        for (const size of [
          { height: 844, width: 390 },
          { height: 720, width: 1280 },
        ]) {
          await page.setViewportSize(size);
          for (const by of ["f and Enter", "pointer"] as const) {
            const at = `${by} at ${size.width} px`;
            await gotoIssue(page, `/issues/${key}/conversation`);
            await expectOpeningLanded(page);
            const folds = nodeRows(page).getByRole("button", {
              exact: true,
              name: CONTROL_LABELS.unfold,
            });
            while ((await folds.count()) > 0) await folds.first().click();
            await expect(button).toHaveCount(1);
            await focusRow(page, away);
            const above = await more.evaluate((line) =>
              line.previousElementSibling?.getAttribute("data-node-id")
            );
            const opened = page.locator(`[data-node-id="${above}"] + [data-node-row]`);
            if (by === "pointer") await button.click();
            else {
              await more.focus();
              await page.keyboard.press("f");
              await expect(button, `${at}: f reaches the line's button`).toBeFocused();
              await page.keyboard.press("Enter");
            }
            await expect(button, `${at}: the line goes as its branch opens`).toHaveCount(0);
            await afterPress(page);
            await expect(opened, `${at}: the first new row has the focus itself`).toBeFocused();
            await expect(opened, `${at}: the first new row is in the window`).toBeInViewport({
              ratio: 1,
            });
          }
        }
      }
    );
  });
}

async function seedServedStatement() {
  await createProject({ key: "SERVED", name: "Served statements" });
  const { key } = await createIssue({
    project: "SERVED",
    spec: ":::requirement{#r1}\nThe rows are read.\n:::\n",
    title: "A statement a task serves",
  });
  const { artifact } = await createIssueArtifact(key, {
    content: `:::plan_task{#t1 serves="${specBlockRef(key, "r1")}"}\nRead the rows.\n:::\n`,
    name: "plan.md",
  });
  return {
    key,
    plan: artifact.id,
    statement: blockNodeId(await primarySlug(key), "r1"),
    task: blockNodeId((await getArtifact(artifact.id)).slug, "t1"),
  };
}

// SLOW(>=2s): a spec and a plan seeded, then one load of Conversation and an editor opened in a row.
test("Enter held on the line that counts a deeper branch opens the branch and does not edit its first row", async ({
  browser,
}) => {
  await phase(browser, seedServedStatement, async (page, { key, plan, statement, task }) => {
    await page.setViewportSize({ height: 844, width: 390 });
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectOpeningLanded(page);
    await nodeRow(page, statement)
      .first()
      .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
      .click();
    const before = await storedMarkdown(plan);
    await branchMoreRows(page).focus();
    await page.keyboard.press("f");
    const button = branchMoreRows(page).getByRole("button");
    await expect(button, "f reaches the line's button").toBeFocused();
    await holdEnter(page, button);
    await expect(
      nodeRow(page, task).first(),
      "the task's row has the focus itself, with no caret in its text"
    ).toBeFocused();
    expect(await storedMarkdown(plan), "the held key wrote in the plan").toBe(before);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "a new Enter did not put the caret in the task" })
      .toBe(true);
  });
});

// SLOW(>=2s): forty comments and a question written, then nine cold loads at three sizes, of this
test("an open question is unfolded and on the first screen @phone", async ({ browser }) => {
  test.setTimeout(240_000);
  const inView = (page: Page, id: string): Promise<boolean> =>
    nodeRow(page, id)
      .first()
      .evaluate(
        (row, properties) => {
          const style = getComputedStyle(document.documentElement);
          const band = Number.parseFloat(style.getPropertyValue(properties.band)) || 0;
          const foot = Number.parseFloat(style.getPropertyValue(properties.foot)) || 0;
          const card = row.querySelector("[data-node-card]") ?? row;
          const box = card.getBoundingClientRect();
          return box.top >= band - 1 && box.top < window.innerHeight - foot;
        },
        { band: IDENTITY_HEIGHT_PROPERTY, foot: FOOT_HEIGHT_PROPERTY }
      );
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const first = blockNodeId(await primarySlug(seeded.key), OPEN_QUESTION_BLOCK_ID);
    for (let older = 1; older <= 40; older += 1) {
      await createComment(seeded.key, { body: `Older words, number ${older}.` });
    }
    const later = await createAsk(
      seeded.key,
      {
        options: [{ label: "Left" }, { label: "Right" }],
        question: "Which of the two ships first?",
      },
      asPlanner
    );

    for (const size of [PHONE, DESKTOP]) {
      const at = `${size.width}x${size.height}`;
      await openAt(page, size, `/issues/${seeded.key}/conversation`, true);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the page does not open with the focus on the first open question that waits on the reader at ${at}`,
        })
        .toBe(first);
      expect(
        await inView(page, first),
        `the focused question is not in the viewport at ${at}`
      ).toBe(true);
    }

    await page.keyboard.press("q");
    await expect
      .poll(() => focusedNodeId(page), { message: "q did not reach the second open question" })
      .toBe(later.id);
    expect(await inView(page, later.id), "q left the second question off screen").toBe(true);
    await page.keyboard.press("q");
    await expect(
      nodeRow(page, later.id).first().locator("[data-row-report]"),
      "with no further open question the key says nothing at the row it was pressed on"
    ).toHaveCount(1);
    expect(await pageStatus(page).count(), "the key's report is drawn at more than one row").toBe(
      1
    );
    expect(
      wordsIn(await pageStatus(page).first().innerText()).filter(
        (word) => !DECLARED_WORDS.includes(word)
      ),
      "that report uses words the page does not declare"
    ).toEqual([]);
    await page.keyboard.press("k");
    await expect(pageStatus(page), "the report stays after the reader moved on").toHaveCount(0);

    await answerAsk(seeded.openQuestion.askId, {
      expected_edited_at: null,
      selected: [],
      text: "1280 px.",
    });
    for (const size of [DESKTOP, PHONE]) {
      const at = `${size.width}x${size.height}`;
      await openAt(page, size, `/issues/${seeded.key}/conversation`, true);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the page does not open with the focus on the question under forty older nodes at ${at}`,
        })
        .toBe(later.id);
      await expect
        .poll(() => inView(page, later.id), {
          message: `the question under forty older nodes is not in the viewport at ${at}`,
        })
        .toBe(true);
      expect(
        await page.evaluate(() => window.scrollY),
        `the page did not scroll to the question at ${at}, so the seed put it on the first screen`
      ).toBeGreaterThan(size.height);
    }

    await answerAsk(later.id, { expected_edited_at: null, selected: ["Left"] });
    for (const size of [DESKTOP, PHONE, { height: 664, width: 390 }]) {
      const at = `${size.width}x${size.height}`;
      await openAt(page, size, `/issues/${seeded.key}/conversation`, true);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      const rows = await drawnRows(page);
      expect(
        await focusedNodeId(page),
        `the page does not open with the focus on the outline's first row at ${at}`
      ).toBe(rows[0]?.id ?? "");
      expect(await page.evaluate(() => window.scrollY), `the page opens scrolled at ${at}`).toBe(0);
    }

    const tall = await createIssue({
      force: true,
      project: PROJECT,
      title: "An issue whose first row is taller than the window",
    });
    const long = await createComment(tall.key, {
      body: Array.from(
        { length: 120 },
        (_, paragraph) => `Paragraph ${paragraph + 1} of words taller than any window.`
      ).join("\n\n"),
    });
    for (const size of [DESKTOP, { height: 664, width: 390 }]) {
      const at = `${size.width}x${size.height} on a first row taller than the window`;
      await openAt(page, size, `/issues/${tall.key}/conversation`, true);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the page does not open with the focus on the first row at ${at}`,
        })
        .toBe(long.id);
      expect(
        idsOf(await drawnRows(page))[0],
        `the long comment is not the outline's first row at ${at}`
      ).toBe(long.id);
      const row = nodeRow(page, long.id).first();
      await expect(rowBody(row), `the focused first row draws no body at ${at}`).toHaveCount(1);
      expect(
        await row.evaluate((element) => element.getBoundingClientRect().height),
        `the first row is not taller than the window at ${at}`
      ).toBeGreaterThan(size.height);
      expect(await page.evaluate(() => window.scrollY), `the page opens scrolled at ${at}`).toBe(0);
    }
  });
});

// SLOW(>=2s): a whole seeded issue, then at two sizes a load from the Inbox and one from the
test("an issue opened by a link lands on Dashboard with its question waiting, and Conversation opens with the focus on it, or on its first row where none waits", async ({
  browser,
}) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const question = blockNodeId(await primarySlug(seeded.key), OPEN_QUESTION_BLOCK_ID);
    const waiting = issuePage(page).getByRole("region", {
      exact: true,
      name: DASHBOARD_WORDS.parts.waiting,
    });
    const questionItem = waiting.getByTestId(
      `dashboard-item-question-${seeded.openQuestion.askId}`
    );
    for (const size of [DESKTOP, PHONE]) {
      const at = `${size.width}x${size.height}`;
      await page.goto("about:blank");
      await page.setViewportSize({ height: size.height, width: size.width });
      await page.goto("/");
      const link = page
        .locator(`[data-inbox-row] [data-dispatch-ref="dispatch://${seeded.key}"]`)
        .first();
      await expect(link, `the Inbox draws no link to ${seeded.key} at ${at}`).toBeVisible();
      await link.click();
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the issue opened from the Inbox does not open with the focus on its open question at ${at}`,
        })
        .toBe(question);
    }

    for (const size of [DESKTOP, PHONE]) {
      const at = `${size.width}x${size.height}`;
      await openAt(page, size, `/issues/${seeded.parentKey}/conversation`, true);
      await expectIssuePageDrawn(page);
      const link = childRow(page, seeded.key).locator(`a[href$="/issues/${seeded.key}"]`).first();
      await expect(
        link,
        `the parent's outline draws no link to ${seeded.key} at ${at}`
      ).toBeVisible();
      await link.click();
      await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}$`));
      await expect(waiting, `the parent's outline link drew no Dashboard at ${at}`).toBeVisible();
      await expect(
        questionItem,
        `the waiting question is not drawn on Dashboard at ${at}`
      ).toBeVisible();
      if (size === DESKTOP) {
        await pickPreset(page, PRESET_NAMES.conversation);
      } else {
        await focusThePage(page);
        await page.keyboard.press("t");
        await page.keyboard.press("c");
      }
      await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, "conversation")}$`));
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `Conversation after the parent's outline link does not open with the focus on its open question at ${at}`,
        })
        .toBe(question);
    }

    await answerAsk(seeded.openQuestion.askId, {
      expected_edited_at: null,
      selected: [],
      text: "1280 px.",
    });
    for (const size of [DESKTOP, PHONE]) {
      const at = `${size.width}x${size.height}`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, `/issues/${seeded.parentKey}/conversation`);
      await expectIssuePageDrawn(page);
      const link = childRow(page, seeded.key).locator(`a[href$="/issues/${seeded.key}"]`).first();
      await expect(
        link,
        `the parent's outline draws no link to ${seeded.key} at ${at}`
      ).toBeVisible();
      await link.click();
      await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}$`));
      await expect(waiting, `the parent's outline link drew no Dashboard at ${at}`).toBeVisible();
      await expect(
        questionItem,
        `the answered question still waits on Dashboard at ${at}`
      ).toHaveCount(0);
      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press("c");
      await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, "conversation")}$`));
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      expect(
        await focusedNodeId(page),
        `Conversation after the parent's outline link does not open with the focus on the outline's first row at ${at}`
      ).toBe((await drawnRows(page))[0]?.id ?? "");
    }
  });
});

// SLOW(>=2s): the project and a long document of its own, a load waited on until the statement
test("the caret Enter puts in a statement deep in its document stays on screen while the reader writes", async ({
  browser,
}) => {
  await phase(browser, seedLayoutProject, async (page) => {
    const deep = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A spec whose one statement is under eighty paragraphs",
        "",
        ...Array.from({ length: 80 }, (_, n) => [
          `Paragraph ${n + 1} of the words above the statement.`,
          "",
        ]).flat(),
        ":::requirement{#r-deep}",
        "The statement under eighty paragraphs.",
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose one statement is deep in its spec",
    });
    const statement = blockNodeId(await primarySlug(deep.key), "r-deep");
    await gotoIssue(page, `/issues/${deep.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), { message: "the page does not open on the statement" })
      .toBe(statement);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
      .toBe(true);
    const caretOnScreen = (): Promise<boolean> =>
      page.evaluate(
        ({ band, foot }) => {
          const selection = window.getSelection();
          if (selection === null || selection.rangeCount === 0) return false;
          const style = getComputedStyle(document.documentElement);
          const top = Number.parseFloat(style.getPropertyValue(band)) || 0;
          const bottom =
            window.innerHeight - (Number.parseFloat(style.getPropertyValue(foot)) || 0);
          const anchor = selection.anchorNode;
          const line = anchor instanceof Element ? anchor : anchor?.parentElement;
          const box = selection.getRangeAt(0).getClientRects()[0] ?? line?.getBoundingClientRect();
          return box !== undefined && box.top >= top - 1 && box.bottom <= bottom;
        },
        { band: IDENTITY_HEIGHT_PROPERTY, foot: FOOT_HEIGHT_PROPERTY }
      );
    await expect
      .poll(caretOnScreen, {
        message: "the caret Enter put in the statement is off screen at 1440x900",
      })
      .toBe(true);
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    await nextFrames(page);
    await nextFrames(page);
    expect(
      await caretOnScreen(),
      "a new line written in the statement took the caret off screen at 1440x900"
    ).toBe(true);
  });
});

// SLOW(>=2s): the project and two long specs of its own, a load of each waited on until the
test("a row that edits a statement is no taller than the window, and the page around it stays put", async ({
  browser,
}) => {
  await phase(browser, seedLayoutProject, async (page) => {
    const deep = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A spec whose one statement is under eighty paragraphs",
        "",
        ...Array.from({ length: 80 }, (_, n) => [
          `Paragraph ${n + 1} of the words above the statement.`,
          "",
        ]).flat(),
        ":::requirement{#r-deep}",
        "The statement under eighty paragraphs.",
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose one statement is deep in its spec",
    });
    const statement = blockNodeId(await primarySlug(deep.key), "r-deep");
    await gotoIssue(page, `/issues/${deep.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), { message: "the page does not open on the statement" })
      .toBe(statement);
    const row = nodeRow(page, statement).first();
    const before = await row.evaluate((element) => ({
      scroll: window.scrollY,
      top: element.getBoundingClientRect().top,
    }));
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
      .toBe(true);
    await nextFrames(page);
    const after = await row.evaluate((element) => ({
      height: element.getBoundingClientRect().height,
      scroll: window.scrollY,
      top: element.getBoundingClientRect().top,
    }));
    expect(
      after.height,
      "the row that edits the statement is taller than the window at 1440x900"
    ).toBeLessThanOrEqual(DESKTOP.height);
    expect(
      Math.abs(after.scroll - before.scroll) + Math.abs(after.top - before.top),
      "the page around the row that edits the statement moved at 1440x900"
    ).toBeLessThanOrEqual(1);

    const long = await createIssue(
      {
        force: true,
        project: PROJECT,
        spec: [
          "# Long statements an agent wrote",
          "",
          ...Array.from({ length: 12 }, (_, index) => [
            `:::requirement{#r-long-${index + 1}}`,
            `Statement ${index + 1} says ${Array.from({ length: 500 }, (_, word) => `word${word}`).join(" ")}.`,
            ":::",
            "",
          ]).flat(),
        ].join("\n"),
        title: "An issue of long statements an agent wrote",
      },
      asPlanner
    );
    const last = blockNodeId(await primarySlug(long.key), "r-long-12");
    await gotoIssue(page, `/issues/${long.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await page.keyboard.press("End");
    await expect
      .poll(() => focusedRow(page), { message: "End did not reach the last statement" })
      .toBe(last);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
      .toBe(true);
    await expect
      .poll(
        () =>
          nodeRow(page, last)
            .first()
            .evaluate((element) => element.getBoundingClientRect().height),
        { message: "the row that edits a statement the reader moved to is taller than the window" }
      )
      .toBeLessThanOrEqual(DESKTOP.height);
  });
});

// SLOW(>=2s): a spec written, one load of the issue, and its row's editor opened.
test("the keys of priority and pin stay with a focused checkbox of a question about the spec", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ["## Requirements", "", ":::requirement{#r-fox}", "The quick brown fox.", ":::", ""].join(
      "\n"
    ),
    title: "A question about the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const statement = blockNodeId(await primarySlug(issue.key), "r-fox");
    await enterNode(page, issue.key, statement, "the statement", { enter: true });
    await selectEditorText(page, "brown");
    await barAction(page, "Ask");
    const multiple = composer(page).getByRole("checkbox", { name: "Allow multiple" });
    await multiple.focus();
    await expect(multiple).toBeFocused();

    const writes: string[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (request.method() === "PATCH" && pathname === `/api/v1/issues/${issue.key}`) {
        writes.push("priority");
      }
      if (
        request.method() === "PUT" &&
        pathname === `/api/v1/me/issues/${issue.key}/state` &&
        request.postDataJSON().pinned !== undefined
      ) {
        writes.push("pin");
      }
    });
    await page.keyboard.press("1");
    await page.keyboard.press("Shift+P");
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });
    expect(writes, "a key pressed on the checkbox wrote to the issue").toEqual([]);

    await page.evaluate(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    });
    await page.keyboard.press("1");
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 1 });
    await page.keyboard.press("Shift+P");
    await expect.poll(() => writes).toEqual(["priority", "pin"]);
    await expect(
      issueHeader(page).locator('[data-issue-action="pin"]'),
      "Shift+P did not pin the issue"
    ).toHaveAccessibleName(CONTROL_LABELS.unpin_issue);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seeded issue, a document of another project written and renamed and a spec citing
test("a row's editor on a phone does not scroll sideways, and its words wrap @phone @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 664, width: 390 });
    const cited = await seedCitedDocument();
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A plain statement under a cited document and a path",
        "",
        "## Problem",
        "",
        `- ${cited}`,
        "",
        `:::callout{#n-path kind="note" title="${UNBROKEN_PATH}"}`,
        "The note's own words.",
        ":::",
        "",
        "## Requirements",
        "",
        ":::requirement{#r-plain}",
        "A plain statement.",
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose plain statement stands under wide words",
    });
    const statement = blockNodeId(await primarySlug(spec.key), "r-plain");
    await enterNode(page, spec.key, statement, "the statement", { enter: true });
    const box = nodeRow(page, statement).first().locator("[data-editor-box]");
    await expect(
      box.locator("a.dispatch-reference"),
      "the row's editor draws no name for the cited document"
    ).toBeVisible();
    await nextFrames(page);
    const drawn = await box.evaluate((element) => {
      const title = element.querySelector("[data-proof-block-title]");
      return {
        clientWidth: element.clientWidth,
        scrollWidth: element.scrollWidth,
        titleLines:
          title === null
            ? 0
            : title.getBoundingClientRect().height /
              Number.parseFloat(getComputedStyle(title).lineHeight),
      };
    });
    expect(
      drawn.scrollWidth,
      "the editor's box of a plain statement scrolls sideways at 390x664"
    ).toBeLessThanOrEqual(drawn.clientWidth);
    expect(
      drawn.titleLines,
      "the note's title, a path with no space in it, is not wrapped at 390x664"
    ).toBeGreaterThan(1.5);
  });
});

// SLOW(>=2s): a seeded issue, a document of another project written and renamed and a spec citing
test("a table a row's editor holds scrolls sideways inside itself, and the box around it does not @phone @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 664, width: 390 });
    const cited = await seedCitedDocument();
    const columns = Array.from({ length: 16 }, (_, index) => index + 1);
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A note that holds a table wider than a phone",
        "",
        ':::callout{#summary kind="note"}',
        "What the issue is about, in a sentence.",
        ":::",
        "",
        ':::callout{#n-table kind="note"}',
        `The note names ${cited} and lists what it found in sixteen columns.`,
        "",
        `| ${columns.map((column) => `column ${column}`).join(" | ")} |`,
        `| ${columns.map(() => "---").join(" | ")} |`,
        `| ${columns.map((column) => `cell ${column}`).join(" | ")} |`,
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose note holds a table wider than a phone",
    });
    const note = blockNodeId(await primarySlug(spec.key), "n-table");
    await enterNode(page, spec.key, note, "the note", { enter: true });
    const box = nodeRow(page, note).first().locator("[data-editor-box]");
    await expect(
      box.locator("a.dispatch-reference"),
      "the row's editor draws no name for the cited document"
    ).toBeVisible();
    const table = box.locator("table");
    await expect(table, "the row's editor draws no table in the note").toHaveCount(1);
    await nextFrames(page);
    const widths = () =>
      box.evaluate((element) => {
        const drawn = element.querySelector("table");
        const shown = drawn?.getBoundingClientRect();
        const last = drawn?.querySelector("tr")?.lastElementChild?.getBoundingClientRect();
        return {
          box: {
            client: element.clientWidth,
            left: element.scrollLeft,
            scroll: element.scrollWidth,
          },
          lastShown:
            shown !== undefined &&
            last !== undefined &&
            last.left >= shown.left - 0.5 &&
            last.right <= shown.right + 0.5,
          table: { client: drawn?.clientWidth ?? 0, scroll: drawn?.scrollWidth ?? 0 },
        };
      });
    const before = await widths();
    expect(
      before.box.scroll,
      "the editor's box of a note that holds a table scrolls sideways at 390x664"
    ).toBeLessThanOrEqual(before.box.client);
    expect(
      before.table.scroll,
      "the table is no wider than what it shows, so it does not scroll inside itself"
    ).toBeGreaterThan(before.table.client);
    expect(before.lastShown, "the table shows its last column before it is scrolled").toBe(false);
    const held = await box.boundingBox();
    const placed = await table.boundingBox();
    expect(held, "the row's editor has no box on the page").not.toBeNull();
    expect(placed, "the table has no box on the page").not.toBeNull();
    const boxMiddle = {
      x: (held?.x ?? 0) + (held?.width ?? 0) / 2,
      y: (held?.y ?? 0) + (held?.height ?? 0) / 2,
    };
    expect(
      await page.evaluate(
        ({ x, y }) => document.elementFromPoint(x, y)?.closest("[data-editor-box]") != null,
        boxMiddle
      ),
      "the middle of the row's editor box is under something else the page draws"
    ).toBe(true);
    await page.mouse.move(boxMiddle.x, boxMiddle.y);
    await page.mouse.wheel(0, (placed?.y ?? 0) + (placed?.height ?? 0) / 2 - boxMiddle.y);
    const tableMiddle = () =>
      table.evaluate((drawn) => {
        const at = drawn.getBoundingClientRect();
        const x = at.left + at.width / 2;
        const y = at.top + at.height / 2;
        return { onTop: document.elementFromPoint(x, y)?.closest("table") === drawn, x, y };
      });
    let last: { readonly x: number; readonly y: number } | undefined;
    await expect
      .poll(
        async () => {
          const now = await tableMiddle();
          const still = last !== undefined && now.x === last.x && now.y === last.y;
          last = now;
          return still && now.onTop;
        },
        { message: "the middle of the table is under something else the page draws" }
      )
      .toBe(true);
    const point = await tableMiddle();
    await page.mouse.move(point.x, point.y);
    await page.mouse.wheel(before.table.scroll, 0);
    await expect
      .poll(async () => (await widths()).lastShown, {
        message: "a sideways scroll over the table does not reach its last column",
      })
      .toBe(true);
    expect(
      (await widths()).box.left,
      "a sideways scroll over the table scrolled the editor's box"
    ).toBe(0);
  });
});

// SLOW(>=2s): a seeded issue and a spec, two readers' pages each loaded and waited on until its
test("a collaborator's caret label near a line's end hangs back inside the row's editor box", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 900, width: 1280 });
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A statement two readers edit at once",
        "",
        "## Requirements",
        "",
        ":::requirement{#r-plain}",
        "Tworeaderseditthisstatementwhoselinerunstotheendofthebox".repeat(6),
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose statement two readers edit",
    });
    const statement = blockNodeId(await primarySlug(spec.key), "r-plain");
    await enterNode(page, spec.key, statement, "the statement on alice's page", { enter: true });
    const bob = await asUser(browser, "bob");
    try {
      await withIssuePage(bob, "bob");
      const bobPage = await bob.newPage();
      await bobPage.setViewportSize({ height: 900, width: 1280 });
      await enterNode(bobPage, spec.key, statement, "the statement on bob's page", { enter: true });
      await bobPage.keyboard.press("End");
      await bobPage.keyboard.press("ArrowLeft");
      const label = nodeRow(page, statement)
        .first()
        .locator("[data-editor-box]")
        .locator(cursorLabel(page, "bob"));
      await expect(label, "alice's row draws no caret of bob's").toBeVisible();
      await nextFrames(page);
      const drawn = await label.evaluate((element) => {
        const box = element.closest("[data-editor-box]");
        if (box === null) throw new Error("bob's caret label stands in no editor box");
        const edges = ({ bottom, left, right, top }: DOMRect) => ({ bottom, left, right, top });
        return {
          box: {
            ...edges(box.getBoundingClientRect()),
            clientWidth: box.clientWidth,
            scrollWidth: box.scrollWidth,
          },
          label: {
            ...edges(element.getBoundingClientRect()),
            clientWidth: element.clientWidth,
            scrollWidth: element.scrollWidth,
            text: element.textContent,
          },
        };
      });
      expect(
        drawn.box.scrollWidth,
        "alice's editor box scrolls sideways while bob's caret stands near a line's end"
      ).toBeLessThanOrEqual(drawn.box.clientWidth);
      expect(
        {
          bottom: drawn.label.bottom <= drawn.box.bottom,
          left: drawn.label.left >= drawn.box.left,
          right: drawn.label.right <= drawn.box.right,
          top: drawn.label.top >= drawn.box.top,
        },
        `bob's label (${JSON.stringify(drawn.label)}) passes an edge of alice's editor box (${JSON.stringify(drawn.box)})`
      ).toEqual({ bottom: true, left: true, right: true, top: true });
      expect(drawn.label.text, "bob's label does not read his name").toBe("bob");
      expect(drawn.label.scrollWidth, "bob's label cuts his name short").toBeLessThanOrEqual(
        drawn.label.clientWidth
      );
    } finally {
      await bob.close();
    }
  });
});

async function holdTheCaretRace(page: Page): Promise<() => number> {
  const rewritten = await rewriteScripts(page.context(), (source, url) => {
    if (/\.worker-[^/]+\.js$/.test(new URL(url).pathname)) return { code: source, rewritten: 0 };
    let count = 0;
    const code = source.replace(
      /setTimeout\(\(\)=>\{(?=[^{}]*\.focusNode==)(?=[^{}]*\.focusOffset==)[^{}]*\},20\)/g,
      (call) => {
        count += 1;
        return call.replace("setTimeout(", "globalThis.__holdFocusCheck(");
      }
    );
    return { code, rewritten: count };
  });
  await page.addInitScript(() => {
    let armed = false;
    const held: (() => void)[] = [];
    document.addEventListener(
      "selectionchange",
      (event) => {
        if (document.documentElement.hasAttribute("data-hold-caret-reports")) {
          event.stopImmediatePropagation();
        }
      },
      { capture: true }
    );
    Object.assign(window, {
      __holdFocusCheck: (handler: () => void, timeout: number) => {
        if (!armed) return window.setTimeout(handler, timeout);
        held.push(handler);
        document.documentElement.dataset.heldFocusTimers = String(held.length);
        return 0;
      },
    });
    document.addEventListener("hold-focus-check", () => {
      armed = true;
    });
    document.addEventListener("run-focus-timers", (event) => {
      const count = event instanceof CustomEvent ? Number(event.detail) : 0;
      for (const run of held.splice(0, count)) run();
      document.documentElement.dataset.heldFocusTimers = String(held.length);
    });
  });
  return rewritten;
}

async function heldFocusTimers(page: Page): Promise<number> {
  return Number(await page.evaluate(() => document.documentElement.dataset.heldFocusTimers ?? 0));
}

async function runFocusTimers(page: Page, count: number): Promise<number> {
  await page.evaluate((runs) => {
    document.dispatchEvent(new CustomEvent("run-focus-timers", { detail: runs }));
  }, count);
  return heldFocusTimers(page);
}

function caretAgainstFirstLine(
  page: Page,
  words: string
): Promise<{ caret: number | null; firstLineEnd: number; length: number }> {
  return page.evaluate((start) => {
    const editable = document.activeElement?.closest('[contenteditable="true"]');
    if (editable === null || editable === undefined) throw new Error("no editor holds the focus");
    const walker = document.createTreeWalker(editable, NodeFilter.SHOW_TEXT);
    let text: Node | null = walker.nextNode();
    while (text !== null && !(text.textContent ?? "").startsWith(start)) text = walker.nextNode();
    if (text === null) throw new Error(`the editor draws no text that starts with ${start}`);
    const found = text;
    const length = found.textContent?.length ?? 0;
    const top = (index: number) => {
      const range = document.createRange();
      range.setStart(found, index);
      range.setEnd(found, index + 1);
      return range.getBoundingClientRect().top;
    };
    const first = top(0);
    let firstLineEnd = 1;
    while (firstLineEnd < length && top(firstLineEnd) === first) firstLineEnd += 1;
    const selection = getSelection();
    const caret = selection?.anchorNode === found ? selection.anchorOffset : null;
    return { caret, firstLineEnd, length };
  }, words);
}

test("End pressed before the editor's check of a caret just placed, its move not yet reported, takes the caret to the line's end", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 900, width: 1280 });
    const words = "Tworeaderseditthisstatementwhoselinerunstotheendofthebox";
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A statement the reader edits",
        "",
        "## Requirements",
        "",
        ":::requirement{#r-plain}",
        words.repeat(6),
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose statement the reader edits",
    });
    const statement = blockNodeId(await primarySlug(spec.key), "r-plain");
    const rewrittenFocusChecks = await holdTheCaretRace(page);
    await enterNode(page, spec.key, statement, "the statement", { enter: false });
    await page.evaluate(() => document.dispatchEvent(new Event("hold-focus-check")));
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
      .toBe(true);
    expect(
      rewrittenFocusChecks(),
      "the page did not load exactly one ProseMirror focus check"
    ).toBe(1);
    expect(await heldFocusTimers(page), "the editor did not schedule exactly one focus check").toBe(
      1
    );
    await page.evaluate(() => document.documentElement.setAttribute("data-hold-caret-reports", ""));
    await page.keyboard.press("End");
    expect(await runFocusTimers(page, 1), "the editor's check did not run").toBe(0);
    const read = await caretAgainstFirstLine(page, words);
    await page.evaluate(() => document.documentElement.removeAttribute("data-hold-caret-reports"));
    expect(read.firstLineEnd, "the statement's first line draws all of it").toBeLessThan(
      read.length
    );
    expect(read.caret, "the editor's check took End's caret back from the line's end").toBe(
      read.firstLineEnd
    );
  });
});

async function holdTheBuildsHandBacks(page: Page): Promise<() => number> {
  const rewritten = await rewriteScripts(page.context(), (source) => {
    const definition =
      /function\s+([$\w]+)\(\)\{const\{promise:([$\w]+),resolve:([$\w]+)\}=Promise\.withResolvers\(\);return setTimeout\(\3,0\),\2\}/.exec(
        source
      );
    const symbol = definition?.[1];
    if (symbol === undefined) return { code: source, rewritten: 0 };
    const name = symbol.replace(/[$]/g, "\\$&");
    const call = `await ${name}\\(\\)`;
    let count = 0;
    let code = source.replace(
      new RegExp(`${call},([\\w$]+)\\.composing&&!\\1\\.isDestroyed`, "g"),
      (site) => {
        count += 1;
        return site.replace(
          new RegExp(call),
          `await globalThis.__holdBuildHandBack("adopt",()=>${symbol}())`
        );
      }
    );
    code = code.replace(
      new RegExp(
        `${call},!([\\w$]+)\\)\\|\\|([\\w$]+)\\.awareness&&\\([^;{}]*?\\.setLocalStateField\\("user",[^;{}]*?${call}`,
        "g"
      ),
      (site) => {
        let position = 0;
        return site.replace(new RegExp(call, "g"), () => {
          count += 1;
          const phase = position++ === 0 ? "before-cursors" : "after-cursors";
          return `await globalThis.__holdBuildHandBack("${phase}",()=>${symbol}())`;
        });
      }
    );
    return { code, rewritten: count };
  });
  await page.addInitScript(() => {
    const held: { phase: string; run: () => void }[] = [];
    let holding = true;
    const report = () => {
      document.documentElement.dataset.heldHandBacks = String(held.length);
      document.documentElement.dataset.heldHandBackPhases = JSON.stringify(
        held.map((handBack) => handBack.phase)
      );
    };
    Object.assign(window, {
      __holdBuildHandBack: (phase: string, task: () => Promise<void>) => {
        if (!holding) return task();
        const { promise, resolve, reject } = Promise.withResolvers<void>();
        held.push({ phase, run: () => void task().then(resolve, reject) });
        report();
        return promise;
      },
    });
    const run = (count: number) => {
      for (const handBack of held.splice(0, count)) handBack.run();
      report();
    };
    document.addEventListener("run-hand-backs", (event) => {
      run(event instanceof CustomEvent ? Number(event.detail) : 0);
    });
    document.addEventListener("let-hand-backs-go", () => {
      holding = false;
      run(held.length);
    });
  });
  return rewritten;
}

async function heldHandBacks(page: Page): Promise<number> {
  return Number(await page.evaluate(() => document.documentElement.dataset.heldHandBacks ?? 0));
}

async function heldHandBackPhases(page: Page): Promise<string> {
  return page.evaluate(() => document.documentElement.dataset.heldHandBackPhases ?? "[]");
}

async function runHandBacks(page: Page, count: number): Promise<void> {
  await page.evaluate((runs) => {
    document.dispatchEvent(new CustomEvent("run-hand-backs", { detail: runs }));
  }, count);
}

// SLOW(>=2s): a seeded issue and a spec, two readers' pages each loaded and waited on until its
test("End pressed on a caret that a collaborator's caret shares as the editor installs collaborators' carets takes the caret to the line's end", async ({
  browser,
}) => {
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 900, width: 1280 });
    const words = "Tworeaderseditthisstatementwhoselinerunstotheendofthebox";
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A statement two readers edit at once",
        "",
        "## Requirements",
        "",
        ":::requirement{#r-plain}",
        words.repeat(6),
        ":::",
        "",
      ].join("\n"),
      title: "An issue whose statement two readers edit",
    });
    const statement = blockNodeId(await primarySlug(spec.key), "r-plain");
    await enterNode(page, spec.key, statement, "the statement on alice's page", { enter: true });
    const bob = await asUser(browser, "bob");
    try {
      await withIssuePage(bob, "bob");
      const bobPage = await bob.newPage();
      await bobPage.setViewportSize({ height: 900, width: 1280 });
      const rewrittenBuildHandBacks = await holdTheBuildsHandBacks(bobPage);
      await enterNode(bobPage, spec.key, statement, "the statement on bob's page", { enter: true });
      expect(
        rewrittenBuildHandBacks(),
        "bob's page did not load the three editor build hand-back sites"
      ).toBe(3);
      expect(
        await heldHandBacks(bobPage),
        "bob's editor holds no hand-back before its binding adopts the document"
      ).toBe(1);
      expect(await heldHandBackPhases(bobPage)).toBe('["adopt"]');
      await runHandBacks(bobPage, 1);
      await expect
        .poll(() => heldHandBacks(bobPage), {
          message: "bob's editor did not hand back before it installs collaborators' carets",
        })
        .toBe(1);
      expect(await heldHandBackPhases(bobPage)).toBe('["before-cursors"]');
      await runHandBacks(bobPage, 1);
      await expect
        .poll(() => heldHandBacks(bobPage), {
          message: "bob's editor did not hand back after it installed collaborators' carets",
        })
        .toBe(1);
      expect(await heldHandBackPhases(bobPage)).toBe('["after-cursors"]');
      await bobPage.keyboard.press("End");
      await bobPage.evaluate(() => {
        document.dispatchEvent(new CustomEvent("let-hand-backs-go"));
      });
      const read = await caretAgainstFirstLine(bobPage, words);
      expect(read.firstLineEnd, "the statement's first line draws all of it").toBeLessThan(
        read.length
      );
      expect(read.caret, "End stopped past alice's caret, before the line's end").toBe(
        read.firstLineEnd
      );
    } finally {
      await bob.close();
    }
  });
});

// SLOW(>=2s): a whole seeded issue and forty comments, a load waited on until the focus lands,
test("zooming back out of a top-level row keeps that row on screen", async ({ browser }) => {
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    for (let older = 1; older <= 40; older += 1) {
      await createComment(seeded.key, { body: `Older words, number ${older}.` });
    }
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await page.keyboard.press("End");
    await expectFocusedRowOnScreen(page, "End", "left the last row off screen");
    const last = await focusedRow(page);
    await page.keyboard.press(".");
    await expect
      .poll(async () => (await visibleIds(page))[0], {
        message: "the zoom key did not make the last row the tree's root",
      })
      .toBe(last);
    await page.keyboard.press(",");
    expect(await focusedRow(page), "the key back out moved the focus off the row").toBe(last);
    await expectFocusedRowOnScreen(
      page,
      "the key back out of a top-level row",
      "left that row off screen at 1440x900"
    );
  });
});

// SLOW(>=2s): the project, sixty documents of another project written and renamed and a
test("the caret Enter puts in a statement stays on screen while the editor draws the names its document cites", async ({
  browser,
}) => {
  await phase(browser, seedLayoutProject, async (page) => {
    const cited = await seedSixtyCitedDocuments();
    const spec = await createIssue(
      {
        force: true,
        project: PROJECT,
        spec: [
          "# Long statements under words that cite another project",
          "",
          "## Problem",
          "",
          ...Array.from({ length: 6 }, (_, paragraph) => [
            `Paragraph ${paragraph + 1} cites ${cited.slice(paragraph * 10, paragraph * 10 + 10).join(", ")}.`,
            "",
          ]).flat(),
          "## Requirements",
          "",
          ...Array.from({ length: 12 }, (_, index) => [
            `:::requirement{#r-cited-${index + 1}}`,
            `Statement ${index + 1} says ${Array.from({ length: 500 }, (_, word) => `word${word}`).join(" ")}.`,
            ":::",
            "",
          ]).flat(),
        ].join("\n"),
        title: "An issue whose statements stand under words citing another project",
      },
      asPlanner
    );
    const last = blockNodeId(await primarySlug(spec.key), "r-cited-12");
    await gotoIssue(page, `/issues/${spec.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await page.keyboard.press("End");
    await expect
      .poll(() => focusedRow(page), { message: "End did not reach the last statement" })
      .toBe(last);
    const reads = watchApiRequests(page);
    await page.keyboard.press("Enter");
    await expectQueriesSettled(page, reads, () =>
      expect
        .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
        .toBe(true)
    );
    await nextFrames(page);
    expect(
      await page.evaluate(
        ({ band, foot }) => {
          const selection = window.getSelection();
          if (selection === null || selection.rangeCount === 0) return false;
          const style = getComputedStyle(document.documentElement);
          const top = Number.parseFloat(style.getPropertyValue(band)) || 0;
          const bottom =
            window.innerHeight - (Number.parseFloat(style.getPropertyValue(foot)) || 0);
          const anchor = selection.anchorNode;
          const line = anchor instanceof Element ? anchor : anchor?.parentElement;
          const box = selection.getRangeAt(0).getClientRects()[0] ?? line?.getBoundingClientRect();
          return box !== undefined && box.top >= top - 1 && box.bottom <= bottom;
        },
        { band: IDENTITY_HEIGHT_PROPERTY, foot: FOOT_HEIGHT_PROPERTY }
      ),
      "the caret went off screen while the editor drew the names its document cites at 1440x900"
    ).toBe(true);
  });
});

// SLOW(>=2s): the project, sixty documents of another project written and renamed and a
test("the words the caret Enter puts in a statement stand still while the editor draws the names above them", async ({
  browser,
}) => {
  await phase(browser, seedLayoutProject, async (page) => {
    const cited = await seedSixtyCitedDocuments();
    const spec = await createIssue(
      {
        force: true,
        project: PROJECT,
        spec: [
          "# Long statements under words that cite another project",
          "",
          "## Problem",
          "",
          ...Array.from({ length: 6 }, (_, paragraph) => [
            `Paragraph ${paragraph + 1} cites ${cited.slice(paragraph * 10, paragraph * 10 + 10).join(", ")}.`,
            "",
          ]).flat(),
          "## Requirements",
          "",
          ...Array.from({ length: 12 }, (_, index) => [
            `:::requirement{#r-cited-${index + 1}}`,
            `Statement ${index + 1} says ${Array.from({ length: 500 }, (_, word) => `word${word}`).join(" ")}.`,
            ":::",
            "",
          ]).flat(),
        ].join("\n"),
        title: "An issue whose statements stand under words citing another project",
      },
      asPlanner
    );
    const statement = "r-cited-12";
    const last = blockNodeId(await primarySlug(spec.key), statement);
    await enterNode(page, spec.key, last, "the last statement", { enter: false });
    type CaretReading = { readonly at: number; readonly scroll: number; readonly top: number };
    const sampler = await page.evaluateHandle(
      ({ block, span }) => {
        const done = Promise.withResolvers<{
          readonly first: CaretReading;
          readonly lineHeight: number;
          readonly readings: readonly CaretReading[];
        }>();
        const readings: CaretReading[] = [];
        let start: number | undefined;
        let lineHeight = 0;
        const frame = (now: number) => {
          const selection = window.getSelection();
          const anchor = selection?.anchorNode ?? null;
          if (start === undefined) {
            const editable =
              document.activeElement?.closest('[data-node-row] [contenteditable="true"]') ?? null;
            const drawn = editable?.querySelector(`[data-block-id="${block}"]`) ?? null;
            if (editable === null || anchor === null || drawn?.contains(anchor) !== true) {
              requestAnimationFrame(frame);
              return;
            }
            start = now;
            const style = getComputedStyle(editable);
            const height = Number.parseFloat(style.lineHeight);
            lineHeight = Number.isFinite(height) ? height : 1.2 * Number.parseFloat(style.fontSize);
          }
          const line = anchor instanceof Element ? anchor : anchor?.parentElement;
          const box =
            (selection !== null && selection.rangeCount > 0
              ? selection.getRangeAt(0).getClientRects()[0]
              : undefined) ?? line?.getBoundingClientRect();
          const reading = {
            at: Math.round(now - start),
            scroll: window.scrollY,
            top: box?.top ?? Number.NaN,
          };
          readings.push(reading);
          if (now - start < span) {
            requestAnimationFrame(frame);
            return;
          }
          done.resolve({ first: readings[0] ?? reading, lineHeight, readings });
        };
        requestAnimationFrame(frame);
        return { done: done.promise };
      },
      { block: statement, span: 2_000 }
    );
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInRowBlock(page, statement), {
        message: "Enter did not put the caret in the statement",
      })
      .toBe(true);
    const { first, lineHeight, readings } = await sampler.evaluate((armed) => armed.done);
    const path = readings
      .filter(
        (reading, index) =>
          Math.round(reading.top) !== Math.round(readings[index - 1]?.top ?? Number.NaN)
      )
      .map((reading) => `${Math.round(reading.top)} px at ${reading.at} ms`);
    expect(
      Math.max(...readings.map((reading) => Math.abs(reading.top - first.top))),
      `the caret stood ${path.join(", ")} down the window after it was in the statement, more than one line of the editor (${lineHeight} px) from where it went in, while the editor drew the names above it at 1440x900`
    ).toBeLessThanOrEqual(lineHeight);
    const scrolled = Math.max(
      ...readings.map((reading) => Math.abs(reading.scroll - first.scroll))
    );
    expect(
      scrolled,
      `the window scrolled by ${scrolled} px while the editor drew the names above the caret at 1440x900`
    ).toBe(0);
  });
});

// SLOW(>=2s): two seeds and twenty-three cold loads - each view's address at two sizes, each waited
test("the children are one group of rows of the outline @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const running = seeded.children.keys[0] ?? "";
    await patchIssue(running, { status: "in_progress" });
    await claimIssue(running, asPlanner);
    const blocked = seeded.children.blocked;
    const [firstChild = "", secondChild = ""] = seeded.children.keys;
    const toChildren = async (from: string, at: string) => {
      await page.keyboard.press("t");
      await page.keyboard.press("h");
      await expect
        .poll(() => focusedNodeId(page), {
          message: `t h ${from} does not focus the group's first row at ${at}`,
        })
        .toBe(firstChild);
    };
    const toSecondChild = async (at: string) => {
      await page.keyboard.press("j");
      await expect
        .poll(() => focusedNodeId(page), {
          message: `j does not move to the next child's row at ${at}`,
        })
        .toBe(secondChild);
    };

    for (const size of [DESKTOP, PHONE]) {
      const at = `${size.width} px`;
      for (const preset of PRESET_ORDER) {
        const traffic = await watchLoad(page);
        await expectNothingLater(page, traffic, async () => {
          await openAt(page, size, presetPath(seeded.key, preset), true);
          await expectViewDrawn(page, preset);
        });
        expect(
          await childrenSection(page).count(),
          `the ${PRESET_NAMES[preset]} view draws a children's section above the outline at ${at}`
        ).toBe(0);
        if (preset !== "conversation") continue;
        await expectIssuePageDrawn(page);

        await expect(
          childRows(page),
          `the outline draws other than one row a child at ${at}`
        ).toHaveCount(seeded.children.keys.length);
        const rows = await drawnRows(page);
        const places = seeded.children.keys.map((key) => idsOf(rows).indexOf(key));
        expect(
          places.map((place, index) => place - (places[0] ?? 0) - index),
          `the children are not one group of rows at ${at}`
        ).toEqual(places.map(() => 0));
        for (const key of seeded.children.keys) {
          expect(
            ancestorsIn(rows, key),
            `the child ${key} sits under another row at ${at}`
          ).toEqual([]);
        }

        if (size === DESKTOP) {
          for (const key of seeded.children.keys) {
            const child = await getIssue(key);
            const row = childRow(page, key).first();
            await expect(rowWords(row), `the row for ${key} does not draw its title`).toContainText(
              child.title
            );
            expect(
              await row.locator("[data-child-facts]").getAttribute("data-child-status"),
              `the row for ${key} does not name its status`
            ).toBe(child.status);
            const tag = row.locator("[data-child-key]");
            await expect(tag, `the row for ${key} does not carry its key as the tag`).toHaveText(
              key
            );
            expect(await tag.getAttribute("href"), `the tag of ${key} opens another page`).toBe(
              `/issues/${key}`
            );
            expect(
              await row
                .locator("a")
                .evaluateAll((links) => links.map((link) => getComputedStyle(link).color)),
              `a link of the row for ${key} is drawn in the old application's blue`
            ).not.toContain("rgb(0, 105, 168)");
          }
          expect(
            (await childRow(page, blocked).first().innerText()).replace(/\s+/g, " "),
            "the blocked child's row does not name the issue that blocks it"
          ).toContain(`Blocked by ${running}`);
          expect(
            (await childRow(page, running).first().innerText()).replace(/\s+/g, " "),
            "the running child's row does not say who holds it"
          ).toMatch(/Claimed by \S/);
        }

        await expectOpeningLanded(page);
        await toChildren("from the issue's address", at);
        await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/children$`));
        await expect
          .poll(() => onScreen(childRow(page, firstChild).first()), {
            message: `t h leaves the first child off screen at ${at}`,
          })
          .toBe(true);
        await toSecondChild(at);
        await toChildren("a second time, after j", at);
        await toSecondChild(at);
        await page.keyboard.press(".");
        await expect(
          childRow(page, firstChild),
          `. on the second child still draws the first at ${at}`
        ).toHaveCount(0);
        await toChildren("from a zoom into the second child", at);
      }
    }

    for (const size of [PHONE, DESKTOP]) {
      const at = `${size.width} px`;
      await openAt(page, size, `/issues/${seeded.key}/children`, true);
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `/children does not focus the group's first row at ${at}`,
        })
        .toBe(firstChild);
      await expect
        .poll(() => onScreen(childRow(page, firstChild).first()), {
          message: `/children leaves it off screen at ${at}`,
        })
        .toBe(true);
      await toSecondChild(at);
    }
  });

  await phase(browser, seedNoChildren, async (page, seeded) => {
    for (const preset of PRESET_ORDER) {
      await gotoIssue(page, presetPath(seeded.key, preset));
      if (preset === "conversation") await expectIssuePageDrawn(page);
      expect(
        await childrenSection(page).count(),
        `an issue with no children draws a children section with the ${PRESET_NAMES[preset]} view`
      ).toBe(0);
      expect(
        await childRows(page).count(),
        `an issue with no children draws a child's row with the ${PRESET_NAMES[preset]} view`
      ).toBe(0);
      if (preset !== "conversation") continue;

      await expect(outlineRows(page).first(), "the issue draws no row").toBeVisible();
      await expectOpeningLanded(page);
      await focusThePage(page);
      await filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }).click();
      const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(keys).toBeVisible();
      expect(
        await keysListLines(page, "t h"),
        "the Keys list does not draw t h as disabled on an issue with no children"
      ).toEqual(["false"]);
      await page.keyboard.press("Escape");
      await expect(keys).toBeHidden();
      await expect(tabStopRow(page)).toBeFocused();
      const before = await focusedNodeId(page);
      await page.keyboard.press("t");
      await page.keyboard.press("h");
      await nextFrames(page);
      expect(await focusedNodeId(page), "t h moved the focus on an issue with no children").toBe(
        before
      );
      expect(
        await pageStatus(page).count(),
        "t h reported something on an issue with no children"
      ).toBe(0);
    }
  });
});

// SLOW(>=2s): the whole issue seeded and loaded, then four views turned on and off, the outline
test("a view replaces the outline, and the outline comes back", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);

    for (const view of PRESET_ORDER.filter((one) => one !== "conversation")) {
      await presetToggle(page, view).click();
      await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, view)}$`));
      await expect(
        outlineRows(page),
        `the ${PRESET_NAMES[view]} view draws the outline`
      ).toHaveCount(0);
      await presetToggle(page, "conversation").click();
      await expect
        .poll(() => outlineRows(page).count(), {
          message: `${PRESET_NAMES.conversation} does not draw the outline again after ${PRESET_NAMES[view]}`,
        })
        .toBeGreaterThan(0);
    }

    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, "spec")}$`));
    await expect(outlineRows(page), "t s left the outline drawn under the Spec view").toHaveCount(
      0
    );
    await page.keyboard.press("t");
    await page.keyboard.press("c");
    await expect
      .poll(() => outlineRows(page).count(), { message: "t c did not draw the outline again" })
      .toBeGreaterThan(0);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "t s then t c did not leave the focus on a row of the outline",
      })
      .not.toBeNull();

    await focusThePage(page);
    await filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }).click();
    const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keys).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(keys).toBeHidden();
    await expect(
      tabStopRow(page),
      "Keys did not leave the focus on the outline's tab-stop row"
    ).toBeFocused();
  });
});

// SLOW(>=2s): a seeded thread and a reply, the Inbox polled, a load settled and left folded for
test("a thread read on the outline is read in the Inbox", async ({ browser }) => {
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    const answer = await createComment(
      seeded.key,
      { body: "An agent's answer alice has not read.", reply_to: seeded.head },
      asPlanner
    );
    const unread = async () =>
      ((await listMyReplies({ issue: seeded.key }, { login: "alice" })).rows ?? []).some(
        (row) => row.thread_id === seeded.head
      );
    await expect.poll(unread, { message: "the agent's reply left the thread read" }).toBe(true);
    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, async () => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
    });
    await expectOpeningLanded(page);
    await expect(nodeRow(page, seeded.head), "the thread's head draws no row").toHaveCount(1);
    await spendPageClock(
      page,
      2 * DWELL_MS,
      () => settling.quietFor(0),
      true,
      "a request the page sent in the span never ended"
    );
    expect(await unread(), "the thread was marked read before the reader opened it").toBe(true);
    expect(
      rowOf(await drawnRows(page), seeded.head)?.expanded,
      "the thread is not folded as the page opens"
    ).toBe("false");

    await unfoldEveryBranch(page);
    const newest = nodeRow(page, answer.id).first();
    await newest.scrollIntoViewIfNeeded();
    await expect(newest, "the agent's reply draws no row once the thread is open").toBeVisible();
    await expect.poll(unread, { message: "reading the thread did not mark it read" }).toBe(false);
  });
});

// SLOW(>=2s): a seeded issue loaded cold at three widths, each waited on until its words draw and
test("a statement whose words hold an unbroken run keeps the outline inside its viewport @phone", async ({
  browser,
}) => {
  await phase(browser, seedUnbrokenWords, async (page, seeded) => {
    for (const width of [320, 390, 1440]) {
      await openAt(
        page,
        { height: width < 1024 ? PHONE.height : DESKTOP.height, width },
        `/issues/${seeded.key}/conversation`,
        true
      );
      await expectIssuePageDrawn(page);
      await expect(
        page.getByText(UNBROKEN_PATH, { exact: false }).first(),
        `the outline draws none of the statement's words at ${width} px`
      ).toBeVisible();
      await assertPageFits(page);
    }
  });
});

// SLOW(>=2s): a seeded issue and its child, loaded cold at three widths, each waited on until the
test("a child whose title holds an unbroken run keeps the page inside its viewport @phone", async ({
  browser,
}) => {
  await phase(browser, seedUnbrokenChildTitle, async (page, seeded) => {
    for (const width of [320, 390, 1440]) {
      await openAt(
        page,
        { height: width < 1024 ? PHONE.height : DESKTOP.height, width },
        `/issues/${seeded.key}/conversation`,
        true
      );
      await expectIssuePageDrawn(page);
      await expect(
        childRow(page, seeded.childKey).first(),
        `the outline draws no row for ${seeded.childKey} at ${width} px`
      ).toBeVisible();
      await expect(
        page.getByText(UNBROKEN_PATH, { exact: false }).first(),
        `the child's row draws none of its title's words at ${width} px`
      ).toBeVisible();
      await assertPageFits(page);
    }
  });
});

function axeSelector(target: readonly unknown[]): string {
  return target.map((part) => (Array.isArray(part) ? part.join(" ") : String(part))).join(" ");
}

async function crumbTargets(
  page: Page
): Promise<{ readonly faults: readonly string[]; readonly passed: number }> {
  const { incomplete, passes, violations } = await new AxeBuilder({ page })
    .withRules(["target-size"])
    .include("[data-crumb]")
    .analyze();
  const faults = await Promise.all(
    [...violations, ...incomplete]
      .flatMap((result) => result.nodes)
      .map(async (node) => {
        const selector = axeSelector(node.target);
        const box = await page.locator(selector).evaluate((crumb) => {
          const drawn = crumb.getBoundingClientRect();
          return `${Math.round(drawn.width)} by ${Math.round(drawn.height)} px at ${Math.round(drawn.left)}, ${Math.round(drawn.top)}`;
        });
        return `${selector}, ${box}: ${(node.failureSummary ?? "").replace(/\s+/gu, " ")}`;
      })
  );
  return { faults, passed: passes.flatMap((result) => result.nodes).length };
}

async function expectCrumbTargets(page: Page, where: string): Promise<void> {
  let read: Awaited<ReturnType<typeof crumbTargets>> | undefined;
  await expect
    .poll(
      async () => {
        read = await crumbTargets(page);
        return read.faults;
      },
      { message: `at ${where} axe's target-size rule (WCAG 2.2's 2.5.8) fails a crumb` }
    )
    .toEqual([]);
  expect(
    read?.passed,
    `at ${where} axe's target-size rule passed fewer crumbs than the line draws`
  ).toBe(await page.locator("[data-crumb]").count());
}

// SLOW(>=2s): the whole issue seeded and loaded at a phone's size on a reply's address, waited on
test("a crumb draws its node's first line, cut at a word @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const comments = await listComments(seeded.key);
    const reply = comments.find((one) => one.id === seeded.comments.replies[0]);
    const thread = comments.find((one) => one.id === reply?.reply_to);
    expect(thread, "the server holds no thread the seeded reply answers").toBeDefined();
    const crumbs = tree(page).locator("xpath=..").locator("[data-crumb]");
    const zoomIntoReply = async (
      size: { readonly height: number; readonly width: number },
      at: string
    ): Promise<void> => {
      await openAt(
        page,
        size,
        `/issues/${seeded.key}/comments/${seeded.comments.replies[0] ?? ""}`,
        true
      );
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the reply's address does not focus its row${at}`,
        })
        .toBe(seeded.comments.replies[0] ?? "");
      await page.keyboard.press(".");
      await expect
        .poll(() => crumbs.count(), { message: `no crumb is drawn${at}` })
        .toBeGreaterThan(1);
    };
    await zoomIntoReply({ height: PHONE.height, width: PHONE.width }, "");
    const texts = (await crumbs.allInnerTexts()).map((crumb) => crumb.trim());
    expect(texts[0], "the issue's crumb repeats its title").toBe(seeded.key);
    expect(texts[1], "the thread's crumb is not its stored first line").toBe(
      firstLineOf(thread?.body ?? "").line
    );
    for (const crumb of texts.slice(1)) {
      expect(crumb, `the crumb "${crumb}" ends a sentence and then an ellipsis`).not.toMatch(
        /[.!?]…$/
      );
      expect(crumb.length, `the crumb "${crumb}" is longer than a first line`).toBeLessThanOrEqual(
        101
      );
    }
    expect(
      await crumbs.evaluateAll(
        (all) =>
          all.filter(
            (crumb) =>
              getComputedStyle(crumb).textOverflow === "ellipsis" ||
              crumb.scrollWidth > crumb.clientWidth + 1
          ).length
      ),
      "a crumb is cut by its box, which cuts inside a word"
    ).toBe(0);
    const drawn = await crumbs.evaluateAll((all) => {
      const [first] = all;
      const line = first?.closest("p");
      const crumbBox = first?.getBoundingClientRect();
      return {
        heights: all.map((crumb) => crumb.getBoundingClientRect().height),
        line: line?.getBoundingClientRect().height ?? Number.NaN,
        oneLine: [...(line?.children ?? [])].every((element) => {
          const box = element.getBoundingClientRect();
          return (
            crumbBox !== undefined &&
            box.top >= crumbBox.top - 1 &&
            box.bottom <= crumbBox.bottom + 1
          );
        }),
      };
    });
    for (const [index, height] of drawn.heights.entries()) {
      expect(
        height,
        `crumb ${index + 1} is shorter than a finger's ${PRESS_SQUARE} px target`
      ).toBeGreaterThanOrEqual(PRESS_SQUARE);
    }
    expect(
      drawn.oneLine,
      'the crumbs and their "/" wrap at 390 px, where they fit on one line'
    ).toBe(true);
    expect(
      drawn.line,
      "the crumb line is taller than the press square of one line of crumbs"
    ).toBeLessThanOrEqual(PRESS_SQUARE + 1);
    await assertPageFits(page);

    await page.setViewportSize({ height: 664, width: 390 });
    await expectCrumbTargets(page, "390 by 664 px");
    await zoomIntoReply(DESKTOP, " at 1440 px");
    await expectCrumbTargets(page, "1440 by 900 px");

    const replyId = seeded.comments.replies[0] ?? "";
    await page.keyboard.press(",");
    await expect(crumbs, "`,` did not zoom out at 1440 px").toHaveCount(0);
    await focusRow(page, replyId);
    await page.keyboard.press("ArrowLeft");
    await expect
      .poll(() => focusedNodeId(page), { message: "Left on the reply did not step to its thread" })
      .toBe(thread?.id ?? "");
    await page.keyboard.press("ArrowLeft");
    await expect(
      nodeRow(page, thread?.id ?? "").first(),
      "Left on the thread the address goes through drew it still open"
    ).toHaveAttribute("aria-expanded", "false");
    await expect(nodeRow(page, replyId), "the folded thread still draws the reply").toHaveCount(0);
    await expect(pageStatus(page), "Left on the thread said something").toHaveCount(0);
  });
});

async function expectRowLetGo(page: Page, after: string): Promise<void> {
  await expect(nodeBodies(page), `a row's body is still drawn after ${after}`).toHaveCount(0);
  await expect(
    nodeRows(page).locator("[data-row-acts]"),
    `a row still draws its acts after ${after}`
  ).toHaveCount(0);
  expect(
    await nodeRows(page)
      .locator("[data-node-card]")
      .evaluateAll(
        (cards, look) => cards.filter((card) => card.className.includes(look)).length,
        pageFocusedRow
      ),
    `a row still looks focused after ${after}`
  ).toBe(0);
}

// SLOW(>=2s): the whole issue seeded and loaded, every row and every link rested on past the
test("a body opens on focus and nothing opens on hover", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const settling = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);

    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("Tab");
    const focused = await focusedNodeId(page);
    expect(
      focused,
      "Tab put the focus on no row of the tree, so no body can open on focus"
    ).not.toBeNull();
    await expectIssuePageDrawn(page);
    expect(await nodeBodies(page).count(), "more than the focused node's body is drawn").toBe(1);
    expect(
      (await drawnRows(page)).filter((row) => row.body).map((row) => row.id),
      "the body drawn is not the focused node's"
    ).toEqual([focused]);

    await page.keyboard.press("o");
    expect(await pinnedBodies(page).count(), "o pinned no body open").toBe(1);
    await page.keyboard.press("j");
    expect(
      await nodeBodies(page).count(),
      "the pinned body and the focused node's are not the two bodies drawn"
    ).toBe(2);
    const movedTo = await focusedNodeId(page);
    await pinnedBodies(page)
      .getByRole("button", { exact: true, name: CONTROL_LABELS.let_close })
      .click();
    await expect
      .poll(() => pinnedBodies(page).count(), { message: "Let it close left the body pinned" })
      .toBe(0);
    expect(
      await focusedNodeId(page),
      "a press on Let it close moved the focus off the row the reader moved to"
    ).toBe(movedTo);
    await page.keyboard.press("k");
    await page.keyboard.press("o");
    expect(await pinnedBodies(page).count(), "o pinned no body open again").toBe(1);
    await page.keyboard.press("o");
    expect(await pinnedBodies(page).count(), "o did not close the pinned body").toBe(0);

    await focusRow(page, focused ?? "");
    const actions = issuePage(page)
      .locator("[data-issue-header]")
      .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions });
    await actions.click();
    await expect(
      actions,
      "a press on the header's actions control, with a row's body open, did not open the actions"
    ).toHaveAttribute("aria-expanded", "true");
    await expectRowLetGo(page, "the press on the header's actions control ended");
    await page.keyboard.press("Escape");
    await expect(actions, "Escape did not close the issue's actions").toHaveAttribute(
      "aria-expanded",
      "false"
    );

    await focusRow(page, focused ?? "");
    await page.keyboard.press("End");
    expect(await focusedNodeId(page), "End did not move to the outline's last row").toBe(
      (await visibleIds(page)).at(-1) ?? ""
    );
    const last = tabStopRow(page);
    await expect(rowBody(last), "End opened no body on the outline's last row").toHaveCount(1);
    const below = await standInControlBelow(page);
    await below.control.evaluate((control) => control.scrollIntoView({ block: "center" }));
    await below.control.click();
    expect(
      await below.presses(),
      "a press on a control under the focused row, with the row's body open, did not fire it"
    ).toBe(1);
    await expectRowLetGo(page, "the press on the control under the focused row ended");
    await below.remove();

    await focusRow(page, focused ?? "");
    await page.keyboard.press("Tab");
    expect(await focusedNodeId(page), "Tab left the focus on a row of the outline").toBeNull();
    await expectRowLetGo(page, "Tab left the outline");

    await focusRow(page, focused ?? "");
    await presetToggle(page, "spec").click();
    await expect(
      page,
      "a press on Spec with a row's body open did not open the Spec view"
    ).toHaveURL(new RegExp(`${presetPath(seeded.key, "spec")}$`));
    await expect(outlineRows(page), "the Spec view draws the outline").toHaveCount(0);
    await presetToggle(page, "conversation").click();
    await expect
      .poll(() => outlineRows(page).count(), {
        message: "Conversation does not draw the outline again after Spec",
      })
      .toBeGreaterThan(0);

    await focusThePage(page);
    expect(
      await nodeBodies(page).count(),
      "a body is drawn with the keyboard focus on no control"
    ).toBe(0);
    await expectQueriesSettled(page, settling, () =>
      expect(outlineRows(page).first()).toBeVisible()
    );
    await page.clock.install();
    await page.clock.resume();
    const resting = REF_PREVIEW_OPEN_DELAY_MS + 200;
    const rest = async (): Promise<void> => {
      await page.clock.runFor(resting);
      await page.clock.setSystemTime(Date.now());
      await nextFrames(page);
    };
    const before = await treeText(page);
    const rows = nodeRows(page);
    const count = await rows.count();
    for (let index = 0; index < count; index += 1) {
      await rows.nth(index).hover();
      await rest();
      expect(
        await nodeBodies(page).count(),
        `the pointer resting on row ${index} opened a body with the focus elsewhere`
      ).toBe(0);
    }
    expect(await treeText(page), "the pointer crossing every row changed the tree's text").toBe(
      before
    );
    expect(
      await tooltipTexts(page),
      "the page carries tooltips, which a reader on a phone or on the keyboard never sees"
    ).toEqual([]);

    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const decision = nodeRow(page, blockNodeId(specSlug, seeded.decisions[0] ?? "")).first();
    await decision.focus();
    await page.keyboard.press("o");
    await focusThePage(page);
    await expect
      .poll(() => rowWords(decision).locator("a[href]:visible").count(), {
        message: "the pinned decision's words draw no link",
      })
      .toBeGreaterThan(0);
    const links = issuePage(page).locator(
      "a[href]:visible, [data-dispatch-ref]:visible, [data-dispatch-href]:visible"
    );
    const firstLine = issueHeader(page).locator("[data-scrolled-title]");
    const linkCount = await links.count();
    for (let index = 0; index < linkCount; index += 1) {
      await page.evaluate(() => window.scrollTo(0, 0));
      await expect(
        firstLine,
        "the head's first line still shows the title at the top"
      ).toHaveAttribute("data-scrolled-title", "hidden");
      await links.nth(index).hover();
      await rest();
      expect(
        await page.getByRole("tooltip").count(),
        `the pointer resting on link ${index} of the issue page opened a card`
      ).toBe(0);
    }
    await page.mouse.move(0, 0);
    await decision.focus();
    await page.keyboard.press("o");
    await focusThePage(page);

    const drawn = await drawnRows(page);
    expectRowVocabulary(drawn, await rowTags(page));
    const states = statesDrawn(drawn);
    expect(
      [...new Set(states.values())].length,
      `two states are drawn the same way: ${JSON.stringify([...states])}`
    ).toBe(states.size);
    const types = new Map(
      drawn
        .filter((row) => !UNTYPED_KINDS.includes(row.type ?? ""))
        .map((row) => [row.type ?? "", row.glyphs[0]?.token ?? ""])
    );
    expect(
      [...new Set(types.values())].length,
      `two types draw the same shape: ${JSON.stringify([...types])}`
    ).toBe(types.size);
    await page.emulateMedia({ forcedColors: "active" });
    const forced = await drawnRows(page);
    expectRowVocabulary(forced, await rowTags(page));
    const painted = await shapesPainted(page);
    expect(
      painted.map((row) => row.id),
      "the rows whose shapes were read are not the rows drawn"
    ).toEqual(forced.map((row) => row.id));
    for (const row of painted) {
      for (const shape of row.shapes) {
        expect(
          shape.contrast,
          `the ${shape.token} shape on row ${row.id} is not drawn visibly once the colours are forced`
        ).toBeGreaterThanOrEqual(SHAPE_CONTRAST);
      }
    }

    await page.emulateMedia({ forcedColors: "none" });
    await page.goto("/");
    const owner = page.locator("[data-inbox-row] [data-dispatch-ref]").first();
    await expect(owner, "the Inbox lists no row of the seeded issue's open question").toBeVisible();
    await owner.hover();
    await expect(
      page.getByRole("tooltip"),
      "the Inbox's owner link opened no card for a resting pointer"
    ).toBeVisible();
  });
});

// SLOW(>=2s): the whole issue seeded and loaded in a context of its own, then some twenty keys
test("the tree's keys move, fold, zoom and open the focused node", async ({ browser }) => {
  const { context, page, seeded } = await openTree(browser);
  try {
    const order = await visibleIds(page);
    expect(
      order.length,
      "the keys have no rows to move through: the tree draws none"
    ).toBeGreaterThan(3);
    await expectTreeDrawn(page);

    await page.keyboard.press("Tab");
    expect(await focusedRow(page), "Tab did not put the reader on the first row").toBe(order[0]);
    for (const [index, step] of [
      [1, "j"],
      [2, "ArrowDown"],
      [1, "k"],
      [0, "ArrowUp"],
    ] as const) {
      await page.keyboard.press(step);
      expect(await focusedRow(page), `${step} did not move to row ${index}`).toBe(order[index]);
      await expectFocusedRowClear(page, step);
    }

    await page.keyboard.press("End");
    expect(await focusedRow(page), "End did not reach the last visible row").toBe(
      order[order.length - 1]
    );
    await expectFocusedRowClear(page, "End");
    await page.keyboard.press("Home");
    expect(await focusedRow(page), "Home did not reach the first visible row").toBe(order[0]);

    const folded = (await drawnRows(page)).find(
      (row) => row.expanded === "false" && Number(row.level) < DRAWN_LEVELS
    );
    expect(
      folded,
      "no branch above the drawn levels is folded, so the arrows have nothing to unfold"
    ).toBeDefined();
    const branch = folded?.id ?? "";
    await nodeRow(page, branch).first().focus();
    await page.keyboard.press("ArrowRight");
    expect(
      (await drawnRows(page)).find((row) => row.id === branch)?.expanded,
      "the right arrow did not unfold the focused node"
    ).toBe("true");
    expect(
      await focusedRow(page),
      "the right arrow left the focused node before unfolding it"
    ).toBe(branch);
    const unfolded = (await drawnRows(page)).filter((row) => row.visible);
    const at = unfolded.findIndex((row) => row.id === branch);
    const firstChild = unfolded[at + 1];
    expect(
      firstChild?.level,
      "the unfolded branch draws no row under it, so it has no first child to move into"
    ).toBe(String(Number(unfolded[at]?.level ?? "0") + 1));
    await page.keyboard.press("ArrowRight");
    expect(
      await focusedRow(page),
      "the second right arrow did not move into the branch's first child"
    ).toBe(firstChild?.id);
    await page.keyboard.press("ArrowLeft");
    expect(await focusedRow(page), "the left arrow did not move to the parent").toBe(branch);
    await page.keyboard.press("ArrowLeft");
    expect(
      (await drawnRows(page)).find((row) => row.id === branch)?.expanded,
      "the second left arrow did not fold the focused node"
    ).toBe("false");

    await page.keyboard.press("o");
    expect(await pinnedBodies(page).count(), "o pinned no body open").toBe(1);
    await page.keyboard.press("o");
    expect(await pinnedBodies(page).count(), "o did not close the pinned body").toBe(0);

    const whole = await visibleIds(page);
    await page.keyboard.press(".");
    const zoomed = await visibleIds(page);
    expect(
      zoomed.length,
      "the zoom key drew the same rows, so it zoomed into nothing"
    ).toBeLessThan(whole.length);
    expect(zoomed[0], "the zoom key did not make the focused node the tree's root").toBe(branch);
    await page.keyboard.press(",");
    expect(await visibleIds(page), "the key back out did not restore the level above").toEqual(
      whole
    );

    await page.keyboard.press("q");
    const question = await focusedRow(page);
    expect(
      (await drawnRows(page)).find((row) => row.id === question)?.type,
      "the next-question key reached a row that is no open question"
    ).toBe("ask");

    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    await nodeRow(page, blockNodeId(specSlug, requirementBlockId(1)))
      .first()
      .focus();
    await page.keyboard.press("w");
    expect(await focusedRow(page), "w did not move into the decision behind the node").toBe(
      blockNodeId(specSlug, seeded.decisions[0] ?? "")
    );

    await focusThePage(page);
    const atFirst = await drawnRows(page);
    const firstLines = atFirst.filter((row) => row.visible).map((row) => row.id ?? "<no id>");
    const openAtFirst = new Set(
      atFirst.filter((row) => row.expanded === "true").map((row) => row.id)
    );
    await page.keyboard.press("z");
    expect(
      await nodeBodies(page).count(),
      "the second state of the cycle draws no bodies"
    ).toBeGreaterThan(1);
    await page.keyboard.press("z");
    const everything = await drawnRows(page);
    expect(
      everything.filter((row) => row.visible).length,
      "the third state of the cycle draws no more rows than the first"
    ).toBeGreaterThan(firstLines.length);
    const atBranch = everything.findIndex(
      (row) => row.visible && row.expanded === "true" && !openAtFirst.has(row.id)
    );
    const foldedBranch = everything[atBranch];
    expect(
      foldedBranch,
      "the third state of the cycle draws no branch the first draws folded"
    ).toBeTruthy();
    const outside = [
      ...everything.slice(0, atBranch),
      ...everything.slice(atBranch + 1 + heldIn(everything, foldedBranch?.id ?? "")),
    ];
    const stillOpen = outside
      .filter((row) => row.visible && row.expanded === "true")
      .map((row) => row.id);
    await focusRow(page, foldedBranch?.id ?? "");
    await page.keyboard.press("ArrowLeft");
    await expect(
      nodeRow(page, foldedBranch?.id ?? "").first(),
      "Left on an open row in the cycle's third state drew the branch still open"
    ).toHaveAttribute("aria-expanded", "false");
    expect(await focusedRow(page), "Left moved off the row it folded").toBe(foldedBranch?.id ?? "");
    const afterFold = await drawnRows(page);
    expect(
      afterFold.filter((row) => row.visible).length,
      "the fold drew no fewer rows"
    ).toBeLessThan(everything.filter((row) => row.visible).length);
    expect(
      afterFold.filter((row) => row.visible && row.expanded === "true").map((row) => row.id),
      "the fold closed another branch of the third state"
    ).toEqual(stillOpen);
    await page.keyboard.press("z");
    expect(await visibleIds(page), "the cycle did not come back to the first lines").toEqual(
      firstLines
    );

    const second = blockNodeId(specSlug, requirementBlockId(2));
    await nodeRow(page, second).first().focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the focused node" })
      .toBe(true);
    await page.keyboard.press("Escape");
    expect(await caretInNode(page), "Escape did not leave the caret").toBe(false);
    expect(await focusedRow(page), "Escape left the row as well as the caret").toBe(second);
    await page.keyboard.press("Escape");
    expect(await focusedRow(page), "the second Escape did not leave the tree").toBeNull();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the whole issue seeded and loaded in a context of its own, then some sixty keys
test("Tab enters and leaves the tree at one stop and every move keeps the row on screen", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { context, page, seeded } = await openTree(browser);
  const traffic = watchApiRequests(page);
  try {
    const order = await visibleIds(page);

    await page.keyboard.press("Tab");
    expect(await focusInside(tree(page)), "Tab did not enter the tree").toBe(true);
    await expectTreeDrawn(page);
    await page.keyboard.press("j");
    const inside = await focusedRow(page);
    expect(inside, "j moved to no row inside the tree").toBe(order[1]);
    await page.keyboard.press("Tab");
    expect(
      await focusInside(tree(page)),
      "Tab stepped to another row of the tree instead of leaving it"
    ).toBe(false);
    await page.keyboard.press("Shift+Tab");
    expect(await focusInside(tree(page)), "Shift+Tab did not come back into the tree").toBe(true);
    expect(await focusedRow(page), "Shift+Tab came back to another row than the one left").toBe(
      inside
    );

    for (let step = 0; step < Math.min(order.length - 1, 12); step += 1) {
      await page.keyboard.press("j");
      await expectFocusedRowClear(page, `move ${step + 1} with j`);
    }
    await pressToOutlineEnd(page, "End");
    await expectFocusedRowClear(page, "End");
    for (const press of [1, 2, 3]) {
      await page.keyboard.press("z");
      await expectFocusedRowOnScreen(
        page,
        `press ${press} of z on the last row`,
        "left the focused row off the screen"
      );
    }
    await pressToOutlineEnd(page, "Home");
    await expectFocusedRowClear(page, "Home");
    const first = (await focusedNodeId(page)) ?? "";
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect
      .poll(() => onScreen(nodeRow(page, first).first()), {
        message: "the scroll to the page's foot left the first row on screen",
      })
      .toBe(false);
    await pressToOutlineEnd(page, "Home");
    await expectFocusedRowClear(page, "Home on the row that holds the focus, scrolled off");

    const takeFootAway = await standInFootBox(page, 200);
    for (let step = 0; step < Math.min(order.length - 1, 12); step += 1) {
      await page.keyboard.press("j");
      await expectFocusedRowOnScreen(
        page,
        `move ${step + 1} with j`,
        "left the focused row under the box at the foot"
      );
    }
    await pressToOutlineEnd(page, "End");
    await expectFocusedRowOnScreen(page, "End", "left the focused row under the box at the foot");
    await takeFootAway();

    await page.setViewportSize({ height: 664, width: 390 });
    await pressToOutlineEnd(page, "Home");
    await pressToOutlineEnd(page, "End");
    for (let step = 0; step < 25; step += 1) {
      await page.keyboard.press("k");
      await expectFocusedRowOnScreen(
        page,
        `move ${step + 1} with k from End at 390x664`,
        "left the focused row off the screen or under the band that stays at the top"
      );
    }
    await page.keyboard.press(".");
    await expectZoomPlaced(page, traffic, ". at 390x664");
    await expectFocusedRowOnScreen(page, ". at 390x664", "left the focused row off the screen");
    const [zoomRoot, under] = await drawnRows(page);
    expect(zoomRoot?.id, ". left the focus on another row than the zoom's own").toBe(
      await focusedRow(page)
    );
    await page.keyboard.press("ArrowRight");
    if (under !== undefined && Number(under.level) > Number(zoomRoot?.level)) {
      await expect
        .poll(() => focusedRow(page), {
          message: "Right on the zoom's own row did not move to its first child",
        })
        .toBe(under.id);
    } else {
      await expect(
        nodeRow(page, zoomRoot?.id ?? "")
          .first()
          .locator("[data-row-report]"),
        "Right on the zoom's own row, with nothing under it, did not say so at the row"
      ).toHaveText(KEY_REPORTS.nothing_under);
      expect(await focusedRow(page), "Right with nothing under the row moved the focus").toBe(
        zoomRoot?.id
      );
    }

    const long = await createComment(seeded.key, {
      body: Array.from(
        { length: 30 },
        (_, paragraph) => `Paragraph ${paragraph + 1} of words taller than any window.`
      ).join("\n\n"),
    });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectTreeDrawn(page);
    await expectOpeningLanded(page);
    const question = blockNodeId(await primarySlug(seeded.key), OPEN_QUESTION_BLOCK_ID);
    await expect
      .poll(() => focusedRow(page), {
        message: "the page loaded again with the focus off its open question",
      })
      .toBe(question);
    const longRow = await focusRow(page, long.id);
    expect(
      await longRow.evaluate((element) => element.getBoundingClientRect().height),
      "the long comment's focused row is not taller than the window"
    ).toBeGreaterThan(664);
    await page.keyboard.press(".");
    await expectZoomPlaced(page, traffic, ". on a row taller than the window at 390x664");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the whole issue seeded and loaded in a context of its own
test("a read that lands after j and grows the rows above leaves the focused row on screen", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const names = Promise.withResolvers<void>();
  let opened: OpenedTree | undefined;
  try {
    opened = await openTree(browser, holdNamesUntil(names.promise));
    const { page, seeded } = opened;
    const cites = blockNodeId((await getArtifact(seeded.specArtifactId)).slug, CITATION_BLOCK_ID);
    await stepWithJTo(page, cites);

    const floor = await page.evaluate(
      (property) =>
        window.scrollY +
        window.innerHeight -
        (Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue(property)) ||
          0),
      FOOT_HEIGHT_PROPERTY
    );
    names.resolve();
    await expect
      .poll(
        () =>
          nodeRow(page, cites)
            .first()
            .evaluate((element) => element.getBoundingClientRect().bottom + window.scrollY),
        { message: "the read grew the rows above too little to push the focused row off screen" }
      )
      .toBeGreaterThan(floor);
    await expectFocusedRowClear(page, "the read");
    expect(await focusedRow(page), "the read moved the focus").toBe(cites);
  } finally {
    names.resolve();
    await opened?.context.close();
  }
});

// SLOW(>=2s): the whole issue seeded and loaded in a context of its own
test("a script's scroll that takes the row j moved to off screen stands when a late read grows the rows", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const names = Promise.withResolvers<void>();
  let opened: OpenedTree | undefined;
  try {
    opened = await openTree(browser, holdNamesUntil(names.promise));
    const { page, seeded } = opened;
    const moved = blockNodeId(
      (await getArtifact(seeded.specArtifactId)).slug,
      requirementBlockId(1)
    );
    await stepWithJTo(page, moved);

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await nextFrames(page);
    expect(await onScreen(nodeRow(page, moved).first()), "the script left the row on screen").toBe(
      false
    );
    const header = (await identityBlockBottom(page)) ?? 0;
    const height = await settledPageHeight(page);
    const topRow = await nodeRows(page).evaluateAll((rows, under) => {
      const row = rows.find((one) => one.getBoundingClientRect().top >= under);
      return { id: row?.getAttribute("data-node-id") ?? "", top: row?.getBoundingClientRect().top };
    }, header);

    names.resolve();
    await expect
      .poll(() => page.evaluate(() => document.documentElement.scrollHeight), {
        message: "the read grew no row",
      })
      .toBeGreaterThan(height);
    await nextFrames(page);
    const now = await paintedBox(nodeRow(page, topRow.id).first());
    expect(
      Math.abs((now?.y ?? Number.NaN) - (topRow.top ?? Number.NaN)),
      "the read moved the rows the script had scrolled to"
    ).toBeLessThanOrEqual(1);
    expect(await focusedRow(page), "the read moved the focus").toBe(moved);
  } finally {
    names.resolve();
    await opened?.context.close();
  }
});

const TAB_ROUND_BOUND = 300;

interface TabStep {
  readonly id: number | undefined;
  readonly name: string;
  readonly place: "the body" | "Skip to content" | "the tree" | "a control";
}

async function tabRound(page: Page, key: "Tab" | "Shift+Tab"): Promise<TabStep[]> {
  const shell = await tree(page).elementHandle();
  const skip = await page
    .getByRole("link", { exact: true, name: "Skip to content" })
    .elementHandle();
  const steps: TabStep[] = [];
  for (let pressed = 0; pressed < TAB_ROUND_BOUND; pressed += 1) {
    await page.keyboard.press(key);
    const step = await page.evaluate(
      ([outline, start]): TabStep => {
        const walk = window as typeof window & { tabRoundIds?: Map<Element, number> };
        const ids = walk.tabRoundIds ?? new Map<Element, number>();
        walk.tabRoundIds = ids;
        const active = document.activeElement;
        if (active === null || active === document.body) {
          return { id: undefined, name: "the page's body", place: "the body" };
        }
        const words = (active.getAttribute("aria-label") ?? active.textContent ?? "")
          .replace(/\s+/gu, " ")
          .trim()
          .slice(0, 40);
        const name = `${active.localName} "${words}"`;
        const id = ids.get(active) ?? ids.size;
        ids.set(active, id);
        if (active === start) return { id, name, place: "Skip to content" };
        return { id, name, place: outline.contains(active) ? "the tree" : "a control" };
      },
      [shell, skip] as const
    );
    steps.push(step);
    if (step.place === "Skip to content") break;
  }
  return steps;
}

// SLOW(>=2s): the whole issue seeded and loaded in a context of its own, then every stop of the page walked each way
test("Tab and Shift+Tab from Skip to content go round the whole page, through the tree, and back to it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { context, page } = await openTree(browser);
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    const rounds = new Map<"Tab" | "Shift+Tab", TabStep[]>();
    for (const key of ["Shift+Tab", "Tab"] as const) {
      await skip.focus();
      await expect(skip, "Skip to content took no focus").toBeFocused();
      const steps = await tabRound(page, key);
      const path = steps.map((step) => step.name);
      expect(
        steps.at(-1)?.place,
        `${key} from Skip to content came back to it in no ${TAB_ROUND_BOUND} presses; its last stops: ${path.slice(-12).join(", ")}`
      ).toBe("Skip to content");
      expect(
        steps.some((step) => step.place === "the tree"),
        `${key} from Skip to content went round the page past no row of the tree: ${path.join(", ")}`
      ).toBe(true);
      const stops = steps.flatMap((step) => (step.id === undefined ? [] : [step.id]));
      expect(
        new Set(stops).size,
        `${key} from Skip to content reached a stop twice before it came back to it: ${path.join(", ")}`
      ).toBe(stops.length);
      rounds.set(key, steps);
    }
    const back = rounds.get("Shift+Tab")?.find((step) => step.place !== "the body");
    const last = rounds
      .get("Tab")
      ?.filter((step) => step.place !== "the body" && step.place !== "Skip to content")
      .at(-1);
    expect(
      back?.id,
      `Shift+Tab from Skip to content went first to ${back?.name ?? "nothing"}, not to the page's last stop, ${last?.name ?? "nothing"}`
    ).toBe(last?.id);
  } finally {
    await context.close();
  }
});

function focusAgainstRow(row: Locator): Promise<string> {
  return row.evaluate((element) => {
    const focused = document.activeElement;
    if (focused === null || focused === document.body) return "outside the tree, on the page";
    if (focused === element) return "the row";
    const what = focused.localName;
    if (element.contains(focused)) {
      const code = focused.querySelector("pre") !== null;
      const table = focused.querySelector("table") !== null;
      const scrolls = focused.scrollWidth > focused.clientWidth;
      if (what === "pre" || (code && !table && scrolls)) return "its code block";
      if (what === "table" || (table && !code && scrolls)) return "its table";
      return `a ${what} inside the row`;
    }
    if (element.closest('[role="tree"]')?.contains(focused) === true) {
      return `a ${what} elsewhere in the tree`;
    }
    return `outside the tree, on a ${what}`;
  });
}

// SLOW(>=2s): an issue of two comments seeded and loaded at the first one's address, its code
test("Tab from the focused row stops on its code block and its table, then leaves the tree, and a row with neither leaves at once", async ({
  browser,
}) => {
  await phase(browser, seedWideCode, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/comments/${seeded.wide}`);
    await expectTreeDrawn(page);
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "the comment's address did not put the focus on its row",
      })
      .toBe(seeded.wide);
    const row = nodeRow(page, seeded.wide).first();
    for (const [block, what] of [
      ["pre", "code block"],
      ["table", "table"],
    ] as const) {
      await expect
        .poll(
          () =>
            rowWords(row)
              .locator(block)
              .evaluateAll((found) =>
                found.some((element) => element.scrollWidth > element.clientWidth)
              ),
          { message: `the focused comment's row never drew a ${what} wider than its own box` }
        )
        .toBe(true);
    }

    const focused = page.locator(":focus");
    await page.keyboard.press("Tab");
    await expect
      .poll(() => focusAgainstRow(row), {
        message: "Tab from the focused comment's row did not stop on its code block",
      })
      .toBe("its code block");
    await expect(
      focused,
      "the code block's tab stop is not named for what it holds"
    ).toHaveAccessibleName(SCROLLER_LABELS.code);

    const code = rowWords(row).locator("pre");
    await page.keyboard.press("ArrowRight");
    await expect
      .poll(() => code.evaluate((element) => element.scrollLeft), {
        message: "Right on the focused comment's code block did not scroll it sideways",
      })
      .toBeGreaterThan(0);
    await expect
      .poll(() => focusAgainstRow(row), {
        message: "Right on the focused comment's code block took the focus off it",
      })
      .toBe("its code block");
    const folds = async () =>
      (await drawnRows(page)).map(({ expanded, foldedCount, id, tabIndex }) => ({
        expanded,
        foldedCount,
        id,
        tabIndex,
      }));
    const beforeEnd = await folds();
    await page.keyboard.press("End");
    await expect
      .poll(() => focusAgainstRow(row), {
        message: "End on the focused comment's code block took the focus off it",
      })
      .toBe("its code block");
    await expect
      .poll(folds, {
        message: "End on the focused comment's code block moved the tree's stop or a fold",
      })
      .toEqual(beforeEnd);
    for (const key of ["Shift+Tab", "Escape"]) {
      await page.keyboard.press(key);
      await expect
        .poll(() => focusAgainstRow(row), {
          message: `${key} on the focused comment's code block did not give the row back`,
        })
        .toBe("the row");
      await page.keyboard.press("Tab");
      await expect
        .poll(() => focusAgainstRow(row), {
          message: `Tab from the row, after ${key}, did not stop on its code block again`,
        })
        .toBe("its code block");
    }
    await page.keyboard.press("Tab");
    await expect
      .poll(() => focusAgainstRow(row), {
        message: "Tab from the focused comment's code block did not stop on its table",
      })
      .toBe("its table");
    await expect(
      focused,
      "the table's tab stop is not named for what it holds"
    ).toHaveAccessibleName(SCROLLER_LABELS.table);
    await page.keyboard.press("Tab");
    await expect
      .poll(() => focusAgainstRow(row), {
        message: "Tab from the focused comment's table did not leave the tree",
      })
      .toMatch(/^outside the tree/u);

    await page.keyboard.press("Shift+Tab");
    await expect
      .poll(() => focusAgainstRow(row), {
        message: "Shift+Tab from past the tree did not come back to the comment's row",
      })
      .toBe("the row");
    await page.keyboard.press("j");
    await expect
      .poll(() => focusedNodeId(page), {
        message: "j did not move from the comment's row to the comment of words alone",
      })
      .toBe(seeded.plain);
    const plain = nodeRow(page, seeded.plain).first();
    await expect(
      rowWords(plain),
      "the comment of words alone draws no words in its row"
    ).toContainText("A comment of words alone");
    await expect(
      rowWords(plain).locator("pre, table"),
      "the comment of words alone draws a code block or a table"
    ).toHaveCount(0);
    await page.keyboard.press("Tab");
    await expect
      .poll(() => focusAgainstRow(plain), {
        message:
          "Tab from a row whose words hold neither a code block nor a table did not leave the tree at once",
      })
      .toMatch(/^outside the tree/u);
    await page.keyboard.press("Shift+Tab");
    await expect
      .poll(() => focusAgainstRow(plain), {
        message: "Shift+Tab from past the tree did not come back to the comment of words alone",
      })
      .toBe("the row");
    await page.keyboard.press("Shift+Tab");
    await expect
      .poll(() => focusAgainstRow(row), {
        message:
          "Shift+Tab from the comment of words alone did not leave the tree at once, past the blocks of the row above it, which holds no focus",
      })
      .toMatch(/^outside the tree/u);

    await focusRow(page, seeded.wide);
    await expect
      .poll(
        async () =>
          (
            await new AxeBuilder({ page }).withRules(["scrollable-region-focusable"]).analyze()
          ).violations.flatMap((violation) =>
            violation.nodes.map((node) => axeSelector(node.target))
          ),
        {
          message:
            "axe finds scrollers the keyboard cannot reach on the page with the comment's row focused",
        }
      )
      .toEqual([]);
  });
});

// SLOW(>=2s): the whole issue seeded and loaded in a context of its own, for one read of its rows.
test("the tree answers the WAI-ARIA tree pattern's roles and properties", async ({ browser }) => {
  const { context, page } = await openTree(browser);
  try {
    const rows = await drawnRows(page);
    expect(
      rows.length,
      'the tree pattern has nothing to answer for: no role="treeitem" row is drawn'
    ).toBeGreaterThan(0);
    await expectTreeDrawn(page);
    expect(
      rows.filter((row) => row.role !== "treeitem").map((row) => row.id),
      "these rows of the tree are no treeitem"
    ).toEqual([]);
    expect(
      rows.filter((row) => !/^[1-9]\d*$/.test(row.level ?? "")).map((row) => row.id),
      "these rows carry no aria-level"
    ).toEqual([]);

    const levels = rows.map((row) => Number(row.level ?? "0"));
    const holdsChildren = rows.map(
      (row, index) => (levels[index + 1] ?? 0) > (levels[index] ?? 0) || row.foldedCount !== null
    );
    expect(
      rows
        .filter((row, index) => holdsChildren[index] === true && row.expanded === null)
        .map((row) => row.id),
      "these rows hold children and carry no aria-expanded"
    ).toEqual([]);
    expect(
      rows
        .filter((row, index) => holdsChildren[index] !== true && row.expanded !== null)
        .map((row) => row.id),
      "these rows hold no children and carry aria-expanded all the same"
    ).toEqual([]);

    const tabbable = rows.filter((row) => row.tabIndex === 0);
    const named = await treeActiveDescendant(page);
    expect(
      `${tabbable.length}/${named === null ? "none" : "named"}`,
      `the tree has ${tabbable.length} tabbable rows and ${named === null ? "no" : "an"} aria-activedescendant, so it is not one stop`
    ).toMatch(/^(1\/none|0\/named|1\/named)$/);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the whole issue seeded, loaded until its reads settle and unfolded press by press,
test("the chain is reachable and only gaps that tell a node apart are drawn", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    const informed = blockNodeId(specSlug, requirementBlockId(1));
    const decision = blockNodeId(specSlug, seeded.decisions[0] ?? "");
    const check = blockNodeId(verificationSlug, seeded.checks.passed);
    const results = (await getIssueResults(seeded.key)).checks ?? [];
    const latest = results.find((one) => one.block_id === seeded.checks.passed)?.results?.[0];
    expect(latest, "the seed recorded no result against the check that serves r1").toBeDefined();

    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, () =>
      gotoIssue(page, `/issues/${seeded.key}/conversation`)
    );
    await expectOpeningLanded(page);
    await unfoldEveryBranch(page);

    const coverage = await getIssueCoverage(seeded.key);
    const wanted = new Map<string, string[]>();
    for (const requirement of coverage.requirements ?? []) {
      if (requirement.checks === 0) {
        wanted.set(blockNodeId(specSlug, requirement.block_id), ["no_check"]);
      }
    }
    wanted.set(blockNodeId(planSlug, planTaskBlockId(seeded.planTasks.length)), ["nobody_asked"]);
    const uncontrolled = (await getIssueResults(seeded.key)).checks?.find(
      (one) => one.block_id === seeded.checks.uncontrolled
    );
    expect(
      uncontrolled?.negative_control,
      "the seed's uncontrolled check names a negative control"
    ).toBe("");
    await expect
      .poll(
        async () => {
          const drawn = new Map<string, string[]>();
          for (const row of await drawnRows(page)) {
            if (row.gapKinds.length > 0) drawn.set(row.id ?? "", [...row.gapKinds]);
          }
          return Object.fromEntries([...drawn].sort());
        },
        {
          message: "the page draws a gap on a node it does not tell apart, or none on one it does",
        }
      )
      .toEqual(Object.fromEntries([...wanted].sort()));
    await expect
      .poll(async () => rowsByKind(await drawnRows(page)), {
        message: "the unfolded tree does not draw a row for every node the seed wrote",
      })
      .toEqual(rowsOfTheWholeIssue(seeded));

    expect(await parentOfRow(page, check), "the check that serves r1 is not under it").toBe(
      informed
    );
    expect(
      await parentOfRow(page, latest?.id ?? ""),
      "the check's latest result is not under the check"
    ).toBe(check);
    await nodeRow(page, informed).first().focus();
    const walked: (string | null)[] = [];
    for (let step = 0; step < 6; step += 1) {
      await page.keyboard.press("ArrowDown");
      walked.push(await focusedNodeId(page));
    }
    expect(walked, "the arrows from the requirement do not reach its check").toContain(check);
    expect(walked, "the arrows from the requirement do not reach the check's result").toContain(
      latest?.id ?? ""
    );

    await nodeRow(page, check).first().focus();
    await page.keyboard.press("w");
    await expect
      .poll(() => focusedNodeId(page), {
        message: "w on the check does not move the focus to the decision behind its requirement",
      })
      .toBe(decision);

    expect(
      (await drawnRows(page))
        .filter((row) => row.type === "requirement" || row.type === "decision")
        .flatMap((row) => row.gapKinds)
        .filter((kind) => kind !== "no_check"),
      "a requirement or a decision draws a gap its whole kind carries"
    ).toEqual([]);
    for (const words of ["No source given", "Not confirmed in Dispatch", "No author in Dispatch"]) {
      expect(await issuePage(page).getByText(words).count(), `the page draws "${words}"`).toBe(0);
    }
  });
});

// SLOW(>=2s): a seeded thread loaded cold and one of its rows focused, for nine keys pressed,
test("a key with nowhere to go says so at its row, and the next move lets it go", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectIssuePageDrawn(page);
    await focusRow(page, seeded.answeredAsk);
    await page.keyboard.press("w");
    await expect(
      nodeRow(page, seeded.answeredAsk).first().locator("[data-row-report]"),
      "the key's report is not drawn at the row it was pressed on"
    ).toHaveCount(1);
    expect(await pageStatus(page).count(), "the key's report is drawn at more than one place").toBe(
      1
    );
    expect(
      (await issuePage(page).getByRole("status").allInnerTexts()).filter(
        (words) => words.trim() !== ""
      ).length,
      "the key's report is drawn a second time away from the row"
    ).toBe(1);
    await page.keyboard.press("j");
    await expect(pageStatus(page), "the report stays after the reader moved on").toHaveCount(0);
    const reportedAt = async (after: string, words: string): Promise<void> => {
      const at = (await focusedNodeId(page)) ?? "";
      await expect(
        nodeRow(page, at).first().locator("[data-row-report]"),
        `${after} says nothing at the row`
      ).toHaveText(words);
      await expect(
        pageStatus(page),
        `the report of ${after} is drawn at more than one place`
      ).toHaveCount(1);
    };
    await pressToOutlineEnd(page, "Home");
    await pressToOutlineEnd(page, "Home");
    await reportedAt("Home on the first row", KEY_REPORTS.first_row);
    await page.keyboard.press("j");
    await expect(
      pageStatus(page),
      "the report of Home on the first row stays after the reader moved on"
    ).toHaveCount(0);
    await pressToOutlineEnd(page, "End");
    await pressToOutlineEnd(page, "End");
    await reportedAt("End on the last row", KEY_REPORTS.last_row);
    await page.keyboard.press("k");
    await expect(
      pageStatus(page),
      "the report of End on the last row stays after the reader moved on"
    ).toHaveCount(0);
    const leaf =
      (await drawnRows(page)).find((row) => row.visible && row.expanded === null)?.id ?? "";
    expect(leaf, "the outline draws no row with nothing under it").not.toBe("");
    await focusRow(page, leaf);
    await page.keyboard.press("ArrowRight");
    await reportedAt("Right on a row with nothing under it", KEY_REPORTS.nothing_under);
    expect(await focusedNodeId(page), "Right on a row with nothing under it moved the focus").toBe(
      leaf
    );

    await openAt(page, PHONE, `/issues/${seeded.key}/comments/${seeded.first}`, true);
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), { message: "the reply's address does not focus its row" })
      .toBe(seeded.first);
    const crumbs = issuePage(page).locator("[data-crumb]");
    await expect(crumbs, "the reply's address does not zoom the tree to its thread").toHaveCount(1);
    await page.keyboard.press("ArrowLeft");
    await expect(
      nodeRow(page, seeded.first).first().locator("[data-row-report]"),
      "Left on a child of the row the tree is zoomed to says nothing at the row"
    ).toHaveText(KEY_REPORTS.parent_zoomed);
    expect(await focusedNodeId(page), "Left on a child of the zoom moved the focus").toBe(
      seeded.first
    );
    await page.keyboard.press("ArrowUp");
    await expect.poll(() => focusedNodeId(page)).toBe(seeded.head);
    await page.keyboard.press(".");
    await reportedAt(". on the row the tree is zoomed to", KEY_REPORTS.already_zoomed);
    await expect(crumbs, ". on the row the tree is zoomed to zoomed elsewhere").toHaveCount(1);
    expect(await focusedNodeId(page), ". on the zoom's own row moved the focus").toBe(seeded.head);
    await page.keyboard.press("ArrowLeft");
    await expect(crumbs, "Left on the zoom's own row did not zoom out").toHaveCount(0);
    await expect
      .poll(() => focusedNodeId(page), { message: "zooming out took the focus off the head" })
      .toBe(seeded.head);
    await page.keyboard.press("ArrowLeft");
    await expect(
      nodeRow(page, seeded.head).first().locator("[data-row-report]"),
      "Left on a child of the issue, with the whole issue drawn, says nothing at the row"
    ).toHaveText(KEY_REPORTS.whole_tree);
    expect(await focusedNodeId(page), "Left on a child of the issue moved the focus").toBe(
      seeded.head
    );
  });
});

// SLOW(>=2s): a seeded thread and two comments more, loaded cold, a thread zoomed into and a link
test("a comment's address followed from a link while the reader is zoomed elsewhere lands on the comment's row", async ({
  browser,
}) => {
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    const elsewhere = await createComment(seeded.key, {
      body: "A comment outside the thread the reader zooms into.",
    });
    const reference = `dispatch://${seeded.key}/comment/${elsewhere.id}`;
    const pointer = await createComment(seeded.key, {
      body: `The comment this answers is ${reference} for now.`,
      reply_to: seeded.head,
    });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectIssuePageDrawn(page);
    await focusRow(page, seeded.head);
    await page.keyboard.press(".");
    await expect(
      issuePage(page).locator("[data-crumb]"),
      "the thread's head was not zoomed into"
    ).toHaveCount(1);
    await expect(
      nodeRow(page, elsewhere.id),
      "the zoom into the thread draws the comment outside it"
    ).toHaveCount(0);

    await focusRow(page, pointer.id);
    await rowReference(nodeRow(page, pointer.id).first(), reference).click();
    await expect(page, "the link did not go to the comment's address").toHaveURL(
      new RegExp(`/issues/${seeded.key}/comments/${elsewhere.id}$`, "u")
    );
    await expect
      .poll(() => focusedNodeId(page), {
        message: "the comment's address, followed from a zoom into another thread, landed nowhere",
      })
      .toBe(elsewhere.id);
    await expect(
      issuePage(page).locator("[data-crumb]"),
      "the zoom into the other thread stood after the following"
    ).toHaveCount(0);
    await expectFocusedRowOnScreen(page, "the following", "left the comment's row off screen");
  });
});

// SLOW(>=2s): two issues and a comment written, one load of the comment's address under the
test("a comment's address under another issue's key lands on the comment's row in the issue that owns it", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: PROJECT, name: "Outline" });
      const from = await createIssue({ project: PROJECT, title: "The address starts here" });
      const owner = await createIssue({ project: PROJECT, title: "The comment belongs here" });
      const comment = await createComment(owner.key, {
        body: "A comment read after the page drew.",
      });
      return { comment: comment.id, from: from.key, owner: owner.key };
    },
    async (page, { comment, from, owner }) => {
      const itemRead = await holdFirstRequest(
        page,
        new RegExp(`/api/v1/comments/${comment}(\\?|$)`),
        { method: "GET" }
      );
      await gotoIssue(page, `/issues/${from}/comments/${comment}`);
      const held = await itemRead.held;
      await held.continue();
      await expect(page, "the address did not go to the issue that owns the comment").toHaveURL(
        `/issues/${owner}/comments/${comment}`
      );
      await expect
        .poll(() => focusedNodeId(page), {
          message: "the owner issue's page left the focus off the comment's row",
        })
        .toBe(comment);
      await nextFrames(page);
      expect(await focusedNodeId(page), "the comment's row lost the focus a frame later").toBe(
        comment
      );
    }
  );
});

// SLOW(>=2s): two issues written, one load of an item's address with the item's read held open
test("a line drawn in the outline's place after a live update took away the row the reader was on leaves the focus on the body", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      await createProject({ key: PROJECT, name: "Outline" });
      const issue = await createIssue({ project: PROJECT, title: "An address of a gone comment" });
      const child = await createIssue({
        parent: issue.key,
        project: PROJECT,
        title: "The child the reader is on",
      });
      return { child: child.key, key: issue.key };
    },
    async (page, { child, key }) => {
      const itemRead = await holdFirstRequest(
        page,
        new RegExp(`/api/v1/comments/${GONE_COMMENT}(\\?|$)`),
        { method: "GET" }
      );
      await gotoIssue(page, `/issues/${key}/comments/${GONE_COMMENT}`);
      const held = await itemRead.held;
      await expectOpeningLanded(page);
      await expect
        .poll(() => focusedNodeId(page), { message: "the page opened on no row of the child" })
        .toBe(child);
      await page.keyboard.press("Shift");
      expect(await focusedNodeId(page), "the key moved the focus off the child's row").toBe(child);

      await patchIssue(child, { parent: null });
      await expect(childRow(page, child)).toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the child's row went and the focus did not fall to the body")
        .toBe(true);
      await nextFrames(page);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      await held.continue();
      const words = FALLBACK_LINES.comment(key);
      await expect(
        issuePage(page).getByRole("heading", { exact: true, name: words.heading }),
        `the address drew no "${words.heading}" in the outline's place`
      ).toBeVisible();
      await expect(tree(page), "the outline stayed beside the line").toHaveCount(0);
      await expectStillOnBody(page, offsets, before, "the line was drawn");
    }
  );
});

// SLOW(>=2s): the whole issue seeded and loaded, a second reader's context loading it too, both
test("Enter puts the caret in a node, and Escape gives the row back", async ({ browser }) => {
  test.setTimeout(120_000);
  const { context, page, seeded } = await openTree(browser);
  try {
    await expectTreeDrawn(page);
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statement = blockNodeId(specSlug, requirementBlockId(2));
    const typed = "Caretword ";
    const sockets = countDocumentSockets(page, seeded.specArtifactId);

    await focusRow(page, statement);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the row" })
      .toBe(true);
    await expect
      .poll(sockets, { message: "the spec's room took other than one connection" })
      .toBe(1);
    await page.keyboard.type(typed);

    const bob = await asUser(browser, "bob");
    try {
      await withIssuePage(bob, "bob");
      const bobPage = await bob.newPage();
      await bobPage.setViewportSize({ height: 900, width: 1280 });
      const bobSockets = countDocumentSockets(bobPage, seeded.specArtifactId);
      await gotoIssue(bobPage, `/issues/${seeded.key}/conversation`);
      await expectOpeningLanded(bobPage);
      await expectTreeDrawn(bobPage);
      await focusRow(bobPage, statement);
      await bobPage.keyboard.press("Enter");
      await expect
        .poll(() => caretInNode(bobPage), { message: "Enter did not put bob's caret in the row" })
        .toBe(true);
      await expect(
        nodeRow(page, statement).first().locator(cursorLabel(page, "bob")),
        "alice's row draws no caret of bob's, who is editing the same statement"
      ).toBeVisible();
      await expect
        .poll(bobSockets, { message: "bob's room took other than one connection" })
        .toBe(1);
      expect(sockets(), "alice's room took a second connection when bob came in").toBe(1);
    } finally {
      await bob.close();
    }

    await page.keyboard.press("Escape");
    expect(await caretInNode(page), "Escape did not take the caret out").toBe(false);
    expect(await focusedRow(page), "Escape gave the focus to another row").toBe(statement);
    await page.keyboard.press("Escape");
    expect(await focusedRow(page), "the second Escape did not leave the outline").toBeNull();

    const storedWords = async () => {
      await page.reload();
      await expectOpeningLanded(page);
      await expectTreeDrawn(page);
      const row = await focusRow(page, statement);
      return (await rowWords(row).innerText()).replace(/\s+/g, " ");
    };
    expect(await storedWords(), "the word typed in the row was not stored").toContain(typed.trim());
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the row" })
      .toBe(true);
    for (let at = 0; at < typed.length; at += 1) await page.keyboard.press("Delete");
    await page.keyboard.press("Escape");
    await expect
      .poll(storedWords, { message: "the word typed in the row was not removed" })
      .not.toContain(typed.trim());

    const before = await storedMarkdown(seeded.specArtifactId);
    const words = requirementText(2);
    const at = before.indexOf(words);
    expect(at, "the stored spec does not hold the statement's words").toBeGreaterThan(-1);
    const cpu = await context.newCDPSession(page);
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 4 });
    try {
      await page.keyboard.press("Enter");
      const until = Date.now() + 30_000;
      for (let inBlock = 0; inBlock < 3 && Date.now() < until; ) {
        await page.keyboard.press("Delete");
        if (await caretInRowBlock(page, requirementBlockId(2))) inBlock += 1;
      }
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
    await expect
      .poll(() => storedMarkdown(seeded.specArtifactId), {
        message: "no Delete pressed after Enter reached the statement",
      })
      .not.toBe(before);
    const after = await storedMarkdown(seeded.specArtifactId);
    const above = before.slice(0, at);
    const below = before.slice(at + words.length);
    expect(
      after.slice(0, above.length),
      "a key pressed after Enter edited above the statement"
    ).toBe(above);
    expect(after.slice(after.length - below.length), "a key edited below the statement").toBe(
      below
    );
    const left = after.slice(above.length, after.length - below.length);
    expect(
      left.length < words.length && words.endsWith(left),
      `the statement reads "${left}", not its own words with their first ones deleted`
    ).toBe(true);
    await page.keyboard.press("Escape");

    const comment = seeded.comments.threads[0] ?? "";
    await focusRow(page, comment);
    await page.keyboard.press("Enter");
    await expect(
      nodeRow(page, comment).first().locator("[data-row-report]"),
      "Enter on a comment's row did not say it has no text"
    ).toHaveText(KEY_REPORTS.no_text);
    expect(await caretInNode(page), "Enter on a comment put a caret somewhere").toBe(false);
  } finally {
    await context.close();
  }
});

const TRANSPARENT = "rgba(0, 0, 0, 0)";

function editableRows(page: Page): Promise<string[]> {
  return issuePage(page)
    .locator("[data-node-row][data-editable]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-node-id") ?? "<no id>"));
}

function rowCue(row: Locator): Promise<{ readonly background: string; readonly cursor: string }> {
  return row.evaluate((element) => {
    const card = element.querySelector(":scope > [data-node-card]");
    return {
      background: card === null ? "<no card>" : getComputedStyle(card).backgroundColor,
      cursor: getComputedStyle(element).cursor,
    };
  });
}

function editorBoxRule(row: Locator): Promise<{
  readonly color: string;
  readonly focused: boolean;
  readonly offset: string;
  readonly style: string;
  readonly width: string;
}> {
  return row.locator("[data-editor-box]").evaluate((box) => {
    const style = getComputedStyle(box);
    return {
      color: style.outlineColor,
      focused: box.matches(":focus-within"),
      offset: style.outlineOffset,
      style: style.outlineStyle,
      width: style.outlineWidth,
    };
  });
}

function cueColours(page: Page): Promise<{ readonly ink: string; readonly pane: string }> {
  return page.evaluate(() => {
    const probe = document.createElement("span");
    probe.style.color = "var(--color-page-ink)";
    probe.style.backgroundColor = "var(--color-page-pane)";
    document.body.append(probe);
    const style = getComputedStyle(probe);
    const colours = { ink: style.color, pane: style.backgroundColor };
    probe.remove();
    return colours;
  });
}

async function openWithNoRowFocused(page: Page, key: string): Promise<void> {
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);
  await focusThePage(page);
  await page.mouse.move(0, 0);
}

// SLOW(>=2s): the whole issue seeded and loaded, Enter waited on until the statement's editor
test("an editable row shows it takes typing under the pointer and at focus, and a comment row and a closed issue's block show neither", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = () => seedWholeIssue({ keepRepositoryInstalled: true });
  await phase(browser, seed, async (page, seeded) => {
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const verificationSlug = (await getArtifact(seeded.verificationArtifactId)).slug;
    const statement = blockNodeId(specSlug, requirementBlockId(2));
    const check = blockNodeId(verificationSlug, seeded.checks.noResult);
    const comment = seeded.comments.threads[0] ?? "";
    await openWithNoRowFocused(page, seeded.key);
    const colours = await cueColours(page);
    const statementRow = nodeRow(page, statement).first();
    const checkRow = nodeRow(page, check).first();
    const commentRow = nodeRow(page, comment).first();

    await expect
      .poll(
        async () => {
          const marked = await editableRows(page);
          return { check: marked.includes(check), statement: marked.includes(statement) };
        },
        {
          message:
            "the statement's row and the check's are not both marked as taking typing ([data-editable])",
        }
      )
      .toEqual({ check: true, statement: true });
    await expect(commentRow, "the comment's row is not drawn").toBeAttached();
    expect(await editableRows(page), "the comment's row is marked as taking typing").not.toContain(
      comment
    );

    expect(
      await rowCue(statementRow),
      "the statement's row draws a cue with no pointer on it"
    ).toEqual({ background: TRANSPARENT, cursor: "auto" });
    await statementRow.hover();
    await expect
      .poll(() => rowCue(statementRow), {
        message: "the statement's row under the pointer draws no text cursor and no tint",
      })
      .toEqual({ background: colours.pane, cursor: "text" });

    await commentRow.hover();
    await nextFrames(page);
    expect(await rowCue(commentRow), "the comment's row under the pointer draws a cue").toEqual({
      background: TRANSPARENT,
      cursor: "auto",
    });

    await focusRow(page, statement);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
      .toBe(true);
    await expect
      .poll(() => editorBoxRule(statementRow), {
        message: "the box of the statement's editor draws no 1 px rule in the ink at focus",
      })
      .toEqual({ color: colours.ink, focused: true, offset: "-1px", style: "solid", width: "1px" });
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInNode(page), { message: "Escape did not take the caret out" })
      .toBe(false);

    const asRecorder = { actor: recorderActor, as: "agent" as const };
    const results = (await getIssueResults(seeded.key)).checks ?? [];
    const failure = results
      .find((check) => check.block_id === seeded.checks.failed)
      ?.results?.find((result) => result.verdict === "fail");
    if (failure === undefined)
      throw new Error("The fixture did not record its deliberate failure.");
    await retractCheckResult(
      failure.id,
      { reason: "This failure was seeded for the open issue." },
      asRecorder
    );
    for (const check of [
      seeded.checks.failed,
      seeded.checks.noResult,
      seeded.checks.older,
      seeded.checks.unmarked,
    ]) {
      await recordCheckResult(
        seeded.key,
        {
          check,
          commit: HEAD_SHA,
          failed: 0,
          negative_control: "Draw a row with no state and the test fails.",
          observed: "Passing browser fixture result at the seeded merge.",
          run: "bun run e2e -- e2e/issue-page-i.e2e.ts",
          surface: "browser",
          verdict: "pass",
        },
        asRecorder
      );
    }
    const passing = (await getIssueResults(seeded.key)).checks ?? [];
    expect(
      passing.map((check) => [check.block_id, check.pass_stands?.answer]),
      "each check must pass at its comparison commit before the issue closes"
    ).toEqual(seeded.checks.all.map((id) => [id, "yes"]));

    await patchIssue(seeded.key, { status: "done" });
    await openWithNoRowFocused(page, seeded.key);
    await expect(statementRow, "the closed issue's statement row is not drawn").toBeAttached();
    await nodeRow(page, blockNodeId(specSlug, requirementBlockId(3)))
      .first()
      .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
      .click();
    await focusThePage(page);
    await expect(checkRow, "the closed issue's check row is not drawn").toBeAttached();
    await expect
      .poll(() => editableRows(page), {
        message: "a row of the closed issue is marked as taking typing",
      })
      .toEqual([]);
    await statementRow.hover();
    await nextFrames(page);
    expect(
      await rowCue(statementRow),
      "the closed issue's statement under the pointer draws a cue"
    ).toEqual({ background: TRANSPARENT, cursor: "auto" });

    await focusRow(page, statement);
    await page.keyboard.press("Enter");
    const article = statementRow.locator("[data-editor-box] .dispatch-doc");
    await expect(
      article,
      "Enter drew no read-only document in the closed issue's statement row"
    ).toHaveAttribute("data-read-only", "true");
    await article.evaluate((element) => {
      element.tabIndex = -1;
      element.focus();
    });
    expect(
      await editorBoxRule(statementRow),
      "the box of the closed issue's statement editor draws a rule at focus"
    ).toMatchObject({ focused: true, style: "none" });
  });
});

// SLOW(>=2s): the whole issue seeded and loaded, then Enter waited on until the statement's editor
test("a statement of a document the server admits read-only shows no cue that it takes typing", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await page.addInitScript(() => {
      window.WebSocket = new Proxy(window.WebSocket, {
        construct(target, args) {
          const url = new URL(String(args[0]), window.location.href);
          if (url.searchParams.has("schema_version")) url.searchParams.set("schema_version", "0");
          return new target(url.toString(), args[1]);
        },
      });
    });
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statement = blockNodeId(specSlug, requirementBlockId(2));
    const other = blockNodeId(specSlug, requirementBlockId(3));
    await openWithNoRowFocused(page, seeded.key);
    const statementRow = nodeRow(page, statement).first();
    const otherRow = nodeRow(page, other).first();
    await expect(statementRow, "the statement's row is not drawn").toBeAttached();
    await expect(otherRow, "the second statement's row is not drawn").toBeAttached();

    await focusRow(page, statement);
    await page.keyboard.press("Enter");
    await expect(
      statementRow.locator("[data-editor-box] .dispatch-doc"),
      "Enter drew no read-only document in the statement's row"
    ).toHaveAttribute("data-read-only", "true");
    await otherRow.hover();
    await nextFrames(page);
    expect(
      await rowCue(otherRow),
      "a statement of a document the room admitted read-only draws a cue under the pointer"
    ).toEqual({ background: TRANSPARENT, cursor: "auto" });
  });
});

// SLOW(>=2s): the whole issue seeded and loaded, then waited on until the read after the event
test("a read that drops the focused row with no act of the reader's leaves the focus on the page's body and scrolls nothing", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const [gone = "", other = ""] = seeded.comments.threads;
    expect(other, "the seed holds fewer than two comment threads").not.toBe("");
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectOpeningLanded(page);
    await expectIssuePageDrawn(page);
    await focusRow(page, gone);

    await page.route(`**/api/v1/issues/${seeded.key}/comments*`, async (route) => {
      const answer = await route.fetch();
      const body = (await answer.json()) as unknown;
      const without = (list: readonly { readonly id?: string }[]) =>
        list.filter((comment) => comment.id !== gone);
      let json: unknown = body;
      if (Array.isArray(body)) json = without(body);
      else if (typeof body === "object" && body !== null) {
        const record = body as Record<string, unknown>;
        for (const field of ["comments", "items"]) {
          const list = record[field];
          if (Array.isArray(list)) json = { ...record, [field]: without(list) };
        }
      }
      await route.fulfill({ json, response: answer });
    });
    await nextFrames(page);
    const scrolled = await page.evaluate(() => window.scrollY);
    await resolveComment(other);
    await expect(
      nodeRow(page, gone),
      "the read after the event still draws the comment its answer no longer holds"
    ).toHaveCount(0);
    await nextFrames(page);
    expect(
      await page.evaluate(() => document.activeElement === document.body),
      "a read that dropped the focused row, with no act of the reader's, took the focus off the page's body"
    ).toBe(true);
    expect(
      await page.evaluate(() => window.scrollY),
      "a read that dropped the focused row, with no act of the reader's, scrolled the page"
    ).toBe(scrolled);
  });
});

function changeIn(before: string, after: string): string {
  let start = 0;
  while (start < before.length && before[start] === after[start]) start += 1;
  let tail = 0;
  while (
    tail < before.length - start &&
    tail < after.length - start &&
    before[before.length - 1 - tail] === after[after.length - 1 - tail]
  ) {
    tail += 1;
  }
  const around = (text: string) =>
    JSON.stringify(text.slice(Math.max(0, start - 30), text.length - tail + 30).slice(0, 200));
  return `${around(before)} became ${around(after)}`;
}

// SLOW(>=2s): the whole issue seeded and loaded, then seven edits made through the row, each read
test("the keys of a row's editor move its caret and edit inside the node's own block alone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { context, page, seeded } = await openTree(browser);
  try {
    await expectTreeDrawn(page);
    await closeDetails(page);
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statementBlock = requirementBlockId(2);
    const statement = blockNodeId(specSlug, statementBlock);
    const words = requirementText(2);
    const heading = "Keep every address the old page answered";
    const closing = decisionClosingWords(seeded.key, 2);
    const decision = seeded.decisions[1] ?? "";

    const enter = async (blockId: string) => {
      await page.keyboard.press("Enter");
      await expect
        .poll(() => caretInRowBlock(page, blockId), {
          intervals: [25],
          message: "Enter put no caret in the block",
        })
        .toBe(true);
      await page.evaluate(
        ({ boundMs, quietMs }) => {
          const waited = Promise.withResolvers<void>();
          let quiet = 0;
          const end = () => {
            window.clearTimeout(quiet);
            window.clearTimeout(bound);
            document.removeEventListener("focusin", restart, true);
            waited.resolve();
          };
          const restart = () => {
            window.clearTimeout(quiet);
            quiet = window.setTimeout(end, quietMs);
          };
          const bound = window.setTimeout(end, boundMs);
          document.addEventListener("focusin", restart, true);
          restart();
          return waited.promise;
        },
        { boundMs: 2_000, quietMs: 50 }
      );
    };
    const editThroughRow = async (edit: {
      artifactId: string;
      blockId: string;
      edited: string;
      focus: () => Promise<void>;
      keys: readonly string[];
      name: string;
      paste?: string;
      undo: () => Promise<void>;
      words: string;
    }) => {
      const before = await storedMarkdown(edit.artifactId);
      const at = before.indexOf(edit.words);
      expect(
        at > -1 && before.lastIndexOf(edit.words) === at,
        `the stored document does not hold "${edit.words}" once`
      ).toBe(true);
      await edit.focus();
      await enter(edit.blockId);
      for (const key of edit.keys) await page.keyboard.press(key);
      if (edit.paste !== undefined) {
        await page.evaluate((text) => {
          const clipboardData = new DataTransfer();
          clipboardData.setData("text/plain", text);
          document.activeElement?.dispatchEvent(
            new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
          );
        }, edit.paste);
      }
      await page.keyboard.type("Y");
      await page.keyboard.press("Escape");
      await expect
        .poll(() => storedMarkdown(edit.artifactId), { message: `${edit.name}: no Y was stored` })
        .not.toBe(before);
      const after = await storedMarkdown(edit.artifactId);
      expect(
        after,
        `${edit.name} then Y edited other than the block's words: ${changeIn(before, after)}`
      ).toBe(before.slice(0, at) + edit.edited + before.slice(at + edit.words.length));
      await edit.focus();
      await enter(edit.blockId);
      await edit.undo();
      await page.keyboard.press("Escape");
      await expect
        .poll(() => storedMarkdown(edit.artifactId), {
          message: `${edit.name}: the block was not put back`,
        })
        .toBe(before);
    };
    const inStatement = {
      artifactId: seeded.specArtifactId,
      blockId: statementBlock,
      focus: async () => {
        await focusRow(page, statement);
      },
      undo: () => page.keyboard.press("Delete"),
      words,
    };

    await editThroughRow({
      ...inStatement,
      edited: `Y${words}`,
      keys: ["ArrowUp"],
      name: "Up from the statement's first line",
    });
    await editThroughRow({
      ...inStatement,
      edited: `Y${words}`,
      keys: ["ArrowDown"],
      name: "Down from the statement's last line",
    });
    await editThroughRow({
      ...inStatement,
      edited: "Y",
      keys: ["Control+a"],
      name: "select-all",
      undo: async () => {
        await page.keyboard.press("Control+a");
        await page.keyboard.insertText(words);
      },
    });

    const inHeading = {
      artifactId: seeded.specArtifactId,
      blockId: decision,
      focus: async () => {
        await focusRow(page, blockNodeId(specSlug, requirementBlockId(3)));
        await page.keyboard.press("w");
        expect(await focusedRow(page), "w did not move into the decision behind r3").toBe(
          blockNodeId(specSlug, decision)
        );
      },
      undo: async () => {
        await page.keyboard.press("ArrowRight");
        await page.keyboard.press("Backspace");
      },
      words: heading,
    };
    await editThroughRow({
      ...inHeading,
      edited: `Y${heading}`,
      keys: ["Control+Home"],
      name: "Ctrl+Home",
    });
    await editThroughRow({
      ...inHeading,
      edited: `${closing}Y`,
      keys: ["Control+End"],
      name: "Ctrl+End",
      undo: async () => {
        await page.keyboard.press("Control+End");
        await page.keyboard.press("Backspace");
      },
      words: closing,
    });
    await editThroughRow({
      ...inHeading,
      edited: `Y${heading}`,
      keys: ["Backspace", "Backspace", "Backspace"],
      name: "Backspace pressed three times at the heading's start",
    });
    await editThroughRow({
      ...inHeading,
      edited: `Y${heading}`,
      keys: [],
      name: "a paste of two lines at the heading's start",
      paste: "Two\nlines",
    });
  } finally {
    await context.close();
  }
});

function footReferencesControl(page: Page): Locator {
  return footReferences(page).getByRole("button", {
    name: new RegExp(`^${PROPERTY_LABELS.referenced_by}( \\(\\d+\\))?$`),
  });
}

// SLOW(>=2s): the whole issue seeded and loaded, then the row's editor opened twice, each waited
test("Control+M and Tab from a row's editor passes over the controls of an ask another block draws, Shift+Tab goes to the row, and each ends the editing", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { context, page, seeded } = await openTree(browser);
  try {
    await expectTreeDrawn(page);
    const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
    const statementBlock = requirementBlockId(3);
    const statement = blockNodeId(specSlug, statementBlock);
    const before = await storedMarkdown(seeded.specArtifactId);
    const row = nodeRow(page, statement).first();
    const editable = row.locator('[contenteditable="true"]');
    const askControls = row
      .locator(`[data-block-id="${OPEN_QUESTION_BLOCK_ID}"]`)
      .locator('a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])');
    const focusAt = () =>
      page.evaluate((ask) => {
        const active = document.activeElement;
        if (active === null || active === document.body) {
          return { inAsk: false, inBox: false, name: "the page itself" };
        }
        const words = active.getAttribute("aria-label") ?? active.textContent?.slice(0, 40);
        const block = active.closest("[data-block-id]")?.getAttribute("data-block-id");
        const where = typeof block === "string" ? ` of block ${block}` : "";
        return {
          inAsk: active.closest(`[data-block-id="${ask}"]`) !== null,
          inBox: active.closest("[data-editor-box]") !== null,
          name: `${active.tagName.toLowerCase()} "${words}"${where}`,
        };
      }, OPEN_QUESTION_BLOCK_ID);
    const enter = async () => {
      await focusRow(page, statement);
      await page.keyboard.press("Enter");
      await expect
        .poll(() => caretInRowBlock(page, statementBlock), {
          message: "Enter put no caret in the statement",
        })
        .toBe(true);
      await expect
        .poll(() => askControls.count(), {
          message: "the ask's block draws no control in the row's editor",
        })
        .toBeGreaterThan(0);
    };

    await enter();
    await page.keyboard.press("Control+m");
    await page.keyboard.press("Tab");
    const afterTab = await focusAt();
    expect(
      afterTab.inBox,
      `Tab from the row's editor left the focus in an editor's box, on ${afterTab.name}`
    ).toBe(false);
    expect(afterTab.inAsk, `Tab stopped on the ask's ${afterTab.name}`).toBe(false);
    await expect(
      footReferencesControl(page),
      `Tab from the row's editor went to ${afterTab.name}, not the first tab stop after its box`
    ).toBeFocused();
    await expect(editable, "Tab from the row's editor did not end the editing").toHaveCount(0);
    expect(await caretInNode(page), "a caret stayed in a row after Tab").toBe(false);

    await enter();
    await page.keyboard.press("Control+m");
    await page.keyboard.press("Shift+Tab");
    await expect(row, "Shift+Tab from the row's editor did not go to the row").toBeFocused();
    await expect(editable, "Shift+Tab from the row's editor did not end the editing").toHaveCount(
      0
    );
    await expect(row, "the row lost the focus as the editing ended").toBeFocused();
    expect(
      await storedMarkdown(seeded.specArtifactId),
      "Tab or Shift+Tab from the row's editor changed the spec"
    ).toBe(before);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the whole issue seeded with two more anchored comments and loaded, then the row's
test("Control+M and Tab from a row's editor stops at the references button of the node's own block, and at no other block's", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      const seeded = await seedWholeIssue();
      for (const index of [1, 3]) {
        await createComment(seeded.key, {
          anchor: { artifact: "spec", quote: requirementText(index) },
          body: `A comment on requirement ${index}, so its block draws a references button.`,
        });
      }
      return seeded;
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectOpeningLanded(page);
      await expectTreeDrawn(page);
      const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
      const statementBlock = requirementBlockId(2);
      const statement = blockNodeId(specSlug, statementBlock);
      const row = nodeRow(page, statement).first();
      const editable = row.locator('[contenteditable="true"]');
      const references = row
        .locator("[data-editor-box]")
        .getByRole("button", { name: /references on block$/ });

      await focusRow(page, statement);
      await page.keyboard.press("Enter");
      await expect
        .poll(() => caretInRowBlock(page, statementBlock), {
          message: "Enter put no caret in the statement",
        })
        .toBe(true);
      await expect
        .poll(() => references.count(), {
          message: "the row's editor draws no references button for each statement commented on",
        })
        .toBeGreaterThanOrEqual(3);
      await page.keyboard.press("Control+m");
      await page.keyboard.press("Tab");
      const reached = await page.evaluate((block) => {
        const active = document.activeElement;
        const named = active?.getAttribute("data-block-references") ?? null;
        const editable = active
          ?.closest("[data-editor-box]")
          ?.querySelector('[contenteditable="true"]');
        const drawn =
          named === null ? null : editable?.querySelector(`[data-block-id="${CSS.escape(named)}"]`);
        return {
          inStatement: (drawn?.closest(`[data-block-id="${block}"]`) ?? null) !== null,
          name: active?.getAttribute("aria-label") ?? active?.textContent?.slice(0, 40) ?? "",
          named,
        };
      }, statementBlock);
      expect(
        reached.inStatement,
        `Tab from the row's editor went to "${reached.name}", naming block ${reached.named}, not the statement's references button`
      ).toBe(true);
      await expect(editable, "the editing ended at the statement's references button").toHaveCount(
        1
      );
      await page.keyboard.press("Tab");
      await expect(
        footReferencesControl(page),
        "Tab from the statement's references button did not go past every other block's to the first tab stop after the editor's box"
      ).toBeFocused();
      await expect(editable, "Tab out of the editor's box did not end the editing").toHaveCount(0);
    }
  );
});

const TABBABLE =
  'a[href], area[href], button, input, select, textarea, iframe, summary, [tabindex]:not([tabindex="-1"]), [contenteditable]:not([contenteditable="false"])';

// SLOW(>=2s): opening a row's staged document editor on a tall spec, walking every Tab stop on
test("a tall staged document box makes no unnamed Tab stop @firefox", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 720, width: 1280 });
    const paragraphs = Array.from(
      { length: 40 },
      (_unused, index) =>
        `Paragraph ${index + 1}: the staged editor holds the full document inside a bounded scroll box so the surrounding row stays in view.`
    );
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A tall staged document",
        "",
        "## Problem",
        "",
        ...paragraphs.flatMap((line) => [line, ""]),
        "## Requirements",
        "",
        ":::requirement{#r-tall}",
        "A statement in a tall staged document.",
        ":::",
        "",
      ].join("\n"),
      title: "An issue with a tall staged document",
    });
    const statement = blockNodeId(await primarySlug(spec.key), "r-tall");
    await enterNode(page, spec.key, statement, "the statement", { enter: true });
    const box = nodeRow(page, statement).first().locator("[data-editor-box]");
    await expect(box, "the staged document editor box is not drawn").toBeVisible();
    await expect(
      box.locator('[contenteditable="true"]'),
      "the staged document editor box holds no editable region"
    ).toBeVisible();
    await expectRunsPast(box, "the staged document editor box", { axis: "y" });

    await page.keyboard.press("ArrowRight");
    await page.getByRole("link", { name: "Skip to content" }).focus();
    await expect(box, "moving focus outside the tree closed the staged editor").toBeVisible();

    const stops = await walkTabStops(page, { bound: 400 });
    expectNoUnnamedScrollStop({ "tall staged document box at 1280": stops });

    await patchIssue(spec.key, { status: "done" });
    const openReadOnly = async (): Promise<void> => {
      await enterNode(page, spec.key, statement, "the closed issue's statement", { enter: false });
      await page.keyboard.press("Enter");
      await expect(
        box.locator(".dispatch-doc"),
        "Enter drew no read-only document in the closed issue's statement row"
      ).toHaveAttribute("data-read-only", "true");
      await expectRunsPast(box, "the closed issue's staged document box", { axis: "y" });
    };
    await openReadOnly();
    await expect(
      box.locator(TABBABLE).filter({ visible: true }),
      "the closed issue's staged document box holds a control a reader can Tab to"
    ).toHaveCount(0);
    await expect(box).toHaveRole("region");
    await expect(box).toHaveAccessibleName(STAGED_DOCUMENT_LABEL);
    await expect(box).toHaveAttribute(KEPT_SCROLLER, "");
    await expect(
      page.getByRole("region", { exact: true, name: STAGED_DOCUMENT_LABEL }),
      "the staged document's name stands on more than one region"
    ).toHaveCount(1);

    await box.focus();
    await expect(box, "the read-only staged document box took no focus").toBeFocused();
    const scrollKeys = [
      { key: "ArrowDown", way: "down" },
      { key: "End", way: "down" },
      { key: "ArrowUp", way: "up" },
      { key: "Home", way: "up" },
    ] as const;
    for (const { key, way } of scrollKeys) {
      const before = await settledScrollTop(box);
      await page.keyboard.press(key);
      await expect(
        box,
        `${key} on the read-only staged document box moved the focus off it`
      ).toBeFocused();
      await expect(
        box,
        `${key} on the read-only staged document box closed the editing`
      ).toBeVisible();
      const scrolled = expect.poll(() => box.evaluate((node) => node.scrollTop), {
        message: `${key} on the read-only staged document box did not scroll it ${way}`,
      });
      if (way === "down") await scrolled.toBeGreaterThan(before);
      else await scrolled.toBeLessThan(before);
    }

    await openReadOnly();
    await page.getByRole("link", { name: "Skip to content" }).focus();
    await expect(box, "moving focus outside the tree closed the read-only editor").toBeVisible();

    const readOnlyStops = await walkTabStops(page, { bound: 400 });
    expectMarkedBoxIsNamedStop(
      readOnlyStops,
      "[data-editor-box]",
      "the closed issue's tall staged document box"
    );
    expectNoUnnamedScrollStop({ "closed issue's tall staged document box at 1280": readOnlyStops });
  });
});

// SLOW(>=2s): seeding a spec, closing the issue and opening a row's read-only document.
test("Down on a link in a read-only staged document that fits its box moves to the next row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedNoChildren, async (page) => {
    await page.setViewportSize({ height: 720, width: 1280 });
    const spec = await createIssue({
      force: true,
      project: PROJECT,
      spec: [
        "# A short staged document",
        "",
        "## Requirements",
        "",
        ":::requirement{#r-linked}",
        "A statement that cites [the guide](https://example.com/guide).",
        ":::",
        "",
        ":::requirement{#r-next}",
        "The statement after it.",
        ":::",
        "",
      ].join("\n"),
      title: "An issue with a short staged document",
    });
    const slug = await primarySlug(spec.key);
    const linked = blockNodeId(slug, "r-linked");
    const next = blockNodeId(slug, "r-next");

    await patchIssue(spec.key, { status: "done" });
    await gotoIssue(page, `/issues/${spec.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await focusRow(page, linked);
    await page.keyboard.press("Enter");
    const box = nodeRow(page, linked).first().locator("[data-editor-box]");
    await expect(
      box.locator(".dispatch-doc"),
      "Enter drew no read-only document in the closed issue's statement row"
    ).toHaveAttribute("data-read-only", "true");
    await expectRunsPast(box, "the closed issue's short staged document box", {
      axis: "either",
      runsPast: false,
    });
    await expect(
      box,
      "a staged document box that fits its document carries the mark of a scroller that keeps its stop"
    ).not.toHaveAttribute(KEPT_SCROLLER);

    const link = box.getByRole("link", { name: "the guide" });
    await expect(link, "the read-only document draws no link").toBeVisible();
    await link.focus();
    await expect(link, "the link in the read-only document took no focus").toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(
      nodeRow(page, next).first(),
      "Down on a link in a read-only staged document that fits its box did not move to the next row"
    ).toBeFocused();
  });
});

// SLOW(>=2s): the page draws a seeded diagram in its worker, then keys walk to it.
test("a diagram's Mermaid source line is no Tab stop of the outline, and f reaches it from its row", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "MSL", name: "A diagram's source line" });
      const issue = await createIssue({ project: "MSL", title: "A comment draws a diagram" });
      const before = await createComment(issue.key, { body: "A row above the diagram." });
      const diagram = await createComment(issue.key, {
        body: "The flow:\n\n```mermaid\ngraph TD\n  Start --> Finish\n```\n",
      });
      return { before: before.id, diagram: diagram.id, key: issue.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      const row = nodeRow(page, seeded.diagram).first();
      const line = row.locator("summary", { hasText: "Mermaid source" });
      const source = row.locator("pre", { hasText: "Start --> Finish" });
      await expect(line, "the comment's row draws no diagram").toBeVisible();

      for (const [from, what] of [
        [seeded.before, "the row above the diagram's"],
        [seeded.diagram, "the diagram's row"],
      ] as const) {
        await focusRow(page, from);
        await page.keyboard.press("Tab");
        await expect
          .poll(() => focusInside(tree(page)), { message: `Tab from ${what} stays in the outline` })
          .toBe(false);
      }

      await focusRow(page, seeded.diagram);
      await page.keyboard.press("f");
      await expect(line, "f does not reach the diagram's source line").toBeFocused();
      await page.keyboard.press("Enter");
      await expect(source, "Enter on the source line does not open the source").toBeVisible();
      await page.keyboard.press("Space");
      await expect(source, "Space on the source line does not close the source").toBeHidden();
      await expect(source, "closing the source took it off the row").toHaveCount(1);
      await expect(line, "opening and closing the source took the focus").toBeFocused();
      await page.keyboard.press("Escape");
      await expect(row, "Escape does not give the row back from its source line").toBeFocused();
    }
  );
});

// SLOW(>=2s): the page draws a seeded diagram in its worker, then keys walk to it.
test("f reaches the Mermaid source line of a decision's cell in the Spec view", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "MSC", name: "A cell's source line" });
      const issue = await createIssue({
        project: "MSC",
        spec: [
          ":::requirement{#r-flow}",
          "The flow has two steps.",
          ":::",
          "",
          "## Decisions",
          "",
          `:::decision{#d-flow shaped="${specBlockRef("MSC-1", "r-flow")}"}`,
          "### Two steps",
          "",
          "```mermaid",
          "graph TD",
          "  Start --> Finish",
          "```",
          ":::",
          "",
        ].join("\n"),
        title: "A decision draws a diagram",
      });
      expect(issue.key, "the decision shapes a statement of another issue").toBe("MSC-1");
      return { key: issue.key, statement: blockNodeId(await primarySlug(issue.key), "r-flow") };
    },
    async (page, seeded) => {
      await gotoIssue(page, presetPath(seeded.key, "spec"));
      const statement = nodeRow(page, seeded.statement).first();
      const cell = page.locator("[data-spec-cell]");
      const line = cell.locator("summary", { hasText: "Mermaid source" });
      await expect(line, "the decision's cell draws no diagram").toBeVisible();
      await expect(line, "the cell's source line is a Tab stop").toHaveAttribute("tabindex", "-1");
      await statement.focus();
      await expect(statement).toBeFocused();
      await page.keyboard.press("w");
      await expect(cell, "w does not reach the decision's cell").toBeFocused();
      await page.keyboard.press("f");
      await expect(
        cell.locator("[data-spec-whole]"),
        "f does not reach the cell's link to the whole decision"
      ).toBeFocused();
      await page.keyboard.press("f");
      await expect(line, "f does not reach the cell's source line").toBeFocused();
      await page.keyboard.press("Enter");
      await expect(
        cell.locator("pre", { hasText: "Start --> Finish" }),
        "Enter on the source line does not open the source"
      ).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(cell, "Escape does not give the cell back from its source line").toBeFocused();
    }
  );
});

// SLOW(>=2s): two loads, each drawing a diagram in the middle of eighty paragraphs.
test("a row or a cell taller than the screen keeps the Mermaid source line in hand on screen when the source opens", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "MST", name: "A tall row's source line" });
      const words = tallDiagramWords();
      const issue = await createIssue({
        project: "MST",
        spec: [
          ":::requirement{#r-flow}",
          "The flow has two steps.",
          ":::",
          "",
          "## Decisions",
          "",
          `:::decision{#d-flow shaped="${specBlockRef("MST-1", "r-flow")}"}`,
          "### Two steps",
          "",
          words,
          ":::",
          "",
        ].join("\n"),
        title: "A diagram in the middle of a long text",
      });
      expect(issue.key, "the decision shapes a statement of another issue").toBe("MST-1");
      const comment = await createComment(issue.key, { body: words });
      return { comment: comment.id, key: issue.key };
    },
    async (page, seeded) => {
      for (const { item, open, presses, ready, view, what } of [
        {
          item: nodeRow(page, seeded.comment).first(),
          open: () => page.keyboard.press("Enter"),
          presses: ["f"],
          ready: () => Promise.resolve(),
          view: "conversation",
          what: "the comment's row",
        },
        {
          item: page.locator("[data-spec-cell]"),
          open: async (line: Locator) => {
            await line.evaluate((summary) => summary.parentElement?.setAttribute("open", ""));
          },
          presses: ["f", "f"],
          ready: async (line: Locator) => {
            await line.hover();
            await page.mouse.wheel(0, 20);
            await nextFrames(page);
          },
          view: "spec",
          what: "the decision's cell",
        },
      ] as const) {
        await gotoIssue(page, presetPath(seeded.key, view));
        const line = item.locator("summary", { hasText: "Mermaid source" });
        await expect(line, `${what} draws no diagram`).toBeVisible();
        await item.focus();
        await expect(item).toBeFocused();
        for (const key of presses) await page.keyboard.press(key);
        await expect(line, `f does not reach the source line of ${what}`).toBeFocused();
        await expect(line, `f leaves the source line of ${what} off screen`).toBeInViewport();
        expect(
          (await item.boundingBox())?.height ?? 0,
          `${what} is no taller than the window, so it proves nothing`
        ).toBeGreaterThan(DESKTOP.height);
        await ready(line);
        const before = (await line.boundingBox())?.y ?? Number.NaN;
        await open(line);
        await expect(item.locator("pre", { hasText: "Start --> Finish" })).toBeVisible();
        await nextFrames(page);
        await expect(
          line,
          `opening the source scrolls ${what} away from its line`
        ).toBeInViewport();
        const after = (await line.boundingBox())?.y ?? Number.NaN;
        expect(
          Math.abs(after - before),
          `opening the source moves the line of ${what} from ${before} to ${after} px from the top of the window`
        ).toBeLessThanOrEqual(4);
      }
    }
  );
});

function tallDiagramWords(): string {
  const paragraphs = (where: string) =>
    Array.from({ length: 40 }, (_unused, at) => `Paragraph ${at + 1} ${where} the diagram.`);
  return [
    ...paragraphs("above"),
    "```mermaid\ngraph TD\n  Start --> Finish\n```",
    ...paragraphs("below"),
  ].join("\n\n");
}

// SLOW(>=2s): one load drawing a diagram in the middle of eighty paragraphs.
test("a row taller than the screen whose Mermaid source line in hand the reader scrolled away from shows its top, not the line, when it changes height", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "MSA", name: "A tall row read from its top" });
      const issue = await createIssue({
        project: "MSA",
        title: "A diagram in the middle of a long text",
      });
      const comment = await createComment(issue.key, { body: tallDiagramWords() });
      return { comment: comment.id, key: issue.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, presetPath(seeded.key, "conversation"));
      const item = nodeRow(page, seeded.comment).first();
      const line = item.locator("summary", { hasText: "Mermaid source" });
      await expect(line, "the comment's row draws no diagram").toBeVisible();
      await item.focus();
      await page.keyboard.press("f");
      await expect(line, "f does not reach the source line").toBeFocused();
      const start = await line.boundingBox();
      if (start === null) throw new Error("the source line has no box");
      await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
      await page.mouse.wheel(0, start.y + start.height + 50);
      await expect
        .poll(
          async () => {
            const box = await line.boundingBox();
            return box === null ? Number.NaN : box.y + box.height;
          },
          { message: "the wheel left part of the source line in the window" }
        )
        .toBeLessThan(0);
      await nextFrames(page);
      const before = await item.boundingBox();
      if (before === null) throw new Error("the row has no box before its source opens");
      expect(
        before.y,
        "the row's top is in the window before its source opens, so the move below proves nothing"
      ).toBeLessThan(0);
      await line.evaluate((summary) => summary.parentElement?.setAttribute("open", ""));
      await expect(item.locator("pre", { hasText: "Start --> Finish" })).toBeAttached();
      await nextFrames(page);
      await nextFrames(page);
      const after = await item.boundingBox();
      if (after === null) throw new Error("the row has no box after its source opened");
      expect(after.height, "the open source did not make the row higher").toBeGreaterThan(
        before.height
      );
      await expect(
        line,
        "the row's change of height took the page to the source line the reader scrolled away from"
      ).not.toBeInViewport();
      expect(
        after.y,
        "the row's change of height left its top above the window"
      ).toBeGreaterThanOrEqual(0);
      expect(after.y, "the row's change of height left its top below the window").toBeLessThan(
        DESKTOP.height
      );
    }
  );
});

// SLOW(>=2s): a view chord is held across a parent-link removal delivered by the live feed.
test("a held Conversation chord yields after the reader moves to a parent link that a live update removes @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "VCH", name: "A delayed view chord" });
      const parent = await createIssue({ project: "VCH", title: "The reader's later place" });
      const issue = await createIssue({
        parent: parent.key,
        project: "VCH",
        title: "Conversation waits for its frame",
      });
      await createComment(issue.key, { body: "A row for the chord to reach." });
      return { key: issue.key, parent: parent.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      await expect(
        page.locator("[data-dashboard]"),
        "the opening issue view is Dashboard"
      ).toBeVisible();
      await openDetails(page);
      await detailsClose(page).focus();
      await expect(detailsClose(page)).toBeFocused();
      await nextFrames(page);
      await holdFrames(page);
      try {
        await page.keyboard.press("t");
        await page.keyboard.press("c");
        await expect(page).toHaveURL(`/issues/${seeded.key}/conversation`);
        expect(await heldFrameCount(page), "the view chord queued no held frame").toBeGreaterThan(
          0
        );
        const parent = detailsRow(page, "Parent").getByRole("link", {
          exact: true,
          name: seeded.parent,
        });
        await parent.focus();
        await expect(parent).toBeFocused();
        await page.keyboard.press("Shift");
        await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parent);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await releaseFrames(page);
        await nextFrames(page);
        await expectStillOnBody(page, offsets, before, "the expired Conversation chord resumed");
      } finally {
        await releaseFrames(page);
      }
    }
  );
});

test("PROBE docked Details takes the tree's Escape and stores shut", async ({ browser }) => {
  const { context, page } = await openTree(browser);
  try {
    await expectTreeDrawn(page);
    const order = await visibleIds(page);
    await focusRow(page, order[0] ?? "");
    const shell = page.getByTestId("desktop-margin-shell");
    const before = { details: await shell.isVisible(), row: await focusedRow(page) };
    await page.keyboard.press("Escape");
    await nextFrames(page);
    const after = {
      details: await shell.isVisible(),
      row: await focusedRow(page),
      stored: await page.evaluate(() => window.localStorage.getItem("dispatch.issue.drawer:alice")),
    };
    expect({ after, before }).toEqual({
      after: { details: false, row: order[0], stored: "shut" },
      before: { details: true, row: order[0] },
    });
  } finally {
    await context.close();
  }
});

test("PROBE control: with Details shut on load, Escape on a row leaves the tree", async ({
  browser,
}) => {
  const { context, page } = await openTree(browser, (opened) =>
    opened.context().addInitScript(() => {
      window.localStorage.setItem("dispatch.issue.drawer:alice", "shut");
    })
  );
  try {
    await expectTreeDrawn(page);
    const order = await visibleIds(page);
    await focusRow(page, order[0] ?? "");
    await page.keyboard.press("Escape");
    await nextFrames(page);
    expect(await focusedRow(page), "with Details shut, Escape did not leave the tree").toBeNull();
  } finally {
    await context.close();
  }
});

test("PROBE widths beside docked Details", async ({ browser }) => {
  const { context, page, seeded } = await openTree(browser);
  try {
    const out: Record<string, unknown> = {};
    for (const width of [1440, 1280]) {
      for (const shut of [false, true]) {
        await page.setViewportSize({ height: 900, width });
        if (shut) {
          const close = page.getByTestId("details-close");
          if (await close.isVisible()) await close.click();
        } else {
          await page.evaluate(() => window.localStorage.removeItem("dispatch.issue.drawer:alice"));
        }
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectOpeningLanded(page);
        await nextFrames(page);
        out[`${width}${shut ? " shut" : " open"}`] = await page.evaluate(() => {
          const w = (selector: string) =>
            Math.round(document.querySelector(selector)?.getBoundingClientRect().width ?? -1);
          const shell = document.querySelector('[data-testid="desktop-margin-shell"]');
          return {
            body: w("[data-issue-body]"),
            column: w('[data-testid="issue-column"]'),
            contents: w('[data-testid="issue-contents"]'),
            details: shell instanceof HTMLElement && !shell.hidden ? w('[data-testid="desktop-margin-shell"]') : 0,
            tree: w('[role="tree"]'),
          };
        });
      }
    }
    expect(out).toEqual({});
  } finally {
    await context.close();
  }
});
