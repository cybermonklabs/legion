import { Button, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, type Ref, useCallback, useEffect, useRef } from "react";
import { Link } from "react-router-dom";

import { ARM_ON_PRESS } from "../../components/focus-place";
import { closedField, refusedFor } from "../../components/held-press";
import { TruncatedText } from "../../components/TruncatedText";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import type { IssueDrafts } from "./useIssueDrafts";

export const routeHint =
  "New asks, comments, and messages on this issue wake this agent or role; replies inside a thread reach their participants directly. It is where messages go, not who is working the issue — that is the claim.";
export const routeHintId = "issue-route-hint";

const ROUTE_RULE = "A message route must be role:[a-z0-9-]+ or session:[0-9a-f-]{16,}.";
const CLOSED_ISSUE_ROUTE_REFUSAL = "This issue is closed. Reopen it to change the message route.";
const CLOSED_ISSUE_PARENT_REFUSAL = "This issue is closed. Reopen it to change the parent.";
const FORM_ROW = "flex flex-wrap items-center gap-2 md:any-pointer-coarse:gap-4";
const FIELD_WIDTH = "w-full min-w-0 md:w-64";

interface HeaderFormProps {
  drafts: IssueDrafts;
  isClosed: boolean;
  onCancel: () => void;
  onSaved: () => void;
  ref?: Ref<HTMLFormElement>;
  saving: boolean;
  writing: boolean;
}

function useFocusOnOpen() {
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
  }, []);
  return input;
}

function useEditorHandOff(
  onEditingChange: (editing: boolean) => void,
  onCancel: () => void
): {
  formRef: Ref<HTMLFormElement>;
  onCancel: () => void;
  onSaved: () => void;
  opener: Ref<HTMLButtonElement>;
} {
  const opener = useRef<HTMLButtonElement>(null);
  const pressed = useRef(false);
  const formLeft = useFormFocusHandOff(() => (pressed.current ? opener.current : null));
  const formRef = useCallback(
    (form: HTMLFormElement | null) => {
      if (form !== null) pressed.current = false;
      return formLeft(form);
    },
    [formLeft]
  );
  return {
    formRef,
    onCancel: () => {
      pressed.current = true;
      onCancel();
    },
    onSaved: () => {
      pressed.current = true;
      onEditingChange(false);
    },
    opener,
  };
}

export function IssueRouteForm({
  drafts,
  isClosed,
  onCancel,
  onSaved,
  ref,
  saving,
  writing,
}: HeaderFormProps): ReactNode {
  const input = useFocusOnOpen();
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestRouteSubmit()) onSaved();
  };
  const refusal = isClosed
    ? CLOSED_ISSUE_ROUTE_REFUSAL
    : drafts.routeIsValid
      ? undefined
      : { id: "issue-route-help", words: ROUTE_RULE };
  return (
    <form {...ARM_ON_PRESS} className={FORM_ROW} onSubmit={save} ref={ref}>
      <div className={FIELD_WIDTH}>
        <Field describedBy={`${routeHintId} issue-route-help`} label="Message route" labelHidden>
          <Input
            {...closedField(isClosed)}
            onChange={(event) => drafts.writeRoute(event.target.value)}
            onKeyDown={(event) => {
              if (inputMethodKey(event)) return;
              if (event.key === "Escape") onCancel();
            }}
            placeholder="role:legion-controller-core"
            ref={input}
            value={drafts.route}
          />
        </Field>
      </div>
      {}
      <span className="inline-flex shrink-0 items-center gap-2">
        <Button pending={saving} {...refusedFor(refusal)} type="submit">
          {writing ? "Saving route…" : "Save route"}
        </Button>
        <Button onClick={onCancel} variant="ghost">
          Cancel
        </Button>
      </span>
      <span
        className={drafts.routeIsValid ? "sr-only" : `text-sm ${dangerText}`}
        id="issue-route-help"
      >
        {ROUTE_RULE}
      </span>
    </form>
  );
}

