/** The graph excerpts of the task-comment drawing rows: the cuts a read of the reference graph
 *  (`GET /api/v1/references`) answers beside each edge, with the tree the server read each into,
 *  and the surfaces that draw them - the Referenced by list (`ReferencedBy.tsx`'s `Excerpt`: a
 *  clamped `MarkdownPreview`, and a `MarkdownBody` for an excerpt short enough to show whole or
 *  once the reader opens it) and the `[[` picker's block rows (`useRefPicker`'s `blockRows`, drawn
 *  through `PlainText`) - and the start of an answer an ask hit draws in the search palette
 *  (`AskHitStatus`). Each surface draws an excerpt with the empty cut (`EMPTY_CUT`), so what hides
 *  a task form's comment there is the server leaving it out of the excerpt's tree
 *  (`graph_excerpt_comments.go`), decided on the cut where a whole line of it closes the comment's
 *  paragraph and on the text it was cut from otherwise.
 *
 *  Three kinds of excerpt are seeded:
 *
 *  - a document block's stored cut: a project document whose paragraphs each cite the target
 *    document, so the target's Referenced by list and the document's picker parts list each
 *    paragraph's block, whose stored cut the authenticated test hook
 *    `POST /api/v1/artifacts/{id}/_test/block-cut` (`api/block_cut_hook.go`) sets on Dispatch A's
 *    own port, with the text the server reads it against (the block's latest recorded text and
 *    its SHA-256), with no text (the block keeps the one it was indexed with), or with every
 *    recorded text deleted (`text_gone`);
 *  - a comment block's stored cut: a comment whose one top-level block holds a task form and a
 *    citation of the target, read in the body mode (`pmdoc.DisplayBody`), which leaves every HTML
 *    comment out on either build;
 *  - an item's head, which the read cuts from the item's own text: an ask opened on the target
 *    document, listed by its question's first 240 runes (`excerptRunes`, `refs/heads.go`).
 *
 *  The server logs each graph excerpt whose cut holds `<!-- -->` and each cause by which one kept
 *  the comment with no whole text to decide it (`logExcerptComments`); no row here reads that log,
 *  which is the stack's stderr. Each row records instead, for every excerpt of every read it made,
 *  the event the server owes and when the read started (`loggedEvents`), for whoever holds the
 *  stack's log to match. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { treeHead } from "../../web/src/features/refs/tree-fragment";
import {
  answerAsk,
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
} from "../api";
import { blockId } from "../editor";
import { commentField, openFresh } from "../ref-picker";
import { RENDERED_BODY } from "../reference-surfaces";
import { settledValue } from "../settled";
import { expect, type Locator, type Page } from "../test";
import { textOf } from "../witness/step-edits";
import {
  answerHeadCutFixture,
  codeFormFixture,
  type DrawingFixture,
  formFixtures,
  itemHeadCutFixture,
  slicedFixture,
  wordsAfterFixture,
} from "./fixtures";
import { expectCompleted, openSearch, type RenderMode, renderMode, searchOption } from "./mounts";
import type { ProbedFunction } from "./paint-probes";
import { asker, type Carried, commentsShown, expectConsumed, PROJECT, paintInputs } from "./rows";
import { postHookOnA } from "./seed";
import { formOf, shownText, type WatchedAnswers } from "./surfaces";
import { COMMENT, type FormInput, htmlOccurrences } from "./trees";

/** The longest cut the server stores of a document block's text, in runes (`BlockExcerptRunes`,
 *  `refs/heads.go`): a long block's stored cut is its first this many. */
const BLOCK_EXCERPT_RUNES = 480;

/** How many characters of an answer's text an ask hit draws (`ANSWER_PREVIEW_CHARS`,
 *  `AskHitStatus.tsx`), which cuts the answer's tree (`treeHead`). */
const ANSWER_PREVIEW_CHARS = 280;

/** The two lines the server logs of a graph excerpt (`graphExcerptCommentEvent` and
 *  `graphExcerptMissEvent`, `graph_excerpt_comments.go`), each a `log/slog` message. */
const GRAPH_EXCERPT_COMMENT_EVENT =
  "dispatch: a graph excerpt's cut holds the task form's empty comment";
const GRAPH_EXCERPT_MISS_EVENT =
  "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it";

/** The cause a miss is logged with (`graphExcerptMissGone`, `graphExcerptMissNoProof`), or null
 *  for an excerpt that misses nothing. */
export type MissCause = "gone source" | "no proven whole text" | null;

