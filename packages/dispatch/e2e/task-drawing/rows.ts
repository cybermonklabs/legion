/** What the one-process rows and the multiprocess rows of the task-comment drawing share: the
 *  seeds every surface draws, the check that the tree a production drawing function was handed is
 *  the tree its response carried (actual-input preservation), and the checks of a response's tree
 *  and of a search hit's contract. */

import { snippetText } from "@legion/contracts/dispatch-snippet";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { plannerSession, setLiveSessions } from "../agents";
import {
  answerAsk,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  seedAskWithQuestion,
} from "../api";
import { webDistOf } from "../harness-processes";
import { searchable } from "../search";
import { settledValue } from "../settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page } from "../test";
import { asUser } from "../users";
import {
  askSource,
  type DrawingFixture,
  documentSource,
  formFixtures,
  negativeFixtures,
  originCase,
} from "./fixtures";
import { renderMode } from "./mounts";
import {
  type PaintInput,
  type ProbedFunction,
  probeMismatches,
  probePaintInputs,
  readPaintInputs,
} from "./paint-probes";
import { type SeededDocument, seedDocument, storeUncountedVersion, WITH_TREES } from "./seed";
import {
  type EditorState,
  expectBoxAndBlock,
  expectCommentsShown,
  expectHtmlFollowsPredicate,
  formOf,
  markerAbsence,
  shownText,
  treesOf,
  type WatchedAnswers,
} from "./surfaces";
import { COMMENT, formInputOf, htmlOccurrences, treeDifferences } from "./trees";

/** The project every row seeds its issues in. */
export const PROJECT = "DRAW";

/** The session that asks every Inbox question, so each is an open ask in alice's Inbox. */
export const asker = {
  actor: { id: "e2e-task-drawing", kind: "session" as const },
  as: "agent" as const,
};

/** The word every form fixture and every negative fixture but the plain paragraph holds, which
 *  the probes keep a document by. */
export const FIXTURE_WORDS = ["CHARLIE"];

/** What the probes keep the referenced documents by (`seedReferencedDocuments`): the fixtures'
 *  word, and the comment itself, since the plain paragraph holds nothing else. */
export const REFERENCED_WORDS = [...FIXTURE_WORDS, COMMENT];

/** The word every search-origin source holds, which the palette and the picker search for. */
export const ORIGIN_QUERY = "zqorigin";

/** The words of each picker row's ask that tell its row apart. */
export const PICKER_WORDS: Readonly<Record<string, string>> = {
  "ask-comment-split-pieces": "before split pieces",
  "ask-question": "follows the question task",
};

/** Whether `fixture` holds the task form's comment. */
export function isForm(fixture: DrawingFixture): boolean {
  return fixture.occurrences.some((occurrence) => occurrence.qualifies);
}

/** The fixtures an ask's question can hold: every form and negative shape but the plain
 *  paragraph, whose question is nothing but a comment and so holds no words an ask asks. The
 *  document rows draw that shape. */
export function askFixtures(): DrawingFixture[] {
  return [...formFixtures(), ...negativeFixtures()].filter(
    (fixture) => fixture.name !== "inline-drawing-plain-paragraph"
  );
}

/** Probes `context`, a context of this tree's page (Dispatch A's), for the trees its drawing
 *  functions are handed, keeping those that hold one of `words`. */
export async function probeContext(
  context: BrowserContext,
  words: readonly string[]
): Promise<void> {
  await probePaintInputs(context, webDistOf("a"), words);
}

/** A context signed in as alice whose pages report each tree the probed functions are handed,
 *  keeping those that hold one of `words`. */
export async function probedContext(
  browser: Browser,
  words: readonly string[]
): Promise<BrowserContext> {
  const context = await asUser(browser, "alice");
  await probeContext(context, words);
  return context;
}

/** Every tree the probed functions of `page` were handed, read once two reads agree; a chunk the
 *  page was served unprobed fails the row here. */
