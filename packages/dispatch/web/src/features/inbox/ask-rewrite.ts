import type { TextRewrite, TextWording } from "@legion/contracts";
import { compareTimestamps } from "../../lib/timestamps";

export function originalWording(
  rewrite: Pick<TextRewrite, "original" | "state"> | undefined,
  shown: boolean
): TextWording | undefined {
  return shown && rewrite?.state === "rewritten" ? rewrite.original : undefined;
}

export function originalOption(
  option: { readonly label: string },
  original: TextWording
): { description?: string; label: string } {
  const before = original.options?.find((one) => one.label === option.label);
  return before?.description === undefined
    ? { label: option.label }
    : { description: before.description, label: option.label };
}

export function newerRewrite(
  answer: TextRewrite | undefined,
  read: TextRewrite | undefined
): TextRewrite | undefined {
  if (answer === undefined) return read;
  if (read === undefined) return answer;
  return compareTimestamps(read.at, answer.at) >= 0 ? read : answer;
}

export type DefinitionPlace = ({ readonly ask_id: string } | { readonly document: string }) & {
  readonly version?: number;
};
