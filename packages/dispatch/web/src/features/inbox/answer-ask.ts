import type { AnswerAskInput, Ask, AskAnswer } from "../../api/types";
import type { AnswerPick } from "./answer-drafts";

export function hasExactAskOptions(ask: Partial<Pick<Ask, "options">>): boolean {
  return ask.options?.some((option) => option.exact_edit !== undefined) ?? false;
}

export function answerAskInput(
  ask: Pick<Ask, "edited_at"> & Partial<Pick<Ask, "options">>,
  selected: readonly string[],
  text: string,
  replacing?: AskAnswer
): AnswerAskInput {
  return {
    selected: [...selected],
    ...(text.trim() === "" ? {} : { text }),
    expected_edited_at: ask.edited_at,
    ...(hasExactAskOptions(ask) ? { exact_edit_version: 1 } : {}),
    ...(replacing === undefined ? {} : { expected_answer_at: replacing.at }),
  };
}

export function keptAnswerText(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { text } = body as { readonly text?: unknown };
  return typeof text === "string" ? text : "";
}

export function keptAnswerPick(body: unknown): AnswerPick | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { selected } = body as { readonly selected?: unknown };
  const picked = Array.isArray(selected)
    ? selected.filter((label): label is string => typeof label === "string")
    : [];
  const text = keptAnswerText(body);
  return {
    held: false,
    other: picked.length === 0 && text !== undefined && text !== "",
    selected: picked,
  };
}