export async function paintInputs(page: Page): Promise<readonly PaintInput[]> {
  expect(probeMismatches(page.context()), "every probed chunk was served as built").toEqual([]);
  const read = await settledValue("the trees the drawing functions were handed", () =>
    readPaintInputs(page)
  );
  expect(read.errors, "no probe failed to read its input").toEqual([]);
  return read.inputs;
}

/** One tree a response carried, named for a failure. */
export interface Carried {
  readonly label: string;
  readonly tree: DocumentJSON;
}

/** Asserts that every tree `name` was handed is one of `carried`, unchanged by the drawing:
 *  actual-input preservation, which a drawing that took the
 *  comment out of its tree to hide it fails however right it looks. Answers the scopes each
 *  carried tree was drawn under. */
function consumedScopes(
  inputs: readonly PaintInput[],
  name: ProbedFunction,
  carried: readonly Carried[]
): Map<string, PaintInput["scope"][]> {
  const scopes = new Map<string, PaintInput["scope"][]>();
  for (const input of inputs.filter((candidate) => candidate.name === name)) {
    const matched = carried.filter((tree) => treeDifferences(tree.tree, input.before).length === 0);
    expect(
      matched.map((tree) => tree.label),
      `${name} was handed a tree no response carried: ${JSON.stringify(input.before)}`
    ).not.toEqual([]);
    expect(treeDifferences(input.before, input.after), `${name} changed the tree it drew`).toEqual(
      []
    );
    for (const tree of matched) {
      scopes.set(tree.label, [...(scopes.get(tree.label) ?? []), input.scope]);
    }
  }
  return scopes;
}

/** `consumedScopes`, and each tree of `drawn` - every carried tree, unless a row names the ones it
 *  must see drawn - among those `name` was handed. */
export function expectConsumed(
  inputs: readonly PaintInput[],
  name: ProbedFunction,
  carried: readonly Carried[],
  drawn: readonly Carried[] = carried
): Map<string, PaintInput["scope"][]> {
  const scopes = consumedScopes(inputs, name, carried);
  for (const tree of drawn) {
    expect(scopes.has(tree.label), `${name} drew the tree of ${tree.label}`).toBe(true);
  }
  return scopes;
}

/** Asserts `tree`, a response's reading of `fixture`, keeps what its own tree holds: a form's
 *  comment, its state and its block, or a negative shape's every `html` value with no comment the
 *  predicate takes. */
export function expectKept(tree: DocumentJSON, fixture: DrawingFixture, what: string): void {
  if (isForm(fixture)) {
    const kept = formInputOf(tree, what);
    const own = formOf(fixture);
    expect({ block: kept.block, checked: kept.checked, value: kept.comment.value }, what).toEqual({
      block: own.block,
      checked: own.checked,
      value: own.comment.value,
    });
    return;
  }
  expect(
    htmlOccurrences(tree).map((occurrence) => ({
      qualifies: occurrence.qualifies,
      value: occurrence.value,
    })),
    what
  ).toEqual(
    fixture.occurrences.map((occurrence) => ({ qualifies: false, value: occurrence.value }))
  );
}

/** Asserts an editor's state draws `fixture` as the rule says - each `html` node as the predicate
 *  reads the editor's own tree, a form's box, state and block shown and its comment not, a
 *  negative shape's every comment shown - and answers its evidence. */
export async function expectEditorDrawing(
  root: Locator,
  state: EditorState,
  fixture: DrawingFixture,
  what: string
): Promise<Record<string, unknown>> {
  expectHtmlFollowsPredicate(state, htmlOccurrences(state.doc), what);
  const text = await shownText(root, what);
  expectKept(state.doc, fixture, `${what}: the editor's own tree`);
  if (isForm(fixture)) {
    expect(markerAbsence(text, formOf(fixture)), what).toEqual([]);
    await expectBoxAndBlock(root, formOf(fixture));
  } else {
    expectCommentsShown(text, fixture, what);
  }
  return { html: state.html, selection: state.selection, shown: text, tree: state.doc };
}

