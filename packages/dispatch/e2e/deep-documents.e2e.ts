/** @stack real the server stores each deep document and reads it back: the trees a numbered
 *  version and a priority's description are drawn from are its Go reader's, the text the
 *  editor's writing would be stored as is its round trip, and a cold load opens the document
 *  through its live socket, none of which a recording answers for a new document */

/**
 * The browser row of check c-deep-load: each of the five deep corpus documents (`DOCUMENTS`)
 * through the live editor and through every page that loads a stored tree, in Chromium. Each
 * document is a row of its own, so a hang fails that document's row alone. A row runs five steps:
 *
 * (1) In `SAMPLES` fresh pages, a context each, the seeded short spec opens, its document socket
 *     is cut (`documentTransport`), and the live editor's `setDocumentJSON` takes the corpus
 *     fixture's tree (`pm_json`), timed in the page around that call alone. Each call returns
 *     within `CALL_BOUND_MS`, and the editor's document has the fixture's shape.
 * (2) In the first of those pages, before any edit, `getMarkdown` is timed the same way and
 *     returns within `CALL_BOUND_MS`. Its bytes are kept as `<document>-unedited.md`. Dispatch's
 *     round trip of them (`markdownRoundTrip`), parsed by the headless engine, has the loaded
 *     document's shape: each difference is kept and fails the row. The same comparison then runs
 *     against the read-back's shape with its deepest text block removed
 *     (`withoutDeepestTextBlock`), the check's negative control in every row: it must find
 *     differences, and one of them must name the removed block by its path.
 * (3) The corpus file is stored as an issue's spec, read back and named as a version, and a
 *     priority is written with it as its description. A reader who may not write
 *     (`readerWithoutWrite`) opens the version's page and the priority's page. Each page must
 *     draw, with no page error, no error boundary and no failure line of its own, every block of
 *     its document inside its parent block's element, and the document must have the fixture's
 *     shape. The version's display and the description's editor must take no edit. Removing the
 *     deepest displayed text block must fail the same structural or placement comparison, and in
 *     a list document a list item drawn outside its parent list must fail the placement check.
 * (4) The issue's spec page opens `SAMPLES` times as a person opens it, each a cold load: a new
 *     context with the HTTP cache off. The first screen is the page's time from the start of its
 *     navigation to the moment its document carries the drawn mark, recorded in the page
 *     (`recordFirstScreen`).
 * (5) In the last of those pages, connected, the caret goes to the end of the deepest text block
 *     and `TYPED` is pressed `SAMPLES` times. Each press is timed in the page, from its keydown to
 *     a task queued in the first animation frame after its character lands in the editor, which
 *     runs once that frame is drawn (`recordTyping`). Once the document holds every typed
 *     character, step (2)'s writing and read-back run against the edited document and keep its
 *     bytes as `<document>-edited.md`.
 *
 * Deadlines. Every call into a page, page load, request to Dispatch, run of the headless engine
 * and context close has a deadline this runner enforces (`within`, and for the engine, which runs
 * synchronously, its subprocess timeout). No timer in the page bounds anything, since a page
 * whose main thread does not return would hold that timer too. A step past its deadline fails
 * softly, naming the document, the step and the bound. Its context is closed within `CLOSE_MS`,
 * and a close that throws or passes that deadline is logged and fails the row softly too. The row
 * then goes on to its next sample or step. Steps (1), (3) and (4) open a fresh context for each
 * page. Step (2) runs in step (1)'s first page and step (5) in step (4)'s last cold load: when
 * that page failed, the step fails without running and opens no context. A tree crosses between
 * the runner and the page as JSON text, both ways, through `evaluateAsJsonText`
 * (`e2e/json-text.ts`), because Playwright's serialized form of a tree nests about five JSON
 * levels a node, and past Chromium's DevTools-protocol nesting limit the call gets no answer while
 * the page idles.
 *
 * Samples. `DISPATCH_E2E_DEEP_SAMPLES` is the count of fresh pages in step (1), of cold loads in
 * step (4) and of presses in step (5). It is a whole number from 1, written in decimal digits,
 * and 1 where it is unset or empty, the browser lane's cost; any other text is refused as this
 * module loads. The `CALL_BOUND_MS` bound of each `setDocumentJSON` and `getMarkdown` call is
 * asserted at every count. The 90th percentiles of the first screen (`FIRST_SCREEN_P90_MS`) and
 * of a press to its display (`KEY_TO_DISPLAY_P90_MS`) are recorded always and asserted from
 * `MEASURED_SAMPLES` samples on. Every sample and percentile is attached as
 * `<document>-samples.json`, and each percentile is an annotation.
 *
 * The rows read the wall clock, so this is a wall-clock file (`clockSpecNames` in
 * `e2e/configurations.ts`): it runs in `chromium-alone` alone, one worker wide. The measured run:
 *
 *   DISPATCH_E2E_DEEP_SAMPLES=20 bun run e2e -- --project=chromium-alone \
 *     e2e/deep-documents.e2e.ts --workers=1
 */
import { writeFileSync } from "node:fs";

import type { ProseMirrorNode } from "@legion/proof-editor/display";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { fixture, type PmdocFixture } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";
import {
  createIssue,
  createNamedVersion,
  createPriority,
  createProject,
  getArtifact,
  getArtifactText,
  markdownRoundTrip,
} from "./api";
import { connectedDot, documentEditor, documentTransport, openSpec } from "./editor";
import { evaluateAsJsonText } from "./json-text";
import {
  type DisplayedDocument,
  type DocumentShape,
  type DocumentDrawing as Drawing,
  engineDrawings,
  engineReadBack,
  engineShapes,
} from "./read-back";
import { settledState } from "./settled";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "./test";
import { signIn } from "./users";

/** The five deep corpus documents, by their corpus file's name
 *  (`packages/envoy/internal/dispatch/pmdoc/testdata/corpus/<name>.md`). */
const DOCUMENTS = [
  "list-items-chained-50-deep",
  "list-nested-33-deep",
  "list-nested-49-deep-with-blank-lines",
  "quotes-nested-100-deep",
  "typed-blocks-nested-32-deep",
] as const;

/** How many samples each step takes: `DISPATCH_E2E_DEEP_SAMPLES`, a whole number above 0 written
 *  in decimal digits alone, or 1 where it is unset or empty. Any other text is refused as this
 *  module loads, rather than read as `NaN` or as a fraction. */
function deepSampleCount(): number {
  const requested = process.env.DISPATCH_E2E_DEEP_SAMPLES;
  if (requested === undefined || requested === "") return 1;
  if (/^[0-9]+$/.test(requested) && Number(requested) >= 1) return Number(requested);
  throw new Error(
    "DISPATCH_E2E_DEEP_SAMPLES must be a whole number above 0 written in digits alone, such as " +
      `20, or unset, not ${JSON.stringify(requested)}. Leave it unset for one sample a step, or ` +
      "set it to the number of fresh pages, cold loads and presses each row makes."
  );
}

const SAMPLES = deepSampleCount();
/** The sample count from which the two 90th percentiles are asserted: the check's measured run. */
const MEASURED_SAMPLES = 20;
const MEASURED = SAMPLES >= MEASURED_SAMPLES;

/** The bound on each `setDocumentJSON` call and each `getMarkdown` call, asserted at every count. */
const CALL_BOUND_MS = 1_000;
/** The bound on the 90th percentile of the first screen over the cold loads. */
const FIRST_SCREEN_P90_MS = 2_500;
/** The bound on the 90th percentile of a press to its display over the presses. */
const KEY_TO_DISPLAY_P90_MS = 200;

/** The deadline of each call into a page: an editor call, a read of what the page recorded, a
 *  press, and the wait for what a press draws. Ten times the bound a call is held to. */
