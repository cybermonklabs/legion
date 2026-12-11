import { useQuery } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, type Ref, useCallback, useEffect, useRef } from "react";

import { issueQuery } from "../../api/queries";
import { TruncatedText } from "../../components/TruncatedText";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  surfaceMutedHoverBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderTransparent,
  dangerText,
  focusVisibleRing,
  inputClasses,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonText,
  textMutedHoverToSecondary,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import { EVENT_FRESH } from "../refs/reference-target";
import { IssueKeyLine } from "./BlockedByControl";
import { closesOnEscape } from "./closes-on-escape";
import type { IssueDrafts } from "./useIssueDrafts";

/** What the issue's message route is, said for a screen reader under the sidebar's Messages go
 *  to row (`IssueRouteDetails`), with the id `routeHintId`, which the route's control and its
 *  editor each name. */
export const routeHint =
  "New asks, comments, and messages on this issue wake this agent or role; replies inside a thread reach their participants directly. It is where messages go, not who is working the issue — that is the claim.";
export const routeHintId = "issue-route-hint";

const saveButtonBox =
  "min-h-11 rounded px-2 py-1 text-sm font-medium disabled:cursor-not-allowed md:min-h-8";
const cancelButtonBox = "min-h-11 rounded border px-2 py-1 text-sm font-medium md:min-h-8";
const fieldBoxLayout = "w-full rounded px-2 py-1 text-sm outline-none md:w-64";
const saveButton = `${saveButtonBox} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonDisabledText}`;
const cancelButton = `${cancelButtonBox} ${borderTransparent} ${textMutedHoverToSecondary}`;
const fieldBox = `${fieldBoxLayout} ${inputClasses(true)}`;

/** Inside `NoTooltips`, the editors use the page's box, quiet actions and failed red. Each
 *  text/ground pair is registered in `CONTRAST_CHECKS`, including Save's refused state. */
const ON_PAGE = {
  box: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  cancel: `${pageQuietText} not-refused:hover:text-page-muted`,
  failure: pageFailedText,
  save: `${pageLineBorder} ${pagePaperBg} ${pageMutedText} not-refused:hover:text-page-ink refused:text-page-quiet`,
} as const;

const pageSaveButton = `${saveButtonBox} ${ON_PAGE.save}`;
/** The page's Cancel is its quiet words alone, with no border: a transparent one would put a raw
 *  colour (`borderTransparent`) among the page's. */
const pageCancelButtonBox = "min-h-11 rounded px-2 py-1 text-sm font-medium md:min-h-8";
const pageCancelButton = `${pageCancelButtonBox} ${ON_PAGE.cancel}`;
const pageFieldBox = `${fieldBoxLayout} ${ON_PAGE.box}`;

interface HeaderFormProps {
  drafts: IssueDrafts;
  isClosed: boolean;
  /** Gives the edit up and closes the editor: its Cancel and its Escape. */
  onCancel: () => void;
  /** Closes the editor after a save that was sent or queued. */
  onSaved: () => void;
  /** The form, for the hand-off of the editor's opener once a save closes it
   *  (`useSavedEditorHandOff`). */
  ref?: Ref<HTMLFormElement>;
  /** Whether the header's issue write is out, which holds Save. */
  saving: boolean;
}

/**
 * The input an editor opens on: the control that opened it unmounts with the press, so without
 * this the focus would drop to the body and a keyboard reader would have to find the form again.
 */
function useFocusOnOpen() {
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
  }, []);
  return input;
}

/**
 * The focus of an editor of the sidebar that the reader closes. Save route or Save parent, Enter
 * in the editor's field, Cancel and Escape each take the form away with the focus inside it, and
 * the close draws the control that opened the editor again in its place: that control takes the
 * focus (`useFormFocusHandOff`), so a keyboard reader goes on from the row they were in rather than
 * from the page's body. Only a close the reader made hands it on: a close made elsewhere - the
 * issue closing under them, a read answering - leaves the focus where it fell, which is the
 * page's body, and the sidebar's own rule then answers for it
 * (`IssueSidebarGroups`'s `leftEditor`). Answers the ref of the form, the ref of the control
 * that opens the editor, the editor's `onSaved`, and `closing`, which wraps the caller's Cancel.
 */
