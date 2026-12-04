/**
 * The one module that owns the choice between a stored text's display tree and its Markdown on
 * render paths (`storedTextChoice`, which every export here applies first).
 *
 * The choice: a tree the answer carries, whose `content` is an array, is the reading, and nothing
 * is parsed; an empty stored text (`""`), for which the server builds no tree, reads as
 * `EMPTY_READING` with no parse and no reader loaded; a text with no Markdown and no tree reads
 * as nothing. Only a non-empty text whose answer carries no tree is read from its Markdown: a
 * pod of the build before the server sent these trees answers some stored texts so, and this
 * module reads them until that fallback is deleted. It reads them by one of its two lazy
 * readers, each loaded through a dynamic import and each parse counted by the surface that asked
 * (`storedTextParses`):
 * - the stored-text reader (`features/decision-card/stored-reading.ts`), in a chunk of its own
 *   that only the one `import()` below loads, for a view that reads a text's words: the Contents
 *   line (`issue-page/issue-tree.ts`), a target's name (`issue-page/target-naming.ts`), a change
 *   anchor (`decision-card/change-anchor.ts`) and the spec filter's quote
 *   (`issue-page/spec-filter/spec-decided-by.ts`) (`storedTextReading`; each reading is
 *   remembered for its holder in a `WeakMap`, and `useStoredTextReader` draws again once the
 *   reader lands or fails);
 * - the Markdown engine's parse (`features/refs/markdown-engine.ts`, which loads
 *   `@legion/proof-editor/headless` lazily), for a view that draws the text: a row
 *   (`issue-page/RowText.tsx`), a node's first line (`issue-page/node-line.tsx`) and the
 *   change-mark baseline (`doc/change-marks.ts`) (`useDrawnStoredText`, `storedTextDocument`).
 * The renderer (`features/refs/useRenderedMarkdown.tsx`, `useMarkdownHeadline`) and the read-only
 * editors (`doc/VersionView.tsx`, `priorities/PriorityDescription.tsx`) take only the choice from
 * this module and keep their own engine's parse for a `{ markdown }` choice, which is also the
 * parse of a text Dispatch never stores. A reference target's name carries its tree
 * (`ReferenceTarget.name_tree`) under `Dispatch-Trees: 1`.
 *
 * Files that may still parse Markdown outside this module:
 * - the stored-text reader: `features/decision-card/stored-reading.ts`
 * - the Markdown engine's own files: `features/refs/markdown-engine.ts`,
 *   `features/refs/parsed-references.ts`, `features/refs/useRenderedMarkdown.tsx`, and the parse
 *   worker `features/refs/markdown-parse.worker.ts`
 * - edit paths: `features/conversation/draft-pills.tsx` and a draft's preview
 * The repository's `.dependency-cruiser.json` defines two rules for that boundary:
 * `stored-reading-only-from-reading-module` (no other production file imports the stored-text
 * reader) and `markdown-parsers-only-in-readers` (no other production file imports a
 * `mdast-util-*` or `micromark-*` package). A run of dependency-cruiser with that config reports
 * a violation of either, where TypeScript is installed beside it as `tools/quality/npm` pins the
 * two; one run through `bunx` alone loads no TypeScript and reads no `.ts` file. The quality
 * tool (`tools/quality/internal/tools/depcruise.go`) records only `no-circular` violations, so
 * no CI job enforces the two rules.
 */

import type { Node as ProseMirrorNode } from "prosemirror-model";
import { useLayoutEffect, useMemo, useState, useSyncExternalStore } from "react";

import type { DisplayTree } from "../../api/types";
import {
  drawWithEngine,
  headlineOf,
  loadedEngine,
  type MarkdownHeadline,
  NO_REFERENCE_NAMING,
  type ReferenceNaming,
  renderWithEngine,
  type SoftBreaks,
} from "./markdown-engine";
import { useLoadedEngine } from "./parsed-references";

/** The closed set of render-path surfaces whose missing-tree parses this module counts. */
export type ReadingSurface =
  | "issue-contents"
  | "target-name"
  | "decision-change"
  | "spec-decided-by"
  | "row-text"
  | "node-line"
  | "change-marks";

/** The reading of an empty stored text (`""`): no blocks, no parse and no reader load. */
export const EMPTY_READING: DisplayTree = Object.freeze({ type: "doc" });

