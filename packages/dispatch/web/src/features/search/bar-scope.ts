import { cutText } from "@legion/contracts/text-cut";

import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import {
  parseIssuePath,
  parseProjectPath,
  routeProjectOf,
  threadsTabOn,
  unknownToShell,
} from "../refs/page-routes";

const BLOCK_TEXT_MAX = 60;
const NAMED_SELECTION_MAX = 3;

let selectedIssues: readonly string[] = [];

export function setSelectedIssues(keys: readonly string[]): void {
  selectedIssues = keys;
}

export function readSelectedIssues(): readonly string[] {
  return selectedIssues;
}

function joinKeys(keys: readonly string[]): string {
  const named = keys.slice(0, NAMED_SELECTION_MAX);
  const rest = keys.length - named.length;
  const last = rest === 0 ? named.pop() : `${rest} more`;
  return named.length === 0 ? (last ?? "") : `${named.join(", ")} and ${last}`;
}

function blockText(text: string): string {
  const collapsed = text.replace(/\s+/gu, " ").trim();
  if (collapsed.length <= BLOCK_TEXT_MAX) {
    return collapsed;
  }
  const cut = cutText(collapsed, BLOCK_TEXT_MAX);
  const lastSpace = cut.lastIndexOf(" ");
  return `${(lastSpace === -1 ? cut : cut.slice(0, lastSpace)).trimEnd()}…`;
}

export function scopeAtCursor(): { label: string; id: string } | undefined {
  const focused = document.activeElement;
  if (!(focused instanceof HTMLElement) || !focused.isContentEditable) {
    return undefined;
  }
  const anchor = window.getSelection()?.anchorNode ?? null;
  const from = anchor instanceof Element ? anchor : (anchor?.parentElement ?? focused);
  const inside = focused.contains(from) ? from : focused;
  const block = inside.closest<HTMLElement>(BLOCK_ID_SELECTOR);
  const text = block === null ? "" : blockText(block.textContent ?? "");
  return text === ""
    ? undefined
    : { label: `the block “${text}”`, id: block?.getAttribute(BLOCK_ID_ATTRIBUTE) ?? "" };
}

export function scopeOfProject(
  pathname: string,
  search: string,
  newPage = false,
  threads = threadsTabOn(search)
): string | undefined {
  if (unknownToShell(pathname, search, newPage, threads)) return undefined;
  const project = routeProjectOf(pathname);
  return project === undefined ? undefined : `the project ${project}`;
}

export function scopeOfPage(
  pathname: string,
  search: string,
  documentName: string | undefined,
  selected: readonly string[],
  newPage = false,
  threads = threadsTabOn(search)
): string | undefined {
  if (unknownToShell(pathname, search, newPage, threads)) return undefined;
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
  return selected.length === 0
    ? scopeOfProject(pathname, search, newPage, threads)
    : joinKeys(selected);
}

export function issueOfPage(
  pathname: string,
  search: string,
  newPage = false,
  threads = threadsTabOn(search)
): string | undefined {
  if (unknownToShell(pathname, search, newPage, threads)) return undefined;
  return parseIssuePath(pathname, search)?.key;
}

export type BarScopeLevel = "block" | "page" | "project";

export interface BarTargets {
  readonly block: string | undefined;
  readonly issue: string | undefined;
  readonly project: string | undefined;
}

export function barTargets(level: BarScopeLevel, page: BarTargets): BarTargets {
  return {
    block: level === "block" ? page.block : undefined,
    issue: level === "project" ? undefined : page.issue,
    project: page.project,
  };
}