/** One open ask a row seeded, with the fixture its question is. */
export interface SeededAsk {
  readonly fixture: DrawingFixture;
  readonly id: string;
}

/** The open asks of `fixtures`, one each, on one issue of `PROJECT`, asked by `asker`. */
export async function seedAsks(fixtures: readonly DrawingFixture[]): Promise<SeededAsk[]> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const issue = await createIssue({ force: true, project: PROJECT, title: "Drawn questions" });
  const asks: SeededAsk[] = [];
  for (const fixture of fixtures) {
    const ask = await seedAskWithQuestion(issue.key, { question: fixture.markdown }, asker);
    asks.push({ fixture, id: ask.id });
  }
  return asks;
}

/** Asserts the page's answers carried a question tree for each ask, each keeping the fixture's
 *  form or its negative values, and answers one tree per ask for the input checks. */
export async function expectQuestionTrees(
  answers: WatchedAnswers,
  asks: readonly SeededAsk[]
): Promise<Carried[]> {
  await answers.settled();
  return asks.map(({ fixture, id }) => {
    const trees = answers.answers.flatMap(({ body }) => treesOf(body, id, "question_tree"));
    expect(trees.length, `${fixture.name}: an answer carried the question's tree`).toBeGreaterThan(
      0
    );
    for (const tree of trees) expectKept(tree, fixture, `${fixture.name}: question_tree`);
    return { label: fixture.name, tree: trees[0] };
  });
}

/** One search-origin source a row seeded: its case's name and the id of its hit, and for an ask
 *  answered with a fixture's Markdown rather than an origin case's, that fixture. */
export interface SeededOrigin {
  readonly name: string;
  readonly id: string;
  readonly answer?: DrawingFixture;
}

/** The documents of the search-origin cases `names`, each an issue document holding its source's
 *  exact bytes as its latest version, as the capture stored them, and each one a hit of the
 *  keyword search for the origin query before this returns (`searchable`). */
export async function seedOriginDocuments(names: readonly string[]): Promise<SeededOrigin[]> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const owner = await createIssue({ force: true, project: PROJECT, title: "Search sources" });
  const documents: SeededOrigin[] = [];
  for (const name of names) {
    const created = await createIssueArtifact(owner.key, { content: "", name: `${name}.md` });
    // An origin's source may hold block HTML, which renders no tree, and an issue document has no
    // task count to record, so it is stored uncounted.
    await storeUncountedVersion(created.artifact.id, documentSource(originCase(name).source));
    documents.push({ id: created.artifact.id, name });
  }
  for (const { id } of documents) await searchable(ORIGIN_QUERY, "document", id);
  return documents;
}

/** One ask for each fixture of `answers`, whose question holds the origin query and whose answer
 *  is the fixture's Markdown, so its hit's answer holds a task form whose task holds the fixture's
 *  block; then the asks of the search-origin cases `names`, written as the capture wrote them:
 *  asked and answered by alice. A row reads them in that order. Each one is a hit of the keyword
 *  search for the origin query before this returns (`searchable`). */
export async function seedOriginAsks(
  names: readonly string[],
  answers: readonly DrawingFixture[] = []
): Promise<SeededOrigin[]> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const owner = await createIssue({ force: true, project: PROJECT, title: "Search asks" });
  const asks: SeededOrigin[] = [];
  for (const answer of answers) {
    const ask = await createAsk(owner.key, {
      options: [{ label: "Keep" }, { label: "Drop" }],
      question: `Which answer keeps its task's block? ${ORIGIN_QUERY}`,
    });
    await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: answer.markdown });
    asks.push({ answer, id: ask.id, name: `answer:${answer.name}` });
  }
  for (const name of names) {
    const source = askSource(originCase(name).source);
    const ask = await seedAskWithQuestion(owner.key, {
      question: source.question,
      ...(source.options === undefined ? {} : { options: [...source.options] }),
    });
    if (source.answer !== undefined) {
      await answerAsk(ask.id, {
        expected_edited_at: ask.edited_at ?? null,
        selected: [...source.answer.selected],
        ...(source.answer.text === undefined ? {} : { text: source.answer.text }),
      });
    }
    asks.push({ id: ask.id, name });
  }
  for (const { id } of asks) await searchable(ORIGIN_QUERY, "ask", id);
  return asks;
}