/** What `storedTextChoice` decides for a `(markdown, tree)` pair. */
type StoredTextChoice =
  | { readonly tree: DisplayTree }
  | { readonly none: true }
  | { readonly markdown: string };

/** What `storedTextBlocks` returns for a decision's text: either the tree's non-heading blocks or
 *  the blank-line-split Markdown blocks. */
type StoredTextBlocks =
  | { readonly blocks: readonly DisplayTree[]; readonly kind: "tree"; readonly tree: DisplayTree }
  | { readonly blocks: readonly string[]; readonly kind: "markdown" };

/** The minimal shape of the lazily loaded stored-text reader module. */
interface StoredTextReaderModule {
  readonly storedReading: (markdown: string) => DisplayTree;
}

/** The lifecycle state of the lazy stored-text reader chunk. */
type StoredTextReaderState = "idle" | "loading" | "ready" | "failed";

/** What `useDrawnStoredText` returns for a text drawn through the Markdown engine. */
type DrawnStoredText =
  | { readonly status: "loading" }
  | { readonly status: "failed" }
  | { readonly status: "refused" }
  | { readonly status: "ready"; readonly tree: DisplayTree };

/** Constant headline for an empty stored text (`""`), returned without loading or parsing. */
const EMPTY_HEADLINE: MarkdownHeadline = Object.freeze({
  addresses: [],
  cut: false,
  named: [],
  questions: false,
  text: "",
});

/** Per-surface parse counts across both readers in this process. */
const parseCounts: Record<ReadingSurface, number> = {
  "change-marks": 0,
  "decision-change": 0,
  "issue-contents": 0,
  "node-line": 0,
  "row-text": 0,
  "spec-decided-by": 0,
  "target-name": 0,
};

function countParse(surface: ReadingSurface): void {
  parseCounts[surface] += 1;
}

/** How many parses this module ran in this process, for one surface or across all surfaces. */
export function storedTextParses(surface?: ReadingSurface): number {
  if (surface !== undefined) return parseCounts[surface];
  return Object.values(parseCounts).reduce((total, count) => total + count, 0);
}

let readerState: StoredTextReaderState = "idle";
let readerModule: StoredTextReaderModule | undefined;
let readerLoad: Promise<void> | undefined;
let readerGeneration = 0;
const readerListeners = new Set<() => void>();

/** Per-holder memo for the words route: each entry lives only as long as its holder object. */
let heldReadings = new WeakMap<
  object,
  { readonly markdown: string; readonly reading: DisplayTree }
>();

function notifyReaderListeners(): void {
  for (const listener of [...readerListeners]) {
    listener();
  }
}

function subscribeStoredTextReader(listener: () => void): () => void {
  readerListeners.add(listener);
  return () => {
    readerListeners.delete(listener);
  };
}

/** The lazy stored-text reader's load state now: `"failed"` once its chunk failed to load, which
 *  `storedTextReading` alone does not tell from a load still running under
 *  `{ onFailure: "none" }`. */
export function storedTextReaderState(): StoredTextReaderState {
  return readerState;
}

/** Subscribes a component or hook to the lazy stored-text reader's load state so memos that read
 *  through `storedTextReading` re-run when the chunk resolves or fails. */
export function useStoredTextReader(): StoredTextReaderState {
  return useSyncExternalStore(subscribeStoredTextReader, storedTextReaderState);
}

/** Starts loading the stored-text reader chunk once and settles when it resolves or fails. A failed
 *  load is kept for the life of the page without retrying. */
export function loadStoredTextReader(
  load: () => Promise<StoredTextReaderModule> = () => import("../decision-card/stored-reading")
): Promise<void> {
  if (readerLoad !== undefined) {
    return readerLoad;
  }
  readerState = "loading";
  const generation = readerGeneration;
  let loading: Promise<StoredTextReaderModule>;
  try {
    loading = load();
  } catch (error) {
    loading = Promise.reject(error);
  }
  const pending = loading.then(
    (loaded) => {
      if (readerGeneration !== generation) return;
      readerModule = loaded;
      readerState = "ready";
      notifyReaderListeners();
    },
    () => {
      if (readerGeneration !== generation) return;
      readerModule = undefined;
      readerState = "failed";
      notifyReaderListeners();
    }
  );
  readerLoad = pending;
  return pending;
}

