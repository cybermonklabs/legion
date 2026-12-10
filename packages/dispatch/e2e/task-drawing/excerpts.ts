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
 *  These excerpts are seeded:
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
 *    document, listed by its question's first 240 runes (`excerptRunes`, `refs/heads.go`);
 *  - a mention's cut: a project document whose task form's heading cites the target, listed by
 *    that heading's block; and the spec of an issue whose callout's `title` cites the target, cut
 *    by the block-index reconciliation from a live text the test hook
 *    `POST /api/v1/artifacts/{id}/_test/stored-version` seeds, which differs from the stamped
 *    version it stores beyond the cut. An unindexed callout leaves the document's own mention edge
 *    listed, with the cut stored on it; an indexed one lists the callout's block, with the block's
 *    stored cut and its recorded text.
 *
 *  The server logs each graph excerpt whose cut holds `<!-- -->` and each cause by which one kept
 *  the comment with no whole text to decide it (`logExcerptComments`); no row here reads that log,
 *  which is the stack's stderr. Each row records instead, for every excerpt of every read it made,
 *  the event the server owes and when the read started (`loggedEvents`), for whoever holds the
 *  stack's log to match. */

import { MAX_BLOCK_ID_BYTES } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { treeHead } from "../../web/src/features/refs/tree-fragment";
import {
  answerAsk,
  baseUrl,
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getArtifactBlocks,
  getArtifactText,
  userHeaders,
} from "../api";
import { blockId } from "../editor";
import { sql } from "../psql";
import { commentField, openFresh } from "../ref-picker";
import { RENDERED_BODY } from "../reference-surfaces";
import { sqlLiteral } from "../seed";
import { settledValue } from "../settled";
import { expect, type Locator, type Page } from "../test";
import { textOf } from "../witness/step-edits";
import {
  answerHeadCutFixture,
  type CalloutIndexing,
  calloutMentionFixtures,
  codeFormFixture,
  type DrawingFixture,
  formFixtures,
  itemHeadCutFixture,
  mentionInFormFixture,
  slicedFixture,
  wordsAfterFixture,
} from "./fixtures";
import { expectCompleted, openSearch, type RenderMode, renderMode, searchOption } from "./mounts";
import type { ProbedFunction } from "./paint-probes";
import { asker, type Carried, commentsShown, expectConsumed, PROJECT, paintInputs } from "./rows";
import { latestText, postHookOnA, storedVersion, storeVersion, WITH_TREES } from "./seed";
import { formOf, shownText, type WatchedAnswers } from "./surfaces";
import { COMMENT, type FormInput, formInputOf, htmlOccurrences } from "./trees";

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
  readonly ref?: string;
  readonly document?: string;
  readonly parent?: { readonly kind?: string; readonly id?: string } | null;
}

/** One graph excerpt a row seeds: what it is cut from, the task it holds, whether the head leaves
 *  that task's comment out of its tree, and what the server logs of it. */