/** One node of a graph read, as far as these rows read it. */
interface ReadNode {
  readonly kind?: string;
  readonly id?: string;
  readonly block_id?: string;
  readonly parent?: { readonly kind?: string; readonly id?: string } | null;
}

/** One graph excerpt a row seeds: what it is cut from, the task it holds, whether the head leaves
 *  that task's comment out of its tree, and what the server logs of it. */
export interface SeededExcerpt {
  readonly name: string;
  readonly source: "document block" | "comment block" | "item head";
  readonly fixture: DrawingFixture;
  /** The task the excerpt holds: its state, and the block after its comment where the cut keeps
   *  it (`expectBoxAndBlock`, `markerAbsence`). */
  readonly form: FormInput;
  /** Whether the head's tree leaves the comment out. */
  readonly hidden: boolean;
  readonly cause: MissCause;
  /** Whether the Referenced by list clamps it: more than three lines or 240 characters
   *  (`CLAMP_LINES`, `CLAMP_CHARACTERS`). */
  readonly clamped: boolean;
  /** The excerpt's text the reads must answer: the stored cut byte for byte, or for an item's
   *  head the start of the item's text it is. */
  readonly text: (text: string) => boolean;
  /** Whether a node of a read is this excerpt's. */
  readonly is: (node: ReadNode) => boolean;
  /** The excerpt's rows in the Referenced by list `panel`. */
  readonly rows: (panel: Locator) => Locator;
}

/** A project document a row lists excerpts under: its id, slug, page and address. */
export interface ExcerptTarget {
  readonly id: string;
  readonly slug: string;
  readonly path: string;
  readonly address: string;
}

/** A project document whose blocks each cite a target and hold a cut the hook stored: the word
 *  its text holds, which the picker finds it by, and its excerpts, each with its block's id. */
export interface CitingDocument {
  readonly id: string;
  readonly slug: string;
  readonly word: string;
  readonly excerpts: readonly (SeededExcerpt & { readonly blockId: string })[];
}

/** One cut the hook stores for a block of a citing document. */
interface StoredCut {
  readonly name: string;
  readonly fixture: DrawingFixture;
  readonly excerpt: string;
  /** The block's latest recorded text, written with its SHA-256; absent, the block keeps the
   *  text it was indexed with. */
  readonly text?: string;
  /** Whether every text recorded of the block is deleted. */
  readonly gone?: boolean;
  readonly form: FormInput;
  readonly hidden: boolean;
  readonly cause: MissCause;
  readonly clamped: boolean;
}

/** `fixture`'s bytes up to the end of its first `<!-- -->`: a cut right after the comment. */
function cutAfterComment(fixture: DrawingFixture): string {
  const at = fixture.markdown.indexOf(COMMENT);
  if (at < 0) throw new Error(`${fixture.name} holds no ${COMMENT}`);
  return fixture.markdown.slice(0, at + COMMENT.length);
}

/** `fixture`'s task with the block after its comment, or with none where the cut drops it. */
function formWith(fixture: DrawingFixture, block: boolean): FormInput {
  const form = formOf(fixture);
  return block ? form : { ...form, block: null };
}

/** The Referenced by list a page draws (`ReferencedBy`). */
export function referencedByPanel(page: Page): Locator {
  return page.getByRole("region", { name: "Referenced by" });
}

/** The cards of `panel`, one for each citing source. */
function cards(panel: Locator): Locator {
  return panel.locator(":scope > ul > li");
}

/** The rows of `card`, one for each edge of its source. */
function rowsOf(card: Locator): Locator {
  return card.locator(":scope > ul > li");
}

async function seedTarget(name: string): Promise<ExcerptTarget> {
  const { artifact } = await createProjectDocument(PROJECT, { content: "", name });
  return {
    address: `dispatch://${PROJECT}/artifact/${artifact.slug}`,
    id: artifact.id,
    path: `/projects/${PROJECT}/documents/${artifact.slug}`,
    slug: artifact.slug,
  };
}

/** A project document of one paragraph for each cut, each citing `target` and holding `word`,
 *  and each paragraph's block given its cut by the hook. */
