/** Seeds the graph excerpts of the task-comment drawing rows and their sources, then waits for the
 *  block index to list each edge (`awaitListed`).
 *
 *  These excerpts are seeded:
 *
 *  - a document block's stored cut: a project document whose paragraphs each cite the target
 *    document, so the target's Referenced by list and the document's picker parts list each
 *    paragraph's block, whose stored cut the authenticated test hook
 *    `POST /api/v1/artifacts/{id}/_test/block-cut` (`api/block_cut_hook.go`) sets on Dispatch A's
 *    own port, through `processHook` (`e2e/witness/surfaces.ts`), with the text the server reads it
 *    against (the block's latest recorded text and its SHA-256), with no text (the block keeps the
 *    one it was indexed with), or with every recorded text deleted (`text_gone`);
 *  - a comment block's stored cut: a comment whose one top-level block holds a task form and a
 *    citation of the target, read in the body mode (`pmdoc.DisplayBody`), which leaves every HTML
 *    comment out on either build;
 *  - an item's head, which the read cuts from the item's own text: an ask opened on the target
 *    document, listed by its question's first 240 runes (`excerptRunes`, `refs/heads.go`);
 *  - a mention's cut: a project document whose task form's heading cites the target, listed by
 *    that heading's block; and the spec of an issue whose callout's `title` cites the target,
 *    written by the issue's real create. `seedCalloutMention` explains the saved text, stored cut
 *    and proof available for indexed and unindexed callouts.
 *
 *  Beside them, the excerpt-kept rows seed an answered ask, the start of whose answer an ask hit
 *  draws in the search palette (`AskHitStatus`). */

import { MAX_BLOCK_ID_BYTES } from "@legion/contracts/dispatch-block-ref";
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
import { sqlLiteral } from "../seed";
import { expect, type Locator } from "../test";
import { processHook } from "../witness/surfaces";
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
import { asker, PROJECT } from "./rows";
import { latestText, publishedWrite, storedVersion, WITH_TREES } from "./seed";
import { formOf } from "./surfaces";
import { COMMENT, type FormInput, formInputOf } from "./trees";

/** The longest cut the server stores of a document block's text, in runes (`BlockExcerptRunes`,
 *  `refs/heads.go`): a long block's stored cut is its first this many. */
const BLOCK_EXCERPT_RUNES = 480;

/** The cause a miss is logged with (`graphExcerptMissGone`, `graphExcerptMissNoProof`,
 *  `graphExcerptMissGuard`), or null for an excerpt that misses nothing. */
export type MissCause = "gone source" | "no proven whole text" | "guard stopped" | null;

/** The element weight the server refuses a complete parse past (`MaxDocumentElements`,
 *  `pmdoc/elements.go`). */
const MAX_DOCUMENT_ELEMENTS = 65_536;

/** c-drawing's over-wide-table fixture: `form`'s text, then, inside its task, a table whose row
 *  is wider than its header, which the display read refuses as one block. */
function overWideTableText(form: DrawingFixture): string {
  return `${form.markdown}\n  | H |\n  | - |\n  | a | EXTRA |\n`;
}

/** c-drawing's weighed-limit fixture: `form`'s text, then headings enough that the weighed
 *  element limit refuses the complete parse. */
function weighedLimitText(form: DrawingFixture): string {
  return `${form.markdown}\n${"# a\n".repeat(MAX_DOCUMENT_ELEMENTS / 4 + 1)}`;
}

/** c-drawing's guard-stopped fixture: `form`'s text, then a paragraph of lines enough that the
 *  element guard stops the parse part-way (`parseCount.stopped`). The three texts are those of
 *  `api/graph_excerpt_comments_test.go`, with the corpus form in place of its `# KEEP` task. */
function guardStoppedText(form: DrawingFixture): string {
  return `${form.markdown}\n${"a\n".repeat(70_000)}`;
}

/** One node of a graph read, as far as these rows read it. */
export interface ReadNode {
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
  readonly source:
    | "document block"
    | "document mention"
    | "comment block"
    | "ask part"
    | "item head";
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
  /** The clause of c-drawing's run the excerpt serves, where it was added for one. */
  readonly clause?: string;
}

