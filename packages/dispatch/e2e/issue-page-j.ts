import { expect, type Locator, type Page } from "@playwright/test";

import { cutMayEndAfter, drawnLine, firstLineOf } from "../web/src/features/issue-page/first-line";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createComment, createIssue, createProject, editArtifact, getArtifact } from "./api";
import { PROJECT } from "./issue-layout-seed-support";
import { requirementBlockId, specDocument } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";
import { DESKTOP } from "./issue-page-g";
import { onScreen, openPreset } from "./issue-page-i";
import { settledScrollTop } from "./mermaid-helpers";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/**
 * How the Spec view's rows read the new issue page's Spec view and its Contents slot
 * (`e2e/issue-page-j.e2e.ts`): the readers that `e2e/issue-page.ts` (the page's root and its
 * frame), `e2e/issue-page-g.ts` (one node's row, and the tree as rows) and `e2e/issue-page-i.ts`
 * (the outline) do not hold, and the seeds of the view's own.
 *
 * What the Spec view and the Contents slot draw, beyond what those files name:
 *
 * - **The issue's three sentences** `[data-testid="issue-three-things"]`, each an `li` whose
 *   label is `[data-page-chrome]` and whose sentence is `[data-author-text]`: In short, in the
 *   Contents pane where it stands, and else above the view's first row, the Spec view's first
 *   group (dispatch://INFRA-6968's design part 3.2).
 * - **The two rows under them**, one `button[data-brief-row="plan" | "verification"]` each, named
 *   by its label alone, with what it counts in `[data-brief-counts]`: the Plan control's count and
 *   noun, or the number of checks and its noun `[data-brief-total]` and, for each state that
 *   holds one, `[data-brief-state="<state>"]` with its shape, count and word.
 * - **The Contents list**, one `[data-contents-entry="<node id>"]` per entry, its line
 *   `[data-contents-line]`, and above it the toggle named `CONTROL_LABELS.focus_branch`.
 * - **The Spec view** `[data-spec-body]` (design part 5.2): its header `[data-view-header]`, which
 *   counts the statements and each state `[data-spec-state-count="<mark>"]`, its tree
 *   `[data-spec-tree]`, one `[data-spec-group]` per parent, its statements
 *   `[data-spec-statement]` (`data-spec-mark`), each at the column's whole width with its state
 *   and the link to its checks `[data-spec-checks]`, where a check serves it, and under it one
 *   line `[data-decision-line]` (`data-said`) for each decision that shaped it: the question it
 *   answers `[data-spec-question]`, the quote `[data-spec-quote]`, the link to the whole of it
 *   `[data-spec-whole]`, and `[data-spec-changed-since]` where the statement changed after its
 *   tie; "No decision" `[data-spec-no-decision]` at a statement's end where others have one.
 */

// ---------------------------------------------------------------------------------------------
// The seed.
// ---------------------------------------------------------------------------------------------

/** One issue of `seedChildWithSpec`: its key, its spec's slug, and the block ids of the
 *  statements its spec holds, in document order. */
export interface IssueWithSpec {
  readonly key: string;
  readonly requirements: readonly string[];
  readonly specSlug: string;
}

export interface ChildWithSpecSeed {
  readonly child: IssueWithSpec;
  readonly parent: IssueWithSpec;
}

/** A statement of a seeded spec: one `requirement` block. */
export function statementBlock(id: string, words: string): string {
  return `:::requirement{#${id}}\n${words}\n:::`;
}

/** The slug of the spec `createIssue` made for an issue, by its artifact's id. */
async function specSlugOf(artifactId: string): Promise<string> {
  if (artifactId === "") throw new Error("the seeded issue holds no spec");
  return (await getArtifact(artifactId)).slug;
}

/**
 * A parent and its child, each with a spec of its own, in the project the issue-layout seeds
 * make: the parent's summary and its two statements, then the child's summary and its two
 * statements, each in words of its own. The child's Spec view draws its own two statements and
 * none of its parent's (R6; `useIssueTree.ts` reads the issue's own coverage).
 * `e2e/issue-layout-seed.ts`'s seeds give a parent no spec, so none of them can show that. An
 * issue created under an ancestor whose spec holds a statement may hold none of its own
 * (`REQUIREMENT_BELONGS_TO_ANCESTOR`), so the child is created while its parent's spec holds its
 * summary alone, and the parent's two statements are written after the summary once the child
 * stands.
 */