const CALL_MS = 10_000;
/** The deadline of each page load to its drawn editor, and of each context's opening. */
const LOAD_MS = 30_000;
/** The deadline of each context close. A close that passes it, or that throws, fails the row
 *  softly and the row goes on. */
const CLOSE_MS = 30_000;
/** The deadline of each request to the harness's Dispatch. */
const SERVER_MS = 30_000;
/** The deadline of each run of the headless engine under bun (`engine-reading.ts`), which starts
 *  a process and builds the engine before it reads a document. */
const ENGINE_MS = 60_000;

/** Every deadline a row can spend, step by step as the steps below spend them, and a minute for
 *  the attachments and the bookkeeping between them, so the row's own timeout is never what
 *  ends a step. */
const ROW_BUDGET_MS =
  // The seed: the project and the short spec.
  2 * SERVER_MS +
  // (1): each page opened offline, its `setDocumentJSON`, its close; one engine run.
  SAMPLES * (LOAD_MS + CALL_MS + CLOSE_MS) +
  ENGINE_MS +
  // (2): `getMarkdown`, the close, the round trip and one engine run, which parses the round trip
  // and shapes both documents.
  CALL_MS +
  CLOSE_MS +
  SERVER_MS +
  ENGINE_MS +
  // (3): the issue's write; its spec's read beside the corpus file's round trip; the version,
  // the spec's address and the priority together; then two pages: the context, the load, the
  // DOM parse or handle, the reading of the blocks, the render-error and read-only checks and
  // the close each; and one engine run, which shapes both drawn documents.
  3 * SERVER_MS +
  2 * (2 * LOAD_MS + 3 * CALL_MS + CLOSE_MS) +
  ENGINE_MS +
  // (4): each cold load's context, the load, the reading and the close.
  SAMPLES * (2 * LOAD_MS + CALL_MS + CLOSE_MS) +
  // (5): the connection, five calls before the first press, a press and its display each, the
  // record, the typed text, `getMarkdown`, the close, the round trip and one engine run.
  LOAD_MS +
  (5 + 2 * SAMPLES + 3) * CALL_MS +
  CLOSE_MS +
  SERVER_MS +
  ENGINE_MS +
  // Contexts a step left open, closed at the end.
  2 * CLOSE_MS +
  60_000;

/** The project every row's issues are in. */
const PROJECT = "DEEP";
/** The short spec step (1) opens each page on, before its tree goes in. */
const SEED_TEXT = "Seed paragraph.";
/** The title of the issue that holds `SEED_TEXT`. It shares no term with any document's name, so
 *  Dispatch's duplicate check does not refuse step (3)'s issue, whose title is the document's
 *  name alone, as `409 POSSIBLE_DUPLICATE`. */
const SEED_TITLE = "Seed paragraph";
/** The character step (5) types. The page counts the editor's copies of it before the first
 *  press, so a document that holds it already reads the same. */
const TYPED = "q";

/** What the version view draws in place of a version it cannot draw (`VersionView.tsx`). */
const VERSION_REFUSALS = [
  "This version could not be rendered",
  "Could not load this document version.",
] as const;
/** What the description draws in place of a description it cannot draw
 *  (`PriorityDescription.tsx`). */
const DESCRIPTION_REFUSALS = ["This description could not be drawn"] as const;
/** The lines a page draws beside a drawn editor where it fell back: the live document that could
 *  not load (`ProofDocument.tsx`'s line for `useLiveDocument`'s `shownLoadError`), and a
 *  description the server's parser does not take whole, drawn from its reading
 *  (`PriorityDescription.tsx`). */
const FALLBACK_LINES = [
  "This document could not load",
  "Dispatch cannot read this description as markdown",
] as const;

/** A sample's milliseconds, or null where the sample passed its deadline or never ran. */
type Ms = number | null;

/** What a page records of the first screen (`recordFirstScreen`), in the page's time. */
type FirstScreen = { drawnAt?: number };

/** What a page records of the presses (`recordTyping`), each list by press, in the page's time:
 *  each keydown, and a task queued in the first animation frame after each character's landing
 *  in the editor, which runs once that frame is drawn. */
type TypingRecord = { readonly pressed: number[]; readonly shown: number[] };

/** The deepest text block of a document, the first in document order where two are as deep:
 *  its depth, the position at the end of its content and its text. */
type Deepest = { readonly depth: number; readonly end: number; readonly text: string };

/** The pages of step (3) that draw a stored tree: the numbered version's, and the priority's,
 *  whose description it is. */
type StoredPage = "version" | "description";

type StoredDrawing = {
  readonly drawing: Drawing;
  readonly control?: { readonly drawing: Drawing; readonly removed: string };
  /** The version page's reading with its deepest nested list item drawn in its grandparent item,
   *  outside its own list; none for a document with no nested list item. */
  readonly planted?: Drawing;
};

declare global {
  interface Window {
    __deepFirstScreen?: FirstScreen;
    __deepTyping?: TypingRecord;
  }
}

/** A context of a row's own and its one page. */
interface Session {
  readonly context: BrowserContext;
  readonly page: Page;
  /** Each error the page threw and did not catch, as `pageerror` reports it. */
  readonly pageErrors: string[];
  /** How many of the page's sign-in reads `readerWithoutWrite` answered; 0 in every other
   *  session. */
  readonly answeredAsReader: () => number;
}

/** Every sample, percentile and difference a row records, attached as `<document>-samples.json`. */
interface Evidence {
  readonly document: string;
  readonly samples: number;
  readonly percentilesAsserted: boolean;
  readonly boundsMs: Readonly<Record<string, number>>;
  readonly deadlinesMs: Readonly<Record<string, number>>;
  readonly load: { setDocumentJSONMs: Ms[]; p90Ms: Ms; differences: (string[] | null)[] };
  readonly write: {
    getMarkdownMs: Ms;
    roundTrip: string | null;
    differences: string[] | null;
    /** The negative control: the path of the text block removed from the read-back's shape, and
     *  the differences the comparison found without it. */
    negativeControl: { removed: string; differences: string[] } | null;
  };
  readonly stored: {
    versionPath: string | null;
    priorityPath: string | null;
    pages: Partial<
      Record<StoredPage, { blocks: number; misplaced: string[]; differences: string[] | null }>
    >;
    negativeControl: { removed: string; differences: string[]; misplaced: string[] } | null;
    /** The planted list item's reading: the placement check's lines for the item moved out of
     *  its list. */
    plantedItem: { misplaced: string[] } | null;
  };
  readonly coldLoads: { firstScreenMs: Ms[]; p90Ms: Ms };
  readonly typing: {
    keyToDisplayMs: Ms[];
    p90Ms: Ms;
    getMarkdownMs: Ms;
    roundTrip: string | null;
    differences: string[] | null;
  };
  readonly failures: string[];
  readonly unclosed: string[];
}

const PAST = Symbol("past its deadline");

/** `work`'s answer, or `PAST` once `ms` pass first. The timer is this runner's, so a page whose
 *  main thread does not return cannot hold it. Work that loses goes on, and its later rejection,
 *  as a call into a page rejects once that page's context closes, is no unhandled one:
 *  `Promise.race` took a handler on `work` when the race began. */
async function within<T>(ms: number, work: Promise<T>): Promise<T | typeof PAST> {
  const deadline = Promise.withResolvers<typeof PAST>();
  const timer = setTimeout(() => deadline.resolve(PAST), ms);
  try {
    return await Promise.race([work, deadline.promise]);
  } finally {
    clearTimeout(timer);
  }
}

/** `ms` as the seconds a failure names. */
function seconds(ms: number): string {
  return `${ms / 1000} s`;
}

/** A sample's milliseconds as an annotation names them. */
function shownMs(ms: Ms): string {
  return ms === null ? "past its deadline" : `${ms.toFixed(1)} ms`;
}

/** The 90th percentile of `samples` by nearest rank. A sample that never came (null) counts as
 *  slower than every other, so the percentile is null where one of the slowest tenth is missing. */