async function seedCitingDocument(
  word: string,
  target: ExcerptTarget,
  cuts: readonly StoredCut[]
): Promise<CitingDocument> {
  const paragraphs = cuts.map((_, index) => `Cut ${index + 1} of ${word} cites ${target.address}.`);
  const { artifact } = await createProjectDocument(PROJECT, {
    content: `${paragraphs.join("\n\n")}\n`,
    name: `${word}.md`,
  });
  const excerpts: (SeededExcerpt & { readonly blockId: string })[] = [];
  for (const [index, cut] of cuts.entries()) {
    const block = await blockId(artifact.id, paragraphs[index] ?? "");
    await postHookOnA(`/api/v1/artifacts/${artifact.id}/_test/block-cut`, {
      block_id: block,
      excerpt: cut.excerpt,
      ...(cut.text === undefined ? {} : { text: cut.text }),
      ...(cut.gone === true ? { text_gone: true } : {}),
    });
    excerpts.push({
      blockId: block,
      cause: cut.cause,
      clamped: cut.clamped,
      fixture: cut.fixture,
      form: cut.form,
      hidden: cut.hidden,
      is: (node) => node.kind === "block" && node.block_id === block,
      name: cut.name,
      // The document's card holds a row for each of its blocks, each linked to its block.
      rows: (panel) =>
        rowsOf(cards(panel)).filter({ has: panel.page().locator(`a[href$="#b-${block}"]`) }),
      source: "document block",
      text: (text) => text === cut.excerpt,
    });
  }
  return { excerpts, id: artifact.id, slug: artifact.slug, word };
}

/** An ask opened on `target` whose question is `fixture`, listed in the target's Referenced by
 *  list by the head of its question, which the read cuts. */
async function seedHeadAsk(
  name: string,
  target: ExcerptTarget,
  fixture: DrawingFixture,
  expected: Pick<SeededExcerpt, "cause" | "clamped" | "form" | "hidden" | "text">
): Promise<SeededExcerpt & { readonly askId: string }> {
  const ask = await createArtifactAsk(target.id, { question: fixture.markdown }, asker);
  return {
    ...expected,
    askId: ask.id,
    fixture,
    is: (node) => node.kind === "ask" && node.id === ask.id,
    name,
    // The ask is its own source, listed by the edges it writes to the document it is on.
    rows: (panel) => rowsOf(cards(panel).filter({ hasText: /(Owned|Anchored) item · / })),
    source: "item head",
  };
}

/** Everything the referenced-by and picker-block rows draw: the target, a citing document whose
 *  blocks hold three forms on their cuts, the fourth on its proven whole text and a long text's
 *  head, a comment whose block holds the first form and cites the target, an ask on the target
 *  whose question, a task over a code block, the read cuts as its head, and the issue whose
 *  Comment box hosts the picker. */
export interface ReferencedExcerpts {
  readonly target: ExcerptTarget;
  readonly citing: CitingDocument;
  readonly comment: SeededExcerpt & { readonly commentId: string };
  readonly ask: SeededExcerpt & { readonly askId: string };
  readonly host: string;
}

export async function seedReferencedExcerpts(): Promise<ReferencedExcerpts> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const target = await seedTarget("drawntarget.md");
  const [checkedHeading, uncheckedHeading, checkedQuote, uncheckedQuote] = formFixtures();
  if (
    checkedHeading === undefined ||
    uncheckedHeading === undefined ||
    checkedQuote === undefined ||
    uncheckedQuote === undefined
  ) {
    throw new Error("the corpus holds fewer than four task forms");
  }
  const onItsCut = (fixture: DrawingFixture): StoredCut => ({
    cause: null,
    clamped: false,
    excerpt: fixture.markdown,
    fixture,
    form: formWith(fixture, true),
    hidden: true,
    name: `${fixture.name}, decided on its cut`,
    text: fixture.markdown,
  });
  const long = slicedFixture();
  const citing = await seedCitingDocument("drawncuts", target, [
    onItsCut(checkedHeading),
    onItsCut(uncheckedHeading),
    onItsCut(checkedQuote),
    {
      // The cut of a block's text with its last line feed off: the block's line after the
      // comment is no whole line of the cut, so the text it was cut from decides the comment.
      cause: null,
      clamped: false,
      excerpt: uncheckedQuote.markdown.trimEnd(),
      fixture: uncheckedQuote,
      form: formWith(uncheckedQuote, true),
      hidden: true,
      name: `${uncheckedQuote.name}, decided on its proven whole text`,
      text: uncheckedQuote.markdown,
    },
    {
      cause: null,
      clamped: true,
      excerpt: long.markdown.slice(0, BLOCK_EXCERPT_RUNES),
      fixture: long,
      form: formWith(long, true),
      hidden: true,
      name: `${long.name}'s stored head, decided on its cut`,
      text: long.markdown,
    },
  ]);
  const commented = await createIssue({
    force: true,
    project: PROJECT,
    title: "Drawn comment excerpt",
  });
  // The citation stands in the task, so the comment's one top-level block holds both.
  const body = `${checkedHeading.markdown}  See ${target.address}.\n`;
  const posted = await createComment(commented.key, { body }, asker);
  const comment: SeededExcerpt & { readonly commentId: string } = {
    cause: null,
    clamped: false,
    commentId: posted.id,
    fixture: checkedHeading,
    form: formWith(checkedHeading, true),
    hidden: true,
    is: (node) =>
      node.kind === "block" && node.parent?.kind === "comment" && node.parent.id === posted.id,
    name: `${checkedHeading.name} in a comment's block, read in the body mode`,
    rows: (panel) => rowsOf(cards(panel).filter({ hasText: `Comment · ${commented.key}` })),
    source: "comment block",
    text: (text) => text === body.trimEnd(),
  };
  const code = codeFormFixture();
  const ask = await seedHeadAsk(`${code.name}, its question's head cut at the read`, target, code, {
    cause: null,
    clamped: true,
    form: formWith(code, true),
    hidden: true,
    text: (text) => text.trimEnd() === code.markdown.trimEnd(),
  });
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  return { ask, citing, comment, host: host.key, target };
}