export async function seedChildWithSpec(): Promise<ChildWithSpecSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const parentRequirements = ["r-parent-1", "r-parent-2"] as const;
  const parentSummary = "summary";
  const parent = await createIssue({
    force: true,
    project: PROJECT,
    spec:
      `:::callout{#${parentSummary} title="What this issue is"}\n` +
      "Every part of the spring release ships together.\n:::\n",
    title: "The spring release ships as one",
  });
  const childRequirements = ["r-child-1", "r-child-2"] as const;
  const child = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    spec: `${[
      ':::callout{#summary title="What this issue is"}\n' +
        "The release notes ship with the release. They name every change a customer sees. " +
        "Each change links the pull request that made it.\n:::",
      statementBlock(childRequirements[0], "The notes list each change under the part it changed."),
      statementBlock(childRequirements[1], "The notes are published an hour before the release."),
    ].join("\n\n")}\n`,
    title: "The release notes ship with the spring release",
  });
  const parentStatements = [
    statementBlock(parentRequirements[0], "The release ships on one day for every customer."),
    statementBlock(parentRequirements[1], "The release can be rolled back within ten minutes."),
  ].join("\n\n");
  await editArtifact(parent.primary_artifact_id, {
    ops: [{ after: `block:${parentSummary}`, markdown: parentStatements, op: "insert" }],
  });
  return {
    child: {
      key: child.key,
      requirements: childRequirements,
      specSlug: await specSlugOf(child.primary_artifact_id),
    },
    parent: {
      key: parent.key,
      requirements: parentRequirements,
      specSlug: await specSlugOf(parent.primary_artifact_id),
    },
  };
}

/** The issue of `seedTallSpec`: its key, its spec's artifact id and slug, the block ids of the
 *  statements its spec holds, in document order, and the id of its one comment. */
export interface TallSpecSeed extends IssueWithSpec {
  readonly commentId: string;
  readonly specArtifactId: string;
}

/**
 * One issue whose spec holds sixty statements (`specDocument`), so that the Spec view's
 * statements alone stand well past one screen at 1440 by 900, and one comment on the issue
 * itself, which answers no other and is anchored to nothing, in the project the issue-layout
 * seeds make. Each statement's words are a sentence or two (`requirementText`), on a row at least
 * 30 px tall: one line of words, 24 px, with 3 px above and below it (`SpecFilterBody.tsx`'s
 * `Statement`). So sixty rows stand at least 1,800 px tall, twice the screen's height, below the
 * view's legend and column heads. A row that lands on a row of the view below the first screen
 * reads it: the file's other seeds draw too few statements to put a row below the screen.
 */
export async function seedTallSpec(): Promise<TallSpecSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const count = 60;
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: count, summary: false }),
    title: "The Spec view draws a spec longer than one screen",
  });
  const comment = await createComment(issue.key, {
    body: "Does every requirement of the redesign need a row of its own?",
  });
  return {
    commentId: comment.id,
    key: issue.key,
    requirements: Array.from({ length: count }, (_, index) => requirementBlockId(index + 1)),
    specArtifactId: issue.primary_artifact_id,
    specSlug: await specSlugOf(issue.primary_artifact_id),
  };
}

/**
 * `seedTallSpec`'s issue with one block more in its spec, after its third statement: the
 * statement `block` writes once the issue stands, one `statementBlock`. A seed for `phase`.
 */
export function seedStatement(
  block: (seeded: TallSpecSeed) => string
): () => Promise<TallSpecSeed> {
  return async () => {
    const seeded = await seedTallSpec();
    await editArtifact(seeded.specArtifactId, {
      ops: [{ after: `block:${requirementBlockId(3)}`, markdown: block(seeded), op: "insert" }],
    });
    return seeded;
  };
}

// ---------------------------------------------------------------------------------------------
// The readers.
// ---------------------------------------------------------------------------------------------

/** The issue's three sentences under "In short", wherever the reader sees them: in the pane, or
 *  above the view's first row. The In short of a pane hidden under a view that draws none, which
 *  stays in the document once the pane has stood (`contents-frame.tsx`), is none of them. */
export function threeThings(page: Page): Locator {
  return page.getByTestId("issue-three-things").filter({ visible: true });
}

/** One of the two rows under the sentences in `scope`: the button that turns the Plan filter on
 *  or the one that turns the Verification filter on. */
