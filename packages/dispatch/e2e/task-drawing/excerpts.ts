/** Reads graph excerpts from API answers and from the Referenced by list, picker and search
 *  palette; asserts each task's tree and drawing, and records the log events the server owes. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { treeHead } from "../../web/src/features/refs/tree-fragment";
import { getArtifactBlocks } from "../api";
import { sql } from "../psql";
import { commentField, openFresh } from "../ref-picker";
import { RENDERED_BODY } from "../reference-surfaces";
import { searchable } from "../search";
import { sqlLiteral } from "../seed";
import { settledValue } from "../settled";
import { expect, type Locator, type Page } from "../test";
import { textOf } from "../witness/step-edits";
import type {
  CalloutMention,
  CitingDocument,
  ExcerptTarget,
  ReadNode,
  SeededExcerpt,
  SeededMention,
} from "./excerpt-seeds";
import { expectCompleted, openSearch, type RenderMode, renderMode, searchOption } from "./mounts";
import type { ProbedFunction } from "./paint-probes";
import { type Carried, commentsShown, expectConsumed, paintInputs } from "./rows";
import { latestText } from "./seed";
import { shownText, type WatchedAnswers } from "./surfaces";
import { COMMENT, type FormInput, formInputOf, htmlOccurrences } from "./trees";

/** How many characters of an answer's text an ask hit draws (`ANSWER_PREVIEW_CHARS`,
 *  `AskHitStatus.tsx`), which cuts the answer's tree (`treeHead`). */
const ANSWER_PREVIEW_CHARS = 280;
/** The word the answered ask's question and answer hold, which the palette searches for. */
const ANSWER_QUERY = "zqanswerhead";

/** The two lines the server logs of a graph excerpt (`graphExcerptCommentEvent` and
 *  `graphExcerptMissEvent`, `graph_excerpt_comments.go`), each a `log/slog` message. */
const GRAPH_EXCERPT_COMMENT_EVENT =
  "dispatch: a graph excerpt's cut holds the task form's empty comment";
const GRAPH_EXCERPT_MISS_EVENT =
  "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it";

/** The Referenced by list a page draws (`ReferencedBy`). */
export function referencedByPanel(page: Page): Locator {
  return page.getByRole("region", { name: "Referenced by" });
}

/** Asserts what decided the comment of `mention`'s excerpt in the reads `found`, as the store holds
 *  it at the read, and answers it for the row's evidence. `seedCalloutMention` in `excerpt-seeds.ts`
 *  explains the saved text, stored cut and proof available for each callout. This read checks the
 *  unindexed mention's stamped cut or the indexed block's latest recorded text and its SHA-256. */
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
  expect(recorded.version, `${mention.name}: the block text is recorded at the saved version`).toBe(
    mention.version
  );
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