export interface SeededExcerpt {
  readonly name: string;
  readonly source: "document block" | "document mention" | "comment block" | "item head";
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

/** `fixture`'s task with the block after its comment, or with none where the cut drops it. The
 *  comment is the fixture's first `<!-- -->` in a task, which a cut right after it holds alone in
 *  the task's first paragraph even where words after it in the whole text keep it from the form. */
function formWith(fixture: DrawingFixture, block: boolean): FormInput {
  const form = formInputOf(fixture.tree, fixture.name, false);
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
 *  cuts right after a comment with words after it, a document whose task form's heading cites the
 *  target, a mention in the title of an unindexed and of an indexed callout over the form, each cut
 *  from live text with words after the comment its stamped version holds alone, an answered ask
 *  whose answer's start keeps a comment with words after it, and the issue whose Comment box hosts
 *  the picker. */
export interface KeptExcerpts {
  readonly target: ExcerptTarget;
  readonly citing: CitingDocument;
  readonly ask: SeededExcerpt & { readonly askId: string };
  readonly mention: SeededMention;
  readonly callouts: readonly CalloutMention[];
  readonly answered: { readonly id: string; readonly fixture: DrawingFixture };
  readonly host: string;
}

/** A mention inside a task form, with the text of the heading that holds it. */
type SeededMention = SeededExcerpt & { readonly heading: string };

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
  // The callouts' cuts wait on a pass of the block-index reconciliation, which lists both at once.
  const [mention, ...callouts] = await Promise.all([
    seedFormMention(target),
    seedCalloutMention(target, "unindexed"),
    seedCalloutMention(target, "indexed"),
  ]);
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  return {
    answered: { fixture: answerFixture, id: answered.id },
    ask,
    callouts,
    citing,
    host: host.key,
    mention,
    target,
  };
}

/** A document whose text is a task form whose heading cites `target`, written as a person writes
 *  one, and the mention's edge in the target's references once the block index has listed it: the
 *  edge of a block of the document, which must be the heading that holds the mention, whose text
 *  is `heading` (`expectMentionExcerpt`). */
async function seedFormMention(target: ExcerptTarget): Promise<SeededMention> {
  const fixture = mentionInFormFixture();
  expect(fixture.markdown, "the corpus file cites the target").toContain(target.address);
  const { artifact } = await createProjectDocument(PROJECT, {
    content: fixture.markdown,
    name: "keptmention.md",
  });
  const { markdown } = await getArtifactText(artifact.id);
  const headings = (await getArtifactBlocks(artifact.id)).filter(({ type }) => type === "heading");
  expect(headings.length, "the document holds one heading").toBe(1);
  const [heading] = headings;
  if (heading === undefined) throw new Error("the document holds no heading");
  const is = (node: ReadNode): boolean =>
    node.kind === "block" &&
    [node.ref, node.document].some((at) => at?.includes(`/${artifact.slug}`) === true);
  await awaitListed(target, "the block index lists the mention's edge", is);
  return {
    cause: null,
    clamped: false,
    fixture,
    form: formOf(fixture),
    heading: markdown.slice(heading.from, heading.to),
    hidden: false,
    is,
    name: `a mention in ${fixture.name}'s heading`,
    // The document is its own source, of one row, linked to the block the mention stands in.
    rows: (panel) =>
      rowsOf(
        cards(panel).filter({
          has: panel.page().locator(`a[href*="/documents/${artifact.slug}"]`),
        })
      ),
    source: "document block",
    // Whichever block of the document the read lists, it is found; `expectMentionExcerpt` then
    // holds its text to the heading's.
    text: () => true,
  };
}

/** A mention in the `title` of a callout over the task form (`calloutMentionFixtures`), in the spec
 *  of an issue of its own, and what its edge in the target's references must serve. */
export interface CalloutMention extends SeededExcerpt {
  readonly indexing: CalloutIndexing;
  readonly artifactId: string;
  /** The version the hook stored, which holds the comment alone in its task's first paragraph:
   *  the one the block-index reconciliation stamps the cut with. */
  readonly version: number;
  readonly calloutId: string;
  /** The live text's cut of the callout: its first 480 runes, which end right after the comment. */
  readonly cut: string;
}

/** Seeds a callout mention, its callout indexed or not as `indexing` says, cut through the
 *  block-index reconciliation from a live text that differs from its stamped version beyond the
 *  cut. The test hook stores the stamped text as a version of an issue created with no spec, and
 *  seeds its live tree, before that version, with the text that has words after the comment
 *  (`SeedStoredVersionForTest`: the settlement the room's append leaves owed writes no version
 *  over it). The version's insert leaves the document owed a block index, whose reconciliation
 *  indexes the live text at that version (`indexOwedDocument`): each mention's cut, the callout's
 *  first 480 runes, ends right after the comment, which is alone in its paragraph in the stamped
 *  version and has words after it in the live text.
 *
 *  An unindexed callout is no node, so no block holds the mention and the document's own mention
 *  edge is listed with the cut stored on it (`documentMentionExcerpts`), which carries no proof of
 *  its whole text: the comment keeps its node, and the miss is logged with the cause `no proven
 *  whole text`. An indexed callout's block is the edge (`heldByABlock` hides the document's), with
 *  the block's stored cut, decided on the block's latest recorded text, which its SHA-256 proves
 *  (`expectCalloutProvenance`): that text has words after the comment, so the comment keeps its
 *  node and nothing misses. */
async function seedCalloutMention(
  target: ExcerptTarget,
  indexing: CalloutIndexing
): Promise<CalloutMention> {
  const { stamped, live } = calloutMentionFixtures(indexing);
  expect(stamped.markdown, `${stamped.name} cites the target`).toContain(target.address);
  expect(
    stamped.occurrences.map(({ qualifies }) => qualifies),
    `${stamped.name}: the comment is alone in its task's first paragraph`
  ).toEqual([true]);
  expect(
    live.occurrences.map(({ qualifies }) => qualifies),
    `${live.name}: the comment has words after it`
  ).toEqual([false]);
  if (live.yjs === undefined) throw new Error(`${live.name} carries no Yjs update`);
  const [callout] = live.tree.content ?? [];
  expect(callout?.type, `${live.name} opens with a callout`).toBe("callout");
  const calloutId = callout?.attrs?.blockId;
  if (typeof calloutId !== "string") throw new Error(`${live.name}'s callout carries no id`);
  expect(
    Buffer.byteLength(calloutId) > MAX_BLOCK_ID_BYTES,
    `${live.name}: the callout's id is past a graph node's bound only where it is unindexed`
  ).toBe(indexing === "unindexed");
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: `Mention in an ${indexing} callout`,
  });
  const artifactId = issue.primary_artifact_id;
  const version = await storeVersion(artifactId, stamped.markdown, live.yjs);
  expect(
    (await storedVersion(artifactId, version)).markdown,
    `${stamped.name}: the version holds the stamped text byte for byte`
  ).toBe(stamped.markdown);
  const { markdown } = await latestText(artifactId);
  const cut = markdown.slice(0, BLOCK_EXCERPT_RUNES);
  const endsCut = `${live.name}: the live text's cut ends right after the comment`;
  expect(cut.endsWith(COMMENT), endsCut).toBe(true);
  expect(
    markdown.slice(BLOCK_EXCERPT_RUNES).split("\n")[0]?.trim(),
    `${live.name}: the live text has words after the comment, past the cut`
  ).not.toBe("");
  const is =
    indexing === "unindexed"
      ? (node: ReadNode): boolean => node.kind === "artifact" && node.id === artifactId
      : (node: ReadNode): boolean => node.kind === "block" && node.block_id === calloutId;
  // Where the edge never serves the cut, the failure names what it served last, and from where.
  const what = `the block-index reconciliation lists the mention in the ${indexing} callout`;
  let served: unknown = "no edge of the node";
  try {
    await awaitListed(target, what, (node, excerpt) => {
      if (!is(node)) return false;
      served = { excerpt: excerpt ?? null, node };
      return excerpt === cut;
    });
  } catch (error) {
    const seen = `${JSON.stringify(served)}, where the cut is ${JSON.stringify(cut)}`;
    throw new Error(`${what}: the read served ${seen}`, { cause: error });
  }
  return {
    artifactId,
    calloutId,
    cause: indexing === "unindexed" ? "no proven whole text" : null,
    clamped: true,
    cut,
    fixture: stamped,
    form: formWith(stamped, false),
    hidden: false,
    indexing,
    is,
    name: `a mention in an ${indexing} callout's title, cut from live text past its version`,
    // The issue's spec is its own source, of one row.
    rows: (panel) => {
      const link = panel.page().locator(`a[href^="/issues/${issue.key}/"]`);
      return rowsOf(cards(panel).filter({ has: link }));
    },
    source: indexing === "unindexed" ? "document mention" : "document block",
    text: (text) => text === cut,
    version,
  };
}

