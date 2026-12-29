import { Button, CONTROL_ROW, PaletteScope } from "@legion/design/ui";
import { type ComponentProps, type FormEvent, type ReactNode, useEffect, useRef } from "react";

import type { IssueDetails } from "../../api/types";
import { heldField } from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { focusBorder, pageFailedText, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { focusVisibleRing, pageInkText } from "../../theme/shell-classes";
import type { IssueDrafts } from "../issue/useIssueDrafts";
import { HELP_LINES, pageChrome, pressLine } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

const ON_PAGE = {
  box: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  failure: pageFailedText,
} as const;

export type IssueField = "parent" | "route";

const CLOSED = {
  parent: { id: "issue-parent-closed", words: STATE_LINES.closed },
  route: { id: "issue-route-closed", words: STATE_LINES.closed },
} as const;

function ClosedReason({ field }: { field: IssueField }): ReactNode {
  return (
    <span className="sr-only" id={CLOSED[field].id} {...pageChrome}>
      {CLOSED[field].words}
    </span>
  );
}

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
  refusal,
  saveLabel,
  saving,
  waiting = false,
}: {
  cancel: () => void;
  refusal?: ComponentProps<typeof Button>["refused"];
  saveLabel: string;
  saving: boolean;
  waiting?: boolean;
}): ReactNode {
  return (
    <PaletteScope name="page">
      <span className={`${CONTROL_ROW} ${pressLine}`}>
        <Button
          pending={saving}
          refused={refusal}
          type="submit"
          variant="secondary"
          {...pageChrome}
        >
          {saveLabel}
        </Button>
        <Button
          onClick={cancel}
          pending={waiting}
          refused={waiting ? ANSWER_LINES.saving_field : undefined}
          variant="ghost"
          {...pageChrome}
        >
          {CONTROL_LABELS.cancel}
        </Button>
      </span>
    </PaletteScope>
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
        aria-describedby={isClosed ? `issue-route-help ${CLOSED.route.id}` : "issue-route-help"}
        {...heldField(isClosed)}
        className={`w-full min-w-0 rounded-sm border px-2 py-1 text-sm outline-none focus-visible:ring-2 ${ON_PAGE.box} ${focusVisibleRing}`}
        id="issue-route"
        onChange={(event) => drafts.writeRoute(event.target.value)}
        placeholder="role:legion-controller-core"
        ref={input}
        value={drafts.route}
      />
      <FormActions
        cancel={cancel}
        refusal={
          isClosed
            ? CLOSED.route
            : drafts.routeIsValid
              ? undefined
              : { id: "issue-route-help", words: HELP_LINES.route_shape }
        }
        saveLabel={CONTROL_LABELS.save_route}
        saving={saving}
      />
      <span
        className={drafts.routeIsValid ? "sr-only" : `text-sm ${ON_PAGE.failure}`}
        id="issue-route-help"
        {...pageChrome}
      >
        {HELP_LINES.route_shape}
      </span>
      {isClosed ? <ClosedReason field="route" /> : null}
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
        aria-describedby={isClosed ? `issue-parent-help ${CLOSED.parent.id}` : "issue-parent-help"}
        {...heldField(isClosed)}
        className={`w-full min-w-0 rounded-sm border px-2 py-1 text-sm outline-none focus-visible:ring-2 ${ON_PAGE.box} ${focusVisibleRing}`}
        id="issue-parent"
        onChange={(event) => drafts.writeParent(event.target.value)}
        placeholder={`${issue.project}-12`}
        ref={input}
        value={drafts.parent}
      />
      <FormActions
        cancel={cancel}
        refusal={isClosed ? CLOSED.parent : undefined}
        saveLabel={CONTROL_LABELS.save_parent}
        saving={saving}
      />
      <span className="sr-only" id="issue-parent-help">
        Parent issue key, in {issue.project} or another project; leave empty to clear the parent.
      </span>
      {isClosed ? <ClosedReason field="parent" /> : null}
    </EditorForm>
  );
}