export function briefRow(scope: Locator | Page, filter: "plan" | "verification"): Locator {
  return scope.locator(`[data-brief-row="${filter}"]`);
}

/** What the second row draws under its label: the number of checks with its noun, then each
 *  state that holds a check, in the order they are drawn. */
export interface ChecksDrawn {
  readonly states: readonly {
    readonly count: string;
    readonly shape: string | null;
    readonly state: string | null;
    readonly word: string;
  }[];
  readonly total: string;
}

/** The checks `row`, the second row under the sentences, counts. */
export function checksDrawn(row: Locator): Promise<ChecksDrawn> {
  return row.evaluate((element) => ({
    states: [...element.querySelectorAll("[data-brief-state]")].map((part) => ({
      count: part.querySelector("[data-author-text]")?.textContent?.trim() ?? "",
      shape: part.querySelector("svg")?.getAttribute("data-glyph") ?? null,
      state: part.getAttribute("data-brief-state"),
      word: part.querySelector("[data-page-chrome]")?.textContent?.trim() ?? "",
    })),
    total: (element.querySelector("[data-brief-total]")?.textContent ?? "").trim(),
  }));
}

/** The author named inside `scope`, where the page names one. */
export function rowAuthor(scope: Locator): Locator {
  return scope.locator("[data-node-author]");
}

/** The rows of the Contents list, wherever it is drawn: the pane, or the Outline sheet. */
export function drawnContentsEntries(scope: Locator): Locator {
  return scope.locator("[data-contents-entry]");
}

/** The Focus branch toggle above the Contents list in `scope`. */
export function focusBranchControl(scope: Locator): Locator {
  return scope.getByRole("button", { exact: true, name: CONTROL_LABELS.focus_branch });
}

/**
 * Where the page may cut `line` short of its end to a row's width (design part 3.2): right after
 * each segment of it by `Intl.Segmenter`'s word granularity (UAX #29) that a cut may end after
 * (`cutMayEndAfter`), so a mark the cut drops - a separator, an opening bracket or quote - stands
 * between the cut and the next word, and a space need not follow the cut.
 */
export function wordCutEnds(line: string): number[] {
  const ends: number[] = [];
  for (const { index, segment } of new Intl.Segmenter(undefined, { granularity: "word" }).segment(
    line
  )) {
    const end = index + segment.length;
    if (end < line.length && cutMayEndAfter(line, index, segment)) ends.push(end);
  }
  return ends;
}

/**
 * What is wrong with the line a Contents entry draws of `text`, read from the browser's own
 * layout in the face the page draws in now: the line must fit the box the entry leaves it, and
 * must hold the next word of `text`'s first line too wherever that word and the ellipsis fit
 * there (R1's first-line rule, cut at a word to the entry's width). The next word is the page's
 * next cut (`wordCutEnds`), past any mark the cut drops, laid out as the page would draw it: the
 * first line to that word and "…", or the whole first line as drawn (`drawnLine`). Empty where
 * the line is the right one.
 */
export function contentsLineFaults(entry: Locator, text: string): Promise<string[]> {
  const first = firstLineOf(text);
  const cuts = [
    ...wordCutEnds(first.line).map((end) => ({ drawn: `${first.line.slice(0, end)}…`, end })),
    { drawn: drawnLine(first), end: first.line.length },
  ];
  return entry.evaluate(
    (element, { cuts, line: whole }) => {
      const line = element.querySelector<HTMLElement>("[data-contents-line]");
      if (line === null) return ["the entry draws no line"];
      const shown = line.textContent ?? "";
      const words = shown.endsWith("…") ? shown.slice(0, -1) : shown;
      if (!whole.startsWith(words)) {
        return [`the entry draws "${shown}", which "${whole}" does not begin with`];
      }
      const room = line.getBoundingClientRect().width;
      const drawn = document.createRange();
      drawn.selectNodeContents(line);
      const width = drawn.getBoundingClientRect().width;
      const faults: string[] = [];
      if (width > room + 1) {
        faults.push(`"${shown}" is ${width.toFixed(1)} px, past its ${room.toFixed(1)} px box`);
      }
      const next = cuts.find((cut) => cut.end > words.length);
      if (next === undefined) return faults;
      // The longer cut, laid out beside the line in the same face and size.
      const probe = line.cloneNode(false) as HTMLElement;
      probe.textContent = next.drawn;
      probe.style.cssText =
        "position: absolute; visibility: hidden; flex: none; width: auto; white-space: nowrap";
      line.after(probe);
      const longer = probe.getBoundingClientRect().width;
      probe.remove();
      if (longer <= room - 2) {
        faults.push(
          `"${shown}" leaves out "${whole.slice(words.length, next.end).trim()}", though "${next.drawn}" is ${longer.toFixed(1)} px, inside its ${room.toFixed(1)} px box`
        );
      }
      return faults;
    },
    { cuts, line: first.line }
  );
}

