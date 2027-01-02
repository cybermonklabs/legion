import type { RelatedCheckInput, Suggestions, WriteAdvice } from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import { askOnceWithin, type CommandContext, defined } from "./context";

const MEANING_TIMED_OUT = "meaning search did not answer within ";
export const MEANING_CHECK_DEADLINE_MS = 5_000;

type CheckedText = Pick<RelatedCheckInput, "title" | "text">;

export interface CheckedWrite {
  readonly line: string;
  readonly project: string;
  readonly issue: string | null | undefined;
  readonly document?: string | undefined;
  readonly checked: CheckedText | "ask_blocks";
}

interface Check {
  readonly suggestions: Suggestions | null | undefined;
  readonly text: CheckedText;
}

export async function comparedByMeaning(
  { input, newClient }: Pick<CommandContext, "input" | "newClient">,
  write: CheckedWrite,
  advice: WriteAdvice | undefined
): Promise<WriteAdvice | undefined> {
  const checks = checksOf(write, advice);
  if (advice === undefined || !checks.some(meaningTimedOut)) return advice;
  input.onWritten?.(write.line);
  const client = newClient(askOnceWithin(MEANING_CHECK_DEADLINE_MS));
  const compared = await Promise.all(
    checks.map((check) =>
      meaningTimedOut(check) ? askedByMeaning(client, write, check) : check.suggestions
    )
  );
  if (write.checked !== "ask_blocks") {
    return { ...advice, ...defined("suggestions", compared[0] ?? undefined) };
  }
  return {
    ...advice,
    decision_block_checks: (advice.decision_block_checks ?? []).map((check, index) => ({
      ...check,
      suggestions: compared[index] ?? check.suggestions,
    })),
  };
}

function checksOf({ checked }: CheckedWrite, advice: WriteAdvice | undefined): readonly Check[] {
  try {
    if (checked !== "ask_blocks") return [{ suggestions: advice?.suggestions, text: checked }];
    return (advice?.decision_block_checks ?? []).map(({ question, suggestions }) => ({
      suggestions,
      text: { ...defined("text", question) },
    }));
  } catch {
    return [];
  }
}

function meaningTimedOut({ suggestions }: Check): boolean {
  return (
    suggestions?.search === "keywords_only" &&
    typeof suggestions.search_note === "string" &&
    suggestions.search_note.startsWith(MEANING_TIMED_OUT)
  );
}

async function askedByMeaning(
  client: DispatchClient,
  { project, issue, document }: CheckedWrite,
  { suggestions: first, text }: Check
): Promise<Check["suggestions"]> {
  try {
    const second = await client.related(project, {
      ...text,
      ...defined("exclude_issue", issue ?? undefined),
    });
    if (second.outcome === "not_made" || second.search !== "meaning_and_keywords") return first;
    const answered = second.related ?? [];
    const related = answered.filter(
      ({ owner }) => owner.kind !== "document" || owner.artifact_id !== document
    );
    if (related.length === 0 && answered.length > 0) {
      return first && { ...first, ...defined("other_projects", second.other_projects) };
    }
    return {
      ...second,
      related,
      ...defined("likely_duplicate", first?.likely_duplicate),
      ...defined("near_copy_check", first?.near_copy_check),
      ...defined("title_matches", first?.title_matches),
    };
  } catch {
    return first;
  }
}