export interface FoundExcerpt {
  readonly text: string;
  readonly tree: DocumentJSON;
  readonly node: ReadNode;
  readonly to: string;
  readonly kind: string | null;
  readonly requestId: string;
  readonly startedAt: number;
  readonly endedAt: number;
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
      found.push({
        endedAt: answer.endedAt,
        kind,
        node,
        requestId: answer.requestId,
        startedAt: answer.startedAt,
        text: String(drawn?.text),
        to,
        tree,
      });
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

/** What the server owes the log for each read that drew `excerpt` (`logExcerptComments`), made
 *  here from the seed and the read, never read from the server: one comment event naming the
 *  node, how many comments its cut holds and how many task-form comments classification hides,
 *  and one miss event of its cause where it misses; nothing for a cut holding no `<!-- -->`.
 *  Body drawing already drops HTML comments, so its event owes no classification hides or miss.
 *  Request identities and browser timing let the log reader attribute events without treating
 *  a duplicate event in an earlier read as evidence of a later read. */
export function owedExcerptLog(
  excerpt: SeededExcerpt,
  found: readonly FoundExcerpt[]
): Record<string, unknown> {
  const reads = found.map((read) => ({
    endedAt: new Date(read.endedAt).toISOString(),
    endedAtMs: read.endedAt,
    kind: read.kind,
    node: read.node.id ?? null,
    node_kind: read.node.kind ?? null,
    requestId: read.requestId,
    startedAt: new Date(read.startedAt).toISOString(),
    startedAtMs: read.startedAt,
    to: read.to,
  }));
  const comments = commentsShown(found[0]?.text ?? "");
  const body = excerpt.source === "comment block";
  const cause = body ? null : excerpt.cause;
  const owed = { cause, excerpt: excerpt.name, per_read: body, reads };
  const neither = [GRAPH_EXCERPT_COMMENT_EVENT, GRAPH_EXCERPT_MISS_EVENT];
  if (comments === 0) {
    return { ...owed, absent: neither, events: `none: the cut holds no ${COMMENT}` };
  }
  return {
    ...owed,
    absent: cause === null ? [GRAPH_EXCERPT_MISS_EVENT] : [],
    events: {
      comment: {
        attrs: { comments, hidden: !body && excerpt.hidden ? comments : 0 },
        message: GRAPH_EXCERPT_COMMENT_EVENT,
      },
      miss:
        cause === null ? null : { attrs: { cause, comments }, message: GRAPH_EXCERPT_MISS_EVENT },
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

/** One block row of the `[[` picker: its excerpt, its element's id, its label's words
 *  (`RefRowLabel`, drawn through `PlainText`) and the whole row's. */
export interface PickedExcerpt {
  readonly excerpt: SeededExcerpt;
  readonly id: string | null;
  readonly label: string;
  readonly row: string;
}

/** Requires the picked row to be the block row of the node the part_of read answered for its
 *  excerpt, which `excerpt.is` has held to its owner: `useRefPicker`'s `ref-picker-block-<id>` of
 *  that node's block. Answers the block's id. */
export function expectPickedBlock(picked: PickedExcerpt, found: readonly FoundExcerpt[]): string {
  const block = found[0]?.node.block_id;
  expect(typeof block, `${picked.excerpt.name}: the read names the part's block`).toBe("string");
  expect(picked.id, `${picked.excerpt.name}: the picked row is that block's`).toBe(
    `ref-picker-block-${block}`
  );
  return String(block);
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
      id: await shown.getAttribute("id"),
      label: await shownText(label, what),
      row: await shownText(shown, what),
    });
  }
  return picked;
}

/** A holder whose parts the `[[` picker lists: how it is searched for and picked, the graph read
 *  of its parts, and each of its excerpts with its row. */
export interface PickerHolder {
  readonly kind: "document" | "comment" | "ask";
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

/** The ask as a holder of parts, found by its question's words, its question's one block the one
 *  row of an ask's part the list holds (`blockKindOf`'s `ask-part`): a block excerpt of an ask's
 *  part. The picker draws no item's head as a graph excerpt: its ask row draws a search snippet. */
export function askParts(
  part: SeededExcerpt & { readonly askId: string; readonly words: string }
): PickerHolder {
  return {
    excerpts: [
      {
        excerpt: part,
        row: (list) => list.locator('[role="option"][data-ref-kind="ask-part"]'),
      },
    ],
    kind: "ask",
    query: part.words,
    read: { kind: "part_of", of: `/${part.askId}` },
    words: part.words,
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
 *  drawing from its tree. The palette searches once the keyword search answers the ask. */
export async function answerPreview(page: Page, askId: string): Promise<Locator> {
  await searchable(ANSWER_QUERY, "ask", askId);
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

/** What the start of an ask hit's answer drew, where the answer's tree holds a task form's
 *  comment: the start's tree, labelled for `expectConsumed`, the eligible ordinals it must be
 *  drawn under, its evidence and the words it shows. */
export interface AnswerStart {
  readonly carried: Carried;
  readonly eligible: readonly number[];
  readonly evidence: Record<string, unknown>;
  readonly shown: string;
}

/** The words the start of an ask hit's answer shows: the hit's second preview (`AskHitStatus`),
 *  drawn to completion. */
export async function answerStartShown(option: Locator, what: string): Promise<string> {
  const previews = option.locator("[data-markdown-preview]");
  await expect(previews, `${what}: the hit draws its snippet and its answer's start`).toHaveCount(
    2
  );
  const preview = previews.nth(1);
  await expectCompleted(preview, what);
  return shownText(preview, what);
}

/** Asserts the start of `hit`'s answer where the answer's tree holds a task form's comment: the
 *  start's tree, a cut of the answer's (`treeHead`), keeps the task's checked state and the block
 *  after its first paragraph, and the start draws each such comment as nothing, every other
 *  `html` value in order, and the words of each block after the list. Where `wanted` names the
 *  state and block the answer was written with, both the answer's tree and its start's hold that
 *  state and that block, which must be one. Answers nothing for a hit with no answer or whose
 *  answer holds no such comment, which `excerpt-kept` holds. */
export async function expectAnswerStart(
  name: string,
  hit: Readonly<Record<string, unknown>>,
  option: Locator,
  wanted?: Pick<FormInput, "block" | "checked">
): Promise<AnswerStart | undefined> {
  const ask = hit.ask as { answer?: { text_tree?: unknown } | null } | null | undefined;
  if (!isTree(ask?.answer?.text_tree)) return undefined;
  const whole = answerTreeOf(hit);
  const head = answerHead(whole);
  const occurrences = htmlOccurrences(head);
  const eligible = occurrences.flatMap(({ ordinal, qualifies }) =>
    qualifies && ordinal !== null ? [ordinal] : []
  );
  if (eligible.length === 0) return undefined;
  const what = `${name}'s answer start`;
  const form = formInputOf(head, what);
  const own = formInputOf(whole, `${name}'s answer`);
  expect(
    { block: form.block, checked: form.checked, value: form.comment.value },
    `${what}: the tree keeps the task's state, its comment and its block`
  ).toEqual({ block: own.block, checked: own.checked, value: COMMENT });
  if (wanted !== undefined) {
    const written = { block: wanted.block, checked: wanted.checked };
    expect(
      written.block,
      `${name}: the answer was written with a block in its task`
    ).not.toBeNull();
    expect(
      {
        answer: { block: own.block, checked: own.checked },
        start: { block: form.block, checked: form.checked },
      },
      `${name}: the answer and its start hold the state and block it was written with`
    ).toEqual({ answer: written, start: written });
  }
  const shown = await answerStartShown(option, what);
  let from = 0;
  for (const occurrence of occurrences) {
    if (occurrence.ordinal !== null && eligible.includes(occurrence.ordinal)) continue;
    const at = shown.indexOf(occurrence.value, from);
    expect(at, `${what} shows ${occurrence.value} after offset ${from}`).toBeGreaterThanOrEqual(0);
    from = at + occurrence.value.length;
  }
  expect(commentsShown(shown), `${what} hides exactly the task form's comments`).toBe(
    occurrences.filter((occurrence) => occurrence.ordinal !== null).length - eligible.length
  );
  for (const block of head.content ?? []) {
    if (block.type === "bullet_list" || block.type === "ordered_list") continue;
    expect(shown, `${what} shows the ${block.type} after the task`).toContain(textOf(block));
  }
  if (wanted?.block != null) {
    expect(shown, `${what} shows the ${wanted.block.type} in the task`).toContain(
      wanted.block.text
    );
  }
  const preview = option.locator("[data-markdown-preview]").nth(1);
  return {
    carried: { label: `${name}: answer's start`, tree: head },
    eligible,
    evidence: {
      case: name,
      input: {
        eligible,
        head,
        mode: "the answer's text_tree cut by treeHead (ANSWER_PREVIEW_CHARS), cut scope",
        wanted: wanted ?? null,
        whole,
      },
      mount: "search palette ask hit, AskHitStatus MarkdownPreview of the answer's start",
      render: await renderMode(preview),
      shown,
    },
    shown,
  };
}