/** Everything the excerpt-kept rows draw: the target, a citing document whose blocks hold a cut
 *  right after a comment with words after it in the block's text, a cut whose text is gone and a
 *  cut its block's text does not start with, an ask on the target whose question's head the read
 *  cuts right after a comment with words after it, an answered ask whose answer's start does the
 *  same, and the issue whose Comment box hosts the picker. */
export interface KeptExcerpts {
  readonly target: ExcerptTarget;
  readonly citing: CitingDocument;
  readonly ask: SeededExcerpt & { readonly askId: string };
  readonly answered: { readonly id: string; readonly fixture: DrawingFixture };
  readonly host: string;
}

/** The word the answered ask's question and answer hold, which the palette searches for. */
const ANSWER_QUERY = "zqanswerhead";

export async function seedKeptExcerpts(): Promise<KeptExcerpts> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const target = await seedTarget("kepttarget.md");
  const after = wordsAfterFixture();
  const [, uncheckedHeading, checkedQuote] = formFixtures();
  if (uncheckedHeading === undefined || checkedQuote === undefined) {
    throw new Error("the corpus holds fewer than three task forms");
  }
  // The gone and the unproven cuts are each a form's text with its last line feed off: the
  // block's line after the comment is no whole line of the cut, so only the text the cut was
  // made from could decide the comment, and neither cut has one.
  const citing = await seedCitingDocument("keptcuts", target, [
    {
      cause: null,
      clamped: false,
      excerpt: cutAfterComment(after),
      fixture: after,
      form: formWith(after, false),
      hidden: false,
      name: `${after.name} cut right after its comment`,
      text: after.markdown,
    },
    {
      cause: "gone source",
      clamped: false,
      excerpt: uncheckedHeading.markdown.trimEnd(),
      fixture: uncheckedHeading,
      form: formWith(uncheckedHeading, true),
      gone: true,
      hidden: false,
      name: `${uncheckedHeading.name} with its source text gone`,
    },
    {
      // No text is written, so the block keeps the paragraph it was indexed with, which does not
      // start with the cut.
      cause: "no proven whole text",
      clamped: false,
      excerpt: checkedQuote.markdown.trimEnd(),
      fixture: checkedQuote,
      form: formWith(checkedQuote, true),
      hidden: false,
      name: `${checkedQuote.name} over a source text that does not start with it`,
    },
  ]);
  const head = itemHeadCutFixture();
  const ask = await seedHeadAsk(`${head.name}, its question cut at the read`, target, head, {
    cause: null,
    clamped: false,
    form: formWith(head, false),
    hidden: false,
    text: (text) => text.endsWith(COMMENT) && head.markdown.startsWith(text),
  });
  const answerFixture = answerHeadCutFixture();
  const owner = await createIssue({ force: true, project: PROJECT, title: "Answered excerpt" });
  const answered = await createAsk(owner.key, { question: answerFixture.markdown });
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: [],
    text: answerFixture.markdown,
  });
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  return {
    answered: { fixture: answerFixture, id: answered.id },
    ask,
    citing,
    host: host.key,
    target,
  };
}

/** One excerpt as a read of the graph answered it: its text, its tree, its node, what the read
 *  asked and when it started. */
