import type { RelatedCheckInput, Suggestions } from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import { askOnceWithin, type CommandContext, defined } from "./context";

const MEANING_TIMED_OUT = "meaning search did not answer within ";
const MEANING_CHECK_DEADLINE_MS = 5_000;

type CheckResult = Suggestions | null | undefined;

export interface CheckedPlace {
  readonly project: string;
  readonly issue: string | null | undefined;
  readonly document?: string | undefined;
}

export interface CheckedText {
  readonly suggestions: CheckResult;
  readonly text: Pick<RelatedCheckInput, "title" | "text">;
}

export async function comparedByMeaning(
  { input, newClient }: Pick<CommandContext, "input" | "newClient">,
  writtenLine: string,
  place: CheckedPlace,
  checks: readonly CheckedText[]
): Promise<CheckResult[]> {
  if (!checks.some(meaningTimedOut)) return checks.map((check) => check.suggestions);
  input.onWritten?.(writtenLine);
  const client = newClient(askOnceWithin(MEANING_CHECK_DEADLINE_MS));
  return Promise.all(
    checks.map((check) =>
      meaningTimedOut(check) ? askedByMeaning(client, place, check) : check.suggestions
    )
  );
}

function meaningTimedOut({ suggestions }: CheckedText): boolean {
  return (
    suggestions?.search === "keywords_only" &&
    String(suggestions.search_note).startsWith(MEANING_TIMED_OUT)
  );
}

async function askedByMeaning(
  client: DispatchClient,
  { project, issue, document }: CheckedPlace,
  { suggestions: first, text }: CheckedText
): Promise<CheckResult> {
  try {
    const second = await client.related(project, {
      ...text,
      ...defined("exclude_issue", issue ?? undefined),
    });
    if (second.outcome === "not_made" || second.search !== "meaning_and_keywords") return first;
    const related = (second.related ?? []).filter(
      ({ owner }) => owner.kind !== "document" || owner.artifact_id !== document
    );
    return {
      ...second,
      outcome: related.length === 0 ? "none" : "found",
      related,
      ...defined("likely_duplicate", first?.likely_duplicate),
      ...defined("near_copy_check", first?.near_copy_check),
      ...defined("title_matches", first?.title_matches),
    };
  } catch {
    return first;
  }
}