function useSavedEditorHandOff(onEditingChange: (editing: boolean) => void): {
  closing: (close: () => void) => () => void;
  formRef: Ref<HTMLFormElement>;
  onSaved: () => void;
  opener: Ref<HTMLButtonElement>;
} {
  const opener = useRef<HTMLButtonElement>(null);
  const byReader = useRef(false);
  // The opener is read once the close is drawn, which is when it is on the page again.
  const formLeft = useFormFocusHandOff(() => (byReader.current ? opener.current : null));
  // Each editor starts with no reader close noted. The stable ref runs once per mounted form.
  const formRef = useCallback(
    (form: HTMLFormElement | null) => {
      if (form !== null) byReader.current = false;
      return formLeft(form);
    },
    [formLeft]
  );
  const onSaved = () => {
    byReader.current = true;
    onEditingChange(false);
  };
  const closing = (close: () => void) => () => {
    byReader.current = true;
    close();
  };
  return { closing, formRef, onSaved, opener };
}

/**
 * The editor of the issue's message route. Its groups, in this order, wrapping whole: the route's
 * field, then Save route and Cancel, then the line that says why a route is refused, drawn only
 * while the draft is no route.
 */
export function IssueRouteForm({
  drafts,
  isClosed,
  onCancel,
  onSaved,
  ref,
  saving,
}: HeaderFormProps): ReactNode {
  const page = usePageWords();
  const input = useFocusOnOpen();
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestRouteSubmit()) onSaved();
  };
  return (
    // Escape anywhere in the editor is the editor's - in the box, on Save, on Cancel - so the
    // page's own Escape, which closes the phone's Details sheet, never takes it (`useDialog.ts`).
    <form
      className="flex flex-wrap items-center gap-2"
      onKeyDown={closesOnEscape(onCancel)}
      onSubmit={save}
      ref={ref}
    >
      <input
        // Inside `NoTooltips` the box is named by the row it stands in, as the new issue page
        // names it ("Messages go to", the design's 11.4: "Its new name says what it does, which
        // the old one did not"); on today's page it keeps `main`'s name.
        aria-label={page?.PROPERTY_LABELS.route ?? "Message route"}
        aria-describedby={`${routeHintId} issue-route-help`}
        className={page === null ? fieldBox : pageFieldBox}
        disabled={isClosed}
        id="issue-route"
        onChange={(event) => drafts.writeRoute(event.target.value)}
        placeholder="role:legion-controller-core"
        ref={input}
        value={drafts.route}
      />
      {/* Save and Cancel are one group: the form wraps it whole onto the next line. */}
      <span className="inline-flex shrink-0 items-center gap-2">
        <button
          className={page === null ? saveButton : pageSaveButton}
          disabled={isClosed || !drafts.routeIsValid || saving}
          type="submit"
        >
          Save route
        </button>
        <button
          className={page === null ? cancelButton : pageCancelButton}
          onClick={onCancel}
          type="button"
        >
          Cancel
        </button>
      </span>
      <span
        className={
          drafts.routeIsValid
            ? "sr-only"
            : `text-sm ${page === null ? dangerText : ON_PAGE.failure}`
        }
        id="issue-route-help"
      >
        A message route must be role:[a-z0-9-]+ or session:[0-9a-f-]{`{16,}`}.
      </span>
    </form>
  );
}

/**
 * The editor of the issue's parent, a key in `project` or in another project. Its groups, in this
 * order, wrapping whole: the key's field, then Save parent and Cancel.
 */
