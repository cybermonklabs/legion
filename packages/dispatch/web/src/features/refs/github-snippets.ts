import type { GitHubAccountStatus, GitHubSnippetLines } from "@legion/contracts";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import type { LinkPreviewDrawer } from "@legion/proof-editor";

import { api } from "../../api/client";
import { isInboxOpenIdentifier } from "../../lib/inbox-open-end";
import {
  borderDefault,
  linkText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { drawCodeHighlights } from "./code-highlighting";
import { codeLanguage } from "./code-languages";
import { drawnSources } from "./drawn-sources";
import { decorationWouldInterrupt } from "./idle-decoration";
import { decodedSegment } from "./page-routes";
import { rememberUpTo } from "./worker-queue";

export interface GitHubLineLink {
  readonly owner: string;
  readonly repo: string;
  readonly blob: string;
  readonly from: number;
  readonly to: number;
}

const LINE_ANCHOR = /^#L([1-9][0-9]{0,8})(?:-L([1-9][0-9]{0,8}))?$/;
const COMMIT = /^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$/;
const PLAIN_SOURCE_QUERY = `?${new URLSearchParams({ plain: "1" })}`;

function nameOf(segment: string): string | undefined {
  const decoded = decodedSegment(segment);
  return decoded === "." || decoded === ".." || decoded?.includes("/") === true
    ? undefined
    : decoded;
}

export function parseGitHubLineLink(href: string): GitHubLineLink | undefined {
  let url: URL;
  try {
    url = new URL(href);
  } catch {
    return undefined;
  }
  if (
    (url.protocol !== "https:" && url.protocol !== "http:") ||
    url.hostname !== "github.com" ||
    url.port !== "" ||
    url.username !== "" ||
    url.password !== "" ||
    (url.search !== "" && url.search !== PLAIN_SOURCE_QUERY)
  ) {
    return undefined;
  }
  const lines = LINE_ANCHOR.exec(url.hash);
  const [, owner, repo, blob, ...rest] = url.pathname.split("/");
  if (
    lines === null ||
    blob !== "blob" ||
    owner === undefined ||
    repo === undefined ||
    parseGitHubRepository(`${owner}/${repo}`) === undefined ||
    rest.length < 2
  ) {
    return undefined;
  }
  const names = rest.map(nameOf);
  if (names.some((name) => name === undefined)) return undefined;
  const from = Number(lines[1]);
  const to = lines[2] === undefined ? from : Number(lines[2]);
  if (to < from) return undefined;
  return { owner, repo, blob: names.join("/"), from, to };
}

export interface StandaloneGitHubLineLink {
  readonly anchor: HTMLAnchorElement;
  readonly href: string;
  readonly link: GitHubLineLink;
  readonly holder: HTMLElement;
  readonly outer: HTMLElement;
  readonly box: HTMLInputElement | undefined;
}

const PARAGRAPH_HOLDERS = "p, li[data-spread='false']";

const EMPHASIS = new Set(["STRONG", "EM", "DEL"]);

function blank(node: Node): boolean {
  return node.nodeType === node.TEXT_NODE && (node.textContent ?? "").trim() === "";
}

function loneAnchor(
  nodes: Iterable<Node>
): { readonly anchor: HTMLAnchorElement; readonly outer: HTMLElement } | undefined {
  let found: { readonly anchor: HTMLAnchorElement; readonly outer: HTMLElement } | undefined;
  for (const node of nodes) {
    if (blank(node)) continue;
    if (found !== undefined) return undefined;
    if (node.nodeName === "A") {
      found = { anchor: node as HTMLAnchorElement, outer: node as HTMLElement };
    } else if (EMPHASIS.has(node.nodeName)) {
      const inner = loneAnchor(node.childNodes);
      if (inner === undefined) return undefined;
      found = { anchor: inner.anchor, outer: node as HTMLElement };
    } else {
      return undefined;
    }
  }
  return found;
}

export function standaloneGitHubLineLink(holder: Element): StandaloneGitHubLineLink | undefined {
  if (!holder.matches(PARAGRAPH_HOLDERS)) return undefined;
  const nodes = Array.from(holder.childNodes);
  const first = nodes.find((node) => !blank(node));
  const box =
    first?.nodeName === "INPUT" && (first as Element).hasAttribute("data-markdown-task-checkbox")
      ? (first as HTMLInputElement)
      : undefined;
  const lone = loneAnchor(box === undefined ? nodes : nodes.filter((node) => node !== box));
  const href = lone?.anchor.getAttribute("href");
  if (lone === undefined || href === null || href === undefined) return undefined;
  const link = parseGitHubLineLink(href);
  return link === undefined
    ? undefined
    : { anchor: lone.anchor, box, holder: holder as HTMLElement, href, link, outer: lone.outer };
}

export interface GitHubSnippetHeader {
  readonly repository: string;
  readonly path: string;
  readonly lines: string;
  readonly commit: string;
  readonly commitId: string;
}

export interface DrawnGitHubSnippet {
  readonly commit: string;
  readonly path: string;
  readonly lines: readonly string[];
}

export function drawableGitHubSnippet(
  snippet: GitHubSnippetLines | null
): DrawnGitHubSnippet | null {
  if (snippet === null || snippet.lines === null) return null;
  return { commit: snippet.commit, lines: snippet.lines, path: snippet.path };
}

export function gitHubSnippetHeader(
  link: GitHubLineLink,
  snippet: DrawnGitHubSnippet
): GitHubSnippetHeader {
  return {
    repository: `${link.owner}/${link.repo}`,
    path: snippet.path,
    lines: link.from === link.to ? `Line ${link.from}` : `Lines ${link.from} to ${link.to}`,
    commit: snippet.commit.slice(0, 7),
    commitId: snippet.commit,
  };
}

const EXTENSION_LANGUAGES: Readonly<Record<string, string>> = {
  cc: "cpp",
  cjs: "javascript",
  cxx: "cpp",
  h: "c",
  hh: "cpp",
  hpp: "cpp",
  jsx: "javascript",
  mjs: "javascript",
  mts: "typescript",
  tsx: "typescript",
};

export function fileLanguage(path: string): string {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  if (dot <= 0) return "";
  const extension = name.slice(dot + 1).toLowerCase();
  const language = EXTENSION_LANGUAGES[extension] ?? extension;
  return codeLanguage(language) === undefined ? "" : language;
}

export function gitHubSnippetFigure(
  link: GitHubLineLink,
  href: string,
  snippet: DrawnGitHubSnippet,
  document: Document
): HTMLElement {
  const header = gitHubSnippetHeader(link, snippet);
  const figure = document.createElement("figure");
  figure.dataset.githubSnippet = "";
  figure.className = `my-3 overflow-hidden rounded-lg border ${borderDefault}`;
  const caption = document.createElement("figcaption");
  // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
  caption.className = `px-3 py-1.5 text-xs ${surfaceMutedBg}`;
  const anchor = document.createElement("a");
  anchor.href = href;
  anchor.target = "_blank";
  anchor.rel = "noreferrer";
  anchor.className = `flex min-w-0 flex-wrap items-baseline gap-x-2 ${linkText}`;
  const part = (text: string, name: string, title = text): HTMLElement => {
    const span = document.createElement("span");
    span.className =
      name === "file"
        ? "min-w-0 truncate font-medium"
        : `min-w-0 truncate ${textMutedOnSurfaceMuted}`;
    span.dataset.snippetPart = name;
    span.title = title;
    span.textContent = text;
    return span;
  };
  anchor.append(
    part(`${header.repository}/${header.path}`, "file"),
    part(header.lines, "lines"),
    part(header.commit, "commit", header.commitId)
  );
  caption.append(anchor);
  const pre = document.createElement("pre");
  const language = fileLanguage(snippet.path);
  if (language !== "") pre.dataset.language = language;
  pre.className = "m-0 rounded-none";
  const code = document.createElement("code");
  if (language !== "") code.dataset.language = language;
  code.textContent = snippet.lines.join("\n");
  pre.append(code);
  figure.append(caption, pre);
  return figure;
}

type GitHubSnippet = DrawnGitHubSnippet | null;

const ANSWERS_LIMIT = 64;
const BRANCH_ANSWER_MS = 60_000;

type SnippetDraw = {
  readonly link: GitHubLineLink;
  readonly draw: (snippet: GitHubSnippet) => void;
  repositoryId: string | null;
  started: boolean;
};

let reader = "";
let ready = true;
const answers = new Map<
  string,
  {
    readonly snippet: GitHubSnippet;
    readonly deadline: number;
    readonly repositoryId: string | null;
  }
>();
type SnippetRead = { readonly waiting: Set<SnippetDraw>; readonly serial: number };
const reading = new Map<string, SnippetRead>();
const inFlight = new Set<SnippetRead>();
const drawings = new Set<SnippetDraw>();
let serial = 0;
let allInvalidatedAt = 0;
let targetedInvalidatedAt = 0;
const repositoryInvalidatedAt = new Map<string, number>();

export function invalidateGitHubSnippets(repositoryIds?: readonly string[]): void {
  serial += 1;
  const ids =
    repositoryIds === undefined || repositoryIds.length === 0 ? null : new Set(repositoryIds);
  if (ids === null) {
    allInvalidatedAt = serial;
    repositoryInvalidatedAt.clear();
  } else if (inFlight.size !== 0) {
    targetedInvalidatedAt = serial;
    for (const id of ids) repositoryInvalidatedAt.set(id, serial);
  }
  for (const [key, answer] of answers) {
    if (ids === null || answer.repositoryId === null || ids.has(answer.repositoryId))
      answers.delete(key);
  }
  if (ids === null) reading.clear();
  for (const drawing of drawings) {
    if (ids === null || (drawing.repositoryId !== null && ids.has(drawing.repositoryId)))
      drawing.draw(null);
  }
}

export function setGitHubSnippetReader(
  login: string,
  principalKey = "",
  account: GitHubAccountStatus | null | "pending" = null
): void {
  const next = JSON.stringify([
    login,
    principalKey,
    account === "pending" ? "pending" : account?.github_user_id,
    account === "pending" ? "pending" : account?.connection_generation,
  ]);
  const wasReady = ready;
  if (next !== reader) {
    reader = next;
    invalidateGitHubSnippets();
  }
  ready = account !== "pending";
  if (ready && !wasReady) {
    for (const drawing of drawings) if (!drawing.started) startSnippet(drawing);
  }
}

function startSnippet(drawing: SnippetDraw): void {
  drawing.started = true;
  const { link, draw } = drawing;
  const key = JSON.stringify([reader, link.owner, link.repo, link.blob, link.from, link.to]);
  const kept = answers.get(key);
  if (kept !== undefined && Date.now() < kept.deadline) {
    drawing.repositoryId = kept.repositoryId;
    draw(kept.snippet);
    return;
  }
  let pending = reading.get(key);
  if (pending === undefined || pending.serial < targetedInvalidatedAt) {
    pending = { waiting: new Set(), serial };
    reading.set(key, pending);
    inFlight.add(pending);
    const started = pending;
    const requestStart = Date.now();
    api
      .getGitHubSnippet(link.owner, link.repo, {
        blob: link.blob,
        from: link.from,
        ...(link.to === link.from ? {} : { to: link.to }),
      })
      .then(
        (answer) => {
          const current = reading.get(key) === started;
          if (current) reading.delete(key);
          inFlight.delete(started);
          const snippet = drawableGitHubSnippet(answer.snippet);
          const metadata = answer.metadata;
          const repositoryId = metadata?.repositoryId ?? null;
          const invalidated =
            started.serial < allInvalidatedAt ||
            (repositoryId !== null &&
              started.serial < (repositoryInvalidatedAt.get(repositoryId) ?? 0));
          if (inFlight.size === 0) repositoryInvalidatedAt.clear();
          const valid =
            metadata !== null &&
            metadata !== undefined &&
            Date.now() < metadata.deadline &&
            !invalidated;
          const atACommit = COMMIT.test(link.blob.slice(0, link.blob.indexOf("/")));
          const deadline =
            snippet === null
              ? requestStart + BRANCH_ANSWER_MS
              : valid
                ? Math.min(
                    metadata.deadline,
                    atACommit ? Infinity : requestStart + BRANCH_ANSWER_MS
                  )
                : 0;
          const drawn = snippet !== null && !valid ? null : snippet;
          if (current && !invalidated && deadline > Date.now())
            rememberUpTo(answers, ANSWERS_LIMIT, key, { snippet: drawn, deadline, repositoryId });
          for (const waiter of started.waiting) {
            waiter.repositoryId = repositoryId;
            waiter.draw(invalidated ? null : drawn);
          }
        },
        () => {
          if (reading.get(key) === started) reading.delete(key);
          inFlight.delete(started);
          if (inFlight.size === 0) repositoryInvalidatedAt.clear();
          for (const waiter of started.waiting) waiter.draw(null);
        }
      );
  }
  pending.waiting.add(drawing);
}

export function requestGitHubSnippet(
  link: GitHubLineLink,
  draw: (snippet: GitHubSnippet) => void
): () => void {
  const drawing: SnippetDraw = { link, draw, repositoryId: null, started: false };
  drawings.add(drawing);
  if (ready) startSnippet(drawing);
  return () => {
    drawings.delete(drawing);
    for (const pending of inFlight) pending.waiting.delete(drawing);
  };
}

const drawnAnswers = new WeakMap<Node, DrawnGitHubSnippet>();

function sameSnippet(a: DrawnGitHubSnippet, b: DrawnGitHubSnippet): boolean {
  return (
    a.commit === b.commit &&
    a.path === b.path &&
    a.lines.length === b.lines.length &&
    a.lines.every((line, index) => line === b.lines[index])
  );
}

function openIdentifierOf(holder: Element | null): string | undefined {
  const timing = holder?.getAttribute("elementtiming");
  return timing !== null && timing !== undefined && isInboxOpenIdentifier(timing)
    ? timing
    : undefined;
}

export function drawGitHubSnippets(
  root: HTMLElement,
  request: typeof requestGitHubSnippet = requestGitHubSnippet
): () => void {
  const cancels: (() => void)[] = [];
  const follow = (
    link: GitHubLineLink,
    href: string,
    replaced: HTMLElement,
    box: HTMLInputElement | undefined,
    drawn?: HTMLElement
  ): void => {
    let figure = drawn;
    let stopHighlighting = drawn === undefined ? undefined : drawCodeHighlights(drawn);
    const discardAdjacentPreview = () => {
      if (figure !== undefined && !drawnSources.has(figure)) {
        stopHighlighting?.();
        figure.remove();
        figure = undefined;
      }
    };
    cancels.push(
      request(link, (snippet) => {
        discardAdjacentPreview();
        if (snippet === null) {
          stopHighlighting?.();
          if (figure !== undefined && root.contains(figure)) figure.replaceWith(replaced);
          figure = undefined;
          return;
        }
        const standing = figure !== undefined && root.contains(figure) ? figure : replaced;
        if (!root.contains(standing)) return;
        const drawnFrom = drawnAnswers.get(standing);
        if (drawnFrom !== undefined && sameSnippet(drawnFrom, snippet)) return;
        stopHighlighting?.();
        const preview = gitHubSnippetFigure(link, href, snippet, root.ownerDocument);
        figure = preview;
        const caption = preview.querySelector("figcaption");
        const paragraph = replaced.nodeName === "P";
        if (paragraph && box !== undefined) caption?.prepend(box.cloneNode(true));
        const timing = openIdentifierOf(paragraph ? replaced : standing.parentElement);
        if (timing !== undefined) {
          for (const part of preview.querySelectorAll("pre, [data-snippet-part]")) {
            part.setAttribute("elementtiming", timing);
          }
        }
        if (standing === replaced && decorationWouldInterrupt(replaced)) {
          caption?.remove();
          replaced.after(preview);
        } else {
          drawnSources.set(preview, replaced);
          drawnAnswers.set(preview, snippet);
          standing.replaceWith(preview);
        }
        stopHighlighting = drawCodeHighlights(preview);
      })
    );
    cancels.push(() => {
      discardAdjacentPreview();
      stopHighlighting?.();
    });
  };
  for (const figure of root.querySelectorAll<HTMLElement>("figure[data-github-snippet]")) {
    const source = drawnSources.get(figure);
    if (source === undefined) continue;
    const paragraph = source.nodeName === "P";
    if (
      !(source instanceof HTMLElement) ||
      openIdentifierOf(paragraph ? source : figure.parentElement) === undefined
    ) {
      figure.replaceWith(source);
      continue;
    }
    const standalone = paragraph ? standaloneGitHubLineLink(source) : undefined;
    const href =
      standalone?.href ??
      (source.nodeName === "A" ? source : source.querySelector("a"))?.getAttribute("href");
    const link = standalone?.link ?? (href == null ? undefined : parseGitHubLineLink(href));
    if (href == null || link === undefined) figure.replaceWith(source);
    else follow(link, href, source, standalone?.box, figure);
  }
  for (const holder of root.querySelectorAll(PARAGRAPH_HOLDERS)) {
    const standalone = standaloneGitHubLineLink(holder);
    if (standalone === undefined) continue;
    const { box, href, link } = standalone;
    follow(link, href, holder.nodeName === "P" ? standalone.holder : standalone.outer, box);
  }
  return () => {
    for (const cancel of cancels) cancel();
  };
}

export const gitHubSnippetPreviews: LinkPreviewDrawer = {
  previews: (href) => parseGitHubLineLink(href) !== undefined,
  draw(href, container) {
    const link = parseGitHubLineLink(href);
    if (link === undefined) return () => {};
    const cancels: (() => void)[] = [];
    let stopHighlighting: (() => void) | undefined;
    cancels.push(
      requestGitHubSnippet(link, (snippet) => {
        if (snippet === null) {
          stopHighlighting?.();
          container.replaceChildren();
          return;
        }
        const figure = gitHubSnippetFigure(link, href, snippet, container.ownerDocument);
        container.replaceChildren(figure);
        stopHighlighting = drawCodeHighlights(figure);
      })
    );
    return () => {
      stopHighlighting?.();
      for (const cancel of cancels) cancel();
    };
  },
};
