import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  type MermaidDrawing,
  mermaidSvgElement,
  showMermaidSvg,
} from "@legion/proof-editor/mermaid";

import { isInboxOpenIdentifier } from "../../lib/inbox-open-end";
import { dangerText } from "../../theme/shell-classes";
import { drawnSources } from "./drawn-sources";
import { decorationWouldInterrupt } from "./idle-decoration";
import type { DrawnSource, MermaidRequest } from "./mermaid-render.worker";
import { rememberUpTo, type WorkerJob, WorkerQueue } from "./worker-queue";

type LateDraw = (drawn: MermaidDrawing, key: string) => void;
type Reparse = (source: string) => ProseMirrorNode | undefined;

const RENDER_TIME_LIMIT_MS = 5000;
const CACHE_LIMIT = 32;
const OPEN_FENCE_PROBE = "\u2063dispatch-open-fence-probe\u2063";
const CONTAINER_LEAD = /^(?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])(?=[ \t]|$)))*[ \t]*/;
const PREVIEW_STYLE = "svg{max-width:100%;height:auto;display:block}";

type CachedDrawing = Exclude<MermaidDrawing, { unavailable: true }>;

const drawings = new Map<string, CachedDrawing>();
const opened = new Map<string, true>();
const settledWaiters: (() => void)[] = [];
let timeLimitMs = RENDER_TIME_LIMIT_MS;

function noop(): void {}

function recover(): void {
  mermaidQueue.recover();
}

function isMermaidLanguage(language: unknown): boolean {
  return typeof language === "string" && language.trim().toLowerCase() === "mermaid";
}

function lastLeafBlock(parsed: ProseMirrorNode): ProseMirrorNode | null {
  let node = parsed.lastChild;
  while (node !== null && !node.isTextblock && node.lastChild !== null) {
    node = node.lastChild;
  }
  return node;
}

export function endsInOpenMermaidFence(
  parsed: ProseMirrorNode,
  markdown: string,
  reparse: Reparse
): boolean {
  const last = lastLeafBlock(parsed);
  if (last?.type.name !== "code_block" || !isMermaidLanguage(last.attrs.language)) return false;
  const source = markdown.trimEnd();
  const lastLine = source.slice(Math.max(source.lastIndexOf("\n"), source.lastIndexOf("\r")) + 1);
  const lead = (CONTAINER_LEAD.exec(lastLine)?.[0] ?? "").replace(/[^\s>]/g, " ");
  const newline = markdown.endsWith("\n") ? "" : "\n";
  const probed = reparse(`${markdown}${newline}${lead}${OPEN_FENCE_PROBE}`);
  const end = probed === undefined ? null : lastLeafBlock(probed);
  return (
    end?.type.name === "code_block" &&
    isMermaidLanguage(end.attrs.language) &&
    end.textContent.endsWith(OPEN_FENCE_PROBE)
  );
}

function refusal(reason: string | null): CachedDrawing {
  return {
    error:
      reason === null
        ? "Unable to render Mermaid diagram."
        : `Unable to render Mermaid diagram: ${reason}`,
  };
}

function noteSettled(): void {
  if (mermaidQueue.waiting || settledWaiters.length === 0) return;
  queueMicrotask(() => {
    if (mermaidQueue.waiting) return;
    for (const resolve of settledWaiters.splice(0)) resolve();
  });
}

const mermaidQueue = new WorkerQueue<WorkerJob, DrawnSource, MermaidDrawing>({
  stopAnAbandonedJob: true,
  answerOf(job, reply) {
    let drawn: CachedDrawing;
    if ("markup" in reply) {
      try {
        drawn = { svg: mermaidSvgElement(reply.markup, document) };
      } catch (error) {
        drawn = refusal(error instanceof Error ? error.message : null);
      }
    } else {
      drawn = refusal(reply.error);
    }
    rememberUpTo(drawings, CACHE_LIMIT, job.key, drawn);
    return drawn;
  },
  createWorker() {
    return new Worker(new URL("./mermaid-render.worker.ts", import.meta.url), { type: "module" });
  },
  limitMs() {
    return timeLimitMs;
  },
  noWorkerFrom(error) {
    window.addEventListener("online", recover, { once: true });
    console.error("Showing Mermaid source as code, the diagram renderer is unavailable", error);
  },
  post(worker, id, job) {
    worker.postMessage({ id, source: job.key } satisfies MermaidRequest);
  },
  settled: noteSettled,
  withoutAWorker() {
    return { unavailable: true };
  },
  withoutTheWorker(job) {
    const refused = refusal(`it did not finish within ${timeLimitMs / 1000} seconds`);
    rememberUpTo(drawings, CACHE_LIMIT, job.key, refused);
    return refused;
  },
});

export const MERMAID_PENDING_ATTRIBUTE = "data-mermaid-pending";

const drawnBlocks = new WeakSet<HTMLPreElement>();
const waitingBlocks = new WeakMap<HTMLPreElement, string>();