function percentile90(samples: readonly Ms[]): Ms {
  const sorted = samples.map((ms) => ms ?? Number.POSITIVE_INFINITY).sort((a, b) => a - b);
  const value = sorted[Math.ceil(sorted.length * 0.9) - 1];
  return value === undefined || !Number.isFinite(value) ? null : value;
}

/** Each place where the shape `got` differs from the shape `want`, named by its path from the
 *  document (`doc/1:callout/0:paragraph`): a node of another kind, an attribute, a text or the
 *  marks that differ, and a node one holds that the other lacks. */
function shapeDifferences(want: DocumentShape, got: DocumentShape, at = "doc"): string[] {
  if (want.type !== got.type) return [`${at}: a ${got.type} where a ${want.type} was`];
  const differences: string[] = [];
  const names = new Set([...Object.keys(want.attrs ?? {}), ...Object.keys(got.attrs ?? {})]);
  for (const name of [...names].sort()) {
    const before = JSON.stringify(want.attrs?.[name]) ?? "absent";
    const after = JSON.stringify(got.attrs?.[name]) ?? "absent";
    if (before !== after) differences.push(`${at}: attribute ${name} ${after} where ${before} was`);
  }
  if (want.text !== got.text) {
    differences.push(
      `${at}: text ${JSON.stringify(got.text)} where ${JSON.stringify(want.text)} was`
    );
  }
  const wantMarks = JSON.stringify(want.marks ?? []);
  const gotMarks = JSON.stringify(got.marks ?? []);
  if (wantMarks !== gotMarks) differences.push(`${at}: marks ${gotMarks} where ${wantMarks} were`);
  const wanted = want.content ?? [];
  const gotten = got.content ?? [];
  for (let index = 0; index < Math.max(wanted.length, gotten.length); index += 1) {
    const wantChild = wanted[index];
    const gotChild = gotten[index];
    if (wantChild === undefined) {
      differences.push(`${at}/${index}: a ${gotChild?.type} where nothing was`);
    } else if (gotChild === undefined) {
      differences.push(`${at}/${index}: nothing where a ${wantChild.type} was`);
    } else {
      differences.push(
        ...shapeDifferences(wantChild, gotChild, `${at}/${index}:${wantChild.type}`)
      );
    }
  }
  return differences;
}

/** `shape` with its deepest text block removed from its parent's `content`: the deepest node
 *  whose content holds a `text` node, the first in document order where two are as deep. Answers
 *  that shape, the removed node's path as `shapeDifferences` names a node (`removed`), and that
 *  path less its type (`at`), with which each line `shapeDifferences` writes of that place
 *  begins: `${at}: nothing where a ${type} was`, or `${removed}: …` and `${removed}/…` where a
 *  later sibling moved into it. Undefined where no node holds a `text` node. */
function withoutDeepestTextBlock(
  shape: DocumentShape
): { at: string; removed: string; shape: DocumentShape } | undefined {
  let deepest: { at: string; indices: readonly number[]; removed: string } | undefined;
  const visit = (node: DocumentShape, indices: readonly number[], at: string, path: string) => {
    const content = node.content ?? [];
    if (
      indices.length > (deepest?.indices.length ?? 0) &&
      content.some(({ type }) => type === "text")
    ) {
      deepest = { at, indices, removed: path };
    }
    content.forEach((child, index) => {
      visit(child, [...indices, index], `${path}/${index}`, `${path}/${index}:${child.type}`);
    });
  };
  visit(shape, [], "doc", "doc");
  if (deepest === undefined) return undefined;
  const without = (node: DocumentShape, [index, ...below]: readonly number[]): DocumentShape => {
    const content = node.content ?? [];
    return {
      ...node,
      content:
        below.length === 0
          ? content.filter((_child, at) => at !== index)
          : content.map((child, at) => (at === index ? without(child, below) : child)),
    };
  };
  return { at: deepest.at, removed: deepest.removed, shape: without(shape, deepest.indices) };
}

/** Whether `tree` holds a list item inside another list item, where the planted step has an item
 *  to move out of its own list. */
function nestsAList(tree: DocumentJSON, insideItem = false): boolean {
  if (insideItem && tree.type === "list_item") return true;
  const inside = insideItem || tree.type === "list_item";
  return (tree.content ?? []).some((child) => nestsAList(child, inside));
}

/** Installs, before the page's own scripts, the map in which `createEditor` records each
 *  editor's handle (`__dispatchEditorHandles`, web/src/features/doc/editor.ts). It is serialised
 *  into the page, so it reads nothing from this module. */
function recordEditorHandles(): void {
  window.__dispatchEditorHandles = new WeakMap();
}

/** Records, in the page, the page's time at which its document first carries the drawn mark
 *  (`DOCUMENT_DRAWN_ATTRIBUTE` in web/src/features/doc/DocumentView.tsx, which the article gets
 *  once the editor's build has ended): the first screen, measured from the start of the
 *  navigation, which is the page clock's origin. It runs before the page's own scripts and is
 *  serialised into the page, so it reads nothing from this module. */
function recordFirstScreen(): void {
  const record: FirstScreen = {};
  window.__deepFirstScreen = record;
  const drawn = 'article[aria-label="Document"][data-document-drawn="true"]';
  const observer = new MutationObserver(() => {
    if (document.querySelector(drawn) === null) return;
    record.drawnAt = performance.now();
    observer.disconnect();
  });
  observer.observe(document, {
    attributeFilter: ["data-document-drawn"],
    attributes: true,
    childList: true,
    subtree: true,
  });
}

/**
 * Makes `context` a reader who may not write. Its pages read Dispatch as the person signed in,
 * and the sign-in read every surface decides by (`GET /auth/whoami`, read through `useIsHuman` in
 * web/src/hooks/useIsHuman.ts) answers as the server answers it, with one change: its `kind` is
 * `agent`, not a person's `user`. So `canWrite` is false on the priority's page, whose
 * description is then drawn read-only from the tree the server read it into, and every read and
 * tree the pages draw is still the server's own.
 *
 * The server serves no browser reader who is not a person, which is why the kind is changed in
 * the page. `/auth/whoami` reads the person from the session cookie alone (`authWhoami` and
 * `CookieIdentity.Login` under packages/envoy/internal/dispatch): a page under an agent's bearer
 * and no cookie is answered 401 NO_IDENTITY and draws the sign-in page, and every answer it
 * gives names the kind `user`. An agent reads Dispatch through `dispatch proxy`, which sends GETs
 * under `/api/` and of `/metrics` and no page (packages/envoy-client/src/dispatch-proxy.ts).
 *
 * Answers how many sign-in reads it has answered so, which each page that uses it holds above 0:
 * a page this never reached was read by a person who may write.
 */
async function readerWithoutWrite(context: BrowserContext): Promise<() => number> {
  let answered = 0;
  await context.route("**/auth/whoami", async (route) => {
    const response = await route.fetch();
    if (!response.ok()) {
      await route.fulfill({ response });
      return;
    }
    answered += 1;
    await route.fulfill({ json: { ...(await response.json()), kind: "agent" }, response });
  });
  return () => answered;
}

/** Waits until the map holds the handle of the editor `editor` draws, which `createEditor`
 *  records once the editor's build has ended. */
async function expectHandle(editor: Locator, timeout?: number): Promise<void> {
  await expect
    .poll(
      () => editor.evaluate((dom) => window.__dispatchEditorHandles?.get(dom)?.view.dom === dom),
      { message: "the page's editor has a handle that draws it", timeout }
    )
    .toBe(true);
}

/** The live editor `editor` draws, given `tree` through `setDocumentJSON`: the call's time,
 *  measured in the page around that call alone, and the document the editor then holds. Both
 *  trees cross as JSON text (`evaluateAsJsonText`). */