/** Asserts what decided the comment of `mention`'s excerpt in the reads `found`, as the store holds
 *  it at the read, and answers it for the row's evidence. Unindexed, the cut stored on the mention,
 *  stamped with the version that holds the comment alone in its paragraph, while the live text has
 *  words after it: no text proves the cut's whole, so the comment is decided on nothing and keeps
 *  its node (cause `no proven whole text`). Indexed, the callout block's stored cut and the block's
 *  latest recorded text, whose SHA-256 is the one the cut was written with and which starts with
 *  the cut: that text is the live text's callout, with words after the comment, so R6's rule on it
 *  keeps the node, and nothing misses. */
export async function expectCalloutProvenance(
  mention: CalloutMention,
  target: ExcerptTarget,
  found: readonly FoundExcerpt[]
): Promise<Record<string, unknown>> {
  for (const read of found) {
    expect(read.text, `${mention.name}: the read serves the live text's cut`).toBe(mention.cut);
  }
  const { markdown } = await latestText(mention.artifactId);
  if (mention.indexing === "unindexed") {
    // refs keys the citing document by its uuid and the cited one by its reference key
    // (`text.TargetID`, `text/refs.go`, on either build), which the route's `StoredExcerpts`
    // reads it by, so the target's key is read from its row of artifacts.
    const raw = await sql(
      `select json_build_object('text', excerpt_text, 'version', excerpt_version) from refs
       where from_kind = 'artifact' and from_id = ${sqlLiteral(mention.artifactId)}
         and to_kind = 'artifact'
         and to_id = (select ref_key from artifacts where id = ${sqlLiteral(target.id)}::uuid)`
    );
    expect(raw, `${mention.name}: the store holds the mention's row`).not.toBe("");
    const stored = JSON.parse(raw) as { text: unknown; version: unknown };
    const stamp = `${mention.name}: the mention's cut, stamped with the stamped version`;
    expect(stored, stamp).toEqual({ text: mention.cut, version: mention.version });
    return {
      decided: "on nothing: a mention's stored cut carries no proof of its whole text",
      expectedCause: mention.cause,
      liveText: markdown,
      stamped: { markdown: mention.fixture.markdown, version: mention.version },
      storedCut: stored,
    };
  }
  const raw = await sql(
    `select json_build_object('excerpt', b.excerpt, 'sum', b.text_sha256,
       'proven', b.text_sha256 = encode(sha256(convert_to(t.text, 'UTF8')), 'hex'),
       'text', t.text, 'version', t.version)
     from document_blocks b
     cross join lateral (select text, version from document_block_texts
       where artifact_id = b.artifact_id and block_id = b.block_id
       order by version desc limit 1) t
     where b.artifact_id = ${sqlLiteral(mention.artifactId)}
       and b.block_id = ${sqlLiteral(mention.calloutId)}`
  );
  expect(raw, `${mention.name}: the store holds the callout's block and a text of it`).not.toBe("");
  const recorded = JSON.parse(raw) as {
    excerpt: unknown;
    sum: unknown;
    proven: unknown;
    text: unknown;
    version: unknown;
  };
  const served = `${mention.name}: the block edge serves the block's stored cut`;
  expect(recorded.excerpt, served).toBe(mention.cut);
  expect(recorded.proven, `${mention.name}: the block's recorded text has its SHA-256`).toBe(true);
  const callout = (await getArtifactBlocks(mention.artifactId)).find(
    ({ id }) => id === mention.calloutId
  );
  if (callout === undefined) throw new Error(`${mention.name}: the live text holds no callout`);
  expect(
    recorded.text,
    `${mention.name}: the block's recorded whole text is the live text's callout`
  ).toBe(markdown.slice(callout.from, callout.to));
  const text = String(recorded.text);
  const prefix = `${mention.name}: the recorded text starts with the cut`;
  expect(text.startsWith(mention.cut), prefix).toBe(true);
  expect(
    text.slice(mention.cut.length).split("\n")[0]?.trim(),
    `${mention.name}: the recorded text has words after the comment`
  ).not.toBe("");
  return {
    decided: "on the whole text: the callout block's latest recorded text, proven by its SHA-256",
    expectedCause: mention.cause,
    recorded,
    rule: "the comment has words after it in that text, so it keeps its node",
  };
}

