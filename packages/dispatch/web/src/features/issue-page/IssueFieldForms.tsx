import { Button } from "@legion/design/components/Button";
import { FieldControl } from "@legion/design/components/Field";
import { inputMethodKey } from "@legion/design/hooks/inputMethodKey";
import {
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useEffect,
  useRef,
} from "react";
import type { IssueDetails } from "../../api/types";
import type { IssueDrafts } from "../issue/useIssueDrafts";
import { HELP_LINES, PROPERTY_LABELS, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

/**
 * A property of the issue the identity block opens an editor for, one editor at a time: the
 * two the reader types rather than picks. Every other property is edited by the control that
 * draws it, as the repository and the components are, so it needs no editor of its own.
 */
export type IssueField = "parent" | "route";

export function IssueFieldForms({
  field,
  isClosed,
  issue,
  onClose,
  writes,
}: {
  /** Which editor is open, and `null` while none is. */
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

/** The buttons every editor of an issue's fields ends on: save, then cancel. Every editor draws
 *  this one pair, so no two editors' buttons can drift apart. `saveLabel` is the editor's own word
 *  for its save, drawn on Save whether or not a save is out: a save that is out only makes Save a
 *  button that refuses a press (`saving`). Each button that refuses is `aria-disabled` with its
 *  press ignored, never `disabled`: a `disabled` button drops the focus to the body in a browser,
 *  so a reader who pressed Save, or Enter in the box, would lose their place. Each draws `main`'s
 *  focus ring, the application's one focus indicator. */
export function FormActions({
  cancel,
  saveLabel,
  saving,
  waiting = false,
}: {
  cancel: () => void;
  saveLabel: string;
  /** Whether Save refuses a press: a save is out, or the value cannot be saved. Save stays
   *  focusable then, drawn and announced as refused, and a press of it, or Enter in the box,
   *  submits nothing. */
  saving: boolean;
  /** Whether the editor waits for the answer to a save that is out, and nothing closes it until
   *  that lands: an editor that draws its refusal in itself. Cancel refuses a press with Save
   *  then, announced as a control that cannot be pressed rather than left to look pressable: it
   *  stays focusable, and a press of it cancels nothing. */
  waiting?: boolean;
}): ReactNode {
  return (
    <>
      <Button held={saving} type="submit" {...pageChrome}>
        {saveLabel}
      </Button>
      <Button held={waiting} onClick={cancel} variant="ghost" type="button" {...pageChrome}>
        {CONTROL_LABELS.cancel}
      </Button>
    </>
  );
}

/** The form every editor of an issue's fields is drawn in, around the editor's label, box, buttons
 *  and help (`children`). Escape in it, from the box, Save or Cancel, is the editor's: it closes
 *  the editor (`cancel`) and nothing around it. On a phone the editor sits in Details, a sheet that
 *  closes on Escape through the key registry's dialog binding (`useDialog`), which takes a press
 *  inside a field and passes over one already `defaultPrevented` (`keymap.ts`); unmarked, one
 *  Escape would close the editor and the whole sheet with it. A press stopped here reaches no
 *  listener above the form either. A press that ends an IME composition gives up what the reader
 *  was composing, not the editor: the form leaves it alone, unmarked, as the registry does. */
// Safari's press that ends a composition, after its compositionend, is the exception: the guard
// below marks it, so no enclosing Escape takes it either.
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
        if (inputMethodEscape(event)) return;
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

/** Whether the Escape `event` in an editor's form is an input method's (`inputMethodKey`), which
 *  the form passes over. The input method's Escape that arrives after its compositionend (Safari's
 *  keyCode 229, `isComposing` false) is marked with preventDefault, so an enclosing Escape that
 *  passes over a press already taken leaves it alone too, as the key registry does with every
 *  input method's key (`packages/design/src/shell/keymap.ts`), and the editor is not cancelled. A
 *  press still composing is the input method's alone. */
export function inputMethodEscape(event: ReactKeyboardEvent<HTMLFormElement>): boolean {
  if (!inputMethodKey(event)) return false;
  if (!event.nativeEvent.isComposing) event.preventDefault();
  return true;
}

/** Where the issue's messages go: the box for the route, its buttons, and the words that say what
 *  the box takes, drawn here, where a reader is deciding what to set. */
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
      {/* The row of Details this editor is drawn in draws the property's label already, so this
          one is for a screen reader alone: it names the box, and the row's words are drawn once. */}
      <label className="sr-only" htmlFor="issue-route" {...pageChrome}>
        {PROPERTY_LABELS.route}
      </label>
      <FieldControl
        aria-describedby="issue-route-help"
        className="min-w-0"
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
        className={drafts.routeIsValid ? "sr-only" : "type-body text-danger"}
        id="issue-route-help"
        {...pageChrome}
      >
        {HELP_LINES.route_shape}
      </span>
    </EditorForm>
  );
}

/** The issue this one sits under. */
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
      {/* Named for a screen reader alone, as the route box is: the row draws the label. */}
      <label className="sr-only" htmlFor="issue-parent" {...pageChrome}>
        {PROPERTY_LABELS.parent}
      </label>
      <FieldControl
        aria-describedby="issue-parent-help"
        className="min-w-0"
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