function loadTree(
  editor: Locator,
  tree: DocumentJSON
): Promise<{ ms: number; tree: DocumentJSON }> {
  return evaluateAsJsonText(
    editor,
    (dom, text) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined || handle.view.dom !== dom) {
        throw new Error("the page's editor has no handle that draws it");
      }
      const input = JSON.parse(text) as DocumentJSON;
      const started = performance.now();
      handle.setDocumentJSON(input);
      const ms = performance.now() - started;
      return JSON.stringify({ ms, tree: handle.view.state.doc.toJSON() });
    },
    tree
  );
}

/** The writing of the live editor `editor` draws: `getMarkdown`'s time, measured in the page
 *  around that call alone, its markdown, and the document it wrote, which crosses as JSON text
 *  (`evaluateAsJsonText`). */
function writeDocument(
  editor: Locator
): Promise<{ markdown: string; ms: number; tree: DocumentJSON }> {
  return evaluateAsJsonText(editor, (dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const started = performance.now();
    const markdown = handle.getMarkdown();
    const ms = performance.now() - started;
    return JSON.stringify({ markdown, ms, tree: handle.view.state.doc.toJSON() });
  });
}

/** Each block of the document the editor `editor` draws, checked where it is drawn: its element
 *  (`view.nodeDOM`) is in the editor, and the nearest element around it that is a block's own
 *  is its parent block's element, the editor's root for a top-level block. Answers how many
 *  blocks were read, each one drawn elsewhere, by its path from the document, and the document,
 *  which crosses as JSON text (`evaluateAsJsonText`). */
function drawnBlocks(editor: Locator): Promise<Drawing> {
  return evaluateAsJsonText(editor, (dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const { view } = handle;
    const placed: { at: string; drawn: Node | null; parent: Node | null }[] = [];
    const visit = (node: ProseMirrorNode, start: number, parent: Node | null, at: string) => {
      node.forEach((child, offset, index) => {
        if (!child.isBlock) return;
        const position = start + offset;
        const drawn = view.nodeDOM(position);
        const where = `${at}/${index}:${child.type.name}`;
        placed.push({ at: where, drawn, parent });
        visit(child, position + 1, drawn, where);
      });
    };
    visit(view.state.doc, 0, view.dom, "doc");
    const blockElements = new Set(placed.flatMap(({ drawn }) => (drawn === null ? [] : [drawn])));
    const misplaced: string[] = [];
    for (const { at, drawn, parent } of placed) {
      if (!(drawn instanceof Element) || !drawn.isConnected || !view.dom.contains(drawn)) {
        misplaced.push(`${at}: not drawn in the editor`);
        continue;
      }
      let around = drawn.parentElement;
      while (around !== null && around !== view.dom && !blockElements.has(around)) {
        around = around.parentElement;
      }
      if (parent === null) {
        misplaced.push(`${at}: its parent block is not drawn`);
      } else if (around !== parent) {
        const name = around === null ? "no element of the editor" : `a ${around.tagName}`;
        misplaced.push(`${at}: drawn inside ${name}, not inside its parent block's element`);
      }
    }
    return JSON.stringify({ blocks: placed.length, misplaced, tree: view.state.doc.toJSON() });
  });
}

function displayedBlocks(body: Locator) {
  return evaluateAsJsonText<{
    drawn: DisplayedDocument;
    control: DisplayedDocument;
    planted: DisplayedDocument | null;
    removed: number;
  }>(body, (dom) => {
    const snapshot = () => {
      const elements = [...dom.querySelectorAll<HTMLElement>("*")];
      const indices = new Map(elements.map((element, index) => [element, index]));
      const copy = dom.cloneNode(true) as HTMLElement;
      for (const [index, element] of [...copy.querySelectorAll("*")].entries()) {
        element.setAttribute("data-deep-element", String(index));
      }
      // A tight item's only paragraph is drawn as the item's own words (`finishBlock` in
      // web/src/features/refs/MarkdownBody.tsx), so such an item is a text block's element too.
      const drawsItsParagraph = (element: HTMLElement) => {
        if (element.tagName !== "LI") return false;
        // This synchronous snapshot cannot interleave an update while its attributes are read.
        const spread = element.getAttribute("data-spread");
        return (
          spread === "false" &&
          ![...element.children].some((child) => ["P", "UL", "OL"].includes(child.tagName))
        );
      };
      const topology = elements.map((element) => ({
        parent:
          element.parentElement === null ? null : (indices.get(element.parentElement) ?? null),
        drawn: element.isConnected && dom.contains(element) && element.getClientRects().length > 0,
        drawsItsParagraph: drawsItsParagraph(element),
      }));
      return { copy, elements, topology };
    };
    const { copy: drawn, elements, topology } = snapshot();
    let removed = -1;
    let depth = -1;
    for (const [index, element] of elements.entries()) {
      const holdsWords = element.tagName === "P" || topology[index].drawsItsParagraph;
      if (!holdsWords || !element.textContent) continue;
      let current = 0;
      for (
        let parent = element.parentElement;
        parent !== null && parent !== dom;
        parent = parent.parentElement
      ) {
        current += 1;
      }
      if (current > depth) {
        removed = index;
        depth = current;
      }
    }
    if (removed === -1) {
      throw new Error(
        "the displayed document holds no deepest text block for the negative control"
      );
    }
    const control = drawn.cloneNode(true) as HTMLElement;
    const target = control.querySelector(`[data-deep-element="${removed}"]`);
    if (target === null) throw new Error("the negative control's text block was not copied");
    // Removing the words, not a tight item itself, leaves the item for the parse to read and
    // takes away the paragraph whose path the control must name.
    if (target.tagName === "P") target.remove();
    else target.replaceChildren();
    // The placement check's own control in a list document: the deepest list item that sits in a
    // list inside another item is drawn in that outer item, its own list taken away, for one
    // snapshot, and then put back where it was.
    let planted: DisplayedDocument | null = null;
    const nested = elements.filter(
      (element) =>
        element.tagName === "LI" && element.parentElement?.parentElement?.tagName === "LI"
    );
    const item = nested.reduce<HTMLElement | undefined>((deepest, element) => {
      const depth = (node: HTMLElement) => {
        let count = 0;
        for (let parent = node.parentElement; parent !== null; parent = parent.parentElement) {
          count += 1;
        }
        return count;
      };
      // The snapshot's ancestor counts cannot change during this synchronous choice of item.
      return deepest === undefined || depth(element) > depth(deepest) ? element : deepest;
    }, undefined);
    const list = item?.parentElement;
    if (item !== undefined && list !== null && list !== undefined) {
      const next = item.nextSibling;
      list.replaceWith(item);
      try {
        const moved = snapshot();
        planted = { elements: moved.topology, html: moved.copy.innerHTML };
      } finally {
        item.replaceWith(list);
        list.insertBefore(item, next);
      }
    }
    return JSON.stringify({
      control: { elements: topology, html: control.innerHTML },
      drawn: { elements: topology, html: drawn.innerHTML },
      planted,
      removed,
    });
  });
}

/** The deepest text block of the document the editor `editor` draws (`Deepest`). With
 *  `placeCaret`, the caret goes to the end of that block's content as a click there puts it: a
 *  DOM range at that place and the `selectionchange` ProseMirror's DOMObserver reads, as
 *  `setEditorRange` in `e2e/editor.ts` does for a quote. A quote names no one block of these
 *  documents, whose text repeats at every depth, so the block is found by its depth. */
