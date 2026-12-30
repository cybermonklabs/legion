import { Button } from "@legion/design/ui";
import { type ReactNode, useId, useRef } from "react";

import type { StatusChangeEntry } from "../../../api/types";
import { armHeldClick } from "../../../components/held-press";
import { textPrimaryOnSurface } from "../../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { statusText } from "../../project/board-model";
import { useCloseOnNavigation, useDialog } from "../../shell/useDialog";
import type {
  ParentStatusChoice,
  ParentStatusOption,
  ParentStatusQuestion,
} from "./useParentStatusMove";

const CHOICE_LABELS: Readonly<Record<ParentStatusOption, string>> = {
  include_children: "Move them with it",
  unlink_children: "Unlink them",
};

function choiceSentence(option: ParentStatusOption, key: string, status: string): string {
  switch (option) {
    case "include_children":
      return `Dispatch moves each open issue below ${key} to ${statusText(status)} too.`;
    case "unlink_children":
      return `Dispatch removes ${key} as the parent of each open child. Each child keeps its status.`;
  }
}

function entryText(entry: StatusChangeEntry): string {
  const parent = entry.parent === null ? "no parent" : `under ${entry.parent}`;
  return `${entry.key}: ${statusText(entry.status)}, ${parent}`;
}

function ChoiceRow({
  choice,
  question,
  refusalId,
}: {
  choice: ParentStatusChoice;
  question: ParentStatusQuestion;
  refusalId: string;
}): ReactNode {
  const sentenceId = useId();
  const checkId = useId();
  const { check, option } = choice;
  const label = CHOICE_LABELS[option];
  const writing = question.writing === option;
  const checking = check.state === "checking";
  const refusal =
    check.state === "refused"
      ? { id: checkId, words: check.message }
      : question.refusal === undefined
        ? undefined
        : { id: refusalId, words: question.refusal };
  return (
    <li className="space-y-1">
      <Button
        aria-describedby={checking ? `${sentenceId} ${checkId}` : sentenceId}
        onClick={(event) => {
          armHeldClick(event);
          question.choose(option);
        }}
        pending={checking || question.writing !== undefined}
        refused={refusal}
        tabIndex={checking || refusal !== undefined ? -1 : undefined}
      >
        {writing ? "Saving…" : label}
      </Button>
      <p className={`text-sm ${textSecondaryOnSurface}`} id={sentenceId}>
        {choiceSentence(option, question.key, question.status)}
      </p>
      {checking ? (
        <p className={`text-xs ${textMutedOnSurface}`} id={checkId}>
          Checking what this changes…
        </p>
      ) : check.state === "refused" ? (
        <p className={`text-xs ${dangerText}`} id={checkId}>
          {check.message}
        </p>
      ) : (
        <ul aria-label={`What ${label} changes`} className={`text-xs ${textSecondaryOnSurface}`}>
          {check.changed.map((entry) => (
            <li key={entry.key}>{entryText(entry)}</li>
          ))}
        </ul>
      )}
    </li>
  );
}

export function ParentStatusDialog({ question }: { question: ParentStatusQuestion }): ReactNode {
  const keepRef = useRef<HTMLButtonElement>(null);
  const refusalId = useId();
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: keepRef,
    onClose: question.close,
    open: true,
  });
  useCloseOnNavigation(true, question.close);
  const title = `Move ${question.key} to ${statusText(question.status)}?`;
  const closing = question.writing !== undefined;
  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-40 ${backdrop50}`}
        onClick={question.close}
      />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <div
          aria-label={title}
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
          <p className={`text-sm ${textSecondaryOnSurface}`}>
            A closed issue has no open issue below it. These issues stop this change:
          </p>
          <ul aria-label="Issues that stop this change" className="space-y-1 text-sm">
            {question.issues.map((issue) => (
              <li className={textPrimaryOnSurface} key={issue.key}>
                <span className="font-semibold">{issue.key}</span> {issue.title}{" "}
                <span className={textMutedOnSurface}>
                  ({issue.relation === "descendant" ? `below ${question.key}` : issue.relation},{" "}
                  {statusText(issue.status)})
                </span>
              </li>
            ))}
          </ul>
          {question.changed.length === 0 ? null : (
            <>
              <p className={`text-sm ${textSecondaryOnSurface}`}>
                Dispatch already made these changes:
              </p>
              <ul aria-label="Changes already made" className={`text-sm ${textSecondaryOnSurface}`}>
                {question.changed.map((entry) => (
                  <li key={entry.key}>{entryText(entry)}</li>
                ))}
              </ul>
            </>
          )}
          <ul aria-label="Choices" className="space-y-3">
            {question.choices.map((choice) => (
              <ChoiceRow
                choice={choice}
                key={choice.option}
                question={question}
                refusalId={refusalId}
              />
            ))}
          </ul>
          {question.refusal === undefined ? null : (
            <p className={`text-sm ${dangerText}`} id={refusalId} role="alert">
              {question.refusal}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <Button onClick={question.close} pending={closing} ref={keepRef}>
              Keep as it is
            </Button>
            <Button onClick={question.close} pending={closing}>
              Cancel
            </Button>
          </div>
        </div>
      </div>
    </>
  );
}