export interface FoundExcerpt {
  readonly text: string;
  readonly tree: DocumentJSON;
  readonly node: ReadNode;
  readonly to: string;
  readonly kind: string | null;
  readonly startedAt: number;
}

/** Which graph reads a surface makes: the Referenced by list's of its node (no `kind`), and the
 *  picker's of a holder's parts (`kind=part_of`), each of the node whose address `to` ends with
 *  `of`. */
export interface GraphReadOf {
  readonly kind: "part_of" | null;
  readonly of: string;
}

/** Every excerpt of `excerpt`'s node in the graph reads `answers` holds that `read` names, each
 *  with its text and tree; the excerpt's text must be its own, and there must be one. */
export async function foundExcerpts(
  answers: WatchedAnswers,
  excerpt: SeededExcerpt,
  read: GraphReadOf
): Promise<FoundExcerpt[]> {
  await answers.settled();
  const found: FoundExcerpt[] = [];
  for (const answer of answers.answers) {
    if (answer.path !== "/api/v1/references") continue;
    const query = new URLSearchParams(answer.query);
    const to = query.get("to") ?? "";
    // A read that names no kind may still spell the parameter, empty.
    const kind = query.get("kind") || null;
    if (kind !== read.kind || !to.endsWith(read.of)) continue;
    const body = answer.body;
    const edges =
      body !== null && typeof body === "object" && "edges" in body ? body.edges : undefined;
    for (const edge of Array.isArray(edges) ? edges : []) {
      if (edge === null || typeof edge !== "object" || !("node" in edge)) continue;
      // A graph read's node, of which these rows read the kind, the id, the block id and the
      // parent (`model.GraphNode`); any of them it lacks reads as absent.
      const node: ReadNode = edge.node ?? {};
      if (!excerpt.is(node)) continue;
      const drawn: { text?: unknown; text_tree?: unknown } | undefined =
        "excerpt" in edge && edge.excerpt !== null && typeof edge.excerpt === "object"
          ? edge.excerpt
          : undefined;
      expect(typeof drawn?.text, `${excerpt.name}: the read answered the excerpt`).toBe("string");
      expect(
        excerpt.text(String(drawn?.text)),
        `${excerpt.name}: the excerpt is its own cut: ${JSON.stringify(drawn?.text)}`
      ).toBe(true);
      const tree = drawn?.text_tree;
      expect(isTree(tree), `${excerpt.name}: the read carried the excerpt's tree`).toBe(true);
      if (!isTree(tree)) continue;
      found.push({ kind, node, startedAt: answer.startedAt, text: String(drawn?.text), to, tree });
    }
  }
  expect(found.length, `${excerpt.name}: a read of the graph listed its excerpt`).toBeGreaterThan(
    0
  );
  return found;
}

/** The first task item of `tree`: its state, what its first paragraph holds and each block after
 *  that paragraph, with its words. */
function taskOf(tree: DocumentJSON):
  | {
      readonly checked: boolean;
      readonly first: readonly DocumentJSON[];
      readonly blocks: readonly { readonly type: string; readonly text: string }[];
    }
  | undefined {
  const checked = tree.attrs?.checked;
  if (tree.type === "list_item" && typeof checked === "boolean") {
    const [first, ...blocks] = tree.content ?? [];
    return {
      blocks: blocks.map((block) => ({ text: textOf(block), type: block.type })),
      checked,
      first: first?.type === "paragraph" ? (first.content ?? []) : [],
    };
  }
  for (const child of tree.content ?? []) {
    const task = taskOf(child);
    if (task !== undefined) return task;
  }
  return undefined;
}

/** Asserts `tree`, a read's tree of `excerpt` from `build`'s server, keeps the task's checked
 *  state and the block after its comment, and holds the comment as the build draws it: left out
 *  where the head hides it, the node alone in the task's first paragraph where it keeps it, and
 *  no `html` node at all in the body mode. Pinned main's server keeps every comment, so its tree
 *  is held to keeping it wherever it is not read in the body mode. */
