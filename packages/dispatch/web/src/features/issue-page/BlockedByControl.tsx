import type { ReactNode, RefObject } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { pageFailedText, pageField, pageHeaderControl } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { useBlockedByEditor } from "../issue/blocked-by-editor";
import type { BlockedByWrite } from "../issue/useIssueBlockedBy";
import { buildIssuePath } from "../refs/page-routes";
import { blockedByControlName } from "./details-names";
import { FormActions } from "./IssueFieldForms";
import { authorText, HELP_LINES, pageChrome } from "./page-structure";
import { ANSWER_LINES, BLOCKED_BY_REFUSALS, CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";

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
  const isClosed = issue.closed_at !== null;
  const { blockers, close, control, editorLeft, input, open, row, save } = useBlockedByEditor({
    draft,
    editing,
    fallback: focusFallback,
    issue,
    onDraft,
    onEditing,
    write,
  });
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
            if (event.key !== "Escape") return;
            if (inputMethodKey(event)) {
              if (!event.nativeEvent.isComposing) event.preventDefault();
              return;
            }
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
