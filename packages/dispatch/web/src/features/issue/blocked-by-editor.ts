import { type FormEvent, type RefObject, useEffect, useRef } from "react";

import type { IssueDetails } from "../../api/types";
import { useFormFocusHandOff } from "../../hooks/useFocusHandOff";
import { firstUsable } from "../issue-page/usable-control";
import type { BlockedByWrite } from "./useIssueBlockedBy";

/** The issues `value` names, in the order they were typed, with every repeat and blank dropped:
 *  what a reader types into the blocked-by editor as the model's own list. */
function issueKeysIn(value: string): readonly string[] {
  const keys = value
    .split(/[\s,]+/u)
    .map((key) => key.toUpperCase())
    .filter((key) => key !== "");
  return [...new Set(keys)];
}

/**
 * The blocked-by editor's state and acts, as both issue pages' controls draw it: the sidebar's
 * (`BlockedByControl`) and the new page's Details (`issue-page/BlockedByControl.tsx`). It is a
 * module of its own, with no import beyond what the new page's control imported before, so the
 * browser specs that read that control's module read nothing more.
 *
 * Opening forgets the last refusal, puts the issue's own list in the box and focuses the box.
 * The reader's own act closes the editor - Cancel, Escape, or a save of theirs that lands - and
 * the focus goes back to the row's control where it was inside the editor as it closed, or after
 * a press of the reader's in the editor (`useFormFocusHandOff`); a live removal of another
 * control grants no landing. The hand-on passes over a control that takes no press
 * (`firstUsable`), read once the close is drawn: on a closed issue the row draws no control, so
 * the focus goes to the first issue the row waits on, and where it waits on none, to `fallback`.
 * The save holds the editor open: the refusal it may bring is drawn in its form and nowhere
 * else, so a close taken meanwhile would throw it away.
 */
export function useBlockedByEditor({
  draft,
  editing,
  fallback,
  issue,
  onDraft,
  onEditing,
  write,
}: {
  draft: string;
  editing: boolean;
  fallback?: RefObject<HTMLElement | null>;
  issue: IssueDetails;
  onDraft: (draft: string) => void;
  onEditing: (editing: boolean) => void;
  write: BlockedByWrite;
}) {
  const blockers = issue.blocked_by ?? [];
  const input = useRef<HTMLInputElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (editing) input.current?.focus();
  }, [editing]);
  const editorLeft = useFormFocusHandOff(() =>
    firstUsable(
      control.current,
      row.current?.querySelector<HTMLElement>("a[href]"),
      fallback?.current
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
  return { blockers, close, control, editorLeft, input, open, row, save };
}
