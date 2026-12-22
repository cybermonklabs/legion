/**
 * The lines of a file a GitHub line link names, drawn under the link where the link stands alone in
 * its paragraph, as GitHub draws such a link: a link to
 * `https://github.com/OWNER/REPO/blob/REF/PATH#La-Lb`, or to one line (`#La`), that is the whole
 * paragraph's content, alone or under emphasis (`**`, `*`, `~~`), in a rendered body as in the
 * document editor. A link inside a sentence stays a link.
 *
 * The lines come from Dispatch's snippet route (`GET /api/v1/repositories/{owner}/{repo}/snippet`),
 * which answers them only to a reader who sees a project whose repositories include the link's
 * repository, and answers no snippet for every other reader, for a file it cannot read, for a range
 * past the file's end and for a file over its bound. With no snippet, and on any failed read, the
 * link stays the plain link it was drawn as, and nothing on the page says why. The route is handed
 * the link's REF and PATH as the one run of names the link writes after `blob/` (`blob`), and tells
 * the two apart itself, since a branch's name may hold a `/`; its answer names the file's path.
 *
 * The plain link draws first, and the snippet replaces it when its answer arrives, so the first
 * draw is no slower: in a rendered body the paragraph is replaced by the snippet's figure, whose
 * header is the link (`drawGitHubSnippets`, a `drawnSources` drawing as a Mermaid diagram is), and
 * in a tight list item, whose paragraph the body draws unwrapped into the item, the link alone is,
 * so the item stays; in the document editor, a past version's included, the figure is drawn into a
 * widget under the paragraph, which stays the editable link (`gitHubSnippetPreviews`, the editor's
 * `LinkPreviewDrawer`). A paragraph at any depth draws one: in a quote, and in a list item, loose or
 * tight, a task item's and one followed by a nested list among them. The lines are drawn as a code
 * block of the file's language, which the code highlighter colours as it colours every block of
 * that language (`drawCodeHighlights`).
 *
 * Answers belong to the verified principal, GitHub identity and connection generation. The
 * server's remaining authority bounds every reuse. Reader/link changes, repository events and
 * incomplete replays discard answers and in-flight results and withdraw drawn source. They do
 * not immediately ask again: a later mount or paint starts a new read. Null answers still recover
 * after one minute.
 */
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

/** A GitHub line link as its address names it: the repository's owner and name as the address
 *  writes them, what it names after `blob/` (its ref and its file's path, each name unescaped),
 *  and its first and last lines, `to` equal to `from` for a link to one line. The server reads the
 *  repository's canonical name itself. */
export interface GitHubLineLink {
  readonly owner: string;
  readonly repo: string;
  readonly blob: string;
  readonly from: number;
  readonly to: number;
}

/** A line anchor: `#L10` or `#L10-L20`, each a line number counted from 1. */
const LINE_ANCHOR = /^#L([1-9][0-9]{0,8})(?:-L([1-9][0-9]{0,8}))?$/;
/** A whole commit id, 40 hex digits or a SHA-256 repository's 64, which names its commit for good. */
const COMMIT = /^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$/;
/** The one query a line link may carry, GitHub's own, which shows a file's source rather than its
 *  rendering, built as `URL` writes a query so that it compares with `url.search` as it stands. */
const PLAIN_SOURCE_QUERY = `?${new URLSearchParams({ plain: "1" })}`;

/** One name of a ref or a path, unescaped (`decodedSegment`), or undefined for one that names
 *  nothing a repository holds: one that does not decode, an empty one, one with a control
 *  character, `.`, `..`, or one that decodes to a `/` of its own. */
function nameOf(segment: string): string | undefined {
  const decoded = decodedSegment(segment);
  return decoded === "." || decoded === ".." || decoded?.includes("/") === true
    ? undefined
    : decoded;
}

/**
 * The GitHub line link `href` is, or undefined for any other address: an `https` or `http` address
 * whose host is github.com as the URL parser reads it (the host rule of
 * `@legion/contracts/github-addresses`), with no port and no credentials, a path of a repository
 * Dispatch reads (`parseGitHubRepository`, which only decides that here), `blob` and at least a ref
 * and a file name, no query but GitHub's own `?plain=1`, and a line anchor whose last line is not
 * before its first.
 */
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

/** A link alone in its paragraph: the `<a>`, its address and the GitHub line link it is, the
 *  element that draws the paragraph's words (`holder`), the child of `holder` the link is drawn in
 *  (`outer`: the `<a>`, or the outermost emphasis that holds it), and the task item's box drawn
 *  first in them (`box`), if any. */
