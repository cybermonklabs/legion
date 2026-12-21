import { SEARCH_OPERATORS, SEARCH_RESULT_KINDS } from "@legion/contracts/dispatch-api-constants";
import type {
  DisplayTree,
  SearchOperator,
  SearchOwner,
  SearchResult,
  SearchResultKind,
} from "../../api/types";

/** `value` as a result kind, or `undefined` where this dashboard knows no such kind. Every
 *  surface that needs the kind itself - the palette, the related-items list - narrows here. */
export function searchResultKind(value: string): SearchResultKind | undefined {
  return SEARCH_RESULT_KINDS.find((known) => known === value);
}

/** The hit's own title, not the name of the issue or document that holds a matching post. */
export function searchResultTitle(hit: SearchResult): string | undefined {
  if (hit.kind === "issue" && hit.owner.kind === "issue") return hit.owner.title;
  if (hit.kind === "document") {
    return hit.artifact?.name ?? (hit.owner.kind === "document" ? hit.owner.name : hit.owner.title);
  }
  return undefined;
}

/** Only the server knows which edges of a snippet omit part of its source. */
export function snippetCut(tree: DisplayTree | undefined): { start: boolean; end: boolean } {
  const attrs = tree?.attrs;
  if (typeof attrs !== "object" || attrs === null) return { start: false, end: false };
  return {
    start: "cutStart" in attrs && attrs.cutStart === true,
    end: "cutEnd" in attrs && attrs.cutEnd === true,
  };
}

/** The operator forms `read` names, as the forms this dashboard knows. An answer's reading of
 *  the query carries each form as the plain string the route table declares, and
 *  `SEARCH_OPERATORS` is the closed list that string is one of; a form this build has no word
 *  for is left out, as is every form when a Dispatch that predates the field answers none. The
 *  one reader asks only whether a form was used, so the answer keeps `SEARCH_OPERATORS`' own
 *  order rather than the reading's. */
export function searchOperators(read: readonly string[] | null | undefined): SearchOperator[] {
  return SEARCH_OPERATORS.filter((known) => read?.includes(known) === true);
}

export interface ResultGroup {
  readonly owner: SearchOwner;
  readonly results: SearchResult[];
}

/** Groups retain the rank order of their first server result. */
export function groupResults(results: readonly SearchResult[]): ResultGroup[] {
  const groups = new Map<string, ResultGroup>();

  for (const result of results) {
    const { owner } = result;
    // The owner is one flat record carrying the fields of whichever arm it is: an issue owner
    // names `key`, a document owner `artifact_id`.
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

/** Mirrors the server's first positive websearch token for document deep links. */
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

export function kindLabel(kind: SearchResultKind): "issue" | "doc" | "comment" | "ask" | "message" {
  return kind === "document" ? "doc" : kind;
}

export function optionId(result: SearchResult): string {
  return `search-option-${result.kind}-${result.id}`;
}
