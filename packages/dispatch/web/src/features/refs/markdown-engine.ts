import type { DisplayTree } from "@legion/contracts";
import {
  HARD_BREAK_PIECE,
  referenceReading,
  type WordsFormatting,
  type WordsPiece,
  wordsAreAddress,
  wordsFormatting,
  wordsPieceUnder,
} from "@legion/contracts/dispatch-mentions";
import type {
  DOMSerializer,
  Mark,
  ProseMirrorNode,
  RenderSpecWithAttrs,
  Schema,
} from "@legion/proof-editor/display";
import { documentFromJSON } from "@legion/proof-editor/document-json";
import type { RawHtml, SoftBreaks } from "@legion/proof-editor/headless";
import { useLayoutEffect, useState } from "react";
import { compiledBlockSchema } from "../doc/schema";
import { renderAskBlockShell, renderTypedBlock } from "../doc/typed-block-drawing";
import { isTimestampProse, readAgentTimestamps, type TimestampMatch } from "./agent-timestamps";
import type { TextExtent } from "./code-ranges";
import { loadedTablePart, loadMarkdownEngineCode, loadTablePart } from "./markdown-engine-code";
import type { ParsedBody, ParseRequest } from "./markdown-parse.worker";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { isPartyRoute } from "./party-references";
import { keyMayNameIssue } from "./project-keys";
import type { reconcileMarkdown } from "./reconcile-markdown";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  namedWithoutPage,
  nodeRouteFromHref,
  referenceHref,
  referenceRouteFromHref,
  shortForm,
} from "./routes";
import { drawnTree, type TaskCommentScope } from "./task-comments";
import { readTextReferences, type TextReference, type TextReferenceForm } from "./text-references";
import { instantOf, isCanonicalDateMention, isTimeAddress, timeInReaderZone } from "./time-link";
import { rememberUpTo, type WorkerJob, WorkerQueue } from "./worker-queue";

export { markdownClassName } from "./markdown-class-name";
export { loadedTablePart, loadTablePart } from "./markdown-engine-code";
export type { RawHtml, SoftBreaks };

export interface MarkdownEngine {
  readonly serializer: DOMSerializer;
  readonly heldSerializer: DOMSerializer;
  readonly renderSpec: RenderSpecWithAttrs;
  readonly schema: Schema;
  readonly displaySchema: Schema;
  draw(tree: DisplayTree): ProseMirrorNode | undefined;
  serialize(document: ProseMirrorNode): string;
  parse(markdown: string, softBreaks?: SoftBreaks, rawHtml?: RawHtml): ProseMirrorNode | undefined;
  readonly reconcile: typeof reconcileMarkdown;
}

let loadingEngine: Promise<MarkdownEngine> | undefined;
let readyEngine: MarkdownEngine | undefined;

function loadEngine(): Promise<MarkdownEngine> {
  if (loadingEngine !== undefined) {
    return loadingEngine;
  }
  const created = loadMarkdownEngineCode()
    .then(async ([{ createHeadlessProof }, { buildEngine }]) =>
      buildEngine(
        await createHeadlessProof({
          blockSchema: compiledBlockSchema,
          readOnly: true,
          renderBlock: (node, type) =>
            type.name === "ask" ? renderAskBlockShell(node) : renderTypedBlock(node, type),
        })
      )
    )
    .then((engine) => {
      readyEngine = engine;
      return engine;
    });
  loadingEngine = created;
  return created;
}

async function loadRenderer(): Promise<MarkdownEngine> {
  const [engine] = await Promise.all([loadEngine(), loadTablePart()]);
  return engine;
}

export async function warmMarkdownRenderer(): Promise<void> {
  await loadRenderer();
}

const PARSE_TIME_LIMIT_MS = 10_000;

const ANSWER_LIMIT = 32;

export interface MarkdownRendering {
  readonly engine: MarkdownEngine | undefined;
  readonly parsed: ProseMirrorNode | undefined;
  readonly pending: boolean;
  readonly openMermaidFence: boolean | undefined;
}