/** How long `awaitListed` waits: two passes of the block-index reconciliation, 30 s apart, and
 *  the settlement of a seeded live tree between them (`DISPATCH_TEST_SETTLE_DELAY`, 250 ms). */
const LISTED_WITHIN = 75_000;

/** Reads the references of `target` through the API as alice, with their trees, until one lists an
 *  edge `listed` takes, by its node and its excerpt's text: a version's write lists its mentions in
 *  its own request where it can, and otherwise the block-index reconciliation does, at its next
 *  pass, every 30 s (`BlockIndexReconcileInterval`). A pass that finds the live text ahead while a
 *  settlement is still owed leaves the document to the pass after (`indexOwedDocument`), so the
 *  wait covers two passes. `what` names what is awaited, for the failure. */
async function awaitListed(
  target: ExcerptTarget,
  what: string,
  listed: (node: ReadNode, excerpt: string | undefined) => boolean
): Promise<void> {
  const headers = { ...(await userHeaders("alice")), ...WITH_TREES };
  const url = new URL(`/api/v1/references?${new URLSearchParams({ to: target.address })}`, baseUrl);
  await expect
    .poll(
      async () => {
        const body: unknown = await (await fetch(url, { headers })).json();
        const edges =
          body !== null && typeof body === "object" && "edges" in body ? body.edges : undefined;
        return (
          Array.isArray(edges) &&
          edges.some(
            (edge) =>
              edge !== null &&
              typeof edge === "object" &&
              listed(edge.node ?? {}, edge.excerpt?.text)
          )
        );
      },
      { message: what, timeout: LISTED_WITHIN }
    )
    .toBe(true);
}