/** The forms and negative shapes as published documents, and one issue whose comment names each
 *  of them, which the hover cards of the inline-fragment rows are opened from. */
export async function seedReferencedDocuments(): Promise<{
  readonly targets: SeededDocument[];
  readonly sourceKey: string;
}> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const targets: SeededDocument[] = [];
  for (const fixture of [...formFixtures(), ...negativeFixtures()]) {
    targets.push(await seedDocument(fixture, PROJECT, "published"));
  }
  const source = await createIssue({
    force: true,
    project: PROJECT,
    title: "References to drawn documents",
  });
  await createComment(
    source.key,
    { body: targets.map((target) => `See dispatch://${target.issueKey}.`).join("\n\n") },
    asker
  );
  return { sourceKey: source.key, targets };
}

/** A comment, a message and a broadcast whose body is the first form, each written with the
 *  display tree its write answers. */
export async function seedBodies(): Promise<{
  readonly fixture: DrawingFixture;
  readonly issueKey: string;
  readonly written: readonly {
    readonly kind: string;
    readonly id: string;
    readonly tree: unknown;
  }[];
}> {
  const fixture = formFixtures()[0];
  await createProject({ key: PROJECT, name: "Drawing" });
  const issue = await createIssue({ force: true, project: PROJECT, title: "Drawn bodies" });
  const trees = { headers: WITH_TREES };
  const comment = await createComment(
    issue.key,
    { body: fixture.markdown },
    { ...asker, ...trees }
  );
  const message = await createMessage(
    issue.key,
    { body: fixture.markdown },
    { ...asker, ...trees }
  );
  await setLiveSessions([plannerSession]);
  const broadcast = await createBroadcast(
    { body: fixture.markdown, delivery: "aside", session_ids: [plannerSession.session_id] },
    trees
  );
  const written = [
    { kind: "comment", written: comment },
    { kind: "message", written: message },
    { kind: "broadcast", written: broadcast },
  ].map(({ kind, written: post }) => ({
    id: post.id,
    kind,
    tree: "body_tree" in post ? post.body_tree : undefined,
  }));
  return { fixture, issueKey: issue.key, written };
}

/** One hit of a search answer, as it was read off the wire. */
export type SearchHit = Readonly<Record<string, unknown>>;

/** The search hit of `kind` and `id` the page's search answers carried, the last of them, read
 *  once every answer the page has read is in. */
export async function searchHit(
  answers: WatchedAnswers,
  kind: string,
  id: string
): Promise<SearchHit> {
  await answers.settled();
  const hits = answers.answers.flatMap(({ body }) => {
    const results =
      body !== null && typeof body === "object" && "results" in body ? body.results : [];
    return (Array.isArray(results) ? (results as SearchHit[]) : []).filter(
      (result) => result.kind === kind && result.id === id
    );
  });
  const hit = hits.at(-1);
  if (hit === undefined) throw new Error(`no search answer carried the ${kind} hit ${id}`);
  return hit;
}

/** The trees of an ask hit's latest answer, which `AskHitStatus` draws under the excerpt, labelled
 *  for `expectConsumed`: the answer's text, and each chosen option's label, drawn from its own tree
 *  at its index in `selected_trees`. None for a hit with no answer. */