export function parsesInTheWorker(markdown: string): boolean {
  return markdown.length > markdownWorkerThreshold;
}

export type ParseWorkerFactory = () => Worker;

export interface AnswerSlot {
  held?: string;
}

interface ParsedAnswer {
  readonly parsed: ProseMirrorNode | undefined;
  readonly openMermaidFence: boolean | undefined;
}

interface SentBody extends WorkerJob {
  readonly engine: MarkdownEngine;
  readonly key: string;
  readonly slot: AnswerSlot | undefined;
  readonly markdown: string;
  readonly rawHtml: RawHtml;
  readonly softBreaks: SoftBreaks;
}

let createParseWorker: ParseWorkerFactory | undefined;
let deadlineMs = PARSE_TIME_LIMIT_MS;
const answers = new Map<string, ParsedAnswer>();

function remember(body: SentBody, answer: ParsedAnswer): void {
  const { key, slot } = body;
  if (slot !== undefined) {
    if (slot.held !== undefined) answers.delete(slot.held);
    slot.held = key;
  }
  rememberUpTo(answers, ANSWER_LIMIT, key, answer);
}

function parseOnThePage(body: SentBody): ParsedAnswer {
  const answer: ParsedAnswer = {
    openMermaidFence: undefined,
    parsed: body.engine.parse(body.markdown, body.softBreaks, body.rawHtml),
  };
  remember(body, answer);
  return answer;
}

function newParseWorker(): Worker {
  return new Worker(new URL("./markdown-parse.worker.ts", import.meta.url), { type: "module" });
}

const parseQueue = new WorkerQueue<SentBody, ParsedBody, ParsedAnswer>({
  stopAnAbandonedJob: false,
  answerOf(body, reply) {
    if (reply.doc === undefined) {
      const refused: ParsedAnswer = { openMermaidFence: undefined, parsed: undefined };
      remember(body, refused);
      return refused;
    }
    let answer: ParsedAnswer;
    try {
      answer = {
        openMermaidFence: reply.openMermaidFence,
        parsed: documentFromJSON(body.engine.schema, reply.doc),
      };
    } catch (error) {
      console.error(
        "Parsing a long Markdown body on the page, its answer does not fit the schema",
        error
      );
      return parseOnThePage(body);
    }
    remember(body, answer);
    return answer;
  },
  createWorker() {
    return (createParseWorker ?? newParseWorker)();
  },
  limitMs() {
    return deadlineMs;
  },
  noWorkerFrom(error) {
    console.error(
      "Parsing long Markdown bodies on the page, the parse worker is unavailable",
      error
    );
  },
  post(worker, id, body) {
    worker.postMessage({
      id,
      markdown: body.markdown,
      rawHtml: body.rawHtml,
      softBreaks: body.softBreaks,
    } satisfies ParseRequest);
  },
  withoutAWorker: parseOnThePage,
  withoutTheWorker: parseOnThePage,
});

export function setParseWorkerFactory(factory: ParseWorkerFactory | undefined): void {
  parseQueue.recover();
  parseQueue.clear(parseOnThePage);
  answers.clear();
  createParseWorker = factory;
}

export function setParseDeadline(limitMs = PARSE_TIME_LIMIT_MS): void {
  deadlineMs = limitMs;
}

export interface RenderWithEngineOptions {
  readonly keepAPostedParse?: boolean;
  readonly slot?: AnswerSlot;
}