function deepestBlock(editor: Locator, placeCaret: boolean): Promise<Deepest> {
  return editor.evaluate((dom, place) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const { view } = handle;
    let deepest: Deepest | undefined;
    view.state.doc.descendants((node, position) => {
      if (!node.isTextblock) return true;
      const depth = view.state.doc.resolve(position).depth;
      if (deepest === undefined || depth > deepest.depth) {
        deepest = { depth, end: position + node.nodeSize - 1, text: node.textContent };
      }
      return false;
    });
    if (deepest === undefined) throw new Error("the editor's document holds no text block");
    if (place) {
      const at = view.domAtPos(deepest.end);
      const range = document.createRange();
      range.setStart(at.node, at.offset);
      range.collapse(true);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    }
    return deepest;
  }, placeCaret);
}

/** Records, in the page, each press of `typed` into the editor `editor` draws (`TypingRecord`):
 *  the keydown's time (`event.timeStamp`, caught in the capture phase before the editor sees the
 *  key), and the time of a task queued in the first animation frame after a MutationObserver on
 *  the editor sees the character land in its text. The task runs once that frame is drawn, not
 *  before its style, layout and paint. Both are the page's clock. How many copies of the character
 *  the editor held before the first press, and how many presses have landed, the page function
 *  keeps to itself. */
function recordTyping(editor: Locator, typed: string): Promise<void> {
  return editor.evaluate((dom, character) => {
    const count = () => (dom.textContent ?? "").split(character).length - 1;
    const before = count();
    let landed = 0;
    const record: TypingRecord = { pressed: [], shown: [] };
    window.__deepTyping = record;
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.key === character) record.pressed.push(event.timeStamp);
      },
      { capture: true }
    );
    new MutationObserver(() => {
      const counted = count() - before;
      while (landed < counted) {
        const press = landed;
        landed += 1;
        requestAnimationFrame(() =>
          setTimeout(() => {
            record.shown[press] = performance.now();
          }, 0)
        );
      }
    }).observe(dom, { characterData: true, childList: true, subtree: true });
  }, typed);
}

/** One document's row: its steps, the contexts they hold open, and what they record. Each step
 *  runs as units (`attempt`) that fail softly, so a hang fails that unit and the row goes on. */
class DeepRow {
  private readonly name: string;
  private readonly browser: Browser;
  private readonly testInfo: TestInfo;
  private readonly fixture: PmdocFixture;
  /** Every context a step opened and has not closed. */
  private readonly open = new Set<BrowserContext>();
  private seedKey: string | undefined;
  /** Step (1)'s first page, kept open for step (2), and the document its editor then held. */
  private firstPage: { session: Session; tree: DocumentJSON } | undefined;
  /** Step (3)'s issue and the addresses of the stored version's and the priority's pages. */
  private stored: { key: string; priorityPath: string; versionPath: string } | undefined;
  /** Step (4)'s last cold load, kept open for step (5). */
  private typingPage: Session | undefined;
  private readonly evidence: Evidence;

  constructor(name: string, browser: Browser, testInfo: TestInfo) {
    this.name = name;
    this.browser = browser;
    this.testInfo = testInfo;
    this.fixture = fixture(name);
    this.evidence = {
      boundsMs: {
        call: CALL_BOUND_MS,
        firstScreenP90: FIRST_SCREEN_P90_MS,
        keyToDisplayP90: KEY_TO_DISPLAY_P90_MS,
      },
      coldLoads: { firstScreenMs: Array<Ms>(SAMPLES).fill(null), p90Ms: null },
      deadlinesMs: {
        call: CALL_MS,
        close: CLOSE_MS,
        engine: ENGINE_MS,
        load: LOAD_MS,
        server: SERVER_MS,
      },
      document: name,
      failures: [],
      load: {
        differences: Array<string[] | null>(SAMPLES).fill(null),
        p90Ms: null,
        setDocumentJSONMs: Array<Ms>(SAMPLES).fill(null),
      },
      percentilesAsserted: MEASURED,
      samples: SAMPLES,
      stored: {
        pages: {},
        negativeControl: null,
        plantedItem: null,
        priorityPath: null,
        versionPath: null,
      },
      typing: {
        differences: null,
        getMarkdownMs: null,
        keyToDisplayMs: Array<Ms>(SAMPLES).fill(null),
        p90Ms: null,
        roundTrip: null,
      },
      unclosed: [],
      write: { differences: null, getMarkdownMs: null, negativeControl: null, roundTrip: null },
    };
  }

  /** Fails the row softly at `label`, naming the document, and lets it go on. */
  private fail(label: string, why: string): void {
    this.evidence.failures.push(`${label}: ${why}`);
    expect.soft(why, `${this.name}, ${label}`).toBeUndefined();
  }

  /** Runs `body` as one unit of a step. A throw, a deadline passed among them, fails the row
   *  softly at `label` and closes each context the unit opened, so the row goes on. */
  private async attempt(label: string, body: () => Promise<void>): Promise<void> {
    const before = new Set(this.open);
    try {
      await body();
    } catch (error) {
      this.fail(label, error instanceof Error ? error.message : String(error));
      for (const context of [...this.open]) {
        if (!before.has(context)) await this.closeContext(context, label);
      }
    }
  }

  /** `work`'s answer, or a throw that names `what` and its deadline once `ms` pass first. */
  private async bounded<T>(ms: number, what: string, work: Promise<T>): Promise<T> {
    const answer = await within(ms, work);
    if (answer === PAST)
      throw new Error(`${what} gave no answer within its ${seconds(ms)} deadline`);
    return answer;
  }

  /** A request to the harness's Dispatch, under `SERVER_MS`. */
  private server<T>(what: string, work: Promise<T>): Promise<T> {
    return this.bounded(SERVER_MS, what, work);
  }

  /** A run of the headless engine, which this runner kills once `ENGINE_MS` pass: `run` hands it
   *  on as its subprocess's timeout, since nothing in the run ends it. */
  private engine<T>(what: string, run: (timeout: number) => T): T {
    try {
      return run(ENGINE_MS);
    } catch (error) {
      if (error instanceof Error && "code" in error && error.code === "ETIMEDOUT") {
        throw new Error(`${what} gave no answer within its ${seconds(ENGINE_MS)} deadline`);
      }
      throw error;
    }
  }

  /** A new context signed in as `login` whose pages record each editor's handle: with `cold`, a
   *  cold load's, which records its first screen and has the HTTP cache off; with `reader`, a
   *  reader's who may not write (`readerWithoutWrite`). The context is among the open ones before
   *  it signs in, so the unit that opened it closes it when the sign-in passes its deadline. */
  private async openSession(
    login: "alice" | "bob",
    { cold = false, reader = false }: { cold?: boolean; reader?: boolean } = {}
  ): Promise<Session> {
    const context = await this.browser.newContext();
    this.open.add(context);
    await signIn(context, login);
    await context.addInitScript(recordEditorHandles);
    if (cold) await context.addInitScript(recordFirstScreen);
    const answeredAsReader = reader ? await readerWithoutWrite(context) : () => 0;
    const page = await context.newPage();
    const pageErrors: string[] = [];
    page.on("pageerror", (error) => {
      pageErrors.push(`${error.name}: ${error.message}`);
    });
    if (cold) {
      // A new context's cache is empty until its first page fills it; Chromium's own switch
      // keeps it off for the whole load, as `inbox-cold-loads.e2e.ts` makes a cold load.
      const cdp = await context.newCDPSession(page);
      await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
    }
    return { answeredAsReader, context, page, pageErrors };
  }

  /** Closes `context` within `CLOSE_MS`. A close that throws before then, or that passes that
   *  deadline, is logged and fails the row softly at `what`, and one that passes it is kept in the
   *  evidence's `unclosed`. */
  private async closeContext(context: BrowserContext, what: string): Promise<void> {
    if (!this.open.delete(context)) return;
    const closing = (async () => {
      await context.unrouteAll({ behavior: "ignoreErrors" });
      await context.close();
    })().catch((error: unknown) => {
      const line = `${this.name}: closing the context of ${what} threw ${String(error)}`;
      console.log(line);
      return line;
    });
    const answer = await within(CLOSE_MS, closing);
    if (answer === PAST) {
      const line = `${this.name}: the context of ${what} did not close within its ${seconds(CLOSE_MS)} deadline`;
      console.log(line);
      this.evidence.unclosed.push(line);
      this.fail(what, line);
    } else if (typeof answer === "string") {
      this.fail(what, answer);
    }
  }

