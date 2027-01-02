import type { IssueDetails } from "@legion/contracts";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { type FormEvent, type ReactNode, type RefObject, useEffect, useRef } from "react";
import { Link } from "react-router-dom";
import { heldField } from "../../components/held-press";
import { StatusGlyph } from "../../components/list/status";
import { ListMoreControl } from "../../components/ShowMore";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { statusText } from "../../lib/issue-status";
import { pageFailedText } from "../../theme/classes";
import { linkText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { NoValue, useGroupListPages } from "./details-leaves";
import { blockedByControlName } from "./details-names";
import { FormActions, formHelp } from "./IssueFieldForms";
import { neededIssues } from "./needed-issues";
import { PageField } from "./PageField";
import { authorText, HELP_LINES, pageChrome } from "./page-structure";
import { ANSWER_LINES, BLOCKED_BY_REFUSALS, CONTROL_LABELS } from "./page-words";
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
  statusOf,
  titleOf,
  write,
}: {
  draft: string;
  editing: boolean;
  focusFallback?: RefObject<HTMLElement | null>;
  issue: IssueDetails;
  onDraft: (draft: string) => void;
  onEditing: (editing: boolean) => void;
  statusOf: (key: string) => string | undefined;
  titleOf: (key: string) => string | undefined;
  write: BlockedByWrite;
}): ReactNode {
  const blockers = neededIssues(issue);
  const input = useRef<HTMLInputElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLDivElement>(null);
  const pages = useGroupListPages<HTMLDivElement>();
  const isClosed = issue.closed_at !== null;
  const closedId = isClosed ? "issue-blocked-by-closed" : undefined;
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
          <NoValue />
        ) : (
          <div className="contents" ref={pages.list}>
            {blockers.slice(0, pages.drawn).map((key) => (
              <IssueLine issueKey={key} key={key} status={statusOf(key)} title={titleOf(key)} />
            ))}
            <ListMoreControl more={pages.more(blockers.length)} />
          </div>
        )}
        {isClosed || editing ? null : (
          <PaletteScope name="page">
            <TextButton
              aria-label={blockedByControlName(issue.key, blockers.length)}
              onClick={open}
              ref={control}
              {...pageChrome}
            >
              {blockers.length === 0 ? CONTROL_LABELS.add : CONTROL_LABELS.edit}
            </TextButton>
          </PaletteScope>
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
          <PageField
            {...heldField(isClosed)}
            describedBy={formHelp("issue-blocked-by-help", closedId)}
            label={`Issues ${issue.key} waits on`}
            onChange={(event) => onDraft(event.target.value)}
            placeholder={`${issue.project}-12 ${issue.project}-13`}
            ref={input}
            value={draft}
          />
          <FormActions
            cancel={close}
            closedId={closedId}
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
  status,
  title,
}: {
  issueKey: string;
  status: string | undefined;
  title: string | undefined;
}): ReactNode {
  return (
    <span className="block w-full min-w-0 [overflow-wrap:anywhere]" data-issue-line={issueKey}>
      {status === undefined ? null : (
        <span className="mr-1 inline-flex align-[-2px]">
          <StatusGlyph status={status} testId={false} />
        </span>
      )}
      <Link
        className={`dispatch-inline-link mr-2 font-semibold ${linkText}`}
        to={buildIssuePath({ key: issueKey, kind: "issue" })}
        {...authorText}
      >
        {issueKey}
      </Link>
      {status === undefined ? null : (
        <span aria-hidden="true" className={`mr-2 text-xs ${pageQuietText}`} {...pageChrome}>
          {statusText(status)}
        </span>
      )}
      {title === undefined || title === "" ? null : <span {...authorText}>{title}</span>}
    </span>
  );
}
