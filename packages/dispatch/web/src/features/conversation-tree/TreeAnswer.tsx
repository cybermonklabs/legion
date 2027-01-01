import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { askThreadQuery, issueAsksQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { AskOptionList } from "../ask-body/AskOptionList";
import { AnswerActionsSlot, QuestionWordsPlace } from "../ask-body/answer-actions-slot";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { AskCard } from "../inbox/AskCard";
import { useAnswersSent } from "../inbox/outstanding-answers";
import { TREE_WORDS } from "./tree-words";

export const ANSWERING = "data-tree-answering";

/** The place a question's row keeps for its Answer button, outside the answer's own box. */
export const ANSWER_ACTIONS = "data-tree-answer-actions";

/** Where the focus is in an answer: its own box, or its Answer button in the row. */
export const IN_ANSWER = `[${ANSWERING}], [${ANSWER_ACTIONS}]`;

export function TreeAnswer({
  askId,
  issueKey,
  answering,
  actionsSlot = null,
  questionWords = null,
  change = false,
  onClose,
  onOpenedAgain,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly answering: boolean;
  /** The place the row keeps for the Answer button on a line it draws anyway. */
  readonly actionsSlot?: HTMLElement | null;
  /** The question's words, which the row draws above the answer. */
  readonly questionWords?: HTMLElement | null;
  readonly change?: boolean;
  readonly onClose: () => void;
  readonly onOpenedAgain?: (focus: boolean) => void;
}): ReactNode {
  const client = useQueryClient();
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  const box = useRef<HTMLDivElement>(null);
  const held = useRef(0);
  const [sent, setSent] = useState(false);
  const taken = useAnswersSent()
    .filter((each) => each.askId === askId)
    .at(-1);
  const drawsForm = ask !== undefined && (change || (!sent && ask.state === "open"));
  useLayoutEffect(() => {
    if (box.current !== null) held.current = box.current.offsetHeight;
  });
  useLayoutEffect(() => {
    const element = box.current;
    if (!answering || !drawsForm || element === null) return;
    if (element.contains(document.activeElement)) return;
    const field = element.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    field?.focus({ preventScroll: true });
    field?.scrollIntoView({ block: "nearest" });
  }, [answering, drawsForm]);
  if (ask === undefined) {
    return asks.isError ? (
      <div className="pt-1 pb-2 md:pb-1">
        <QueryError
          error={asks.error}
          message={TREE_WORDS.answerFailed}
          onRetry={() => void asks.refetch()}
          retrying={asks.isFetching}
        />
      </div>
    ) : null;
  }
  const keyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== "Escape" || event.defaultPrevented) return;
    if (!(event.target instanceof Element) || event.target.closest("textarea, input") === null) {
      return;
    }
    if (event.target.closest('[aria-modal="true"]') !== null) return;
    event.preventDefault();
    event.stopPropagation();
    onClose();
  };
  if (change) {
    const changeEnded = (focus: boolean) => {
      const thread = client.getQueryData(askThreadQuery(askId).queryKey);
      if (thread?.ask.state === "open" && onOpenedAgain !== undefined) onOpenedAgain(focus);
      else onClose();
    };
    return (
      // biome-ignore lint/a11y/noStaticElementInteractions: Escape from the form's own field or option leaves the answer as it was and hands the focus back to the answer's row
      <div className="pt-1 pb-2" onKeyDown={keyDown} ref={box} {...{ [ANSWERING]: ask.id }}>
        <AskCard
          ask={ask}
          frame="outline"
          mode="change"
          onChangeEnd={changeEnded}
          takeInitialChangeFocus={() => true}
          thread="collapsed"
        />
      </div>
    );
  }
  if (sent || ask.state !== "open") {
    return (
      <div aria-hidden className="flow-root" style={{ height: held.current }}>
        {sent && taken !== undefined ? (
          <TreeOptions
            answer={{ selected: taken.selected, text: taken.text }}
            askId={askId}
            issueKey={issueKey}
          />
        ) : null}
      </div>
    );
  }
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: Escape from the answer's own field or option hands the focus back to the question's row
    <div
      className={answering ? undefined : "[&_[data-control=split-button]]:invisible"}
      onKeyDown={keyDown}
      ref={box}
      {...{ [ANSWERING]: ask.id }}
    >
      <AnswerActionsSlot.Provider value={actionsSlot}>
        <QuestionWordsPlace.Provider value={questionWords}>
          <AskCard ask={ask} frame="outline" onAnswered={() => setSent(true)} thread="collapsed" />
        </QuestionWordsPlace.Provider>
      </AnswerActionsSlot.Provider>
    </div>
  );
}

export function TreeOptions({
  askId,
  issueKey,
  answer,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly answer:
    | { readonly selected: readonly string[]; readonly text: string | null }
    | undefined;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  const options = ask?.options ?? [];
  if (ask === undefined || options.length === 0) return null;
  const given = answer ?? ask.answer ?? undefined;
  const chosen = given?.selected ?? [];
  const other = ask.kind === "approval" ? [] : [{ label: ASK_FORM_WORDS.other }];
  const inWords = chosen.length === 0 && (given?.text ?? "") !== "";
  return (
    <AskOptionList
      options={[...options, ...other]}
      quiet
      selected={inWords ? [ASK_FORM_WORDS.other] : chosen}
    />
  );
}
