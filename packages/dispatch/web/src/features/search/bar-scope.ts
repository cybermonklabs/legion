import { cutText } from "@legion/contracts/text-cut";

import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { parseIssuePath, parseProjectPath, routeProjectOf } from "../refs/page-routes";

const BLOCK_TEXT_MAX = 60;

let selectedIssues: readonly string[] = [];

export function setSelectedIssues(keys: readonly string[]): void {
  selectedIssues = keys;
}

export function readSelectedIssues(): readonly string[] {
  return selectedIssues;
}

export interface BarScopeName {
  readonly lead: string;
  readonly name: string;
}

export function scopeWords(scope: BarScopeName): string {
  return `${scope.lead}${scope.name}`;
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

export function scopeAtCursor(): { name: BarScopeName; id: string } | undefined {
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
    : {
        id: block?.getAttribute(BLOCK_ID_ATTRIBUTE) ?? "",
        name: { lead: "the block ", name: `“${text}”` },
      };
}

export function projectOfPage(pathname: string, unknownToShell: boolean): string | undefined {
  return unknownToShell ? undefined : routeProjectOf(pathname);
}

export function scopeOfProject(
  pathname: string,
  unknownToShell: boolean
): BarScopeName | undefined {
  const project = projectOfPage(pathname, unknownToShell);
  return project === undefined ? undefined : { lead: "the project ", name: project };
}

export function scopeOfPage(
  pathname: string,
  search: string,
  documentName: string | undefined,
  unknownToShell: boolean
): BarScopeName | undefined {
  if (unknownToShell) return undefined;
  const issue = parseIssuePath(pathname, search);
  if (issue !== undefined) {
    return { lead: "", name: issue.key };
  }
  const project = parseProjectPath(pathname, search);
  if (project === undefined) {
    return undefined;
  }
  if (project.kind === "document") {
    return { lead: "", name: documentName ?? project.slug };
  }
  return scopeOfProject(pathname, false);
}

export function issueOfPage(
  pathname: string,
  search: string,
  unknownToShell: boolean
): string | undefined {
  return unknownToShell ? undefined : parseIssuePath(pathname, search)?.key;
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
