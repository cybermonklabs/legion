import type { AnswerAskInput, Ask, AskAnswer } from "@legion/contracts";
import type { AnswerPick } from "./answer-drafts";

export function answerAskInput(
  ask: Pick<Ask, "edited_at">,
  selected: readonly string[],
  text: string,
  replacing?: AskAnswer
): AnswerAskInput {
  return {
    selected: [...selected],
    ...(text.trim() === "" ? {} : { text }),
    expected_edited_at: ask.edited_at,
    ...(replacing === undefined ? {} : { expected_answer_at: replacing.at }),
  };
}

export function keptAnswerText(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { text } = body as { readonly text?: unknown };
  return typeof text === "string" ? text : "";
}

export function firstAnswerOrNoWords(body: unknown): boolean {
  const { expected_answer_at, text } = (body ?? {}) as {
    readonly expected_answer_at?: unknown;
    readonly text?: unknown;
  };
  return expected_answer_at === undefined || typeof text !== "string" || text.trim() === "";
}

function sentVersion(body: unknown): string | null | undefined {
  const { expected_edited_at } = (body ?? {}) as { readonly expected_edited_at?: unknown };
  return typeof expected_edited_at === "string" || expected_edited_at === null
    ? expected_edited_at
    : undefined;
}

export function versionItNamed(
  body: unknown,
  { edited_at }: Pick<Ask, "edited_at">
): string | null {
  const sent = sentVersion(body);
  return sent === undefined ? edited_at : sent;
}

export function answersThisQuestion(body: unknown, { edited_at }: Pick<Ask, "edited_at">): boolean {
  return sentVersion(body) === edited_at;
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

export function standsAsSent(note: string, pick: AnswerPick, body: unknown): boolean {
  if (note.trim() !== "" && note !== keptAnswerText(body)) return false;
  if (!pick.other && pick.selected.length === 0) return true;
  const sent = keptAnswerPick(body);
  return (
    sent !== undefined &&
    sent.other === pick.other &&
    sent.selected.join("\n") === pick.selected.join("\n")
  );
}