export function expectExcerptTree(
  tree: DocumentJSON,
  excerpt: SeededExcerpt,
  build: "head" | "pinned main",
  what: string
): void {
  const task = taskOf(tree);
  expect(task, `${what}: the tree holds the task`).toBeDefined();
  if (task === undefined) return;
  expect(task.checked, `${what}: the task's checked state`).toBe(excerpt.form.checked);
  if (excerpt.form.block !== null) {
    expect(task.blocks[0], `${what}: the block after the comment`).toEqual(excerpt.form.block);
  }
  const html = htmlOccurrences(tree);
  if (excerpt.source === "comment block") {
    expect(html, `${what}: the body mode keeps no html node`).toEqual([]);
    expect(task.first, `${what}: the task's first paragraph is empty`).toEqual([]);
    return;
  }
  if (excerpt.hidden && build === "head") {
    expect(
      html.filter((occurrence) => occurrence.value === COMMENT),
      `${what}: the tree leaves the comment out`
    ).toEqual([]);
    expect(task.first, `${what}: the task's first paragraph is empty`).toEqual([]);
    return;
  }
  expect(
    task.first.map((node) => ({ type: node.type, value: node.attrs?.value })),
    `${what}: the tree keeps the comment's node, alone in the task's first paragraph`
  ).toEqual([{ type: "html", value: COMMENT }]);
}

/** What the server owes the log for each read that drew `excerpt` (`logExcerptComments`): one
 *  comment event naming the node, how many comments its cut holds and how many its tree leaves
 *  out, and one miss event of its cause where it misses; nothing for a cut read in the body
 *  mode. Each read is named by when it started. */
export function loggedEvents(
  excerpt: SeededExcerpt,
  found: readonly FoundExcerpt[]
): Record<string, unknown> {
  const reads = found.map((read) => ({
    kind: read.kind,
    node: read.node.id ?? null,
    node_kind: read.node.kind ?? null,
    startedAt: new Date(read.startedAt).toISOString(),
    to: read.to,
  }));
  if (excerpt.source === "comment block") {
    return { events: "none: the body mode draws no HTML comment", excerpt: excerpt.name, reads };
  }
  const comments = commentsShown(found[0]?.text ?? "");
  return {
    events: {
      comment: {
        attrs: { comments, hidden: excerpt.hidden ? comments : 0 },
        message: GRAPH_EXCERPT_COMMENT_EVENT,
      },
      miss:
        excerpt.cause === null
          ? null
          : { attrs: { cause: excerpt.cause, comments }, message: GRAPH_EXCERPT_MISS_EVENT },
    },
    excerpt: excerpt.name,
    reads,
  };
}

/** The words `root` projects beside what it shows: the `title`, `aria-label` and `alt` of it and
 *  of each element in it. */
function projectedWords(root: Locator, what: string): Promise<string[]> {
  return settledValue(`the words ${what} projects`, () =>
    root.evaluate((element) =>
      [element, ...element.querySelectorAll("*")].flatMap((each) =>
        ["title", "aria-label", "alt"].flatMap((name) => each.getAttribute(name) ?? [])
      )
    )
  );
}

/** Asserts no word of `words` holds a character of the comment. */
export function expectNoCommentWords(words: readonly string[], what: string): void {
  expect(
    words.filter((word) => word.includes("<!--") || word.includes("-->")),
    `${what}: no projected word holds the comment`
  ).toEqual([]);
}

/** One drawing of an excerpt in the Referenced by list: its row, the element it draws into, how
 *  that element finished, what it shows and what it projects. */
export interface DrawnExcerpt {
  readonly row: Locator;
  readonly root: Locator;
  readonly presentation: "clamped" | "full";
  readonly render: RenderMode;
  readonly text: string;
  readonly projected: readonly string[];
}

/** The element `row` draws its excerpt into: the clamped preview, or the whole body. */
function excerptRoot(row: Locator, presentation: "clamped" | "full"): Locator {
  return presentation === "clamped"
    ? row.locator("[data-markdown-preview]")
    : row.locator(RENDERED_BODY);
}

async function drawnIn(
  row: Locator,
  presentation: "clamped" | "full",
  what: string
): Promise<DrawnExcerpt> {
  const root = excerptRoot(row, presentation);
  await expect(root, `${what} is drawn ${presentation}`).toHaveCount(1);
  await expectCompleted(root, what);
  return {
    presentation,
    projected: await projectedWords(root, what),
    render: await renderMode(root),
    root,
    row,
    text: await shownText(root, what),
  };
}

/** Each drawing of `excerpt` in the Referenced by list `panel`, every one finished from its tree:
 *  one for each of its rows, clamped where the list clamps it - a row holding a Show more and no
 *  whole body - and whole otherwise - a row holding no preview and no Show more. */