/** A project document a row lists excerpts under: its id, slug, page and address. */
export interface ExcerptTarget {
  readonly id: string;
  readonly slug: string;
  readonly path: string;
  readonly address: string;
}

/** A project document whose blocks each cite a target and hold a cut the hook stored: the word
 *  its text holds, which the picker finds it by, and its excerpts, each with its block's id and
 *  the cut the hook stored for it. */
export interface CitingDocument {
  readonly id: string;
  readonly slug: string;
  readonly word: string;
  readonly excerpts: readonly (SeededExcerpt & {
    readonly blockId: string;
    readonly cut: string;
  })[];
}

/**
 * Waits until no index pass will index `artifactId` again by itself: its document_block_versions
 * row holds a version, the store stated the document at that version (store_version), no mark
 * stands (store_owed_at), and no row of the reference forms queues or of refs_grammar_owed names
 * it. A block-index tick marks owed only a document whose store_version is not its version (docs'
 * markVersionedDocuments), and the reconciliation indexes only a document that a null version or
 * a mark leaves owed; the forms duty indexes again each document a forms queue still holds (docs'
 * drainFormsDocument), and a document a build indexed that does not read every form stays in the
 * queue of the forms it lacks. Every such pass writes each block's excerpt anew, over a cut the
 * hook stored. The queues are named, so a queue main adds later is not waited for; a pass it
 * drives that rewrites a cut fails the read-back before the next read (expectCutsHeld).
 */
async function awaitBlockIndexSettled(artifactId: string, what: string): Promise<void> {
  const id = sqlLiteral(artifactId);
  const queued = (table: string, kinds: string) =>
    `'${table}', exists (select 1 from ${table} where kind in (${kinds}) and id = ${id}::uuid)`;
  let seen = "no read";
  try {
    await expect
      .poll(
        async () => {
          seen = await sql(
            `select json_build_object('version', b.version, 'store_version', b.store_version,
               'store_owed_at', b.store_owed_at,
               ${queued("refs_forms_owed", "'artifact'")},
               ${queued("refs_decisions_forms_owed", "'artifact'")},
               ${queued("refs_decisions_forms_seed_owed", "'artifact'")},
               ${queued("refs_store_forms_owed", "'artifact'")},
               ${queued("refs_result_forms_owed", "'artifact'")},
               ${queued("refs_grammar_owed", "'artifact', 'scope'")})::text
             from document_block_versions b where b.artifact_id = ${id}::uuid`
          );
          if (seen === "") return false;
          const { version, store_version, store_owed_at, ...queues } = JSON.parse(seen) as {
            version: number | null;
            store_version: number | null;
            store_owed_at: string | null;
          } & Record<string, unknown>;
          return (
            version !== null &&
            store_version === version &&
            store_owed_at === null &&
            Object.values(queues).every((held) => held === false)
          );
        },
        { timeout: 120_000 }
      )
      .toBe(true);
  } catch (error) {
    throw new Error(`${what}: the document's index did not settle; the last read was ${seen}`, {
      cause: error,
    });
  }
}

/** Requires each hooked cut of `citing` to stand in its block's row of document_blocks, holding
 *  the comment, right before `reader` reads it: a pass that indexed the document again would have
 *  written the block's own words over it, and a read of those words compares no stored cut. The
 *  row is read as JSON, since `sql` trims its output and a cut can end in a line feed. */
