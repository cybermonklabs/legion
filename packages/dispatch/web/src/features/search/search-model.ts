import type { DisplayTree, SearchOperator, SearchResultKind } from "@legion/contracts";
import { SEARCH_OPERATORS, SEARCH_RESULT_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { SearchOwner, SearchResult } from "@legion/contracts/dispatch-api-v2";
import { snippetPlainText } from "@legion/contracts/dispatch-snippet";
import { cutScope, type TaskCommentScope } from "../refs/task-comments";
import { type TextSource, textSourceKind, textSourceOf } from "../refs/text-references";

export function searchResultKind(value: string): SearchResultKind | undefined {
  return SEARCH_RESULT_KINDS.find((known) => known === value);
}

export function searchResultTitle(hit: SearchResult): string | undefined {
  if (hit.kind === "issue" && hit.owner.kind === "issue") return hit.owner.title;
  if (hit.kind === "document") {
    return hit.artifact?.name ?? (hit.owner.kind === "document" ? hit.owner.name : hit.owner.title);
  }
  return undefined;
}

const NAMED_ISSUE = /^(?:([a-z][a-z0-9]{1,9})[-\s]+)?([0-9]{1,9})$/iu;

function namesIssue(words: string, hit: SearchResult): boolean {
  const named = NAMED_ISSUE.exec(words);
  const key = hit.owner.kind === "issue" ? hit.owner.key : undefined;
  const cut = key?.lastIndexOf("-") ?? -1;
  if (named === null || key === undefined || cut === -1) return false;
  const [, project, number] = named;
  return (
    Number(key.slice(cut + 1)) === Number(number) &&
    (project === undefined || project.toUpperCase() === key.slice(0, cut).toUpperCase())
  );
}

export function exactHits(results: readonly SearchResult[], words: string): SearchResult[] {
  const needle = words.toLowerCase();
  const titled = results.find((hit) => searchResultTitle(hit)?.toLowerCase() === needle);
  if (titled === undefined) return [];
  const named = results.filter((hit) => namesIssue(words, hit));
  return named.includes(titled) ? named : [...named, titled];
}

export function searchResultProse(hit: SearchResult): {
  readonly markdown: string;
  readonly source: TextSource | undefined;
  readonly taskComments: TaskCommentScope;
} {
  return {
    markdown: snippetPlainText(hit.snippet),
    source: textSourceOf(
      textSourceKind(hit.kind),
      hit.id,
      hit.owner.kind === "issue" ? hit.owner.key : undefined,
      hit.question_document,
      hit.author?.kind
    ),
    taskComments: cutScope(hit.snippet_tree_task_comments ?? []),
  };
}

export function snippetCut(tree: DisplayTree | undefined): { start: boolean; end: boolean } {
  const attrs = tree?.attrs;
  if (typeof attrs !== "object" || attrs === null) return { start: false, end: false };
  return {
    start: "cutStart" in attrs && attrs.cutStart === true,
    end: "cutEnd" in attrs && attrs.cutEnd === true,
  };
}

export function searchOperators(read: readonly string[] | null | undefined): SearchOperator[] {
  return SEARCH_OPERATORS.filter((known) => read?.includes(known) === true);
}

export interface ResultGroup {
  readonly owner: SearchOwner;
  readonly results: SearchResult[];
}

export function groupResults(results: readonly SearchResult[]): ResultGroup[] {
  const groups = new Map<string, ResultGroup>();

  for (const result of results) {
    const { owner } = result;
    const ownerKey =
      owner.kind === "issue" ? `issue:${owner.key ?? ""}` : `document:${owner.artifact_id ?? ""}`;
    const group = groups.get(ownerKey);
    if (group === undefined) {
      groups.set(ownerKey, { owner, results: [result] });
    } else {
      group.results.push(result);
    }
  }

  return [...groups.values()];
}

export function firstHighlightTerm(query: string): string | undefined {
  for (const token of query.trim().split(/\s+/u)) {
    if (token === "" || token.startsWith("-") || token.toLowerCase() === "or") {
      continue;
    }
    const term = token.replace(/^"+|"+$/gu, "");
    if (term !== "") {
      return term;
    }
  }
  return undefined;
}

export function stepActive(index: number, delta: 1 | -1, count: number): number {
  return count === 0 ? 0 : (index + delta + count) % count;
}

export function kindLabel(kind: string): string {
  return kind === "document" ? "doc" : kind;
}

export function optionId(result: SearchResult): string {
  return `search-option-${result.kind}-${result.id}`;
}
