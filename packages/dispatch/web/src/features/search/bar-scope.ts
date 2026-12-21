/**
 * What the bar will act on, in the words the chip says it in.
 *
 * The bar is one bar from anywhere, so it has to say what it is pointed at: the issue of an issue
 * page, the document of a document page, the issues a reader has selected on the issue list, or
 * the project where the page names nothing narrower. `Tab` narrows that to the block the writing
 * cursor was in as the bar opened, and `Backspace` widens it to the project.
 *
 * This is not the project chip of the filter bar, which narrows the search and carries its own
 * `Remove Project INFRA` control: that chip says which items are searched, this one says what the
 * bar acts on. They sit on either side of the box, and only the filter chip can be removed.
 */
import {
  GOING_SELECTED_ISSUES_MAX,
  GOING_SELECTION_RUNE_MAX,
  type GoingPageContext,
} from "@legion/contracts";
import { cutText } from "@legion/contracts/text-cut";

import type { IssueDetails } from "../../api/types";
import type { PageAddress } from "../../lib/page-address";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { issueDocuments } from "../issue/issue-documents";
import {
  parseAgentLivePath,
  parseIssuePath,
  parseProjectPath,
  routeProjectOf,
  unknownToShell,
} from "../refs/page-routes";

/** How much of a block's own text the chip names it by. */
const BLOCK_TEXT_MAX = 60;
/** How many selected issues the chip names before it counts the rest. */
const NAMED_SELECTION_MAX = 3;

/**
 * The issues the reader has selected on the issue list (`features/project/IssuesTable.tsx`), which
 * is the one page with a selection of its own. The table writes it while it is mounted and clears
 * it as it goes; the bar reads it once, as it opens, so no render of the table moves a chip the
 * reader is looking at.
 */
let selectedIssues: readonly string[] = [];
let issueSelectionAddress: PageAddress | undefined;

export function setSelectedIssues(keys: readonly string[], address?: PageAddress): void {
  selectedIssues = keys;
  issueSelectionAddress = address;
}

export function readSelectedIssues(): readonly string[] {
  return selectedIssues;
}

type PageSelection = NonNullable<GoingPageContext["selection"]>;
interface CapturedSelection {
  readonly address: PageAddress;
  readonly selection: PageSelection;
}

export function samePage(a: PageAddress, b: PageAddress): boolean {
  return a.pathname === b.pathname && a.search === b.search && a.hash === b.hash;
}

function selectedText(text: string): string {
  const trimmed = text.trim();
  let units = 0;
  let runes = 0;
  for (const rune of trimmed) {
    if (runes === GOING_SELECTION_RUNE_MAX) return trimmed.slice(0, units);
    units += rune.length;
    runes++;
  }
  return trimmed;
}

export function capturePageSelection(address: PageAddress): CapturedSelection | undefined {
  const focused = document.activeElement;
  const range = window.getSelection();
  if (
    !(focused instanceof HTMLElement) ||
    !focused.isContentEditable ||
    !range?.anchorNode ||
    !range.focusNode ||
    !focused.contains(range.anchorNode) ||
    !focused.contains(range.focusNode)
  ) {
    return undefined;
  }
  const blockOf = (node: Node) =>
    (node instanceof Element ? node : node.parentElement)?.closest(BLOCK_ID_SELECTOR);
  const anchor = blockOf(range.anchorNode);
  const block =
    anchor === blockOf(range.focusNode) ? anchor?.getAttribute(BLOCK_ID_ATTRIBUTE) : undefined;
  const text = selectedText(range.toString());
  return text === "" && !block
    ? undefined
    : { address, selection: { text, ...(block && { block }) } };
}

/** Read the page for this request, not the frozen offer chip. */
export function pageContext(
  address: PageAddress,
  newPage: boolean,
  captured?: CapturedSelection,
  readIssue?: (key: string) => IssueDetails | undefined
): GoingPageContext {
  const { pathname: path, search } = address;
  if (unknownToShell(path, newPage)) return { path };
  const issue = parseIssuePath(path, search);
  const projectPage = parseProjectPath(path, search);
  const project = routeProjectOf(path);
  const session = parseAgentLivePath(path, search)?.left;
  let document: string | undefined;
  if (projectPage?.kind === "document") {
    document = projectPage.slug;
  } else if (issue?.kind === "artifact") {
    document = issue.slug;
  } else if (issue?.kind === "spec") {
    document = "spec";
  } else if (issue?.kind === "plan" || issue?.kind === "verification") {
    document = issueDocuments(issue, readIssue?.(issue.key)).drawn[issue.kind]?.slug;
  }
  const currentDocument =
    (projectPage?.kind !== "document" ||
      (projectPage.item === undefined && projectPage.version === undefined)) &&
    (issue?.kind !== "artifact" || issue.version === undefined);
  const selection =
    document !== undefined && currentDocument && captured && samePage(captured.address, address)
      ? captured.selection
      : undefined;
  const issues =
    issueSelectionAddress && samePage(issueSelectionAddress, address) && selectedIssues.length > 0
      ? selectedIssues.slice(0, GOING_SELECTED_ISSUES_MAX)
      : undefined;
  return {
    path,
    ...(project && { project }),
    ...(issue && { issue: issue.key }),
    ...(document && { document }),
    ...(selection && { selection }),
    ...(issues && { issues }),
    ...(session && { session }),
  };
}

