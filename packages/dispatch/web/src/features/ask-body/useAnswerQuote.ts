import { hashKey, type MutationKey } from "@tanstack/react-query";
import { type RefObject, useMemo } from "react";
import { placeInView } from "../../lib/readers-place";
import type { MentionFieldHandle } from "../conversation/MentionField";
import type { AskAnswerForm } from "../inbox/useAskAnswerForm";
import {
  useFieldTextarea,
  useQuoteIntake,
  useQuotePlacement,
  useQuoteTarget,
} from "../threads/quote-reply";

export interface AnswerQuote {
  readonly actionsRef: RefObject<HTMLElement | null>;
  readonly answerFieldRef: RefObject<MentionFieldHandle | null>;
  readonly define: () => (() => void) | undefined;
  readonly form: AskAnswerForm;
  readonly name: MutationKey | undefined;
  readonly read?: (range: Range) => readonly string[];
  readonly root: Element | null;
  readonly takesAnswer: boolean;
  readonly text: string;
}

export function useAnswerQuote({
  actionsRef,
  answerFieldRef,
  define,
  form,
  name,
  read,
  root,
  takesAnswer,
  text,
}: AnswerQuote): void {
  const { setQuestionChoice, words } = form;
  const placeQuote = useQuotePlacement(useFieldTextarea(answerFieldRef), text, () =>
    actionsRef.current === null ? undefined : placeInView(actionsRef.current, { block: "nearest" })
  );
  const quoteIntoAnswer = (blocks: readonly string[]) =>
    placeQuote(blocks, (quoted) => {
      setQuestionChoice(false);
      words.set(quoted);
    });
  const rootRef = useMemo(() => ({ current: root }), [root]);
  useQuoteTarget(rootRef, takesAnswer ? { define, quote: quoteIntoAnswer, read } : null);
  useQuoteIntake(name === undefined ? undefined : hashKey(name), (blocks) => {
    if (takesAnswer) quoteIntoAnswer(blocks);
  });
}