/** The sentence a read of the mention fails on where its excerpt is any block of the document but
 *  the heading that holds the mention, such as the list or the task around it, which hold the
 *  task's box and its comment. */
const MENTION_ALONE = "the mention's excerpt is the form's heading that holds the mention, alone";

/** Asserts each read of the mention answers the heading that holds it, alone: that block's text
 *  byte for byte, with no task's box and no comment, in a tree that holds no list item and no
 *  `html` node. */
export function expectMentionExcerpt(
  found: readonly FoundExcerpt[],
  mention: SeededMention,
  build: string
): void {
  for (const read of found) {
    expect(read.text, MENTION_ALONE).toBe(mention.heading);
    expect(read.text, `${build}: the mention's excerpt holds no task's box`).not.toMatch(
      /\[[ xX]\]/
    );
    expect(read.text, `${build}: the mention's excerpt holds no comment`).not.toContain("<!--");
    const types: string[] = [];
    const walk = (node: DocumentJSON): void => {
      types.push(node.type);
      for (const child of node.content ?? []) walk(child);
    };
    walk(read.tree);
    expect(
      types.filter((type) => type === "list_item" || type === "html"),
      `${build}: the mention's tree holds no list item and no html node`
    ).toEqual([]);
  }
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
 *  out, and one miss event of its cause where it misses; nothing for a cut read in the body mode
 *  or holding no `<!-- -->`. Each read is named by when it started, and the cause a miss is owed
 *  with is named, null where none is. */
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
  const comments = commentsShown(found[0]?.text ?? "");
  const owed = { cause: excerpt.cause, excerpt: excerpt.name, reads };
  if (excerpt.source === "comment block") {
    return { ...owed, events: "none: the body mode draws no HTML comment" };
  }
  if (comments === 0) {
    return { ...owed, events: `none: the cut holds no ${COMMENT}` };
  }
  return {
    ...owed,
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