export async function expectCutsHeld(citing: CitingDocument, reader: string): Promise<void> {
  for (const excerpt of citing.excerpts) {
    const raw = await sql(
      `select to_json(excerpt)::text from document_blocks
       where artifact_id = ${sqlLiteral(citing.id)}::uuid and block_id = ${sqlLiteral(excerpt.blockId)}`
    );
    const what = `${excerpt.name}: the hooked cut stands before ${reader} reads it`;
    expect(raw, `${what}: the block's row is read`).not.toBe("");
    const stored: unknown = JSON.parse(raw);
    expect(stored, what).toBe(excerpt.cut);
    expect(stored, `${what}, holding the comment`).toContain(COMMENT);
  }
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
  readonly clause?: string;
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
 *  and each paragraph's block given its cut by the hook, once no index pass will index the
 *  document again by itself (awaitBlockIndexSettled). The document is created on Dispatch A,
 *  where the hook writes: an index of the document by a build that does not read every
 *  reference form leaves it in a forms queue that only A's forms duty drains. */
async function seedCitingDocument(
  word: string,
  target: ExcerptTarget,
  cuts: readonly StoredCut[]
): Promise<CitingDocument> {
  const paragraphs = cuts.map((_, index) => `Cut ${index + 1} of ${word} cites ${target.address}.`);
  const { artifact } = await createProjectDocument(
    PROJECT,
    { content: `${paragraphs.join("\n\n")}\n`, name: `${word}.md` },
    { process: "a" }
  );
  await awaitBlockIndexSettled(artifact.id, `${word}.md`);
  const excerpts: (SeededExcerpt & { readonly blockId: string; readonly cut: string })[] = [];
  for (const [index, cut] of cuts.entries()) {
    const block = await blockId(artifact.id, paragraphs[index] ?? "");
    const answer = await processHook(
      "a",
      "POST",
      `/api/v1/artifacts/${artifact.id}/_test/block-cut`,
      {
        body: {
          block_id: block,
          excerpt: cut.excerpt,
          ...(cut.text === undefined ? {} : { text: cut.text }),
          ...(cut.gone === true ? { text_gone: true } : {}),
        },
      }
    );
    expect(answer.status, `the block-cut hook: ${JSON.stringify(answer.body)}`).toBe(200);
    excerpts.push({
      blockId: block,
      cut: cut.excerpt,
      cause: cut.cause,
      clamped: cut.clamped,
      ...(cut.clause === undefined ? {} : { clause: cut.clause }),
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
 *  blocks hold three forms on their cuts, the fourth on its proven whole text, a long text's head
 *  and the first form cut where its heading closes its task over each of c-drawing's
 *  over-wide-table, weighed-limit and guard-stopped texts; a comment whose block holds the first
 *  form and cites the target; an ask on the target whose question, a task over a code block, the
 *  read cuts as its head, and that question's block as the ask's part; a document holding each of
 *  the over-wide-table and weighed-limit texts whole, for their display reads; and the issue whose
 *  Comment box hosts the picker. */
export interface ReferencedExcerpts {
  readonly target: ExcerptTarget;
  readonly citing: CitingDocument;
  readonly comment: SeededExcerpt & { readonly commentId: string };
  readonly ask: SeededExcerpt & { readonly askId: string };
  readonly askPart: SeededExcerpt & { readonly askId: string; readonly words: string };
  readonly literal: readonly {
    readonly name: string;
    readonly id: string;
    readonly version: number;
    readonly form: string;
  }[];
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
  // c-drawing's three exceptional texts, each cut where the form's heading closes its task: the
  // cut's own parse decides the comment, so no whole text is read or missed.
  const overTheText = (text: string, what: string, clause: string): StoredCut => ({
    ...onItsCut(checkedHeading),
    clause,
    name: `${checkedHeading.name} cut where its heading closes the task, over ${what}, decided on its cut`,
    text,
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
    overTheText(
      overWideTableText(checkedHeading),
      "c-drawing's over-wide-table text",
      "c-drawing: the over-wide-table fixture at a known offset after its heading's line: the qualifying node is left out of the excerpt tree, the checked state and the child block stay, and the comment adds no word to what is drawn"
    ),
    overTheText(
      weighedLimitText(checkedHeading),
      "c-drawing's weighed-limit text",
      "c-drawing: the weighed-limit fixture at the matching offset: the qualifying node is left out of the excerpt tree, the checked state and the child block stay, and the comment adds no word to what is drawn"
    ),
    overTheText(
      guardStoppedText(checkedHeading),
      "c-drawing's guard-stopped text",
      "c-drawing: the guard-stopped fixture at an offset where a complete line inside the cut closes the paragraph: the on-cut way leaves the node out"
    ),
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
  // The question's one block is the ask's part, whose stored cut the picker's Blocks control of
  // the ask lists: a block excerpt of an ask's part, decided on its cut, where the fence closes
  // the task's first paragraph.
  const askPart: SeededExcerpt & { readonly askId: string; readonly words: string } = {
    askId: ask.askId,
    cause: null,
    clamped: false,
    clause:
      "c-drawing: a block excerpt in the reference picker, here the block of an ask's part; the picker draws no item's head as a graph excerpt, and its ask row draws a search snippet (task drawing/headline)",
    fixture: code,
    form: formWith(code, true),
    hidden: true,
    is: (node) =>
      node.kind === "block" && node.parent?.kind === "ask" && node.parent.id === ask.askId,
    name: `${code.name}, the block of an ask's part`,
    rows: () => {
      throw new Error("an ask's part is listed by the picker's Blocks control alone");
    },
    source: "ask part",
    text: (text) => text.trimEnd() === code.markdown.trimEnd(),
    words: "code CHARLIE",
  };
  // The API refuses the over-wide table, so each text is stored byte for byte by the
  // stored-version hook as a version of an issue's spec, uncounted: the reader counts no task of a
  // text whose parse the weighed limit refuses.
  const literal = await Promise.all(
    [
      { name: "c-drawing's over-wide-table text", text: overWideTableText(checkedHeading) },
      { name: "c-drawing's weighed-limit text", text: weighedLimitText(checkedHeading) },
    ].map(async ({ name, text }) => {
      const issue = await createIssue({ force: true, project: PROJECT, title: `Stored ${name}` });
      const answer = await processHook(
        "a",
        "POST",
        `/api/v1/artifacts/${issue.primary_artifact_id}/_test/stored-version`,
        { body: { markdown: text, task_progress: "uncounted" } }
      );
      expect(
        answer.status,
        `${name}: the stored-version hook: ${JSON.stringify(answer.body)}`
      ).toBe(200);
      const version = (answer.body as { version?: { number?: unknown } } | null)?.version?.number;
      expect(typeof version, `${name}: the stored version's number`).toBe("number");
      return {
        form: checkedHeading.markdown,
        id: issue.primary_artifact_id,
        name,
        version: Number(version),
      };
    })
  );
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  return { ask, askPart, citing, comment, host: host.key, literal, target };
}

/** Everything the excerpt-kept rows draw: the target, a citing document whose blocks hold a cut
 *  right after a comment with words after it in the block's text, a cut whose text is gone, a
 *  cut its block's text does not start with, and a cut right after a comment over c-drawing's
 *  guard-stopped text, an ask on the target whose question's head the read cuts right after a
 *  comment with words after it, a document whose task form's heading cites the target, the
 *  unindexed and indexed callout mentions described by `seedCalloutMention`, an answered ask whose
 *  answer's start keeps a comment with words after it, and the issue whose Comment box hosts the
 *  picker. */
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
export type SeededMention = SeededExcerpt & { readonly heading: string };

export async function seedKeptExcerpts(): Promise<KeptExcerpts> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const target = await seedTarget("kepttarget.md");
  const after = wordsAfterFixture();
  const [checkedHeading, uncheckedHeading, checkedQuote] = formFixtures();
  if (
    checkedHeading === undefined ||
    uncheckedHeading === undefined ||
    checkedQuote === undefined
  ) {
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
    {
      // The comment's paragraph runs to the cut's end, so only the whole text could decide it,
      // and the element guard stops that text's parse part-way: the comment keeps its node.
      cause: "guard stopped",
      clamped: false,
      clause:
        "c-drawing: the guard-stopped fixture at an offset where the paragraph runs to the cut's end: the comment keeps its node, draws as at main commit f6e969538d9747d457ad3cf40e39593b7e7e07c6, and the server logs the miss with the cause that the guard stopped the whole-text parse",
      excerpt: cutAfterComment(checkedHeading),
      fixture: checkedHeading,
      form: formWith(checkedHeading, false),
      hidden: false,
      name: `${checkedHeading.name} cut right after its comment, over c-drawing's guard-stopped text`,
      text: guardStoppedText(checkedHeading),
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
  // Each mention waits for its edge to be listed with its cut, at most two passes of the
  // block-index reconciliation where its write lists none in its own request.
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
  /** The version the real save wrote, which the cut is stamped with and which equals the live
   *  text: the stamped text, with the comment alone in its task's first paragraph, where the
   *  callout is unindexed, and the text with words after the comment where it is indexed. */
  readonly version: number;
  readonly calloutId: string;
  /** The callout's first 480 runes, which end right after the comment: the same in both texts. */
  readonly cut: string;
}

/** Seeds a callout mention, its callout indexed or not as `indexing` says, by the real write of an
 *  issue whose spec is the saved text (`publishedWrite`), so the live text equals the version the
 *  write stores. The stamped text and its twin with words after the comment share their first
 *  480 runes, which end right after the comment, and a mention's stored cut is a block's first 480
 *  runes (`BlockExcerptRunes`), so the cut does not depend on which of the two it was cut from.
 *
 *  An unindexed callout is no node, so no block holds the mention and the document's own mention
 *  edge is listed with the cut stored on it (`documentMentionExcerpts`), which carries no proof of
 *  its whole text. Its row stands for a cut an earlier build stored from live text that differed
 *  from the stamped version only past the cut: a real save of the stamped text stores the same cut
 *  and stamp byte for byte, and a read cannot tell the two rows apart. The comment keeps its node,
 *  and the miss is logged with the cause `no proven whole text`. An indexed callout is saved with
 *  words after the comment, and its block is the edge (`heldByABlock` hides the document's), with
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
  const cut = stamped.markdown.slice(0, BLOCK_EXCERPT_RUNES);
  expect(cut.endsWith(COMMENT), `${stamped.name}: the cut ends right after the comment`).toBe(true);
  expect(
    live.markdown.slice(0, BLOCK_EXCERPT_RUNES),
    `${live.name}: the text with words after the comment differs from the stamped text only past the cut`
  ).toBe(cut);
  expect(
    live.markdown.slice(BLOCK_EXCERPT_RUNES).split("\n")[0]?.trim(),
    `${live.name}: the words after the comment stand past the cut`
  ).not.toBe("");
  const saved = indexing === "unindexed" ? stamped : live;
  const [callout] = saved.tree.content ?? [];
  expect(callout?.type, `${saved.name} opens with a callout`).toBe("callout");
  const calloutId = callout?.attrs?.blockId;
  if (typeof calloutId !== "string") throw new Error(`${saved.name}'s callout carries no id`);
  expect(
    Buffer.byteLength(calloutId) > MAX_BLOCK_ID_BYTES,
    `${saved.name}: the callout's id is past a graph node's bound only where it is unindexed`
  ).toBe(indexing === "unindexed");
  const written = await publishedWrite(
    PROJECT,
    `Mention in an ${indexing} callout`,
    saved.markdown
  );
  if (!written.accepted) {
    throw new Error(`${saved.name}: the real save was refused: ${written.refusal}`);
  }
  const { artifactId, issueKey } = written;
  // The issue's create writes its spec as the document's first version.
  const version = 1;
  expect(
    (await storedVersion(artifactId, version)).markdown,
    `${saved.name}: the saved version holds the text byte for byte`
  ).toBe(saved.markdown);
  expect(
    (await latestText(artifactId)).markdown,
    `${saved.name}: the live text equals the saved version`
  ).toBe(saved.markdown);
  const is =
    indexing === "unindexed"
      ? (node: ReadNode): boolean => node.kind === "artifact" && node.id === artifactId
      : (node: ReadNode): boolean => node.kind === "block" && node.block_id === calloutId;
  // Where the edge never serves the cut, the failure names what it served last, and from where.
  const what = `the real save lists the mention in the ${indexing} callout`;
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
    name: `a mention in an ${indexing} callout's title, cut from its saved version`,
    // The issue's spec is its own source, of one row.
    rows: (panel) => {
      const link = panel.page().locator(`a[href^="/issues/${issueKey}/"]`);
      return rowsOf(cards(panel).filter({ has: link }));
    },
    source: indexing === "unindexed" ? "document mention" : "document block",
    text: (text) => text === cut,
    version,
  };
}
/** How long `awaitListed` waits: two passes of the block-index reconciliation, 30 s apart, and
 *  the settlement of a document's live tree between them (`DISPATCH_TEST_SETTLE_DELAY`, 250 ms). */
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
