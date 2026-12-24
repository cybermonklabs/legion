import { type FormEvent, type ReactNode, useEffect, useRef } from "react";

import type { IssueDetails } from "../../api/types";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { focusBorder, pageFailedText, pageHairBorder, pagePaperBg } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import type { IssueDrafts } from "../issue/useIssueDrafts";
import { HELP_LINES, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

const ON_PAGE = {
  box: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  cancel: `${pageQuietText} not-refused:hover:text-page-muted`,
  failure: pageFailedText,
  save: `${pageLineBorder} ${pagePaperBg} ${pageMutedText} not-refused:hover:text-page-ink refused:text-page-quiet`,
} as const;

export type IssueField = "parent" | "route";

export function IssueFieldForms({
  field,
  isClosed,
  issue,
  onClose,
  writes,
}: {
  field: IssueField | null;
  isClosed: boolean;
  issue: IssueDetails;
  onClose: () => void;
  writes: IssueHeaderWrites;
}): ReactNode {
  if (field === "route") {
    return (
      <RouteForm
        drafts={writes.drafts}
        isClosed={isClosed}
        onClose={onClose}
        saving={writes.updateIssue.isPending}
      />
    );
  }
  if (field === "parent") {
    return (
      <ParentForm
        drafts={writes.drafts}
        isClosed={isClosed}
        issue={issue}
        onClose={onClose}
        saving={writes.updateIssue.isPending}
      />
    );
  }
  return null;
}

export function FormActions({
  cancel,
  saveLabel,
  saving,
  waiting = false,
}: {
  cancel: () => void;
  saveLabel: string;
  saving: boolean;
  waiting?: boolean;
}): ReactNode {
  return (
    <>
      <button
        aria-disabled={saving || undefined}
        className={`min-h-11 rounded border px-2 py-1 text-sm font-medium outline-none refused:cursor-not-allowed focus-visible:ring-2 md:min-h-8 ${ON_PAGE.save} ${focusVisibleRing}`}
        onClick={(event) => {
          if (saving) event.preventDefault();
        }}
        type="submit"
        {...pageChrome}
      >
        {saveLabel}
      </button>
      <button
        aria-disabled={waiting || undefined}
        className={`min-h-11 rounded px-2 py-1 text-sm font-medium outline-none refused:cursor-not-allowed focus-visible:ring-2 md:min-h-8 ${ON_PAGE.cancel} ${focusVisibleRing}`}
        onClick={() => {
          if (!waiting) cancel();
        }}
        type="button"
        {...pageChrome}
      >
        {CONTROL_LABELS.cancel}
      </button>
    </>
  );
}

function EditorForm({
  cancel,
  children,
  onSubmit,
}: {
  cancel: () => void;
  children: ReactNode;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
}): ReactNode {
  return (
    <form
      className="flex w-full min-w-0 flex-wrap items-center gap-2"
      onKeyDown={(event) => {
        if (event.key !== "Escape") return;
        if (inputMethodKey(event)) {
          // The input method's Escape that arrives after its compositionend (Safari's keyCode 229,
          // `isComposing` false) is marked with preventDefault, so an enclosing Escape that passes
          // over a press already taken leaves it alone too, as the key registry does with every
          // input method's key (`shell/keymap.ts`), and the editor is not cancelled. A press still
          // composing is the input method's alone.
          if (!event.nativeEvent.isComposing) event.preventDefault();
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        cancel();
      }}
      onSubmit={onSubmit}
    >
      {children}
    </form>
  );
}

function RouteForm({
  drafts,
  isClosed,
  onClose,
  saving,
}: {
  drafts: IssueDrafts;
  isClosed: boolean;
  onClose: () => void;
  saving: boolean;
}): ReactNode {
  const input = useRef<HTMLInputElement>(null);
  // Focus the input once when the editor opens: the trigger button unmounts, so without this
  // focus would drop to the body and a keyboard user would have to find the form again.
  useEffect(() => {
    input.current?.focus();
  }, []);
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestRouteSubmit()) {
      onClose();
    }
  };
  const cancel = () => {
    drafts.discardRoute();
    onClose();
  };
  return (
    <EditorForm cancel={cancel} onSubmit={save}>
      {}
      <label className="sr-only" htmlFor="issue-route" {...pageChrome}>
        {PROPERTY_LABELS.route}
      </label>
      <input
        aria-describedby="issue-route-help"
        className={`w-full min-w-0 rounded-sm border px-2 py-1 text-sm outline-none focus-visible:ring-2 ${ON_PAGE.box} ${focusVisibleRing}`}
        disabled={isClosed}
        id="issue-route"
        onChange={(event) => drafts.writeRoute(event.target.value)}
        placeholder="role:legion-controller-core"
        ref={input}
        value={drafts.route}
      />
      <FormActions
        cancel={cancel}
        saveLabel={CONTROL_LABELS.save_route}
        saving={isClosed || !drafts.routeIsValid || saving}
      />
      <span
        className={drafts.routeIsValid ? "sr-only" : `text-sm ${ON_PAGE.failure}`}
        id="issue-route-help"
        {...pageChrome}
      >
        {HELP_LINES.route_shape}
      </span>
    </EditorForm>
  );
}

function ParentForm({
  drafts,
  isClosed,
  issue,
  onClose,
  saving,
}: {
  drafts: IssueDrafts;
  isClosed: boolean;
  issue: IssueDetails;
  onClose: () => void;
  saving: boolean;
}): ReactNode {
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
  }, []);
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestParentSubmit()) {
      onClose();
    }
  };
  const cancel = () => {
    drafts.discardParent();
    onClose();
  };
  return (
    <EditorForm cancel={cancel} onSubmit={save}>
      {}
      <label className="sr-only" htmlFor="issue-parent" {...pageChrome}>
        {PROPERTY_LABELS.parent}
      </label>
      <input
        aria-describedby="issue-parent-help"
        className={`w-full min-w-0 rounded-sm border px-2 py-1 text-sm outline-none focus-visible:ring-2 ${ON_PAGE.box} ${focusVisibleRing}`}
        disabled={isClosed}
        id="issue-parent"
        onChange={(event) => drafts.writeParent(event.target.value)}
        placeholder={`${issue.project}-12`}
        ref={input}
        value={drafts.parent}
      />
      <FormActions
        cancel={cancel}
        saveLabel={CONTROL_LABELS.save_parent}
        saving={isClosed || saving}
      />
      <span className="sr-only" id="issue-parent-help">
        Parent issue key, in {issue.project} or another project; leave empty to clear the parent.
      </span>
    </EditorForm>
  );
}