export interface StandaloneGitHubLineLink {
  readonly anchor: HTMLAnchorElement;
  readonly href: string;
  readonly link: GitHubLineLink;
  readonly holder: HTMLElement;
  readonly outer: HTMLElement;
  readonly box: HTMLInputElement | undefined;
}

/** The selector of every element a painted body draws a paragraph's words in: a paragraph, and a
 *  tight list item, whose one paragraph `MarkdownBody`'s paint unwraps into the item. A tight item
 *  that holds a nested list or any other block keeps its paragraph, which is a `p` of its own. */
const PARAGRAPH_HOLDERS = "p, li[data-spread='false']";

/** The elements a painted body draws Markdown's emphasis as (`**`, `*`, `~~`). A link under them
 *  is still its paragraph's only words, as the document editor reads a link under those marks. */
const EMPHASIS = new Set(["STRONG", "EM", "DEL"]);

/** Whether `node` is white space alone, which leaves a link alone among its siblings. */
function blank(node: Node): boolean {
  return node.nodeType === node.TEXT_NODE && (node.textContent ?? "").trim() === "";
}

/** The one `<a>` among `nodes`, and the node of them it is drawn in: the `<a>` itself, with
 *  nothing beside it but white space, or an emphasis element (`EMPHASIS`) that holds the `<a>`
 *  alone in the same way; undefined where `nodes` hold anything else, more words or a second link
 *  among them. */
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

/**
 * The link of `holder`, an element that draws a paragraph's words (`PARAGRAPH_HOLDERS`), where the
 * link is all those words - one `<a>`, alone or under emphasis (`loneAnchor`), with nothing beside
 * it but white space and, first, the box a task item draws (`drawTaskCheckboxes`) - and its address
 * is a GitHub line link; undefined for every other element, a link inside a sentence among them,
 * and a list item that holds a block, whose paragraph is a `p` of its own.
 */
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

/** The words of a snippet's header: the repository, the file's path, the lines, and the commit
 *  shortened to its first seven digits as GitHub shortens one, beside the whole id. */
export interface GitHubSnippetHeader {
  readonly repository: string;
  readonly path: string;
  readonly lines: string;
  readonly commit: string;
  readonly commitId: string;
}

/** A snippet the page draws: the commit its lines were read at, the file's path, and its lines. */
export interface DrawnGitHubSnippet {
  readonly commit: string;
  readonly path: string;
  readonly lines: readonly string[];
}

/** What the route answered for a link, as the page draws it: its snippet, or null where the link
 *  draws alone, which is the route's null and also a snippet whose `lines` are null, an answer
 *  the route's shape allows and that names no line to draw. */
export function drawableGitHubSnippet(
  snippet: GitHubSnippetLines | null
): DrawnGitHubSnippet | null {
  if (snippet === null || snippet.lines === null) return null;
  return { commit: snippet.commit, lines: snippet.lines, path: snippet.path };
}

/** The header of `link`'s snippet as the route answered it, `snippet`, which names the file's path
 *  and the commit its lines were read at. */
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

/** The extensions whose language the highlighter names otherwise, by the language it reads them
 *  as; every other extension is read as itself (`codeLanguage`), and one it does not know draws
 *  the lines plain, as a code block of an unknown language draws. */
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

/** The language a code block of the file at `path` is written in, for the highlighter, or "" for
 *  a file whose language it does not highlight. */
export function fileLanguage(path: string): string {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  if (dot <= 0) return "";
  const extension = name.slice(dot + 1).toLowerCase();
  const language = EXTENSION_LANGUAGES[extension] ?? extension;
  return codeLanguage(language) === undefined ? "" : language;
}

/**
 * The figure that draws `snippet`, the lines of `link` (written as `href`), in a header and a
 * code block. Its groups, in order: the header, a link to `href` that holds the file (the
 * repository, then the path), the lines and the commit, each a group of its own that wraps whole to
 * the next line where the row is narrow and cuts its own words with an ellipsis, its whole text as
 * its title; then the lines, a code block of the file's language that scrolls inside its own box.
 */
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

/** The snippet the route answered for a link, or null where the link draws alone. */
type GitHubSnippet = DrawnGitHubSnippet | null;