function renderLoaded(
  engine: MarkdownEngine,
  markdown: string,
  tree: DisplayTree | undefined,
  softBreaks: SoftBreaks,
  rawHtml: RawHtml,
  render: (rendering: MarkdownRendering) => void,
  { keepAPostedParse = false, slot }: RenderWithEngineOptions
): () => void {
  if (tree !== undefined) {
    render({ engine, openMermaidFence: false, parsed: engine.draw(tree), pending: false });
    return () => undefined;
  }
  if (!parsesInTheWorker(markdown)) {
    render({
      engine,
      openMermaidFence: undefined,
      parsed: engine.parse(markdown, softBreaks, rawHtml),
      pending: false,
    });
    return () => undefined;
  }
  const key = `${softBreaks}\u0000${rawHtml}\u0000${markdown}`;
  const cached = answers.get(key);
  if (cached !== undefined) {
    answers.delete(key);
    answers.set(key, cached);
    render({
      engine,
      openMermaidFence: cached.openMermaidFence,
      parsed: cached.parsed,
      pending: false,
    });
    return () => undefined;
  }
  render({ engine, openMermaidFence: undefined, parsed: undefined, pending: true });
  return parseQueue.wait(
    key,
    () => ({ engine, key, markdown, rawHtml, slot, softBreaks }),
    ({ openMermaidFence, parsed }) => {
      render({ engine, openMermaidFence, parsed, pending: false });
    },
    { keepIfPosted: keepAPostedParse }
  );
}

export function loadedEngine(): MarkdownEngine | undefined {
  return readyEngine;
}

function withEngine(use: (engine: MarkdownEngine | undefined) => void): () => void {
  if (readyEngine !== undefined && loadedTablePart() !== undefined) {
    use(readyEngine);
    return () => undefined;
  }
  let cancelled = false;
  void (async () => {
    let engine: MarkdownEngine | undefined;
    try {
      engine = await loadRenderer();
    } catch (error) {
      console.error("Rendering literal Markdown, the Markdown engine is unavailable", error);
    }
    if (!cancelled) {
      use(engine);
    }
  })();
  return () => {
    cancelled = true;
  };
}

export function drawWithEngine(
  tree: DisplayTree,
  drawn: (document: ProseMirrorNode | undefined) => void
): () => void {
  return withEngine((engine) => {
    drawn(engine?.draw(tree));
  });
}

export function renderWithEngine(
  markdown: string,
  tree: DisplayTree | undefined,
  softBreaks: SoftBreaks,
  rawHtml: RawHtml,
  render: (rendering: MarkdownRendering) => void,
  options: RenderWithEngineOptions = {}
): () => void {
  if (readyEngine !== undefined && loadedTablePart() !== undefined) {
    return renderLoaded(readyEngine, markdown, tree, softBreaks, rawHtml, render, options);
  }
  let cancelAnswer: (() => void) | undefined;
  if (tree === undefined && parsesInTheWorker(markdown)) {
    render({ engine: undefined, openMermaidFence: undefined, parsed: undefined, pending: true });
  }
  const cancelLoad = withEngine((engine) => {
    if (engine === undefined) {
      render({ engine: undefined, openMermaidFence: undefined, parsed: undefined, pending: false });
      return;
    }
    cancelAnswer = renderLoaded(engine, markdown, tree, softBreaks, rawHtml, render, options);
  });
  return () => {
    cancelLoad();
    cancelAnswer?.();
  };
}

export interface ReferenceName {
  readonly name: string | undefined;
  readonly pointer: string | undefined;
  readonly mention: string | undefined;
  readonly status?: string;
}

export interface ReferenceNameLookup {
  get(reference: string): ReferenceName | undefined;
}

function standingName(
  route: DispatchReferenceRoute,
  answer: ReferenceName | undefined,
  written: TextReferenceForm
): string | undefined {
  const name = written === "address" ? answer?.name : answer?.pointer;
  return name === undefined ? undefined : (issueOfRoute(route) ?? name);
}

export interface ReferenceNaming {
  readonly names: ReferenceNameLookup;
  readonly questions?: Readonly<Record<string, string>>;
  readonly cited?: ReadonlySet<string>;
  readonly projects?: ReadonlySet<string>;
  readonly readsNone?: boolean;
}

export const NO_REFERENCE_NAMING: ReferenceNaming = { names: new Map() };