export function IssueParentForm({
  drafts,
  isClosed,
  onCancel,
  onSaved,
  project,
  ref,
  saving,
}: HeaderFormProps & { project: string }): ReactNode {
  const page = usePageWords();
  const input = useFocusOnOpen();
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (drafts.requestParentSubmit()) onSaved();
  };
  return (
    // Escape anywhere in the editor is the editor's - in the box, on Save, on Cancel - so the
    // page's own Escape, which closes the phone's Details sheet, never takes it (`useDialog.ts`).
    <form
      className="flex flex-wrap items-center gap-2"
      onKeyDown={closesOnEscape(onCancel)}
      onSubmit={save}
      ref={ref}
    >
      <label className="sr-only" htmlFor="issue-parent">
        Parent
      </label>
      <input
        aria-describedby="issue-parent-help"
        className={page === null ? fieldBox : pageFieldBox}
        disabled={isClosed}
        id="issue-parent"
        onChange={(event) => drafts.writeParent(event.target.value)}
        placeholder={`${project}-12`}
        ref={input}
        value={drafts.parent}
      />
      <span className="inline-flex shrink-0 items-center gap-2">
        <button
          className={page === null ? saveButton : pageSaveButton}
          disabled={isClosed || saving}
          type="submit"
        >
          Save parent
        </button>
        <button
          className={page === null ? cancelButton : pageCancelButton}
          onClick={onCancel}
          type="button"
        >
          Cancel
        </button>
      </span>
      <span className="sr-only" id="issue-parent-help">
        Parent issue key, in {project} or another project; leave empty to clear the parent.
      </span>
    </form>
  );
}

/** Whether an editor of a sidebar row is open, held by the page that draws the sidebar, so its
 *  header's "⋯" can open one. */
interface DetailsEditorProps extends Omit<HeaderFormProps, "onSaved" | "ref"> {
  editing: boolean;
  onEditingChange: (editing: boolean) => void;
}

/** A sidebar value that opens its editor (dispatch://INFRA-6758; the design's Part 3, 15.2: a
 *  quiet button, text that fills on hover, at the one control height - 28 px, 36 px on a phone,
 *  with a finger's 44 px target from `ds-control`). Its padding is the spacing scale's 8 px, and
 *  it stands that far into the label's gap, so its words stand flush on the value's edge as the
 *  design's Part 5, 22.2, fault 13, asks of a ghost control in a field. Its colour is each
 *  caller's: the ink for a value, and for an empty one the quiet grey every empty field of the
 *  sidebar says its "None" in (`IssueSidebar`'s `EmptyValue`), so Parent's "None" and Messages
 *  go to's "No route" stand in the one grey of Due date's "None" rather than darker (the
 *  design's Part 5, 21.2 rule 7, and Part 3, 15.2, Field; the triage's item 58). */
const quietValue = `ds-control -ml-2 inline-flex h-7 min-w-0 max-w-full items-center rounded-md px-2 text-left text-sm outline-none focus-visible:ring-2 max-md:h-9 ${surfaceMutedHoverBg} ${focusVisibleRing}`;

/**
 * The value of the sidebar's "Messages go to" row. Its groups, in this order: the route - a quiet
 * value that opens its editor, which a `session:` route draws as the agent it names, with that
 * agent's live link - or, while the reader edits it, the editor (`IssueRouteForm`); then what a
 * route is (`routeHint`), for a screen reader alone: the row's name and value say it on screen
 * (the design's Part 2, 11.4).
 */
