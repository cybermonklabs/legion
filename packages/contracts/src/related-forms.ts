import type { Suggestions, WriteSuggestion } from "./dispatch-api";

export type RelatedCheckForm =
  | {
      readonly form: "not_made";
      readonly reason: string;
      readonly searchQuery: string | undefined;
    }
  | {
      readonly form: "items";
      readonly mode: string | undefined;
      readonly related: readonly WriteSuggestion[];
    }
  | { readonly form: "nothing"; readonly mode: string | undefined };

export function relatedCheckFormOf(suggestions: Suggestions): RelatedCheckForm {
  const { outcome, missing } = suggestions;
  const searchQuery = suggestions.search_query;
  if (outcome === "not_made" || (outcome === undefined && missing !== undefined)) {
    return { form: "not_made", reason: missing ?? "the server gave no reason", searchQuery };
  }
  const mode = relatedCheckModeWords(suggestions);
  const related = suggestions.related ?? [];
  if (related.length > 0) {
    return { form: "items", mode, related };
  }
  if (outcome === undefined) {
    return {
      form: "not_made",
      reason: "the server did not say whether it searched",
      searchQuery,
    };
  }
  if (outcome === "found" || outcome === "none") {
    return { form: "nothing", mode };
  }
  return {
    form: "not_made",
    reason: `the server answered an outcome this client does not know (${String(outcome)})`,
    searchQuery,
  };
}

export function relatedCheckModeWords(suggestions: Suggestions): string | undefined {
  const { search, search_note: note } = suggestions;
  if (search === undefined) return undefined;
  const words =
    search === "meaning_and_keywords"
      ? "meaning and keywords"
      : search === "keywords_only"
        ? "keywords only"
        : String(search);
  return note === undefined || note === "" ? words : `${words}: ${note}`;
}

export function relatedCheckSearchWords(text: string): string {
  return (text.match(/[\p{L}\p{N}_]+/gu) ?? [])
    .filter((word) => (word.match(/\p{L}/gu) ?? []).length >= 4)
    .slice(0, 3)
    .join(" ");
}