/** One decision's line under a statement of the Spec view (dispatch://INFRA-6968's design part
 *  5.2): whose words it draws (`data-said`) and its drawn text. */
export interface DecisionLine {
  readonly said: string | null;
  readonly text: string;
}

/** The decisions' lines under each statement of the Spec view, by statement id, in the order they
 *  are drawn; an empty list for a statement that draws none. */
export function decisionLines(page: Page): Promise<Record<string, DecisionLine[]>> {
  return page.evaluate(() =>
    Object.fromEntries(
      [...document.querySelectorAll("[data-spec-statement]")].map((row) => [
        row.getAttribute("data-node-id") ?? "",
        [...row.querySelectorAll("[data-decision-line]")].map((line) => ({
          said: line.getAttribute("data-said"),
          text: (line.querySelector("[data-spec-line]")?.textContent ?? "")
            .replace(/\s+/g, " ")
            .trim(),
        })),
      ])
    )
  );
}

/** Where a box of the page is, in the viewport's pixels. */
export interface SpecBox {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
}

/** The text of each `[data-page-chrome]` element inside `scope`, which is the page's own words,
 *  with what a nested `[data-author-text]` holds left out: a person's or an agent's words inside
 *  the page's own, such as the count in "more · 180 words", are theirs (R7). */
export function ownWords(scope: Locator): Promise<string[]> {
  return scope.locator("[data-page-chrome]").evaluateAll((elements) =>
    elements.map((element) => {
      const own = element.cloneNode(true) as Element;
      for (const theirs of own.querySelectorAll("[data-author-text]")) theirs.replaceWith(" ");
      return own.textContent ?? "";
    })
  );
}

/** Fails unless `target`, the element an address landed on, comes to stand on screen as
 *  `onScreen` reads it: clear of what stays at the top of the screen and above the box that stays
 *  at its foot. Each try that finds it off screen reads where it stands: its top and bottom, the
 *  viewport's height, how tall the page is and how far it is scrolled. A failure names `what`
 *  landed there and those figures as the last try read them, which together say where an element
 *  that left the screen went. */
export async function expectOnScreen(target: Locator, what: string): Promise<void> {
  await expect
    .poll(
      async () => {
        if (await onScreen(target)) return "on screen";
        if ((await target.count()) === 0) return `${what} draws no focused element`;
        const at = await target.first().evaluate((element) => {
          const box = element.getBoundingClientRect();
          return {
            bottom: box.bottom,
            height: window.innerHeight,
            scrollHeight: document.documentElement.scrollHeight,
            scrollY: window.scrollY,
            top: box.top,
          };
        });
        return `${what}: the focused element stands from ${at.top} px to ${at.bottom} px in a viewport ${at.height} px tall, on a page ${at.scrollHeight} px tall scrolled ${at.scrollY} px, not on screen`;
      },
      { message: `${what} leaves the focused element off screen` }
    )
    .toBe("on screen");
}

// ---------------------------------------------------------------------------------------------
// Moves.
// ---------------------------------------------------------------------------------------------

/** Opens the Spec view of `seeded` at 1440 by 900 and waits until its first load has settled;
 *  the row of its statement `blockId`, whether the view draws it or not. */
export async function openSpecStatement(
  page: Page,
  seeded: IssueWithSpec,
  blockId: string
): Promise<Locator> {
  await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
  const body = issuePage(page).locator("[data-spec-body]");
  const traffic = watchApiRequests(page);
  await openPreset(page, seeded.key, "spec");
  await expectLoadSettled(traffic);
  return body.locator(
    `[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, blockId)}"]`
  );
}

/** A turn of the wheel by `deltaY` px with the mouse at the screen's middle, which returns once
 *  the page has moved and stopped moving. */
async function turnWheel(page: Page, deltaY: number): Promise<void> {
  const wheelAt = await settledScrollTop(page);
  await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
  await page.mouse.wheel(0, deltaY);
  await expect
    .poll(() => settledScrollTop(page), { message: "the wheel does not scroll the page" })
    .not.toBe(wheelAt);
}