  private close(session: Session, what: string): Promise<void> {
    return this.closeContext(session.context, what);
  }

  /** Writes `value` under the row's output directory and attaches that file by its path. */
  private async keep(name: string, value: unknown): Promise<void> {
    const markdown = typeof value === "string";
    const path = this.testInfo.outputPath(name);
    writeFileSync(path, markdown ? value : `${JSON.stringify(value, null, 2)}\n`);
    await this.testInfo.attach(name, {
      contentType: markdown ? "text/markdown" : "application/json",
      path,
    });
  }

  /** Dispatch's round trip of `markdown`, parsed by the headless engine, against `tree`: the
   *  round trip's bytes, the shapes of `tree` (`written`) and of the parse (`read`), and each
   *  difference of the two. */
  private async readBack(
    markdown: string,
    tree: DocumentJSON
  ): Promise<{
    differences: string[];
    read: DocumentShape;
    roundTrip: string;
    written: DocumentShape;
  }> {
    const { markdown: roundTrip } = await this.server(
      "Dispatch's round trip of the writing",
      markdownRoundTrip({ markdown })
    );
    const [written, read] = this.engine(
      "the shapes of the written document and of the round trip's parse",
      (timeout) => engineReadBack(tree, roundTrip, timeout)
    );
    return { differences: shapeDifferences(written, read), read, roundTrip, written };
  }

  /** The seed: the project, and the short spec step (1) opens each page on. */
  async seed(): Promise<void> {
    await this.attempt("the seed", async () => {
      await this.server("creating the project", createProject({ key: PROJECT, name: "Deep" }));
      const seeded = await this.server(
        "creating the seeded spec",
        createIssue({ project: PROJECT, spec: `${SEED_TEXT}\n`, title: SEED_TITLE })
      );
      this.seedKey = seeded.key;
    });
  }

  /** The seeded spec open in a new session, its editor's handle recorded, and its document
   *  socket cut, with every reconnect held, so nothing the editor holds reaches the server. */
  private async offlineSpec(seedKey: string): Promise<Session> {
    const session = await this.openSession("alice");
    const { page } = session;
    const transport = await documentTransport(page);
    await openSpec(page, seedKey, SEED_TEXT);
    await expectHandle(documentEditor(page));
    transport.hold();
    await transport.sever();
    await expect(connectedDot(page)).toHaveCount(0);
    return session;
  }

  /** Step (1). */
  async load(): Promise<void> {
    const loaded: { sample: number; tree: DocumentJSON }[] = [];
    for (let sample = 1; sample <= SAMPLES; sample += 1) {
      const label = `step (1), page ${sample} of ${SAMPLES}`;
      await this.attempt(label, async () => {
        if (this.seedKey === undefined) throw new Error("the seed wrote no spec to open");
        const session = await this.bounded(
          LOAD_MS,
          "the seeded spec, opened with its document socket cut,",
          this.offlineSpec(this.seedKey)
        );
        const answer = await this.bounded(
          CALL_MS,
          "setDocumentJSON",
          loadTree(documentEditor(session.page), this.fixture.pm_json)
        );
        this.evidence.load.setDocumentJSONMs[sample - 1] = answer.ms;
        expect
          .soft(answer.ms, `${this.name}, ${label}: setDocumentJSON returns within its bound (ms)`)
          .toBeLessThanOrEqual(CALL_BOUND_MS);
        loaded.push({ sample, tree: answer.tree });
        if (sample === 1) this.firstPage = { session, tree: answer.tree };
        else await this.close(session, label);
      });
    }
    this.evidence.load.p90Ms = percentile90(this.evidence.load.setDocumentJSONMs);
    if (loaded.length === 0) return;
    await this.attempt("step (1), the loaded documents' shapes", async () => {
      const [input, ...shapes] = this.engine("the shapes of the loaded documents", (timeout) =>
        engineShapes([this.fixture.pm_json, ...loaded.map(({ tree }) => tree)], timeout)
      );
      for (const [index, { sample }] of loaded.entries()) {
        const shape = shapes[index];
        const differences = shape === undefined ? ["no shape"] : shapeDifferences(input, shape);
        this.evidence.load.differences[sample - 1] = differences;
        expect
          .soft(
            differences,
            `${this.name}, step (1), page ${sample}: the editor's document holds the input's nodes in their order and nesting`
          )
          .toEqual([]);
      }
    });
  }

  /** Step (2). */
  async write(): Promise<void> {
    const first = this.firstPage;
    this.firstPage = undefined;
    await this.attempt("step (2)", async () => {
      if (first === undefined) {
        throw new Error("step (1)'s first page holds no loaded document, so nothing was written");
      }
      const written = await this.bounded(
        CALL_MS,
        "getMarkdown",
        writeDocument(documentEditor(first.session.page))
      ).finally(() => this.close(first.session, "step (2)"));
      this.evidence.write.getMarkdownMs = written.ms;
      expect
        .soft(written.ms, `${this.name}, step (2): getMarkdown returns within its bound (ms)`)
        .toBeLessThanOrEqual(CALL_BOUND_MS);
      await this.keep(`${this.name}-unedited.md`, written.markdown);
      const {
        differences,
        read,
        roundTrip,
        written: loaded,
      } = await this.readBack(written.markdown, first.tree);
      this.evidence.write.differences = differences;
      this.evidence.write.roundTrip = roundTrip;
      await this.keep(`${this.name}-unedited-read-back.json`, { differences, roundTrip });
      expect
        .soft(
          differences,
          `${this.name}, step (2): the round trip of the unedited writing reads as the loaded document`
        )
        .toEqual([]);
      // The negative control: the same comparison, against the read-back's shape with its
      // deepest text block removed, finds that block missing and names it by its path.
      const control = withoutDeepestTextBlock(read);
      if (control === undefined) {
        throw new Error("the round trip's parse holds no text block for the negative control");
      }
      const missing = shapeDifferences(loaded, control.shape);
      this.evidence.write.negativeControl = { differences: missing, removed: control.removed };
      const at = `${this.name}, step (2), the negative control`;
      expect
        .soft(
          missing,
          `${at}: the read-back without ${control.removed} differs from the loaded document`
        )
        .not.toEqual([]);
      expect
        .soft(
          missing.filter((line) => line.startsWith(`${control.at}:`)),
          `${at}: a difference names ${control.removed}, the text block removed`
        )
        .not.toEqual([]);
    });
  }