export function IssueParentForm({
  drafts,
  isClosed,
  onCancel,
  onSaved,
  project,
  ref,
  saving,
  writing,
}: HeaderFormProps & { project: string }): ReactNode {
  const input = useFocusOnOpen();
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestParentSubmit()) onSaved();
  };
  const refusal = isClosed ? CLOSED_ISSUE_PARENT_REFUSAL : undefined;
  return (
    <form {...ARM_ON_PRESS} className={FORM_ROW} onSubmit={save} ref={ref}>
      <div className={FIELD_WIDTH}>
        <Field describedBy="issue-parent-help" label="Parent" labelHidden>
          <Input
            {...closedField(isClosed)}
            onChange={(event) => drafts.writeParent(event.target.value)}
            onKeyDown={(event) => {
              if (inputMethodKey(event)) return;
              if (event.key === "Escape") onCancel();
            }}
            placeholder={`${project}-12`}
            ref={input}
            value={drafts.parent}
          />
        </Field>
      </div>
      <span className="inline-flex shrink-0 items-center gap-2">
        <Button pending={saving} {...refusedFor(refusal)} type="submit">
          {writing ? "Saving parent…" : "Save parent"}
        </Button>
        <Button onClick={onCancel} variant="ghost">
          Cancel
        </Button>
      </span>
      <span className="sr-only" id="issue-parent-help">
        Parent issue key, in {project} or another project; leave empty to clear the parent.
      </span>
    </form>
  );
}

interface DetailsEditorProps extends Omit<HeaderFormProps, "onSaved" | "ref"> {
  editing: boolean;
  onEditingChange: (editing: boolean) => void;
}

export function IssueRouteDetails({
  editing,
  onEditingChange,
  ...form
}: DetailsEditorProps): ReactNode {
  const { drafts, isClosed } = form;
  const agentText = useAgentText(drafts.route);
  const handOff = useEditorHandOff(onEditingChange, form.onCancel);
  const routeSession = sessionOfAddress(drafts.route);
  const routeLabel = `Messages default to ${
    drafts.route === ""
      ? "no route"
      : routeSession === undefined
        ? drafts.route
        : agentText.sessionText(routeSession, undefined)
  }`;
  const routeButton = (name: ReactNode) => (
    <button
      aria-describedby={routeHintId}
      aria-label={routeLabel}
      className={`inline-flex min-h-11 min-w-0 max-w-full items-center truncate rounded-full px-3 py-2 text-left text-sm outline-none focus-visible:ring-2 xl:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`}
      disabled={isClosed}
      onClick={() => onEditingChange(true)}
      ref={handOff.opener}
      title={drafts.route === "" ? undefined : drafts.route}
      type="button"
    >
      <TruncatedText>{name}</TruncatedText>
    </button>
  );
  return (
    <>
      {editing ? (
        <IssueRouteForm
          {...form}
          onCancel={handOff.onCancel}
          onSaved={handOff.onSaved}
          ref={handOff.formRef}
        />
      ) : routeSession === undefined ? (
        routeButton(drafts.route === "" ? "No route" : drafts.route)
      ) : (
        <AgentName
          className="inline-flex min-w-0 max-w-full items-center"
          kind="control"
          sessionId={routeSession}
          storedTitle={undefined}
        >
          {routeButton}
        </AgentName>
      )}
      <p className={`mt-1 text-xs ${textMutedOnSurface}`} id={routeHintId}>
        {routeHint}
      </p>
    </>
  );
}

export function IssueParentDetails({
  editing,
  onEditingChange,
  parent,
  project,
  ...form
}: DetailsEditorProps & { parent: string | null; project: string }): ReactNode {
  const handOff = useEditorHandOff(onEditingChange, form.onCancel);
  const refusal = form.isClosed ? CLOSED_ISSUE_PARENT_REFUSAL : undefined;
  if (editing) {
    return (
      <IssueParentForm
        {...form}
        onCancel={handOff.onCancel}
        onSaved={handOff.onSaved}
        project={project}
        ref={handOff.formRef}
      />
    );
  }
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-2">
      {parent === null ? null : (
        <Link
          className={`dispatch-inline-link underline ${linkText} ${linkHoverText}`}
          to={buildIssuePath({ key: parent, kind: "issue" })}
        >
          {parent}
        </Link>
      )}
      <Button
        aria-label={parent === null ? "None, set parent issue" : "Edit parent issue"}
        onClick={() => onEditingChange(true)}
        ref={handOff.opener}
        {...refusedFor(refusal)}
      >
        {parent === null ? "None" : "Edit"}
      </Button>
    </span>
  );
}
