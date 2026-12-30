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

const ANSWER_PREVIEW_CHARS = 280;
const ANSWER_QUERY = "zqanswerhead";

const GRAPH_EXCERPT_COMMENT_EVENT =
  "dispatch: a graph excerpt's cut holds the task form's empty comment";
const GRAPH_EXCERPT_MISS_EVENT =
  "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it";

export function referencedByPanel(page: Page): Locator {
  return page.getByRole("region", { name: "Referenced by" });
}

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
     cross join lateral (select text, version from document_block_history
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

const MENTION_ALONE = "the mention's excerpt is the form's heading that holds the mention, alone";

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

export interface GraphReadOf {
  readonly kind: "part_of" | null;
  readonly of: string;
}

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
    const kind = query.get("kind") || null;
    if (kind !== read.kind || !to.endsWith(read.of)) continue;
    const body = answer.body;
    const edges =
      body !== null && typeof body === "object" && "edges" in body ? body.edges : undefined;
    for (const edge of Array.isArray(edges) ? edges : []) {
      if (edge === null || typeof edge !== "object" || !("node" in edge)) continue;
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

export function expectExcerptTree(tree: DocumentJSON, excerpt: SeededExcerpt, what: string): void {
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
  if (excerpt.hidden) {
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

function projectedWords(root: Locator, what: string): Promise<string[]> {
  return settledValue(`the words ${what} projects`, () =>
    root.evaluate((element) =>
      [element, ...element.querySelectorAll("*")].flatMap((each) =>
        ["title", "aria-label", "alt"].flatMap((name) => each.getAttribute(name) ?? [])
      )
    )
  );
}

export function expectNoCommentWords(words: readonly string[], what: string): void {
  expect(
    words.filter((word) => word.includes("<!--") || word.includes("-->")),
    `${what}: no projected word holds the comment`
  ).toEqual([]);
}

export interface DrawnExcerpt {
  readonly row: Locator;
  readonly root: Locator;
  readonly presentation: "clamped" | "full";
  readonly render: RenderMode;
  readonly text: string;
  readonly projected: readonly string[];
}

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

export async function openedExcerpt(drawn: DrawnExcerpt, what: string): Promise<DrawnExcerpt> {
  await drawn.row.getByRole("button", { name: "Show more" }).click();
  await expect(drawn.row.getByRole("button", { name: "Show less" })).toHaveCount(1);
  return drawnIn(drawn.row, "full", `${what}, opened`);
}

export interface PickedExcerpt {
  readonly excerpt: SeededExcerpt;
  readonly id: string | null;
  readonly label: string;
  readonly row: string;
}

export function expectPickedBlock(picked: PickedExcerpt, found: readonly FoundExcerpt[]): string {
  const block = found[0]?.node.block_id;
  expect(typeof block, `${picked.excerpt.name}: the read names the part's block`).toBe("string");
  expect(picked.id, `${picked.excerpt.name}: the picked row is that block's`).toBe(
    `ref-picker-block-${block}`
  );
  return String(block);
}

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

function isTree(value: unknown): value is DocumentJSON {
  return value !== null && typeof value === "object" && "type" in value && value.type === "doc";
}

export function answerHead(answer: DocumentJSON): DocumentJSON {
  const head = treeHead(answer, ANSWER_PREVIEW_CHARS);
  return head as DocumentJSON;
}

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

export interface AnswerStart {
  readonly carried: Carried;
  readonly eligible: readonly number[];
  readonly evidence: Record<string, unknown>;
  readonly shown: string;
}

export async function answerStartShown(option: Locator, what: string): Promise<string> {
  const previews = option.locator("[data-markdown-preview]");
  await expect(previews, `${what}: the hit draws its snippet and its answer's start`).toHaveCount(
    2
  );
  const preview = previews.nth(1);
  await expectCompleted(preview, what);
  return shownText(preview, what);
}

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