export async function drawnExcerpts(
  panel: Locator,
  excerpt: SeededExcerpt,
  build: string
): Promise<DrawnExcerpt[]> {
  const rows = excerpt.rows(panel);
  await expect(rows.first(), `${excerpt.name} on ${build}: its row is listed`).toBeVisible();
  const count = await settledValue(`the rows of ${excerpt.name} on ${build}`, () => rows.count());
  if (excerpt.source !== "item head") {
    expect(count, `${excerpt.name} on ${build}: one row`).toBe(1);
  }
  const drawn: DrawnExcerpt[] = [];
  for (let index = 0; index < count; index++) {
    const row = rows.nth(index);
    const what = `${excerpt.name} on ${build}, row ${index + 1}`;
    const more = row.getByRole("button", { name: "Show more" });
    if (excerpt.clamped) {
      await expect(more, `${what} offers Show more`).toHaveCount(1);
      await expect(excerptRoot(row, "full"), `${what} draws no whole body`).toHaveCount(0);
    } else {
      await expect(more, `${what} offers no Show more`).toHaveCount(0);
      await expect(excerptRoot(row, "clamped"), `${what} draws no preview`).toHaveCount(0);
    }
    drawn.push(await drawnIn(row, excerpt.clamped ? "clamped" : "full", what));
  }
  return drawn;
}

/** A clamped excerpt opened by its Show more, drawn whole. */
export async function openedExcerpt(drawn: DrawnExcerpt, what: string): Promise<DrawnExcerpt> {
  await drawn.row.getByRole("button", { name: "Show more" }).click();
  await expect(drawn.row.getByRole("button", { name: "Show less" })).toHaveCount(1);
  return drawnIn(drawn.row, "full", `${what}, opened`);
}

/** One block row of the `[[` picker: its excerpt, its label's words (`RefRowLabel`, drawn through
 *  `PlainText`) and the whole row's. */
export interface PickedExcerpt {
  readonly excerpt: SeededExcerpt;
  readonly label: string;
  readonly row: string;
}

/** Each block row of `holder` in the `[[` picker of the Comment box of the Conversation `page`
 *  shows: the picker opened in the emptied box with the holder's query, and the holder's parts by
 *  the Blocks control of its one row, which reads them (`kind=part_of`). Each row is read once its
 *  label is drawn from the excerpt's tree: until the engine answers, the label is the row's source
 *  words, which open with the task's box as the source writes it, and a projection never writes
 *  that box. */
export async function pickerParts(
  page: Page,
  holder: PickerHolder,
  build: string
): Promise<PickedExcerpt[]> {
  const list = await openFresh(commentField(page), `[[${holder.query}`);
  const holders = list.locator(`[role="option"][data-ref-kind="${holder.kind}"]`);
  const row = holders.filter({ hasText: holder.words });
  await expect(row, `the ${holder.kind} row holding ${holder.words} on ${build}`).toHaveCount(1);
  await row.getByRole("button", { name: "Blocks" }).click();
  const picked: PickedExcerpt[] = [];
  for (const part of holder.excerpts) {
    const what = `${part.excerpt.name} on ${build}`;
    const shown = part.row(list);
    await expect(shown, `${what}: the row is listed`).toHaveCount(1);
    const label = shown.locator("span.truncate.font-medium").first();
    await expect(label, `${what}: the label is drawn from its tree`).not.toHaveText(
      /^\s*- \[[ xX]\]/
    );
    picked.push({
      excerpt: part.excerpt,
      label: await shownText(label, what),
      row: await shownText(shown, what),
    });
  }
  return picked;
}

/** A holder whose parts the `[[` picker lists: how it is searched for and picked, the graph read
 *  of its parts, and each of its excerpts with its row. */
export interface PickerHolder {
  readonly kind: "document" | "comment";
  readonly query: string;
  readonly words: string;
  readonly read: GraphReadOf;
  readonly excerpts: readonly {
    readonly excerpt: SeededExcerpt;
    readonly row: (list: Locator) => Locator;
  }[];
}

/** The citing document as a holder of parts, found by the word its text holds, each block's row
 *  named by the block's id (`useRefPicker`'s `blockRows`, `ref-picker-block-<id>`). */
export function documentParts(citing: CitingDocument): PickerHolder {
  return {
    excerpts: citing.excerpts.map((excerpt) => ({
      excerpt,
      row: (list) => list.locator(`[role="option"][id="ref-picker-block-${excerpt.blockId}"]`),
    })),
    kind: "document",
    query: citing.word,
    read: { kind: "part_of", of: `/${citing.slug}` },
    words: `${citing.word}.md`,
  };
}

