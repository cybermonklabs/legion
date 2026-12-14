import type { AnswerAskInput, Ask, AskAnswer } from "../../api/types";
import { sentText } from "../conversation/sent-text";
import type { AnswerPick } from "./answer-drafts";

export function answerAskInput(
  ask: Pick<Ask, "edited_at">,
  selected: readonly string[],
  text: string,
  replacing?: AskAnswer
): AnswerAskInput {
  const sent = sentText(text);
  return {
    selected: [...selected],
    ...(sent === "" ? {} : { text: sent }),
    expected_edited_at: ask.edited_at,
    ...(replacing === undefined ? {} : { expected_answer_at: replacing.at }),
  };
}

/** The words of a kept answer, read back from the body of the request it was kept as
 *  (`AnswerAskInput`, `answerAskInput`): `""` for an answer of options alone, `undefined` where
 *  the body is none. */
export function keptAnswerText(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { text } = body as { readonly text?: unknown };
  return typeof text === "string" ? text : "";
}

/** The pick of a kept answer, read back from the body of the request it was kept as
 *  (`AnswerAskInput`, `answerAskInput`): its options, and Other where it picked none and carries
 *  words, as a recorded answer's change reads its own (`startChanging` in `useAskAnswerForm`);
 *  `undefined` where the body is none. */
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
