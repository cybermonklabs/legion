import { Button } from "@legion/design/components/Button";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { useCloseOnNavigation } from "@legion/design/hooks/useCloseOnNavigation";
import { textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  dangerText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { type ReactNode, useId, useRef } from "react";
import type { StatusChangeEntry } from "../../../api/types";
import { IN_WORK_STATUSES, statusText } from "../../project/board-model";
import type {
  ParentStatusChoice,
  ParentStatusOption,
  ParentStatusQuestion,
} from "./useParentStatusMove";

/** What each choice's button says. */
const CHOICE_LABELS: Readonly<Record<ParentStatusOption, string>> = {
  include_children: "Move them with it",
  include_parent: "Move the parents into work too",
  unlink_children: "Unlink them",
};

/** What each choice does, in a sentence under its button. Move them with it moves only the open
 *  issues whose status is in another group than `status` (not started, in work, done): an open
 *  issue is either not started or in work. */
function choiceSentence(option: ParentStatusOption, key: string, status: string): string {
  switch (option) {
    case "include_children": {
      const which =
        status === "done"
          ? ""
          : IN_WORK_STATUSES.has(status)
            ? " that is not in work"
            : " that is in work";
      return `Dispatch moves each open issue under ${key}${which} to ${statusText(status)} too.`;
    }
    case "unlink_children":
      return `Dispatch removes ${key} as the parent of each open child. Each child keeps its status.`;
    case "include_parent":
      return `Dispatch moves each parent of ${key} that is not in work to ${statusText("in_progress")}.`;
  }
}

/** One issue as a status change leaves it: its status, and its parent or none. */
function entryText(entry: StatusChangeEntry): string {
  const parent = entry.parent === null ? "no parent" : `under ${entry.parent}`;
  return `${entry.key}: ${statusText(entry.status)}, ${parent}`;
}

function ChoiceRow({
  choice,
  question,
}: {
  choice: ParentStatusChoice;
  question: ParentStatusQuestion;
}): ReactNode {
  const sentenceId = useId();
  const { check, option } = choice;
  const label = CHOICE_LABELS[option];
  const writing = question.writing === option;
  return (
    <li className="space-y-1">
      <Button
        aria-describedby={sentenceId}
        className="min-h-11 px-3 py-2"
        disabled={
          check.state !== "ready" ||
          question.writing !== undefined ||
          question.refusal !== undefined
        }
        onClick={() => question.choose(option)}
        type="button"
      >
        {writing ? "Saving…" : label}
      </Button>
      <p className={`type-body ${textSecondaryOnSurface}`} id={sentenceId}>
        {choiceSentence(option, question.key, question.status)}
      </p>
      {check.state === "checking" ? (
        <p className={`type-meta ${textMutedOnSurface}`}>Checking what this changes…</p>
      ) : check.state === "refused" ? (
        <p className={`type-meta ${dangerText}`}>{check.message}</p>
      ) : (
        <ul aria-label={`What ${label} changes`} className={`type-meta ${textSecondaryOnSurface}`}>
          {check.changed.map((entry) => (
            <li key={entry.key}>{entryText(entry)}</li>
          ))}
        </ul>
      )}
    </li>
  );
}

/**
 * The question a status write asks when Dispatch's rule would refuse it (R24): the foundation
 * dialog traps focus, closes on Escape and gives focus back to the invoking control. A navigation
 * closes it too, as Keep as it is does
 * (`useCloseOnNavigation`). It names the issues that hold the write, offers each choice those
 * issues allow with what its dry run says it changes, and "Keep as it is" and Cancel, which write
 * nothing. A choice is pressed only once its dry run has answered.
 */
export function ParentStatusDialog({ question }: { question: ParentStatusQuestion }): ReactNode {
  const keepRef = useRef<HTMLButtonElement>(null);
  useCloseOnNavigation(true, question.close);
  const title = `Move ${question.key} to ${statusText(question.status)}?`;
  const closing = question.writing !== undefined;
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) question.close();
      }}
    >
      <DialogPopup
        aria-label={title}
        initialFocus={keepRef}
        className="max-h-dvh w-full max-w-lg overflow-y-auto"
      >
        <h2 className={`type-body font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
        <p className={`type-body ${textSecondaryOnSurface}`}>
          A parent is done only when each child is done. While a child is in work, its parent is in
          work too. These issues stop this change:
        </p>
        <ul aria-label="Issues that stop this change" className="space-y-1 type-body">
          {question.issues.map((issue) => (
            <li className={textPrimaryOnSurface} key={issue.key}>
              <span className="font-semibold">{issue.key}</span> {issue.title}{" "}
              <span className={textMutedOnSurface}>
                ({issue.relation}, {statusText(issue.status)})
              </span>
            </li>
          ))}
        </ul>
        {question.changed.length === 0 ? null : (
          <>
            <p className={`type-body ${textSecondaryOnSurface}`}>
              Dispatch already made these changes:
            </p>
            <ul aria-label="Changes already made" className={`type-body ${textSecondaryOnSurface}`}>
              {question.changed.map((entry) => (
                <li key={entry.key}>{entryText(entry)}</li>
              ))}
            </ul>
          </>
        )}
        <ul aria-label="Choices" className="space-y-3">
          {question.choices.map((choice) => (
            <ChoiceRow choice={choice} key={choice.option} question={question} />
          ))}
        </ul>
        {question.refusal === undefined ? null : (
          <p className={`type-body ${dangerText}`} role="alert">
            {question.refusal}
          </p>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button
            className="min-h-11 px-3 py-2"
            disabled={closing}
            onClick={question.close}
            ref={keepRef}
            type="button"
          >
            Keep as it is
          </Button>
          <Button className="min-h-11 px-3 py-2" disabled={closing} onClick={question.close}>
            Cancel
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