/** The comment as a holder of parts, found by its form's word, its one block's row the one row of
 *  a comment's block the list holds. */
export function commentParts(
  comment: SeededExcerpt & { readonly commentId: string }
): PickerHolder {
  return {
    excerpts: [
      {
        excerpt: comment,
        row: (list) => list.locator('[role="option"][data-ref-kind="comment-block"]'),
      },
    ],
    kind: "comment",
    query: "CHARLIE",
    read: { kind: "part_of", of: `/${comment.commentId}` },
    words: "CHARLIE",
  };
}

/** Asserts each tree the probed function `name` was handed on `page` is one a response of
 *  `answers` carried, unchanged by the drawing, and that each tree of `drawn`, the excerpts' own,
 *  was drawn, every time under the empty cut (`EMPTY_CUT`): the server's tree says what to hide,
 *  and the page hides nothing of its own. Answers the scopes, for the row's evidence. */
export async function expectDrawnUnderEmptyCut(
  page: Page,
  name: ProbedFunction,
  answers: WatchedAnswers,
  drawn: readonly Carried[]
): Promise<Record<string, unknown>> {
  const carried = [...drawn, ...responseTrees(answers)];
  const scopes = expectConsumed(await paintInputs(page), name, carried, drawn);
  for (const { label } of drawn) {
    expect(
      scopes.get(label)?.filter((scope) => scope.kind !== "cut" || scope.eligible.length > 0),
      `${label} was drawn under the empty cut alone`
    ).toEqual([]);
  }
  return Object.fromEntries(scopes);
}

/** The start of the answered ask's answer as the palette draws it under the ask's hit
 *  (`AskHitStatus`): the hit's second preview, the first being its snippet, once it has finished
 *  drawing from its tree. */
export async function answerPreview(page: Page, askId: string): Promise<Locator> {
  const dialog = await openSearch(page, ANSWER_QUERY);
  const { option } = await searchOption(dialog, "ask", askId);
  const previews = option.locator("[data-markdown-preview]");
  await expect(previews, "the hit draws its snippet and its answer's start").toHaveCount(2);
  const preview = previews.nth(1);
  await expectCompleted(preview, "the answer's start");
  return preview;
}

/** Every tree any answer of `answers` carries, in a member named `*_tree`, labelled by where it
 *  was read: what a page may draw beside the excerpts a row names, such as a search row's snippet
 *  or an ask's question in a margin. */
function responseTrees(answers: WatchedAnswers): Carried[] {
  const trees: Carried[] = [];
  for (const [index, answer] of answers.answers.entries()) {
    const walk = (value: unknown, at: string): void => {
      if (Array.isArray(value)) {
        value.forEach((item, position) => {
          walk(item, `${at}.${position}`);
        });
        return;
      }
      if (value === null || typeof value !== "object") return;
      for (const [key, member] of Object.entries(value)) {
        if (isTree(member) && key.endsWith("_tree")) {
          const label = `answer ${index} ${answer.path}${answer.query} ${at}.${key}`;
          trees.push({ label, tree: member });
          continue;
        }
        walk(member, `${at}.${key}`);
      }
    };
    walk(answer.body, "");
  }
  return trees;
}

/** Whether `value` is a display tree: an object whose `type` is a document's. Only the root of a
 *  tree is read, which is all a member named `*_tree` holds. */
function isTree(value: unknown): value is DocumentJSON {
  return value !== null && typeof value === "object" && "type" in value && value.type === "doc";
}

/** The start of an answer an ask hit draws (`AskHitStatus`'s `treeHead`), cut from the answer's
 *  tree the hit carries. */
export function answerHead(answer: DocumentJSON): DocumentJSON {
  // `treeHead` keeps the nodes of the tree it is handed, so its answer is a document's too.
  const head = treeHead(answer, ANSWER_PREVIEW_CHARS);
  return head as DocumentJSON;
}

/** The answer's tree of an ask hit, as the search answered it. */
export function answerTreeOf(hit: Readonly<Record<string, unknown>>): DocumentJSON {
  const ask = hit.ask;
  const answer =
    ask !== null && typeof ask === "object" && "answer" in ask ? ask.answer : undefined;
  const tree =
    answer !== null && typeof answer === "object" && "text_tree" in answer
      ? answer.text_tree
      : undefined;
  if (!isTree(tree)) throw new Error(`the hit carries no answer's tree: ${JSON.stringify(ask)}`);
  return tree;
}