/** `a`, `a and b`, `a, b and c`, then `a, b, c and 2 more`: a chip naming every key of a long
 *  selection would be wider than the bar. */
function joinKeys(keys: readonly string[]): string {
  const named = keys.slice(0, NAMED_SELECTION_MAX);
  const rest = keys.length - named.length;
  const last = rest === 0 ? named.pop() : `${rest} more`;
  return named.length === 0 ? (last ?? "") : `${named.join(", ")} and ${last}`;
}

/** A block named by the start of its own text, which is what a reader recognises it by: runs of
 *  whitespace collapsed, cut at a word and closed with an ellipsis. */
function blockText(text: string): string {
  const collapsed = text.replace(/\s+/gu, " ").trim();
  if (collapsed.length <= BLOCK_TEXT_MAX) {
    return collapsed;
  }
  const cut = cutText(collapsed, BLOCK_TEXT_MAX);
  const lastSpace = cut.lastIndexOf(" ");
  return `${(lastSpace === -1 ? cut : cut.slice(0, lastSpace)).trimEnd()}…`;
}

/**
 * The block the writing cursor is in, as the DOM has it right now. The bar reads this on the
 * render that opens it, while focus is still where the reader left it: a moment later the dialog
 * has taken the focus and the document's selection is no longer the page's.
 *
 * A block is a block of a Dispatch document, the thing a `#b-` reference names, so it is found by
 * the id the editor stamps on it (`BLOCK_ID_ATTRIBUTE`). The cursor has to be inside the writing
 * surface: a reader scrolling an issue page has a selection somewhere too, and that is no cursor.
 */
export function scopeAtCursor(): string | undefined {
  const focused = document.activeElement;
  if (!(focused instanceof HTMLElement) || !focused.isContentEditable) {
    return undefined;
  }
  const anchor = window.getSelection()?.anchorNode ?? null;
  const from = anchor instanceof Element ? anchor : (anchor?.parentElement ?? focused);
  const inside = focused.contains(from) ? from : focused;
  const block = inside.closest<HTMLElement>(BLOCK_ID_SELECTOR);
  const text = block === null ? "" : blockText(block.textContent ?? "");
  return text === "" ? undefined : `the block “${text}”`;
}

/** The project of the page the bar was opened from, which `Backspace` widens the chip to. */
export function scopeOfProject(pathname: string, newPage = false): string | undefined {
  // Each answer of this file is `main`'s at an address of the new issue page alone, where the
  // reader draws today's page (`newPage` false, the default): no project, page or issue.
  if (unknownToShell(pathname, newPage)) return undefined;
  const project = routeProjectOf(pathname);
  return project === undefined ? undefined : `the project ${project}`;
}

/**
 * What the page itself puts under the bar: the issue of an issue page (its key, which names it
 * everywhere in Dispatch), the document of a project document page by its own name, the issues
 * the reader selected on the issue list, and otherwise the project. A page belonging to no
 * project - the Inbox, Agents, Settings - puts nothing there, and the bar shows no chip.
 */
export function scopeOfPage(
  pathname: string,
  search: string,
  documentName: string | undefined,
  selected: readonly string[],
  newPage = false
): string | undefined {
  if (unknownToShell(pathname, newPage)) return undefined;
  const issue = parseIssuePath(pathname, search);
  if (issue !== undefined) {
    return issue.key;
  }
  const project = parseProjectPath(pathname, search);
  if (project === undefined) {
    return undefined;
  }
  if (project.kind === "document") {
    return documentName ?? project.slug;
  }
  return selected.length === 0 ? scopeOfProject(pathname) : joinKeys(selected);
}

/** The issue the page under the bar is on, whatever tab of it, and undefined on every other
 *  page: the issue an offer acts on, as against the chip's words for it. */
export function issueOfPage(pathname: string, search: string, newPage = false): string | undefined {
  if (unknownToShell(pathname, newPage)) return undefined;
  return parseIssuePath(pathname, search)?.key;
}

/** How far the two keys have moved the chip from what the page put under the bar: the page's
 *  own scope, the block the writing cursor was in (`Tab`), or the whole project (`Backspace`). */
export type BarScopeLevel = "block" | "page" | "project";

/** What the bar's offers act on: the block the chip names, the issue the chip names or holds
 *  that block, and the project the chip sits in. Each is undefined where the chip names no such
 *  thing, and an offer with nothing to act on is not listed at all. */
export interface BarTargets {
  readonly block: string | undefined;
  readonly issue: string | undefined;
  readonly project: string | undefined;
}

/**
 * What each offer acts on, for the level the two keys have left the chip at and what the page
 * under the bar offers (`page`, every target the page itself names). The chip says what the bar
 * acts on, so it decides what the offers act on: a row acting on the page while the chip names
 * something narrower is the bar doing one thing and saying another.
 *
 * The block is the chip's at block level alone, since that is the one level that names a block.
 * No issue survives at project level, where the chip has been widened past it. The project
 * stands at every level, because each level sits in one project: a block is in a document of it
 * and an issue belongs to it.
 */
export function barTargets(level: BarScopeLevel, page: BarTargets): BarTargets {
  return {
    block: level === "block" ? page.block : undefined,
    issue: level === "project" ? undefined : page.issue,
    project: page.project,
  };
}