  /** Step (3). */
  async store(): Promise<void> {
    await this.attempt("step (3), storing the document", async () => {
      const issue = await this.server(
        "storing the corpus file as an issue's spec",
        createIssue({ project: PROJECT, spec: this.fixture.markdown, title: this.name })
      );
      const [stored, storable] = await Promise.all([
        this.server("reading the stored spec back", getArtifactText(issue.primary_artifact_id)),
        this.server(
          "Dispatch's round trip of the corpus file",
          markdownRoundTrip({ markdown: this.fixture.markdown })
        ),
      ]);
      expect
        .soft(
          stored.markdown,
          `${this.name}, step (3): the stored spec reads back as the text Dispatch stores for the corpus file`
        )
        .toBe(storable.markdown);
      const [version, { slug }, priority] = await Promise.all([
        this.server(
          "naming a version of the spec",
          createNamedVersion(issue.primary_artifact_id, "The deep document as stored")
        ),
        this.server("reading the spec's address", getArtifact(issue.primary_artifact_id)),
        this.server(
          "writing a priority whose description is the corpus file",
          createPriority({ description: this.fixture.markdown, owner: "alice", title: this.name })
        ),
      ]);
      this.stored = {
        key: issue.key,
        priorityPath: `/priorities/${priority.id}`,
        versionPath: `/issues/${issue.key}/artifacts/${slug}?v=${version.number}`,
      };
      this.evidence.stored.versionPath = this.stored.versionPath;
      this.evidence.stored.priorityPath = this.stored.priorityPath;
    });
    const stored = this.stored;
    const drawn: (StoredDrawing & { kind: StoredPage; label: string })[] = [];
    for (const kind of ["version", "description"] as const) {
      const label = `step (3), the ${kind === "version" ? "numbered version's" : "priority's"} page`;
      await this.attempt(label, async () => {
        if (stored === undefined) throw new Error("step (3) stored no document to open");
        const path = kind === "version" ? stored.versionPath : stored.priorityPath;
        drawn.push({ ...(await this.storedPage(label, kind, path)), kind, label });
      });
    }
    if (drawn.length === 0) return;
    await this.attempt("step (3), the drawn documents' shapes", async () => {
      const control = drawn.find(({ kind }) => kind === "version")?.control;
      const [want, ...shapes] = this.engine(
        "the shapes of the fixture and the drawn documents",
        (timeout) =>
          engineShapes(
            [
              this.fixture.pm_json,
              ...drawn.map(({ drawing }) => drawing.tree),
              ...(control === undefined ? [] : [control.drawing.tree]),
            ],
            timeout
          )
      );
      for (const [index, { drawing, kind, label }] of drawn.entries()) {
        const shape = shapes[index];
        const differences = shape === undefined ? ["no shape"] : shapeDifferences(want, shape);
        this.evidence.stored.pages[kind] = {
          blocks: drawing.blocks,
          differences,
          misplaced: drawing.misplaced,
        };
        expect
          .soft(differences, `${this.name}, ${label}: the drawn document has the fixture's shape`)
          .toEqual([]);
      }
      if (control !== undefined) {
        const shape = shapes[drawn.length];
        const differences = shape === undefined ? ["no shape"] : shapeDifferences(want, shape);
        this.evidence.stored.negativeControl = {
          removed: control.removed,
          differences,
          misplaced: control.drawing.misplaced,
        };
        expect
          .soft(
            differences.filter(
              (line) =>
                line.startsWith(`${control.removed}/`) || line.startsWith(`${control.removed}:`)
            ),
            `${this.name}, step (3): removing displayed block ${control.removed} leaves a difference that names it`
          )
          .not.toEqual([]);
      }
      const planted = drawn.find(({ kind }) => kind === "version")?.planted;
      if (drawn.some(({ kind }) => kind === "version") && nestsAList(this.fixture.pm_json)) {
        expect
          .soft(planted, `${this.name}, step (3): the version page has a nested list item to plant`)
          .toBeDefined();
      }
      if (planted !== undefined) {
        this.evidence.stored.plantedItem = { misplaced: planted.misplaced };
        expect
          .soft(
            planted.misplaced.filter((line) =>
              /list_item: not drawn inside its parent block's element$/.test(line)
            ),
            `${this.name}, step (3): a list item drawn outside its parent list fails the placement check`
          )
          .not.toEqual([]);
      }
    });
  }

  private async storedPage(label: string, kind: StoredPage, path: string): Promise<StoredDrawing> {
    const session = await this.bounded(
      LOAD_MS,
      "a reader's context",
      this.openSession("bob", { reader: true })
    );
    const { page } = session;
    const surface =
      kind === "version"
        ? page.getByTestId("version-view").getByRole("article", { exact: true, name: "Document" })
        : page.getByRole("textbox", { exact: true, name: "Description" });
    const ready =
      kind === "version" ? surface.and(page.locator('[data-document-drawn="true"]')) : surface;
    const refusals = kind === "version" ? VERSION_REFUSALS : DESCRIPTION_REFUSALS;
    // The refusals come first: a page that drew its document and then gave up on it shows both.
    const failures: (readonly [string, Locator])[] = [
      ["the error boundary", page.getByTestId("error-boundary")],
      ...refusals.map((line) => [line, page.getByText(line)] as const),
    ];
    const states: (readonly [string, Locator])[] = [...failures, ["drawn", ready]];
    try {
      const shown = await this.bounded(
        LOAD_MS,
        `the load of ${path}`,
        (async () => {
          await page.goto(path);
          const any = states.map(([, locator]) => locator).reduce((one, other) => one.or(other));
          await expect(any.first()).toBeVisible({ timeout: LOAD_MS });
          return settledState(`the page at ${path}`, states);
        })()
      );
      if (shown !== "drawn") throw new Error(`${path} drew "${shown}" in place of the document`);
      let drawing: Drawing;
      let control: StoredDrawing["control"];
      let planted: Drawing | undefined;
      if (kind === "version") {
        const shown = await this.bounded(
          CALL_MS,
          "the displayed blocks and their negative control",
          displayedBlocks(surface.locator(":scope > .dispatch-markdown"))
        );
        const [read, removed, moved] = engineDrawings(
          [shown.drawn, shown.control, ...(shown.planted === null ? [] : [shown.planted])],
          CALL_MS
        );
        if (read === undefined || removed === undefined) {
          throw new Error("the displayed blocks or their negative control have no reading");
        }
        if (shown.planted !== null && moved === undefined) {
          throw new Error("the planted list item has no reading");
        }
        planted = moved;
        const path = read.textBlocks[String(shown.removed)];
        if (path === undefined) {
          throw new Error(`displayed element ${shown.removed} draws no text block`);
        }
        drawing = read;
        control = { drawing: removed, removed: path };
      } else {
        await this.bounded(CALL_MS, "the editor's handle", expectHandle(surface, CALL_MS));
        drawing = await this.bounded(
          CALL_MS,
          "the reading of each drawn block",
          drawnBlocks(surface)
        );
      }
      const at = `${this.name}, ${label}`;
      expect.soft(session.pageErrors, `${at}: the page throws no error`).toEqual([]);
      expect
        .soft(session.answeredAsReader(), `${at}: the page reads its reader as no person`)
        .toBeGreaterThan(0);
      await this.bounded(
        CALL_MS,
        "the page's render-error and read-only checks",
        (async () => {
          for (const [name, locator] of failures) {
            await expect.soft(locator, `${at}: no ${name}`).toHaveCount(0, { timeout: CALL_MS });
          }
          for (const line of FALLBACK_LINES) {
            await expect
              .soft(page.getByText(line), `${at}: no "${line}"`)
              .toHaveCount(0, { timeout: CALL_MS });
          }
          if (kind === "version") {
            await expect
              .soft(surface, `${at}: the document says it is read-only`)
              .toHaveAttribute("data-read-only", "true", { timeout: CALL_MS });
            await expect
              .soft(surface, `${at}: the display is not editable`)
              .toHaveJSProperty("isContentEditable", false, { timeout: CALL_MS });
            await expect
              .soft(
                surface.locator('[contenteditable]:not([contenteditable="false"])'),
                `${at}: the display takes no edit`
              )
              .toHaveCount(0, { timeout: CALL_MS });
            await expect
              .soft(
                page.getByTestId("version-view").getByRole("textbox"),
                `${at}: no version editor`
              )
              .toHaveCount(0, { timeout: CALL_MS });
          } else {
            await expect
              .soft(surface, `${at}: the editor takes no edit`)
              .toHaveAttribute("contenteditable", "false", { timeout: CALL_MS });
            await expect
              .soft(surface, `${at}: the description says it is read-only`)
              .toHaveAttribute("aria-readonly", "true", { timeout: CALL_MS });
          }
        })()
      );
      expect
        .soft(drawing.misplaced, `${at}: each block is drawn inside its parent block's element`)
        .toEqual([]);
      return { drawing, control, planted };
    } finally {
      await this.close(session, label);
    }
  }