interface ProjectedText {
  readonly words: string;
  readonly addresses: readonly string[];
  readonly named: readonly string[];
  readonly questions: boolean;
  readonly timestamps: readonly TimestampMatch[];
}

interface LineReferences {
  readonly addresses: string[];
  readonly named: string[];
}

function drawnByName(route: DispatchReferenceRoute): boolean {
  return referenceHref(route) !== undefined || namedWithoutPage(route);
}

function candidateTarget(
  found: TextReference,
  projects: ReadonlySet<string> | undefined
): { reference: string; route: DispatchReferenceRoute } | undefined {
  const route =
    found.route ??
    (found.form === "key" && keyMayNameIssue(found.text, projects)
      ? { key: found.text, kind: "issue" as const }
      : undefined);
  if (route === undefined || !drawnByName(route)) {
    return undefined;
  }
  return { reference: found.reference ?? buildDispatchReference(route), route };
}

export function citedReferences(
  markdown: string,
  questions: Readonly<Record<string, string>> | undefined,
  extent: TextExtent = {}
): ReadonlySet<string> {
  const cited = new Set<string>();
  const reading = readTextReferences(markdown, { questions }, extent);
  for (const found of reading.references) {
    const target = candidateTarget(found, undefined);
    if (target !== undefined) {
      cited.add(target.reference);
    }
  }
  return cited;
}

function nameReferences(
  text: string,
  naming: ReferenceNaming,
  references: LineReferences,
  markProse?: (start: number, end: number) => void
): { words: string; questions: boolean } {
  const reading = readTextReferences(text, { questions: naming.questions });
  let words = "";
  let cursor = 0;
  const appendProse = (end: number): void => {
    markProse?.(words.length, words.length + end - cursor);
    words += text.slice(cursor, end);
  };
  for (const found of reading.references) {
    const target = candidateTarget(found, naming.projects);
    if (target === undefined || naming.cited?.has(target.reference) === false) {
      continue;
    }
    references.addresses.push(target.reference);
    const name =
      naming.readsNone === true
        ? undefined
        : standingName(target.route, naming.names.get(target.reference), found.form);
    if (name !== undefined) references.named.push(target.reference);
    const drawn =
      naming.readsNone === true && found.form === "address" && found.text.startsWith("dispatch://")
        ? shortForm(target.route)
        : (name ?? found.text);
    appendProse(found.start);
    words += drawn;
    cursor = found.end;
  }
  appendProse(text.length);
  return { questions: reading.needs.questions, words };
}

function linkDrawn(
  href: string,
  words: string,
  formatting: WordsFormatting,
  naming: ReferenceNaming,
  references: LineReferences
): string | undefined {
  const route = wordsAreAddress(words, href)
    ? referenceRouteFromHref(href)
    : nodeRouteFromHref(href);
  if (route === undefined || !drawnByName(route)) {
    return undefined;
  }
  const reads = referenceReading({
    address: href,
    party: isPartyRoute(route),
    words,
    wordsFormatting: formatting,
  });
  if (reads === "words") {
    return undefined;
  }
  const reference = buildDispatchReference(route);
  references.addresses.push(reference);
  if (naming.readsNone === true && reads !== "mention") {
    return href.startsWith("dispatch://") ? shortForm(route) : undefined;
  }
  const answer = naming.names.get(reference);
  const name = reads === "mention" ? answer?.mention : standingName(route, answer, "address");
  if (name !== undefined) references.named.push(reference);
  return name;
}

export function linkMarkOf(node: ProseMirrorNode): Mark | undefined {
  return node.isText ? node.marks.find((mark) => mark.type.name === "link") : undefined;
}

function breaksLink(parent: ProseMirrorNode, index: number, link: Mark): boolean {
  const next = parent.maybeChild(index + 1);
  return (
    parent.child(index).type.name === "hardbreak" &&
    next !== null &&
    next.isText &&
    link.isInSet(next.marks)
  );
}