/**
 * A turn of the wheel, the reader's own act, by `statement`'s top and 200 px more, which stands
 * that top 200 px above the screen; its failure calls `statement` the long statement, which is
 * the one a row seeds for this. Returns the statement's box and the bottom of what stays at the
 * top of the screen over the view - the view row and the heading line under it (dispatch://
 * INFRA-6968's design part 3) - each read once the page has stopped moving.
 */
export async function wheelPastTop(
  page: Page,
  statement: Locator
): Promise<{ box: Omit<SpecBox, "right">; stuckBottom: number }> {
  const top = await statement.evaluate((row) => row.getBoundingClientRect().top);
  await turnWheel(page, top + 200);
  const box = await statement.evaluate((row) => {
    const { bottom, left, top: rowTop, width } = row.getBoundingClientRect();
    return { bottom, left, top: rowTop, width };
  });
  expect(box.top, "after the wheel the long statement's top is not above the screen").toBeLessThan(
    0
  );
  const stuckBottom = await page.evaluate(() =>
    Math.max(
      0,
      ...[...document.querySelectorAll("[data-filter-row], [data-heading-line]")].map(
        (stuck) => stuck.getBoundingClientRect().bottom
      )
    )
  );
  return { box, stuckBottom };
}

/** The page's record of a press, which `recordTheDrag` writes on the window and `theDrag` reads. */
interface DragRecord {
  readonly entries: string[];
}

declare global {
  interface Window {
    theDrag?: DragRecord;
  }
}

/**
 * Records from now on, for a failure to say what a press over `statement`'s words did: each
 * mousedown, mouseup, click, selectstart, focusin and focusout, heard on the window after the page
 * has answered it, with its target and whether its default was prevented; each change of the
 * selection; each scroll of the page; and each change inside the statement (nodes added or
 * removed, text written, an attribute of the editor's set). Each entry says whether the
 * selection is collapsed then, whether its anchor is in the statement and still in the page, what
 * holds the focus, the page's scroll and the view row's height. At most 120 entries are kept.
 */
export function recordTheDrag(statement: Locator): Promise<void> {
  return statement.evaluate((row) => {
    const record: DragRecord = { entries: [] };
    window.theDrag = record;
    const start = performance.now();
    const named = (node: EventTarget | Node | null): string => {
      if (!(node instanceof Element)) return node instanceof Node ? node.nodeName : "none";
      const id = node.getAttribute("data-node-id") ?? node.getAttribute("data-testid");
      return `${node.tagName.toLowerCase()}${id === null ? "" : `[${id}]`}`;
    };
    const note = (what: string): void => {
      if (record.entries.length >= 120) return;
      const selection = document.getSelection();
      const anchor = selection?.anchorNode ?? null;
      const viewRow = document.querySelector("[data-issue-page] [data-filter-row]");
      record.entries.push(
        `${Math.round(performance.now() - start)}ms ${what} collapsed=${selection?.isCollapsed ?? "none"} ` +
          `anchorIn=${anchor !== null && row.contains(anchor)} anchorLive=${anchor?.isConnected ?? "none"} ` +
          `focus=${named(document.activeElement)} scroll=${window.scrollY} ` +
          `viewRow=${viewRow?.getBoundingClientRect().height ?? "none"}`
      );
    };
    for (const type of ["mousedown", "mouseup", "click", "selectstart", "focusin", "focusout"]) {
      window.addEventListener(type, (event) =>
        note(`${type} on ${named(event.target)} prevented=${event.defaultPrevented}`)
      );
    }
    document.addEventListener("selectionchange", () => note("selectionchange"));
    window.addEventListener("scroll", () => note("scroll"));
    new MutationObserver((changes) => {
      for (const change of changes) {
        note(
          `${change.type} in ${named(change.target)} +${change.addedNodes.length} -${change.removedNodes.length}${change.attributeName === null ? "" : ` ${change.attributeName}`}`
        );
      }
    }).observe(row, {
      attributeFilter: ["contenteditable", "style"],
      characterData: true,
      childList: true,
      subtree: true,
    });
  });
}

/** What `recordTheDrag` recorded, as one line. */
export function theDrag(page: Page): Promise<string> {
  return page.evaluate(() => (window.theDrag?.entries ?? []).join("; "));
}