  /** Step (4). */
  async coldLoads(): Promise<void> {
    const stored = this.stored;
    for (let sample = 1; sample <= SAMPLES; sample += 1) {
      const label = `step (4), cold load ${sample} of ${SAMPLES}`;
      await this.attempt(label, async () => {
        if (stored === undefined) throw new Error("step (3) stored no document page to load");
        const path = `/issues/${stored.key}/spec`;
        const session = await this.bounded(
          LOAD_MS,
          "a cold load's context",
          this.openSession("alice", { cold: true })
        );
        const { page } = session;
        await this.bounded(
          LOAD_MS,
          `the cold load of ${path} to its drawn mark`,
          (async () => {
            await page.goto(path, { waitUntil: "commit" });
            await page.waitForFunction(
              () => window.__deepFirstScreen?.drawnAt !== undefined,
              undefined,
              { timeout: LOAD_MS }
            );
          })()
        );
        const reading = page.evaluate(() => window.__deepFirstScreen?.drawnAt ?? null);
        const drawnAt = await this.bounded(CALL_MS, "the first screen's record", reading);
        this.evidence.coldLoads.firstScreenMs[sample - 1] = drawnAt;
        expect
          .soft(session.pageErrors, `${this.name}, ${label}: the page throws no error`)
          .toEqual([]);
        if (sample === SAMPLES) this.typingPage = session;
        else await this.close(session, label);
      });
    }
    const p90 = percentile90(this.evidence.coldLoads.firstScreenMs);
    this.evidence.coldLoads.p90Ms = p90;
    if (MEASURED) {
      expect
        .soft(
          p90 ?? Number.POSITIVE_INFINITY,
          `${this.name}, step (4): the 90th percentile of the first screen (ms) over ${SAMPLES} cold loads`
        )
        .toBeLessThanOrEqual(FIRST_SCREEN_P90_MS);
    }
  }

  /** Step (5). */
  async typing(): Promise<void> {
    const session = this.typingPage;
    this.typingPage = undefined;
    await this.attempt("step (5)", async () => {
      if (session === undefined) {
        throw new Error(
          "no cold load of step (4) drew the document, so there is no page to type in"
        );
      }
      const { page } = session;
      const editor = documentEditor(page);
      const written = await (async () => {
        await this.bounded(
          LOAD_MS,
          "the document socket's connection",
          expect(connectedDot(page)).toHaveText("connected", { timeout: LOAD_MS })
        );
        await this.bounded(CALL_MS, "the editor's handle", expectHandle(editor, CALL_MS));
        await this.bounded(CALL_MS, "the editor's focus", editor.focus());
        const deepest = await this.bounded(
          CALL_MS,
          "the caret's placing at the end of the deepest text block",
          deepestBlock(editor, true)
        );
        await this.bounded(
          CALL_MS,
          "the editor's taking the caret",
          expect
            .poll(
              () =>
                editor.evaluate((dom) => {
                  const selection = window.__dispatchEditorHandles?.get(dom)?.view.state.selection;
                  return selection === undefined || !selection.empty ? null : selection.from;
                }),
              { message: "the caret at the end of the deepest text block", timeout: CALL_MS }
            )
            .toBe(deepest.end)
        );
        await this.bounded(CALL_MS, "the typing recorder", recordTyping(editor, TYPED));
        for (let press = 1; press <= SAMPLES; press += 1) {
          await this.bounded(CALL_MS, `press ${press}`, page.keyboard.press(TYPED));
          await this.bounded(
            CALL_MS,
            `the display of press ${press}`,
            page.waitForFunction(
              (index) => window.__deepTyping?.shown[index] !== undefined,
              press - 1,
              { polling: "raf", timeout: CALL_MS }
            )
          );
        }
        const record = await this.bounded(
          CALL_MS,
          "the typing record",
          evaluateAsJsonText<TypingRecord | null>(editor, () =>
            JSON.stringify(window.__deepTyping ?? null)
          )
        );
        for (let press = 0; press < SAMPLES; press += 1) {
          // A frame the page never drew is a hole in `shown`, which JSON reads back as null.
          const pressed = record?.pressed[press];
          const shown = record?.shown[press];
          this.evidence.typing.keyToDisplayMs[press] =
            typeof pressed === "number" && typeof shown === "number" ? shown - pressed : null;
        }
        await this.bounded(
          CALL_MS,
          "the deepest text block's holding every typed character",
          expect
            .poll(() => deepestBlock(editor, false).then(({ text }) => text), { timeout: CALL_MS })
            .toMatch(new RegExp(`${TYPED}{${SAMPLES}}$`))
        );
        return this.bounded(CALL_MS, "getMarkdown after the typing", writeDocument(editor));
      })().finally(() => this.close(session, "step (5)"));
      this.evidence.typing.getMarkdownMs = written.ms;
      expect
        .soft(written.ms, `${this.name}, step (5): getMarkdown returns within its bound (ms)`)
        .toBeLessThanOrEqual(CALL_BOUND_MS);
      await this.keep(`${this.name}-edited.md`, written.markdown);
      const { differences, roundTrip } = await this.readBack(written.markdown, written.tree);
      this.evidence.typing.differences = differences;
      this.evidence.typing.roundTrip = roundTrip;
      await this.keep(`${this.name}-edited-read-back.json`, { differences, roundTrip });
      expect
        .soft(
          differences,
          `${this.name}, step (5): the round trip of the edited writing reads as the edited document`
        )
        .toEqual([]);
    });
    const p90 = percentile90(this.evidence.typing.keyToDisplayMs);
    this.evidence.typing.p90Ms = p90;
    if (MEASURED) {
      expect
        .soft(
          p90 ?? Number.POSITIVE_INFINITY,
          `${this.name}, step (5): the 90th percentile of a press to its display (ms) over ${SAMPLES} presses`
        )
        .toBeLessThanOrEqual(KEY_TO_DISPLAY_P90_MS);
    }
  }

  /** Closes what the steps left open, then attaches every sample and percentile and annotates
   *  the percentiles. */
  async finish(): Promise<void> {
    for (const context of [...this.open]) await this.closeContext(context, "a step left open");
    const recorded = MEASURED ? "asserted" : `recorded, asserted from ${MEASURED_SAMPLES} samples`;
    this.testInfo.annotations.push(
      {
        description: `${this.name}: ${shownMs(this.evidence.load.p90Ms)} over ${SAMPLES} calls`,
        type: "setDocumentJSON p90",
      },
      {
        description: `${this.name}: ${shownMs(this.evidence.coldLoads.p90Ms)} over ${SAMPLES} cold loads, ${recorded}`,
        type: "first-screen p90",
      },
      {
        description: `${this.name}: ${shownMs(this.evidence.typing.p90Ms)} over ${SAMPLES} presses, ${recorded}`,
        type: "key-to-display p90",
      }
    );
    await this.keep(`${this.name}-samples.json`, this.evidence);
  }
}

for (const name of DOCUMENTS) {
  // SLOW(>=2s): DISPATCH_E2E_DEEP_SAMPLES fresh pages, cold loads and presses over a deep
  // document, its store, a version and a priority read back, and an engine run in four steps.
  test(`${name}: the live editor loads and writes it, its stored pages draw it, and a cold load draws it and takes typing`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(ROW_BUDGET_MS);
    const row = new DeepRow(name, browser, testInfo);
    try {
      await test.step("the seed", () => row.seed());
      await test.step("(1) setDocumentJSON in fresh pages", () => row.load());
      await test.step("(2) getMarkdown before an edit, and its read-back", () => row.write());
      await test.step("(3) the stored version's and priority's pages", () => row.store());
      await test.step("(4) cold loads of the spec page", () => row.coldLoads());
      await test.step("(5) typing, and the edited writing's read-back", () => row.typing());
    } finally {
      await row.finish();
    }
  });
}