export function IssueRouteDetails({
  editing,
  onEditingChange,
  saved,
  ...form
}: DetailsEditorProps & {
  /** The route the issue holds, which the value names on a closed issue in place of the draft:
   *  Dispatch saves no route of a closed issue (`ISSUE_CLOSED`), so a draft it refused would
   *  otherwise be named there until a reload. */
  saved: string | null;
}): ReactNode {
  const { drafts, isClosed } = form;
  const agentText = useAgentText();
  // The route the value names: the draft, so a route being saved reads at once; on a closed
  // issue, the route the issue holds.
  const route = isClosed ? (saved ?? "") : drafts.route;
  const tooltips = useTooltips();
  const handOff = useSavedEditorHandOff(onEditingChange);
  // A `session:` route is an agent: its button names it as `AgentName` does, with the agent's own
  // live link beside it. A role route is its address.
  const routeSession = sessionOfAddress(route);
  const routeLabel = `Messages default to ${
    route === ""
      ? "no route"
      : routeSession === undefined
        ? route
        : agentText.sessionText(routeSession, undefined)
  }`;
  // Inside `NoTooltips` - the new issue page - the button carries no tooltip: no element of that
  // page does (root R6; Verification v60 row 33). Its whole route is in its accessible name
  // already (`routeLabel`), which is what the tooltip said. Today's pages keep the tooltip,
  // which R6 does not bind.
  const routeButton = (name: ReactNode) => (
    <button
      aria-describedby={routeHintId}
      aria-label={routeLabel}
      className={`${quietValue} ${route === "" ? textMutedOnSurface : textPrimaryOnSurface}`}
      disabled={isClosed}
      onClick={() => onEditingChange(true)}
      ref={handOff.opener}
      title={tooltips && route !== "" ? route : undefined}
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
          onCancel={handOff.closing(form.onCancel)}
          onSaved={handOff.onSaved}
          ref={handOff.formRef}
        />
      ) : routeSession === undefined ? (
        routeButton(route === "" ? "No route" : route)
      ) : (
        <AgentName
          className="inline-flex min-w-0 max-w-full items-center"
          control={routeButton}
          kind="control"
          sessionId={routeSession}
          storedTitle={undefined}
        />
      )}
      <p className="sr-only" id={routeHintId}>
        {routeHint}
      </p>
    </>
  );
}

/**
 * The value of the sidebar's Parent row. Its groups, in this order, wrapping whole: the parent
 * issue as one unit - its status mark, its key and its title - when it has one, then the quiet
 * value that opens the editor ("None" or "Edit"); or, while the reader edits it, the editor
 * (`IssueParentForm`).
 *
 * The unit is the one every list of issues draws (`BlockedByControl`'s `IssueKeyLine`), read
 * from the parent's own issue read: the row drew a bare key, which says neither where the
 * parent stands nor what it is about (`issue-481-today-1440x900.png`; the triage's item 38;
 * the design's Part 5, 21.2 rule 5, and Part 2, 11.2). While that read is out the unit is the
 * key alone, as a blocker's line is. Events keep successful reads fresh (`EVENT_FRESH`); a window
 * focus retries the read only while it is in error.
 */
export function IssueParentDetails({
  editing,
  onEditingChange,
  parent,
  project,
  ...form
}: DetailsEditorProps & { parent: string | null; project: string }): ReactNode {
  const read = useQuery({ ...issueQuery(parent ?? ""), ...EVENT_FRESH, enabled: parent !== null });
  const handOff = useSavedEditorHandOff(onEditingChange);
  if (editing) {
    return (
      <IssueParentForm
        {...form}
        onCancel={handOff.closing(form.onCancel)}
        onSaved={handOff.onSaved}
        project={project}
        ref={handOff.formRef}
      />
    );
  }
  return (
    <span className="flex min-w-0 flex-col items-start gap-1">
      {parent === null ? null : <IssueKeyLine issue={read.data} issueKey={parent} />}
      <button
        // The name starts with the word on the button - "None" or "Edit" - because a name that
        // does not contain the visible text leaves the control out of reach of a voice user
        // (WCAG 2.5.3, axe's `label-content-name-mismatch`).
        aria-label={parent === null ? "None, set parent issue" : "Edit parent issue"}
        className={`${quietValue} shrink-0 ${parent === null ? textMutedOnSurface : textPrimaryOnSurface}`}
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
