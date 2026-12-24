import type { ReactNode } from "react";
import type { DisplayTree } from "../../api/types";
import { usePlainHeadline } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { type AskOrdinal, askIssueKey, controlName, type NamedAsk } from "./ask-name";

export function useControlName(
  ask: NamedAsk & {
    readonly question_document?: string | null;
    readonly question_tree?: DisplayTree;
  },
  ordinal: AskOrdinal | undefined
): { name: string; reads: ReactNode } {
  const { reads, text } = usePlainHeadline(ask.question_tree, ask.question, {
    taskComments: WHOLE_TEXT,
    source: textSourceOf("ask", ask.id, askIssueKey(ask), ask.question_document),
    surface: "inbox-control-name",
  });
  return { name: controlName(ask, ordinal, text?.text ?? ask.question), reads };
}
