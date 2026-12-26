import type { CodeToken } from "@legion/proof-editor";
import type { HighlightAnswer, HighlightRequest, HighlightToken } from "./code-highlighting.worker";
import { type CodeLanguage, codeLanguage } from "./code-languages";
import { drawnSources } from "./drawn-sources";
import { rememberUpTo, type WorkerJob, WorkerQueue } from "./worker-queue";

const CACHE_LIMIT = 32;
const HIGHLIGHT_JOB_LIMIT_MS = 6000;
const tokensBySource = new Map<string, readonly HighlightToken[]>();
const loadedLanguages = new Set<CodeLanguage>();
let priorLanguages: CodeLanguage[] | undefined;
const noHighlight = () => undefined;

function reportHighlightError(error: unknown): void {
  console.error("Showing plain code", error);
}

interface HighlightJob extends WorkerJob {
  language: CodeLanguage;
  text: string;
}

const highlighting = new WorkerQueue<
  HighlightJob,
  HighlightAnswer,
  readonly HighlightToken[] | undefined
>({
  stopAnAbandonedJob: false,
  answerOf(job, reply) {
    if ("error" in reply) {
      reportHighlightError(reply.error);
      return undefined;
    }
    rememberUpTo(tokensBySource, CACHE_LIMIT, job.key, reply.tokens);
    return reply.tokens;
  },
  createWorker() {
    priorLanguages = [...loadedLanguages];
    return new Worker(new URL("./code-highlighting.worker.ts", import.meta.url), {
      type: "module",
    });
  },
  limitMs: () => HIGHLIGHT_JOB_LIMIT_MS,
  noWorkerFrom: reportHighlightError,
  observeReply(job, reply) {
    if (!("error" in reply)) loadedLanguages.add(job.language);
  },
  post(worker, id, job) {
    worker.postMessage({
      id,
      language: job.language,
      text: job.text,
      priorLanguages,
    } satisfies HighlightRequest);
    priorLanguages = undefined;
  },
  withoutAWorker: noHighlight,
  withoutTheWorker: noHighlight,
});

type StructuredHighlighter = (
  text: string,
  info: string,
  draw: (tokens: readonly HighlightToken[] | undefined) => void
) => () => void;

export const requestCodeHighlighting: StructuredHighlighter = (text, info, draw) => {
  const language = codeLanguage(info);
  if (language === undefined) {
    draw(undefined);
    return noHighlight;
  }
  const key = `${language}\n${text}`;
  const cached = tokensBySource.get(key);
  if (cached !== undefined) {
    draw(cached);
    return noHighlight;
  }
  highlighting.recover();
  return highlighting.wait(key, () => ({ key, language, text }), draw);
};

function colorCode(code: HTMLElement, tokens: readonly CodeToken[]): void {
  const walker = code.ownerDocument.createTreeWalker(code, NodeFilter.SHOW_TEXT);
  let node = walker.nextNode() as Text | null;
  let offset = 0;
  let tokenIndex = 0;
  while (node !== null) {
    const next = walker.nextNode() as Text | null;
    const text = node.data;
    const end = offset + text.length;
    while (tokenIndex < tokens.length && tokens[tokenIndex].to <= offset) tokenIndex += 1;
    if (tokenIndex < tokens.length && tokens[tokenIndex].from < end) {
      const fragment = code.ownerDocument.createDocumentFragment();
      let at = 0;
      while (tokenIndex < tokens.length) {
        const token = tokens[tokenIndex];
        if (token.from >= end) break;
        const from = Math.max(at, token.from - offset);
        const to = Math.min(text.length, token.to - offset);
        if (from > at) fragment.append(text.slice(at, from));
        const span = code.ownerDocument.createElement("span");
        span.className = "proof-code-token";
        span.style.cssText = token.style;
        span.textContent = text.slice(from, to);
        fragment.append(span);
        at = to;
        if (token.to > end) break;
        tokenIndex += 1;
      }
      if (at < text.length) fragment.append(text.slice(at));
      node.replaceWith(fragment);
    }
    offset = end;
    node = next;
  }
}

function textOffset(block: HTMLElement, node: Node, offset: number): number {
  const range = block.ownerDocument.createRange();
  range.setStart(block, 0);
  range.setEnd(node, offset);
  return range.toString().length;
}

function textPoint(block: HTMLElement, offset: number): [Node, number] {
  const walker = block.ownerDocument.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  let left = offset;
  let node = walker.nextNode() as Text | null;
  while (node !== null) {
    if (left <= node.length) return [node, left];
    left -= node.length;
    node = walker.nextNode() as Text | null;
  }
  return [block, block.childNodes.length];
}

function keepSelection(source: HTMLElement): ((colored: HTMLElement) => void) | undefined {
  const selection = source.ownerDocument.getSelection();
  if (selection === null) return undefined;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
  if (anchorNode === null || focusNode === null) return undefined;
  const anchorText = source.contains(anchorNode)
    ? textOffset(source, anchorNode, anchorOffset)
    : undefined;
  const focusText = source.contains(focusNode)
    ? textOffset(source, focusNode, focusOffset)
    : undefined;
  if (anchorText === undefined && focusText === undefined) return undefined;
  return (colored) => {
    const anchor: [Node, number] =
      anchorText === undefined ? [anchorNode, anchorOffset] : textPoint(colored, anchorText);
    const focus: [Node, number] =
      focusText === undefined ? [focusNode, focusOffset] : textPoint(colored, focusText);
    selection.setBaseAndExtent(...anchor, ...focus);
  };
}

export function drawCodeHighlights(root: HTMLElement): () => void {
  const cancels: (() => void)[] = [];
  for (const code of root.querySelectorAll<HTMLElement>(
    "pre[data-language] > code, code[data-language]"
  )) {
    if (drawnSources.has(code)) continue;
    const block = code.parentElement?.tagName === "PRE" ? code.parentElement : code;
    const language = code.dataset.language ?? block.dataset.language ?? "";
    const text = code.textContent ?? "";
    cancels.push(
      requestCodeHighlighting(text, language, (tokens) => {
        if (
          tokens === undefined ||
          tokens.length === 0 ||
          code.textContent !== text ||
          !root.contains(code)
        )
          return;
        const colored = code.cloneNode(true) as HTMLElement;
        colorCode(colored, tokens);
        drawnSources.set(colored, code);
        const { scrollLeft } = code;
        const putSelectionOn = keepSelection(code);
        const heldFocus = code.contains(code.ownerDocument.activeElement);
        code.replaceWith(colored);
        if (heldFocus) colored.focus({ preventScroll: true });
        putSelectionOn?.(colored);
        if (scrollLeft !== 0) colored.scrollLeft = scrollLeft;
      })
    );
  }
  return () => {
    for (const cancel of cancels) cancel();
  };
}

export function resetCodeHighlighting(): void {
  highlighting.clear();
  highlighting.recover();
  tokensBySource.clear();
  loadedLanguages.clear();
}