export function linkWordsAt(
  parent: ProseMirrorNode,
  index: number,
  link: Mark
): { words: string; formatting: WordsFormatting } {
  let words = "";
  const pieces: WordsPiece[] = [];
  for (let at = index; at < parent.childCount; at += 1) {
    const child = parent.child(at);
    if (child.isText && link.isInSet(child.marks)) {
      words += child.text ?? "";
      pieces.push(wordsPieceUnder(child.marks));
    } else if (breaksLink(parent, at, link)) {
      words += " ";
      pieces.push(HARD_BREAK_PIECE);
    } else {
      break;
    }
  }
  return { formatting: wordsFormatting(pieces), words };
}

export function listItemNumber(order: unknown, index: number, within = ""): string {
  return `${within}${(typeof order === "number" ? order : 1) + index}. `;
}

function plainLines(
  doc: ProseMirrorNode,
  naming: ReferenceNaming,
  taskComments: TaskCommentScope,
  localizeAgentTimestamps: boolean
): ProjectedText[] {
  if (typeof __DISPATCH_TEST_HOOKS__ !== "undefined" && __DISPATCH_TEST_HOOKS__) {
    window.__taskDrawingProbe?.("plainLines", doc, taskComments);
  }
  const drawn = drawnTree(doc, taskComments);
  const lines: ProjectedText[] = [];
  let words = "";
  let references: LineReferences = { addresses: [], named: [] };
  let questions = false;
  let timeSpans: { start: number; end: number; canonicalDate?: true }[] | undefined;
  let containsRawHTML = false;
  let rowEnd = -1;
  let reading: { link: Mark; drawn: boolean } | undefined;
  let numbers: { readonly end: number; readonly text: string } | undefined;
  const markProse = (start: number, end: number): void => {
    if (start === end) return;
    timeSpans ??= [];
    const previous = timeSpans.at(-1);
    if (previous !== undefined && !previous.canonicalDate && previous.end === start) {
      previous.end = end;
    } else {
      timeSpans.push({ start, end });
    }
  };
  const breakLine = (position: number): void => {
    if (position < rowEnd) {
      words += " ";
      return;
    }
    lines.push({
      ...references,
      questions,
      words,
      timestamps:
        timeSpans?.flatMap<TimestampMatch>(({ start, end, canonicalDate }) => {
          const literal = words.slice(start, end);
          if (canonicalDate) return [{ start, end, literal, datetime: literal, canonicalDate }];
          if (containsRawHTML) return [];
          const prose: TimestampMatch[] = [];
          for (const match of readAgentTimestamps(literal)) {
            const from = start + match.start;
            const to = start + match.end;
            if (isTimestampProse(words, from, to)) {
              prose.push({ ...match, start: from, end: to });
            }
          }
          return prose;
        }) ?? NO_TIMESTAMPS,
    });
    words = "";
    references = { addresses: [], named: [] };
    questions = false;
    timeSpans = undefined;
    containsRawHTML = false;
  };
  const write = (position: number, text: string, name: boolean): void => {
    for (const [index, line] of text.split("\n").entries()) {
      if (index > 0) {
        breakLine(position);
      }
      if (numbers !== undefined && (position >= numbers.end || line.trim() !== "")) {
        words += position < numbers.end ? numbers.text : "";
        numbers = undefined;
      }
      if (!name) {
        words += line;
        continue;
      }
      const named = nameReferences(
        line,
        naming,
        references,
        localizeAgentTimestamps
          ? (start, end) => markProse(words.length + start, words.length + end)
          : undefined
      );
      words += named.words;
      questions ||= named.questions;
    }
  };
  drawn.descendants((node, position, parent, index) => {
    const link = linkMarkOf(node);
    if (reading !== undefined && link?.eq(reading.link) === true) {
      if (!reading.drawn) {
        write(position, node.text ?? "", false);
      }
      return true;
    }
    if (reading !== undefined && parent !== null && breaksLink(parent, index, reading.link)) {
      breakLine(position);
      return true;
    }
    reading = undefined;
    if (node.isText) {
      const text = node.text ?? "";
      const href = link?.attrs.href;
      if (link !== undefined && parent !== null) {
        const written = linkWordsAt(parent, index, link);
        const instant = isTimeAddress(href) ? instantOf(href) : undefined;
        if (instant !== undefined && isCanonicalDateMention(instant, written.words)) {
          reading = { drawn: true, link };
          write(position, instant, false);
          timeSpans ??= [];
          timeSpans.push({
            start: words.length - instant.length,
            end: words.length,
            canonicalDate: true,
          });
          return true;
        }
        const drawn =
          typeof href === "string"
            ? linkDrawn(href, written.words, written.formatting, naming, references)
            : undefined;
        reading = { drawn: drawn !== undefined, link };
        write(position, drawn ?? text, false);
        return true;
      }
      const code =
        parent?.type.spec.code === true || node.marks.some((mark) => mark.type.spec.code === true);
      write(position, text, !code);
    } else if (node.type.name === "html") {
      containsRawHTML = true;
      write(position, String(node.attrs.value ?? ""), false);
    } else if (node.isBlock || node.type.name === "hardbreak") {
      breakLine(position);
      if (node.type.name === "table_row" || node.type.name === "table_header_row") {
        rowEnd = position + node.nodeSize;
      }
      if (node.type.name === "list_item" && parent?.type.name === "ordered_list") {
        const within = numbers !== undefined && position < numbers.end ? numbers.text : "";
        numbers = {
          end: position + node.nodeSize,
          text: listItemNumber(parent.attrs.order, index, within),
        };
      }
    } else if (node.isLeaf) {
      words += " ";
    }
    return true;
  });
  breakLine(drawn.content.size);
  return lines;
}