/** Resets the stored-text reader load state to `"idle"`, for tests exercising cold or failed
 *  loads. */
export function forgetStoredTextReader(): void {
  readerGeneration += 1;
  readerState = "idle";
  readerModule = undefined;
  readerLoad = undefined;
  heldReadings = new WeakMap();
}

/** Whether `tree` is a display tree carrying a `content` array. A tree with no `content` array
 *  holds no blocks and is treated as absent. */
function isValidTree(tree: DisplayTree | undefined): tree is DisplayTree {
  return tree !== undefined && Array.isArray(tree.content);
}

/** A one-paragraph display tree holding `text`'s literal characters as one run, used when a reader
 *  fails to load so words are not lost. */
function charactersReading(text: string): DisplayTree {
  return {
    content: [{ content: [{ text, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}

/**
 * The central tree-or-Markdown choice applied by every export in this module:
 * 1. A supplied tree whose `content` is an array always wins, even if `markdown` is `undefined` or `""`.
 * 2. Without a valid tree and with `markdown === undefined`, there is nothing to read (`{ none: true }`).
 * 3. Without a valid tree and with `markdown === ""`, it reads as `EMPTY_READING` with no load or parse.
 * 4. Otherwise (non-empty Markdown and no valid tree), it must be read from its Markdown.
 */
export function storedTextChoice(
  markdown: string | undefined,
  tree: DisplayTree | undefined
): StoredTextChoice {
  if (isValidTree(tree)) return { tree };
  if (markdown === undefined) return { none: true };
  if (markdown === "") return { tree: EMPTY_READING };
  return { markdown };
}

/** The top-level non-heading blocks of a decision's text: taken from its display tree when valid,
 *  or split by blank lines with headings removed when read from Markdown. */
export function storedTextBlocks(
  markdown: string,
  tree: DisplayTree | undefined
): StoredTextBlocks {
  const choice = storedTextChoice(markdown, tree);
  if ("tree" in choice) {
    const content = choice.tree.content;
    const blocks = Array.isArray(content)
      ? (content as DisplayTree[]).filter((node) => node.type !== "heading")
      : [];
    return { blocks, kind: "tree", tree: choice.tree };
  }
  if ("none" in choice) {
    return { blocks: [], kind: "markdown" };
  }
  const blocks = choice.markdown
    .split(/\n\s*\n/)
    .map((block) => block.trim())
    .filter((block) => block !== "" && !block.startsWith("#"));
  return { blocks, kind: "markdown" };
}

/**
 * The words route: returns a valid display tree or `EMPTY_READING` immediately; for non-empty
 * Markdown with no valid tree, returns the reading remembered for `holder` when unchanged, else
 * reads through the lazily loaded stored-text reader (counted under `surface`). While the chunk
 * loads, returns `undefined` and starts the load once; after a failed load, returns the literal
 * characters reading (or `undefined` under `{ onFailure: "none" }`).
 */
export function storedTextReading(
  markdown: string | undefined,
  tree: DisplayTree | undefined,
  surface: ReadingSurface,
  holder?: object,
  { onFailure = "characters" }: { readonly onFailure?: "characters" | "none" } = {}
): DisplayTree | undefined {
  const choice = storedTextChoice(markdown, tree);
  if ("tree" in choice) return choice.tree;
  if ("none" in choice) return undefined;
  if (holder !== undefined) {
    const own = heldReadings.get(holder);
    if (own?.markdown === choice.markdown) return own.reading;
  }
  if (readerState === "ready" && readerModule !== undefined) {
    countParse(surface);
    // Keep the property call `.storedReading(` intact: `e2e/parse-counting.ts` rewrites it.
    const reading = readerModule.storedReading(choice.markdown);
    if (holder !== undefined) {
      heldReadings.set(holder, { markdown: choice.markdown, reading });
    }
    return reading;
  }
  if (readerState === "failed") {
    return onFailure === "none" ? undefined : charactersReading(choice.markdown);
  }
  void loadStoredTextReader();
  return undefined;
}

/**
 * The drawing route for views that need full display-tree fidelity (heading levels, images, code
 * languages, directives, soft-break mode): returns a valid tree or `EMPTY_READING` immediately
 * with zero loads and zero parses, and otherwise subscribes to the lazy Markdown engine and parses
 * once per `(markdown, softBreaks, surface)` counted under `surface`.
 */
export function useDrawnStoredText(
  markdown: string,
  tree: DisplayTree | undefined,
  surface: ReadingSurface,
  softBreaks?: SoftBreaks
): DrawnStoredText;
export function useDrawnStoredText(
  markdown: string | undefined,
  tree: DisplayTree | undefined,
  surface: ReadingSurface,
  softBreaks?: SoftBreaks
): DrawnStoredText | { readonly status: "none" };
export function useDrawnStoredText(
  markdown: string | undefined,
  tree: DisplayTree | undefined,
  surface: ReadingSurface,
  softBreaks: SoftBreaks = "space"
): DrawnStoredText | { readonly status: "none" } {
  const choice = storedTextChoice(markdown, tree);
  const choiceTree = "tree" in choice ? choice.tree : undefined;
  const parsedMarkdown = "markdown" in choice ? choice.markdown : undefined;
  const needsEngine = parsedMarkdown !== undefined;

  // Only a text that must be parsed asks for the engine, and only while no load has resolved, so
  // a text that carries its tree, or an empty one, starts no load.
  const loaded = useLoadedEngine(needsEngine && loadedEngine() === undefined);
  const engine = needsEngine ? (loaded.engine ?? loadedEngine()) : undefined;

  return useMemo<DrawnStoredText | { readonly status: "none" }>(() => {
    if (choiceTree !== undefined) return { status: "ready", tree: choiceTree };
    if (parsedMarkdown === undefined) return { status: "none" };
    if (engine === undefined) return { status: loaded.failed ? "failed" : "loading" };
    countParse(surface);
    const parsed = engine.parse(parsedMarkdown, softBreaks)?.toJSON() as DisplayTree | undefined;
    return parsed === undefined ? { status: "refused" } : { status: "ready", tree: parsed };
  }, [choiceTree, engine, loaded.failed, parsedMarkdown, softBreaks, surface]);
}

/**
 * The synchronous document route for callers that have already warmed the Markdown engine: draws a
 * valid display tree with zero parses, or parses non-empty Markdown counted under `surface`.
 * Returns `undefined` when no engine is loaded or when neither tree nor Markdown is given.
 */
export function storedTextDocument(
  markdown: string | undefined,
  tree: DisplayTree | undefined,
  surface: ReadingSurface
): ProseMirrorNode | undefined {
  const choice = storedTextChoice(markdown, tree);
  if ("none" in choice) return undefined;
  const engine = loadedEngine();
  if (engine === undefined) return undefined;
  if ("tree" in choice) return engine.draw(choice.tree);
  countParse(surface);
  return engine.parse(choice.markdown);
}

/** Whether two lists of references are the same, in the same order. */
function sameReferences(one: readonly string[], other: readonly string[]): boolean {
  return one.length === other.length && one.every((reference, at) => other[at] === reference);
}

/** Whether two headlines read the same: the same words, cut alike, from the same references,
 *  named alike. */
function sameHeadline(
  one: MarkdownHeadline | undefined,
  other: MarkdownHeadline | undefined
): boolean {
  if (one === undefined || other === undefined) return one === other;
  return (
    one.text === other.text &&
    one.cut === other.cut &&
    one.questions === other.questions &&
    sameReferences(one.addresses, other.addresses) &&
    sameReferences(one.named, other.named)
  );
}

/**
 * A stored text projected to one line of plain words and cut to `max` characters, for a place
 * that can hold only a string: a reference link's text, a card's title, a hover tooltip, an
 * `aria-label`. The words are `tree`'s, drawn from the reading Go made of that text, so nothing
 * on this page parses markdown for a stored text. Formatting goes (a link's own styling is the
 * formatting there) and no syntax stays: `**Blocking:** the deploy` reads `Blocking: the
 * deploy`, a code span keeps its words, every reference reads as a rendered body draws it, by
 * the facts `naming` holds (`nameReferences`, `linkDrawn`), and the cut happens on the projected
 * text, so it never splits a mark (nor a character outside the Basic Multilingual Plane).
 * Blocks and hard breaks become single spaces. `cut` says whether the text was cut, which an
 * ellipsis the author typed cannot fake.
 *
 * The choice between `tree` and `markdown` is `storedTextChoice`'s: a tree that holds a
 * `content` array is drawn (`drawWithEngine`), whether or not `markdown` is given; `markdown`
 * given as `""` with no such tree is the empty headline, with no engine loaded and nothing
 * parsed; and `markdown` absent with no such tree is no headline at all. Any other `markdown` is
 * for a text that carries no tree to take the words from. That is the three texts Dispatch does
 * not store — a refused broadcast send's row names its own text on hover
 * (`BroadcastSends.tsx`) — and it is also a stored text whose answer carries no tree: a caller
 * that did not ask for one, or a pod of the build before the server sent one (this module's
 * header). It is parsed (`renderWithEngine`) as a body (`rawHtml: "text"`), so a title made from
 * one holding the `<!-- legion: … -->` footer reads the words before it and nothing of the
 * comment, and other raw HTML reads as the characters the body itself shows.
 *
 * `naming` is what a caller has resolved for the references the last projection answered; a
 * caller that leaves it out reads every reference as written. A title drawn over one record's
 * text reads none of them, since a name inside a name resolves nothing, and says so
 * (`ReferenceNaming.readsNone`, `useReferenceTarget`): a `dispatch://` reference reads there as
 * its short form, and every other one as written.
 *
 * `firstLine` projects the text's first line alone (`firstLineOf` of `markdown-engine.ts`): the
 * first line of the projection that holds any words - of a paragraph, a heading, a list item, a
 * code block, a table's whole row, or a block of HTML, which reads as its own first line's
 * literal characters (`<details>`) - the lines before it that hold none - an image alone, a
 * break - passed over, for a place that shows the opening line of a text and no more of it. A
 * text read from `markdown` is parsed with its soft breaks kept as line breaks for this reading,
 * so a paragraph's first line is the line its author wrote; a tree's soft break is whatever Go's
 * reading made of it, a space, so only a hard break ends that line. `cut` still says only
 * whether the projected words were cut to `max`, and `addresses` holds only the line's own.
 *
 * `undefined` where neither is given, until the engine has answered (one pre-paint commit once
 * it is loaded on the page, and for a parsed body until the worker's answer lands), and for a
 * tree the schema refuses or an engine that cannot load: the surfaces that show a headline
 * show their own words in its place.
 */
export function useMarkdownHeadline(
  tree: DisplayTree | undefined,
  max: number,
  markdown?: string,
  naming: ReferenceNaming = NO_REFERENCE_NAMING,
  firstLine = false
): MarkdownHeadline | undefined {
  const [headline, setHeadline] = useState<MarkdownHeadline | undefined>(() => {
    const choice = storedTextChoice(markdown, tree);
    return "tree" in choice && choice.tree === EMPTY_READING ? EMPTY_HEADLINE : undefined;
  });
  useLayoutEffect(() => {
    const choice = storedTextChoice(markdown, tree);
    if ("none" in choice) {
      setHeadline(undefined);
      return;
    }
    if ("tree" in choice && choice.tree === EMPTY_READING) {
      setHeadline((current) => (sameHeadline(current, EMPTY_HEADLINE) ? current : EMPTY_HEADLINE));
      return;
    }
    const fit = (document: ProseMirrorNode | undefined): void => {
      const next =
        document === undefined ? undefined : headlineOf(document, max, naming, firstLine);
      // A projection again over facts that change nothing of the line - a name read for a
      // reference it does not hold, a lookup made anew - keeps the headline in hand, so its
      // caller draws nothing again.
      setHeadline((current) => (sameHeadline(current, next) ? current : next));
    };
    if ("tree" in choice) {
      return drawWithEngine(choice.tree, fit);
    }
    return renderWithEngine(
      choice.markdown,
      undefined,
      firstLine ? "line" : "space",
      "text",
      ({ parsed, pending }) => {
        // A long body's headline waits for the worker rather than reading as its own source,
        // and the headline left in place would be the one a frame before it produced.
        fit(pending ? undefined : parsed);
      }
    );
  }, [firstLine, markdown, max, naming, tree]);
  return headline;
}