function drawBlock(
  pre: HTMLPreElement,
  drawn: MermaidDrawing,
  key: string
): HTMLElement | undefined {
  if ("unavailable" in drawn) return;
  const document = pre.ownerDocument;
  const marked = null as string | null;
  pre.removeAttribute("elementtiming");
  const timing = marked !== null && isInboxOpenIdentifier(marked) ? marked : null;
  const figure = document.createElement("figure");
  figure.className = "dispatch-mermaid";
  const details = document.createElement("details");
  details.className = "dispatch-mermaid-source";
  const summary = document.createElement("summary");
  summary.textContent = "Mermaid source";
  if (timing !== null) summary.setAttribute("elementtiming", timing);
  if ("svg" in drawn) {
    const preview = document.createElement("div");
    preview.className = "dispatch-mermaid-preview";
    showMermaidSvg(preview, drawn.svg, PREVIEW_STYLE);
    figure.append(preview);
    details.open = opened.has(key);
    const remember = (open: boolean): void => {
      if (!open) opened.delete(key);
      else if (!opened.has(key)) rememberUpTo(opened, CACHE_LIMIT, key, true);
    };
    summary.addEventListener("click", () => remember(!details.open));
    details.addEventListener("toggle", () => remember(details.open));
  } else {
    const status = document.createElement("p");
    status.setAttribute("role", "status");
    status.className = dangerText;
    status.textContent = drawn.error;
    if (timing !== null) status.setAttribute("elementtiming", timing);
    figure.append(status);
    details.open = true;
  }
  if (decorationWouldInterrupt(pre)) {
    pre.after(figure);
    return figure;
  }
  const scrollLeft = pre.scrollLeft;
  drawnSources.set(figure, pre);
  drawnBlocks.add(pre);
  pre.replaceWith(figure);
  details.append(summary, pre);
  figure.append(details);
  if (scrollLeft !== 0) {
    if (details.open) pre.scrollLeft = scrollLeft;
    else {
      details.addEventListener(
        "toggle",
        () => {
          if (details.open) pre.scrollLeft = scrollLeft;
        },
        { once: true }
      );
    }
  }
}

function sourceKey(source: string): string {
  return source.replace(/\r\n?/g, "\n");
}

export function requestMermaidDrawing(source: string, draw: LateDraw): () => void {
  const normalised = sourceKey(source);
  const drawn = drawings.get(normalised);
  if (drawn !== undefined) {
    draw(drawn, normalised);
    return noop;
  }
  return mermaidQueue.wait(
    normalised,
    () => ({ key: normalised }),
    (drawn) => draw(drawn, normalised)
  );
}

function mermaidCodeBlocks(element: HTMLElement): HTMLPreElement[] {
  return Array.from(element.querySelectorAll<HTMLPreElement>("pre[data-language]")).filter((pre) =>
    isMermaidLanguage(pre.getAttribute("data-language"))
  );
}

export function lastMermaidCodeBlock(element: HTMLElement): HTMLPreElement | undefined {
  return mermaidCodeBlocks(element).at(-1);
}

export function drawMermaidDiagrams(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  markdown: string,
  reparse: Reparse,
  openFence?: boolean
): () => void {
  const blocks = mermaidCodeBlocks(element);
  if (blocks.length > 0 && (openFence ?? endsInOpenMermaidFence(parsed, markdown, reparse))) {
    blocks.pop();
  }
  const cancels: (() => void)[] = [];
  for (const pre of blocks) {
    if (drawnBlocks.has(pre)) continue;
    let answered = false;
    let adjacent: HTMLElement | undefined;
    const source = pre.textContent ?? "";
    const cancel = requestMermaidDrawing(source, (drawn, key) => {
      answered = true;
      waitingBlocks.delete(pre);
      pre.removeAttribute(MERMAID_PENDING_ATTRIBUTE);
      adjacent = drawBlock(pre, drawn, key);
    });
    if (!answered) {
      waitingBlocks.set(pre, source);
      if (isInboxOpenIdentifier(pre.getAttribute("elementtiming") ?? "")) {
        pre.setAttribute(MERMAID_PENDING_ATTRIBUTE, "");
      }
    }
    cancels.push(() => {
      cancel();
      waitingBlocks.delete(pre);
      pre.removeAttribute(MERMAID_PENDING_ATTRIBUTE);
      adjacent?.remove();
    });
  }
  return () => {
    for (const cancel of cancels) cancel();
  };
}

export function holdMermaidDrawings(element: HTMLElement): () => void {
  const releases: (() => void)[] = [];
  for (const pre of mermaidCodeBlocks(element)) {
    const source = waitingBlocks.get(pre);
    if (source !== undefined) releases.push(requestMermaidDrawing(source, noop));
  }
  return () => {
    for (const release of releases) release();
  };
}

export function mermaidDrawsSettled(): Promise<void> {
  if (!mermaidQueue.waiting) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  settledWaiters.push(resolve);
  return promise;
}

export function mermaidDrawsWaiting(): boolean {
  return mermaidQueue.waiting;
}

export function resetMermaidDiagrams(limitMs = RENDER_TIME_LIMIT_MS): void {
  mermaidQueue.clear();
  mermaidQueue.recover();
  window.removeEventListener("online", recover);
  drawings.clear();
  opened.clear();
  timeLimitMs = limitMs;
}