const NO_TIMESTAMPS: readonly TimestampMatch[] = [];

function plainWords(
  doc: ProseMirrorNode,
  naming: ReferenceNaming,
  taskComments: TaskCommentScope,
  localizeAgentTimestamps: boolean
): ProjectedText {
  const lines = plainLines(doc, naming, taskComments, localizeAgentTimestamps);
  let timestamps: TimestampMatch[] | undefined;
  let offset = 0;
  for (const line of lines) {
    for (const timestamp of line.timestamps) {
      timestamps ??= [];
      timestamps.push({
        ...timestamp,
        start: offset + timestamp.start,
        end: offset + timestamp.end,
      });
    }
    offset += line.words.length + 1;
  }
  return {
    addresses: lines.flatMap((line) => line.addresses),
    named: lines.flatMap((line) => line.named),
    questions: lines.some((line) => line.questions),
    words: lines.map((line) => line.words).join(" "),
    timestamps: timestamps ?? NO_TIMESTAMPS,
  };
}

function firstLineOf(
  doc: ProseMirrorNode,
  naming: ReferenceNaming,
  taskComments: TaskCommentScope,
  localizeAgentTimestamps: boolean
): ProjectedText {
  return (
    plainLines(doc, naming, taskComments, localizeAgentTimestamps).find(
      (line) => line.words.trim() !== ""
    ) ?? {
      addresses: [],
      named: [],
      questions: false,
      words: "",
      timestamps: NO_TIMESTAMPS,
    }
  );
}

export interface MarkdownHeadline {
  readonly text: string;
  readonly cut: boolean;
  readonly addresses: readonly string[];
  readonly named: readonly string[];
  readonly questions: boolean;
  readonly timestamps?: readonly TimestampMatch[];
}

export function* headlineTimestamps(line: string, headline: MarkdownHeadline | undefined) {
  for (const timestamp of headline?.timestamps ?? []) {
    if (line.slice(timestamp.start, timestamp.end) !== timestamp.literal) break;
    yield timestamp;
  }
}

