import { type FormEvent, type ReactNode, type RefObject, useEffect, useRef } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { pageFailedText, pageField, pageHeaderControl } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { blockedByControlName } from "./details-names";
import { FormActions } from "./IssueFieldForms";
import { authorText, HELP_LINES, pageChrome } from "./page-structure";
import { ANSWER_LINES, BLOCKED_BY_REFUSALS, CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";
import { firstUsable } from "./usable-control";
import type { BlockedByWrite } from "./useIssueBlockedBy";

function issueKeysIn(value: string): readonly string[] {
  const keys = value
    .split(/[\s,]+/u)
    .map((key) => key.toUpperCase())
    .filter((key) => key !== "");
  return [...new Set(keys)];
}

export function BlockedByControl({
  draft,
  editing,
  focusFallback,
  issue,
  onDraft,
  onEditing,
  titleOf,
  write,
}: {
  draft: string;
  editing: boolean;
  focusFallback?: RefObject<HTMLElement | null>;
  issue: IssueDetails;
  onDraft: (draft: string) => void;
  onEditing: (editing: boolean) => void;
  titleOf: (key: string) => string | undefined;
  write: BlockedByWrite;
}): ReactNode {
  const blockers = issue.blocked_by ?? [];
  const input = useRef<HTMLInputElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLDivElement>(null);
  const isClosed = issue.closed_at !== null;
  useEffect(() => {
    if (editing) input.current?.focus();
  }, [editing]);
  const editorLeft = useFormFocusHandOff(() =>
    firstUsable(
      control.current,
      row.current?.querySelector<HTMLElement>("a[href]"),
      focusFallback?.current
    )
  );
  const open = () => {
    write.forgetRefusal();
    onDraft(blockers.join(" "));
    onEditing(true);
  };
  const close = () => {
    if (!write.pending) onEditing(false);
  };
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    write.save(issueKeysIn(draft));
  };
  return (
    <div className={`flex w-full min-w-0 flex-col gap-1 text-sm ${pageInkText}`} ref={row}>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        {blockers.length === 0 ? (
          <span className={pageQuietText} {...pageChrome}>
            {CONTROL_LABELS.none}
          </span>
        ) : (
          blockers.map((key) => <IssueLine issueKey={key} key={key} title={titleOf(key)} />)
        )}
        {isClosed || editing ? null : (
          <button
            aria-label={blockedByControlName(issue.key, blockers.length)}
            className={pageHeaderControl}
            onClick={open}
            ref={control}
            type="button"
            {...pageChrome}
          >
            {blockers.length === 0 ? CONTROL_LABELS.add : CONTROL_LABELS.edit}
          </button>
        )}
      </div>
      {editing ? (
        <form
          className="flex min-w-0 flex-wrap items-center gap-2"
          onKeyDown={(event) => {
            // A press that ends an IME composition gives up what the reader was composing, not
            // the editor: the form leaves it alone, unmarked, as the key registry does.
            // Safari's press that ends it, after its compositionend, is the exception: the guard
            // below marks it, so no enclosing Escape takes it either.
            if (event.key !== "Escape") return;
            if (inputMethodKey(event)) {
              // The input method's Escape that arrives after its compositionend (Safari's keyCode
              // 229, `isComposing` false) is marked with preventDefault, so an enclosing Escape that
              // passes over a press already taken leaves it alone too, as the key registry does
              // with every input method's key (`shell/keymap.ts`), and the form is not cancelled.
              // A press still composing is the input method's alone.
              if (!event.nativeEvent.isComposing) event.preventDefault();
              return;
            }
            // Escape anywhere in the editor, its box, its Save or its Cancel, is Cancel's, and is
            // held as Cancel is while the save is out. It is marked taken: the page's own Escape,
            // which closes Details and the phone's Details sheet with it, passes over a press a
            // control has taken (`shell/keymap.ts`, `useDialog.ts`).
            event.preventDefault();
            close();
          }}
          onSubmit={save}
          ref={editorLeft}
        >
          <input
            aria-describedby="issue-blocked-by-help"
            aria-label={`Issues ${issue.key} waits on`}
            className={`w-full rounded-[7px] border px-2 py-1 text-sm outline-none ${pageField}`}
            onChange={(event) => onDraft(event.target.value)}
            placeholder={`${issue.project}-12 ${issue.project}-13`}
            ref={input}
            value={draft}
          />
          <FormActions
            cancel={close}
            saveLabel={write.pending ? ANSWER_LINES.saving_field : CONTROL_LABELS.save_blocked_by}
            saving={write.pending}
            waiting={write.pending}
          />
          {}
          <span className="sr-only" id="issue-blocked-by-help" {...pageChrome}>
            {HELP_LINES.blocked_by}
          </span>
          {}
          {write.unansweredLine !== undefined ? (
            <span className={`basis-full text-sm ${pageFailedText}`} role="alert" {...pageChrome}>
              {write.unansweredLine}
            </span>
          ) : write.error === undefined ? null : typeof write.error === "string" ? (
            <span className={`basis-full text-sm ${pageFailedText}`} role="alert" {...authorText}>
              {write.error}
            </span>
          ) : (
            <span className={`basis-full text-sm ${pageFailedText}`} role="alert" {...pageChrome}>
              {BLOCKED_BY_REFUSALS[write.error.words].before}
              {write.error.key === undefined ? null : (
                <span {...authorText}>{write.error.key}</span>
              )}
              {BLOCKED_BY_REFUSALS[write.error.words].after}
            </span>
          )}
        </form>
      ) : null}
    </div>
  );
}

export function IssueLine({
  issueKey,
  title,
}: {
  issueKey: string;
  title: string | undefined;
}): ReactNode {
  return (
    <span className="block w-full min-w-0 [overflow-wrap:anywhere]">
      <Link
        className={`dispatch-inline-link mr-1.5 font-semibold ${ROW_LINK} ${pageInkText}`}
        to={buildIssuePath({ key: issueKey, kind: "issue" })}
        {...authorText}
      >
        {issueKey}
      </Link>
      {title === undefined || title === "" ? null : <span {...authorText}>{title}</span>}
    </span>
  );
}
