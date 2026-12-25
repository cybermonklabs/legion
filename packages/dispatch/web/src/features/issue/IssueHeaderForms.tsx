import { type FormEvent, type ReactNode, type Ref, useCallback, useEffect, useRef } from "react";
import { Link } from "react-router-dom";

import { TruncatedText } from "../../components/TruncatedText";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../theme/classes";
import {
  borderTransparent,
  dangerText,
  focusVisibleRing,
  inputClasses,
  linkHoverText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonText,
  textMutedHoverToSecondary,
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

const saveButton = `min-h-11 rounded px-2 py-1 text-sm font-medium disabled:cursor-not-allowed md:min-h-8 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonDisabledText}`;
const cancelButton = `min-h-11 rounded border px-2 py-1 text-sm font-medium md:min-h-8 ${borderTransparent} ${textMutedHoverToSecondary}`;
const fieldBox = `w-full rounded px-2 py-1 text-sm outline-none md:w-64 ${inputClasses(true)}`;

interface HeaderFormProps {
  drafts: IssueDrafts;
  isClosed: boolean;
  onCancel: () => void;
  onSaved: () => void;
  ref?: Ref<HTMLFormElement>;
  saving: boolean;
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
}: HeaderFormProps): ReactNode {
  const input = useFocusOnOpen();
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestRouteSubmit()) onSaved();
  };
  return (
    <form className="flex flex-wrap items-center gap-2" onSubmit={save} ref={ref}>
      <input
        aria-label="Message route"
        aria-describedby={`${routeHintId} issue-route-help`}
        className={fieldBox}
        disabled={isClosed}
        id="issue-route"
        onChange={(event) => drafts.writeRoute(event.target.value)}
        onKeyDown={(event) => {
          if (inputMethodKey(event)) return;
          if (event.key === "Escape") onCancel();
        }}
        placeholder="role:legion-controller-core"
        ref={input}
        value={drafts.route}
      />
      {}
      <span className="inline-flex shrink-0 items-center gap-2">
        <button
          className={saveButton}
          disabled={isClosed || !drafts.routeIsValid || saving}
          type="submit"
        >
          Save route
        </button>
        <button className={cancelButton} onClick={onCancel} type="button">
          Cancel
        </button>
      </span>
      <span
        className={drafts.routeIsValid ? "sr-only" : `text-sm ${dangerText}`}
        id="issue-route-help"
      >
        A message route must be role:[a-z0-9-]+ or session:[0-9a-f-]{`{16,}`}.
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
}: HeaderFormProps & { project: string }): ReactNode {
  const input = useFocusOnOpen();
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    void fetch(`/api/v1/issues/${window.location.pathname.split("/")[2]}/events`, {
      headers: { "X-Control": "events-read" },
    });
    if (drafts.requestParentSubmit()) onSaved();
  };
  return (
    <form className="flex flex-wrap items-center gap-2" onSubmit={save} ref={ref}>
      <label className="sr-only" htmlFor="issue-parent">
        Parent
      </label>
      <input
        aria-describedby="issue-parent-help"
        className={fieldBox}
        disabled={isClosed}
        id="issue-parent"
        onChange={(event) => drafts.writeParent(event.target.value)}
        onKeyDown={(event) => {
          if (inputMethodKey(event)) return;
          if (event.key === "Escape") onCancel();
        }}
        placeholder={`${project}-12`}
        ref={input}
        value={drafts.parent}
      />
      <span className="inline-flex shrink-0 items-center gap-2">
        <button className={saveButton} disabled={isClosed || saving} type="submit">
          Save parent
        </button>
        <button className={cancelButton} onClick={onCancel} type="button">
          Cancel
        </button>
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
          control={routeButton}
          kind="control"
          sessionId={routeSession}
          storedTitle={undefined}
        />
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
      <button
        aria-label={parent === null ? "None, set parent issue" : "Edit parent issue"}
        className={`inline-flex min-h-11 shrink-0 items-center rounded-full px-3 py-2 text-left text-sm outline-none focus-visible:ring-2 xl:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`}
        disabled={form.isClosed}
        onClick={() => onEditingChange(true)}
        ref={handOff.opener}
        type="button"
      >
        {parent === null ? "None" : "Edit"}
      </button>
    </span>
  );
}
