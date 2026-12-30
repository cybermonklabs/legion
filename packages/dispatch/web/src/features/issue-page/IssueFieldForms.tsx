import { Button, CONTROL_WRAP, PaletteScope } from "@legion/design/ui";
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

type Refusal = ComponentProps<typeof Button>["refused"];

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
  if (field === null) return null;
  const { isPending, variables } = writes.updateIssue;
  const saving = isPending && variables?.input[field] !== undefined;
  const form = {
    closedId: isClosed ? "issue-editor-closed" : undefined,
    drafts: writes.drafts,
    onClose,
    refusal: isPending && !saving ? STATE_LINES.other_change_saving : undefined,
    saving,
  };
  return field === "route" ? <RouteForm {...form} /> : <ParentForm {...form} issue={issue} />;
}

export function formBox(helpId: string, closedId: string | undefined) {
  return {
    "aria-describedby": closedId === undefined ? helpId : `${helpId} ${closedId}`,
    ...heldField(closedId !== undefined),
  };
}

export function FormActions({
  cancel,
  closedId,
  refusal,
  saveLabel,
  saving,
  waiting = false,
}: {
  cancel: () => void;
  closedId?: string;
  refusal?: Refusal;
  saveLabel: string;
  saving: boolean;
  waiting?: boolean;
}): ReactNode {
  const closed = closedId === undefined ? undefined : { id: closedId, words: STATE_LINES.closed };
  return (
    <PaletteScope name="page">
      <span className={`${CONTROL_WRAP} ${pressLine}`}>
        <Button
          pending={saving}
          refused={closed ?? refusal}
          type="submit"
          variant="secondary"
          wrap
          {...pageChrome}
        >
          {saveLabel}
        </Button>
        <Button
          onClick={cancel}
          pending={waiting}
          refused={waiting ? ANSWER_LINES.saving_field : undefined}
          variant="ghost"
          wrap
          {...pageChrome}
        >
          {CONTROL_LABELS.cancel}
        </Button>
        {closed === undefined ? null : (
          <span className="sr-only" id={closed.id} {...pageChrome}>
            {closed.words}
          </span>
        )}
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
  closedId,
  drafts,
  onClose,
  refusal,
  saving,
}: {
  closedId: string | undefined;
  drafts: IssueDrafts;
  onClose: () => void;
  refusal: Refusal;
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
        {...formBox("issue-route-help", closedId)}
        className={`w-full min-w-0 rounded-sm border px-2 py-1 text-sm outline-none focus-visible:ring-2 ${ON_PAGE.box} ${focusVisibleRing}`}
        id="issue-route"
        onChange={(event) => drafts.writeRoute(event.target.value)}
        placeholder="role:legion-controller-core"
        ref={input}
        tabIndex={closedId === undefined ? undefined : -1}
        value={drafts.route}
      />
      <FormActions
        cancel={cancel}
        closedId={closedId}
        refusal={
          refusal ??
          (drafts.routeIsValid
            ? undefined
            : { id: "issue-route-help", words: HELP_LINES.route_shape })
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
    </EditorForm>
  );
}

function ParentForm({
  closedId,
  drafts,
  issue,
  onClose,
  refusal,
  saving,
}: {
  closedId: string | undefined;
  drafts: IssueDrafts;
  issue: IssueDetails;
  onClose: () => void;
  refusal: Refusal;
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
        {...formBox("issue-parent-help", closedId)}
        className={`w-full min-w-0 rounded-sm border px-2 py-1 text-sm outline-none focus-visible:ring-2 ${ON_PAGE.box} ${focusVisibleRing}`}
        id="issue-parent"
        onChange={(event) => drafts.writeParent(event.target.value)}
        placeholder={`${issue.project}-12`}
        ref={input}
        tabIndex={closedId === undefined ? undefined : -1}
        value={drafts.parent}
      />
      <FormActions
        cancel={cancel}
        closedId={closedId}
        refusal={refusal}
        saveLabel={CONTROL_LABELS.save_parent}
        saving={saving}
      />
      <span className="sr-only" id="issue-parent-help">
        Parent issue key, in {issue.project} or another project; leave empty to clear the parent.
      </span>
    </EditorForm>
  );
}