/** How many links' answers the page keeps; the oldest goes first. */
const ANSWERS_LIMIT = 64;
/** Branches and null answers recover after one minute. Commit answers also need live authority. */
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
/** The read a drawing of each key joins. */
const reading = new Map<string, SnippetRead>();
/** Every read still out, those a newer read replaced in `reading` among them. */
const inFlight = new Set<SnippetRead>();
const drawings = new Set<SnippetDraw>();
let serial = 0;
let allInvalidatedAt = 0;
/** The latest targeted invalidation a read was out for. A read begun before it may be of an
 * invalidated repository, which only its answer names, so a drawing that starts later does not
 * join it. */
let targetedInvalidatedAt = 0;
const repositoryInvalidatedAt = new Map<string, number>();

/** Withdraw matching drawings and reads without re-requesting source on an open body. A read
 * whose repository id is not known yet checks the invalidation serial when its headers arrive. */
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

/** Set the signed-in person, their opaque verified principal ("" without one) and the current
 * link before child bodies paint. An answer depends on the person, who sees the projects that
 * name a repository, and on the link, so each is part of the partition. The first account read
 * holds source requests. A later partition change withdraws drawings but never restarts them. */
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
          // A read a newer one replaced still answers its own drawings, and leaves the key's
          // entry and retained answer to the newer read.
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

/** Subscribe a drawing to one read and its later withdrawal. Cancellation removes the drawing
 * from both the retained-view set and any request still out. */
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

/** The answer each figure that `drawGitHubSnippets` drew was drawn from, which a paint that keeps
 *  the figure compares its link's next answer with. */
const drawnAnswers = new WeakMap<Node, DrawnGitHubSnippet>();

/** Whether `a` and `b` are the same lines of the same file at the same commit. */
function sameSnippet(a: DrawnGitHubSnippet, b: DrawnGitHubSnippet): boolean {
  return (
    a.commit === b.commit &&
    a.path === b.path &&
    a.lines.length === b.lines.length &&
    a.lines.every((line, index) => line === b.lines[index])
  );
}

/** The Inbox open's identifier `holder` carries (`isInboxOpenIdentifier`): the paragraph a figure
 *  stands in place of, or the list item around a tight item's link. A caller's own mark outside an
 *  Inbox scope is none. */
function openIdentifierOf(holder: Element | null): string | undefined {
  const timing = holder?.getAttribute("elementtiming");
  return timing !== null && timing !== undefined && isInboxOpenIdentifier(timing)
    ? timing
    : undefined;
}

/**
 * Draws, once its answer arrives, the figure of the lines of each GitHub line link of `root`, a
 * painted body, that is all the words of its paragraph (`standaloneGitHubLineLink`), and leaves
 * every other paragraph, and one whose link has no snippet, as it was. A paragraph of its own is
 * replaced by the figure, which carries a copy of a task item's box first in its header; in a tight
 * list item, which holds the paragraph's words itself, the link alone is, with the emphasis it is
 * drawn in (`outer`), so the item, its box and the list around it stay as they were. The figure
 * draws the words of the element that held them, so where that element carries an Inbox open's
 * identifier (`isInboxOpenIdentifier`), its header's groups and its lines carry it too, as a
 * coloured code block keeps its block's. Each figure is a drawing of what it replaced
 * (`drawnSources`), so a repaint that keeps that keeps the figure. In an Inbox result it stands,
 * with its scroll and selection, while its link's answer is the one it draws (`drawnAnswers`);
 * an answer of other lines draws a new figure in its place, and one that withdraws it puts back
 * what it replaced, as for a figure this pass draws. Anywhere else the figure goes back to what
 * it replaced, which this pass draws again. Its lines are coloured as a code block of the file's
 * language is. `request` is `requestGitHubSnippet`, which a test names a stand-in for. Answers
 * the cancel of every answer and colouring still owed.
 */
export function drawGitHubSnippets(
  root: HTMLElement,
  request: typeof requestGitHubSnippet = requestGitHubSnippet
): () => void {
  const cancels: (() => void)[] = [];
  /** Follows the answer of `link`, written `href`, for `replaced`, the element its figure stands
   *  in place of; `drawn` is the figure a paint before drew there. */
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
        // A caller's own mark outside an Inbox scope times only the text block it tagged.
        if (timing !== undefined) {
          for (const part of preview.querySelectorAll("pre, [data-snippet-part]")) {
            part.setAttribute("elementtiming", timing);
          }
        }
        if (standing === replaced && decorationWouldInterrupt(replaced)) {
          // Keep this layout until a source repaint; tabbing out must not move the next link.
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

/** The document editor's drawer of a link alone in its paragraph: a GitHub line link's snippet,
 *  drawn into the widget the editor places under the paragraph, which stays empty where the link
 *  has none. */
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