export function answerTrees(name: string, hit: SearchHit): Carried[] {
  const ask = hit.ask;
  const answer =
    ask !== null && typeof ask === "object" && "answer" in ask
      ? (ask.answer as { text_tree?: unknown; selected_trees?: unknown } | null | undefined)
      : undefined;
  if (answer === null || typeof answer !== "object") return [];
  const trees: Carried[] = [];
  if (answer.text_tree !== null && typeof answer.text_tree === "object") {
    trees.push({ label: `${name}: answer`, tree: answer.text_tree as DocumentJSON });
  }
  if (Array.isArray(answer.selected_trees)) {
    answer.selected_trees.forEach((tree: unknown, index: number) => {
      if (tree !== null && typeof tree === "object") {
        trees.push({ label: `${name}: chosen option ${index}`, tree: tree as DocumentJSON });
      }
    });
  }
  return trees;
}

/** Asserts a hit keeps the cut pinned main answered for its case, byte for byte: its raw snippet
 *  and its snippet tree (`main.json`). Answers the tree. */
function expectBaselineCut(name: string, hit: SearchHit): DocumentJSON {
  const { baseline } = originCase(name);
  expect(hit.snippet, `${name}: the raw snippet is pinned main's`).toBe(baseline.snippet);
  expect(hit.snippet_tree, `${name}: the snippet tree is pinned main's`).toEqual(
    baseline.snippet_tree
  );
  return hit.snippet_tree as DocumentJSON;
}

/** How many exact comments `text` shows. */
export function commentsShown(text: string): number {
  return text.split(COMMENT).length - 1;
}

/** The exact comments a cut's tree holds. */
export function exactComments(tree: DocumentJSON): number {
  return htmlOccurrences(tree).filter((occurrence) => occurrence.ordinal !== null).length;
}

/** Asserts a head's hit and its drawn option keep the case's contract: pinned main's cut, the
 *  eligible ordinals the producer owes in the response itself (absent reads as none, which the
 *  oracle `task-comments.json` then has to name), the server's match marked, every `html` value
 *  but the eligible comments shown in order, and exactly the eligible comments hidden. */
export async function expectSearchHit(
  name: string,
  hit: SearchHit,
  option: Locator,
  preview: Locator
): Promise<{
  readonly evidence: Record<string, unknown>;
  readonly carried: Carried;
  readonly eligible: readonly number[];
  readonly shown: string;
}> {
  const { eligible } = originCase(name);
  const tree = expectBaselineCut(name, hit);
  expect(hit.snippet_tree_task_comments ?? [], `${name}: the response's eligible ordinals`).toEqual(
    eligible
  );
  await expect(option.locator("mark").first()).toHaveText(new RegExp(ORIGIN_QUERY, "i"));
  const text = await shownText(preview, `${name}'s snippet`);
  let from = 0;
  for (const occurrence of htmlOccurrences(tree)) {
    if (occurrence.ordinal !== null && eligible.includes(occurrence.ordinal)) continue;
    const at = text.indexOf(occurrence.value, from);
    expect(
      at,
      `${name}: the snippet shows ${occurrence.value} after offset ${from}`
    ).toBeGreaterThanOrEqual(0);
    from = at + occurrence.value.length;
  }
  expect(commentsShown(text), `${name}: the snippet hides exactly the eligible comments`).toBe(
    exactComments(tree) - eligible.length
  );
  return {
    carried: { label: name, tree },
    eligible,
    evidence: {
      case: name,
      input: {
        eligible: hit.snippet_tree_task_comments ?? null,
        mode: "snippet_tree, cut scope",
        snippet: hit.snippet,
        snippet_tree: tree,
      },
      mount: "SearchPalette ResultOption MarkdownPreview",
      render: await renderMode(preview),
      shown: text,
      source: { snippetText: snippetText(String(hit.snippet ?? "")) },
    },
    shown: text,
  };
}