export function plainHeadlineText(headline: MarkdownHeadline | undefined): string | undefined {
  if (headline?.timestamps === undefined) return headline?.text;
  const line = headline.text;
  let text = "";
  let previous = 0;
  for (const timestamp of headlineTimestamps(line, headline)) {
    text += line.slice(previous, timestamp.start) + timeInReaderZone(timestamp.datetime);
    previous = timestamp.end;
  }
  return text + line.slice(previous);
}

export function useMarkdownHeadline(
  tree: DisplayTree | undefined,
  max: number,
  taskComments: TaskCommentScope,
  markdown?: string,
  naming: ReferenceNaming = NO_REFERENCE_NAMING,
  firstLine = false,
  localizeAgentTimestamps = false
): MarkdownHeadline | undefined {
  const [headline, setHeadline] = useState<MarkdownHeadline>();
  useLayoutEffect(() => {
    const fit = (document: ProseMirrorNode | undefined): void => {
      const next =
        document === undefined
          ? undefined
          : headlineOf(document, max, naming, firstLine, taskComments, localizeAgentTimestamps);
      setHeadline((current) => (sameHeadline(current, next) ? current : next));
    };
    if (tree !== undefined) {
      return drawWithEngine(tree, fit);
    }
    if (markdown === undefined) {
      setHeadline(undefined);
      return;
    }
    return renderWithEngine(
      markdown,
      undefined,
      firstLine ? "line" : "space",
      "text",
      ({ parsed, pending }) => {
        fit(pending ? undefined : parsed);
      }
    );
  }, [firstLine, localizeAgentTimestamps, markdown, max, naming, taskComments, tree]);
  return headline;
}

function sameReferences(one: readonly string[], other: readonly string[]): boolean {
  return one.length === other.length && one.every((reference, at) => other[at] === reference);
}

function sameTimestamps(
  one: readonly TimestampMatch[] | undefined,
  other: readonly TimestampMatch[] | undefined
): boolean {
  if (one === undefined || other === undefined) return one === other;
  return (
    one.length === other.length &&
    one.every((timestamp, at) => {
      const next = other[at];
      return (
        timestamp.canonicalDate === next.canonicalDate &&
        timestamp.start === next.start &&
        timestamp.end === next.end &&
        timestamp.literal === next.literal &&
        timestamp.datetime === next.datetime
      );
    })
  );
}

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
    sameReferences(one.named, other.named) &&
    sameTimestamps(one.timestamps, other.timestamps)
  );
}

function headlineOf(
  document: ProseMirrorNode,
  max: number,
  naming: ReferenceNaming,
  firstLine: boolean,
  taskComments: TaskCommentScope,
  localizeAgentTimestamps: boolean
): MarkdownHeadline {
  const projected = firstLine
    ? firstLineOf(document, naming, taskComments, localizeAgentTimestamps)
    : plainWords(document, naming, taskComments, localizeAgentTimestamps);
  const characters = Array.from(projected.words.replace(/\s+/gu, " ").trim());
  const cut = characters.length > max;
  let visible = characters.slice(0, max).join("");
  const timestamps: TimestampMatch[] = [];
  const spaces = projected.words.matchAll(/\s+/gu);
  let space = projected.timestamps.length === 0 ? undefined : spaces.next();
  let removed = 0;
  for (const timestamp of projected.timestamps) {
    while (space?.done === false && space.value.index < timestamp.start) {
      removed += space.value[0].length - (space.value.index === 0 ? 0 : 1);
      space = spaces.next();
    }
    const start = timestamp.start - removed;
    if (start >= visible.length) break;
    const end = start + timestamp.literal.length;
    if (end > visible.length) {
      visible = visible.slice(0, start).trimEnd();
      break;
    }
    timestamps.push({ ...timestamp, start, end });
  }
  const text = cut ? `${visible}…` : visible;
  return {
    addresses: projected.addresses,
    named: projected.named,
    questions: projected.questions,
    cut,
    text,
    ...(timestamps.length === 0 ? {} : { timestamps }),
  };
}
