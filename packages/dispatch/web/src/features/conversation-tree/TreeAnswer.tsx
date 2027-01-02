import { useQuery } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { AskOptionList } from "../ask-body/AskOptionList";
import { AnswerActionsSlot, QuestionWordsPlace } from "../ask-body/answer-actions-slot";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { AskCard } from "../inbox/AskCard";
import { useAnswersSent } from "../inbox/outstanding-answers";
import { OptionLabel, useOptionsHeld } from "./TreeOptionList";
import { TREE_WORDS } from "./tree-words";

export const ANSWERING = "data-tree-answering";

export const ANSWER_ACTIONS = "data-tree-answer-actions";

export const IN_ANSWER = `[${ANSWERING}], [${ANSWER_ACTIONS}]`;

export function TreeAnswer({
  askId,
  issueKey,
  answering,
  actionsSlot = null,
  questionWords = null,
  change = false,
  onClose,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly answering: boolean;
  readonly actionsSlot?: HTMLElement | null;
  readonly questionWords?: HTMLElement | null;
  readonly change?: boolean;
  readonly onClose: () => void;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  const box = useRef<HTMLDivElement>(null);
  const held = useRef(0);
  const [sent, setSent] = useState(false);
  const taken = useAnswersSent()
    .filter((each) => each.askId === askId)
    .at(-1);
  useLayoutEffect(() => {
    if (box.current !== null) held.current = box.current.offsetHeight;
  });
  useLayoutEffect(() => {
    const element = box.current;
    if (!answering || element === null || element.contains(document.activeElement)) return;
    const field = element.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    field?.focus({ preventScroll: true });
    field?.scrollIntoView({ block: "nearest" });
  }, [answering]);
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
    return (
      // biome-ignore lint/a11y/noStaticElementInteractions: Escape from the form's own field or option leaves the answer as it was and hands the focus back to the answer's row
      <div className="pt-1 pb-2" onKeyDown={keyDown} ref={box} {...{ [ANSWERING]: ask.id }}>
        <AskCard
          ask={ask}
          frame="outline"
          mode="change"
          onChangeEnd={onClose}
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
  const { edits, held } = useOptionsHeld();
  const ask = asks.data?.find((row) => row.id === askId);
  const draft = held.drafts.get(askId);
  const options =
    draft === undefined
      ? (ask?.options ?? [])
      : draft.options.map(({ description, label }) => ({
          label,
          ...(description === undefined ? {} : { description }),
        }));
  if (options.length === 0 && draft?.failed === undefined) return null;
  const given = answer ?? ask?.answer ?? undefined;
  const chosen = given?.selected ?? [];
  const other = ask?.kind === "approval" ? [] : [{ label: ASK_FORM_WORDS.other }];
  const inWords = chosen.length === 0 && (given?.text ?? "") !== "";
  const writes = edits !== null && (edits.mayEdit(askId) || draft?.failed !== undefined);
  const open = held.open?.list === askId ? held.open : null;
  const noteAt = draft?.failed === undefined ? -1 : Math.min(draft.at, options.length - 1);
  return (
    <div
      // biome-ignore lint/plugin/literal-style: a field under 16 px makes a phone zoom the page when it takes the focus, so every field is 16 px below 80rem (styles.css); the options the reader may write are drawn at that size there too, so nothing moves when one becomes a field, and the others keep the size of the answer form
      className={`basis-full ${writes ? "max-xl:[&_li]:text-base max-xl:[&_li]:leading-6" : ""}`}
      data-tree-options={askId}
    >
      <AskOptionList
        options={[...options, ...other]}
        quiet
        selected={inWords ? [ASK_FORM_WORDS.other] : chosen}
      >
        {edits === null || (!writes && noteAt === -1)
          ? undefined
          : (at, label) =>
              at >= options.length ? (
                label
              ) : (
                <OptionLabel
                  at={at}
                  edits={edits}
                  list={askId}
                  note={at === noteAt ? draft?.failed : undefined}
                  open={open}
                  words={options[at]?.label ?? ""}
                  writes={writes}
                >
                  {label}
                </OptionLabel>
              )}
      </AskOptionList>
      {options.length === 0 && draft?.failed !== undefined ? (
        <span
          className="block pt-1 text-xs text-page-failed"
          data-tree-option-note=""
          role="status"
        >
          {draft.failed}
        </span>
      ) : null}
    </div>
  );
}
