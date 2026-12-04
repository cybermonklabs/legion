import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { controlPadding } from "../../components/control-names";
import { landWhole } from "../../components/focus-place";
import { surfaceMutedHoverBg } from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  surfaceBg,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { usePriorityWrites } from "./priority-writes";

/** Each button here, at the size of the toolbar it stands in (`controlPadding`'s `toolbar`), so
 *  each is the size of the controls it stands beside: from 1280 px up the one height of a
 *  toolbar's controls. */
const BUTTON = `rounded-lg border text-sm ${controlPadding.toolbar} ${borderDefault} ${surfaceMutedHoverBg}`;

/**
 * The way a priority is added: a button that opens a one-line form for its title. It stands in
 * the priorities table's control row as the page's own control (`TableToolbar`), and on the page
 * alone where no priority is written yet, which is the one place a fresh deployment can write
 * its first. Drawn only for a reader who may write a priority (`usePriorityWrites`); every other
 * reader is shown nothing here. Open, the form takes a line of its own at the end of the flex
 * line it is drawn in (`order-last basis-full`), at every width, so that line never has to hold
 * the title box, Add priority and Cancel beside its other controls. In the control row the form
 * is marked as the row's own line (`data-row-line`): while it is drawn, the row's first line
 * wraps and the slot of the page's own controls draws no box, so the form stands under the row's
 * other controls and the row never runs past its width (`ControlRow`). Its title box, Add priority
 * and Cancel wrap inside the form where the line cannot hold them. Cancel, and Add priority with a
 * title (by Enter in the title box, a click or Space), put the keyboard focus back on New
 * priority, the button that opened the form, before the form goes, with no scroll of the
 * engine's own (`landWhole`), so the focus never falls to the page's body and the row's hand-off
 * has no loss to answer. A refused Add moves the focus no further: it stays on that New priority.
 * A title of blanks alone sends nothing: Add priority is disabled, and Enter in the title box
 * leaves the form open and the focus in the box. After the empty page's first Add, the page
 * hands the focus on to the table's New priority, found by `data-new-priority`, as the empty
 * state goes, where that state's New priority or its form held the focus as it went (`onAdd`,
 * `onGone`).
 */
export function NewPriority({
  onAdd,
  onGone,
}: {
  /** Called once for each Add that sends a priority, after the focus is back on New priority,
   *  with whether that press's write lands: a promise that resolves `true` once Dispatch takes
   *  it, and `false` once Dispatch refuses it or it ends with no verdict (the reader's Stop
   *  trying, a spent key, or a refusal after an unanswered attempt), which owes no landing
   *  either, though Dispatch may still land it; it never rejects. It settles for every press, the
   *  newest or not, whether or not this New priority is still drawn. The page passes it to the
   *  empty state's New priority (`PrioritiesPage`), to hand the focus on to the table's New
   *  priority as the empty state goes; the control row's is passed nothing. */
  onAdd?: (landed: Promise<boolean>) => void;
  /** Called as this New priority leaves the page, with whether the keyboard focus was on its
   *  button or in its form at that moment: read in a layout effect's cleanup, which React runs
   *  for a removed subtree before it takes that subtree's elements out of the page. That is once,
   *  except in development, where React's StrictMode (`main.tsx`) runs the cleanup once more as
   *  this New priority is first drawn, so it is called then too, before the real going, which
   *  comes last. The page passes it to the empty state's New priority (`PrioritiesPage`), whose
   *  going for any reason other than the read that brings a priority ends every landing owed,
   *  and whose hand-off to the table's New priority happens only where that state held the focus
   *  as it went; the control row's is passed nothing. */
  onGone?: (heldFocus: boolean) => void;
}): ReactNode {
  const { add, canWrite } = usePriorityWrites();
  const [adding, setAdding] = useState(false);
  const [title, setTitle] = useState("");
  const opener = useRef<HTMLButtonElement>(null);
  const form = useRef<HTMLFormElement>(null);
  // The newest `onGone`, which the cleanup below reads, so a new function from the page's render
  // reports nothing: only this New priority's going does.
  const onGoneRef = useRef(onGone);
  onGoneRef.current = onGone;
  // React runs this cleanup before it takes the removed elements out of the page, and before it
  // lets go of their refs, so the focus is still on this button or in its form if it was there.
  useLayoutEffect(
    () => () => {
      const focused = document.activeElement;
      onGoneRef.current?.(
        focused !== null && (focused === opener.current || form.current?.contains(focused) === true)
      );
    },
    []
  );
  if (!canWrite) return null;
  return (
    <>
      <button
        className={BUTTON}
        data-new-priority=""
        onClick={() => setAdding((was) => !was)}
        ref={opener}
        type="button"
      >
        New priority
      </button>
      {adding ? (
        <form
          aria-label="New priority"
          className="order-last flex basis-full flex-wrap items-center gap-2"
          data-row-line=""
          onSubmit={(event) => {
            event.preventDefault();
            const named = title.trim();
            if (named === "") return;
            // The press's own promise, which TanStack settles for every press: a `mutate`'s own
            // callbacks run for the newest press alone, and only while this button is drawn. Read
            // as whether the write landed, so a refusal reaches no page as an unhandled rejection,
            // as `mutate` swallows it; the shell's pending-writes line follows the write as for a
            // `mutate` (`useKeyedWrite`).
            const landed = add.mutateAsync({ title: named }).then(
              () => true,
              () => false
            );
            setTitle("");
            setAdding(false);
            if (opener.current !== null) landWhole(opener.current);
            onAdd?.(landed);
          }}
          ref={form}
        >
          <input
            aria-label="Title of the new priority"
            className={`w-full min-w-0 flex-none rounded-lg border text-sm sm:w-auto sm:min-w-64 sm:flex-1 ${controlPadding.toolbar} ${borderDefault} ${surfaceBg} ${textPrimaryOnCanvas}`}
            maxLength={ISSUE_TITLE_MAX}
            onChange={(event) => setTitle(event.target.value)}
            placeholder="What the new priority is"
            value={title}
          />
          <button
            className={`${BUTTON} disabled:opacity-40 ${focusVisibleRing}`}
            disabled={title.trim() === ""}
            type="submit"
          >
            Add priority
          </button>
          <button
            className={BUTTON}
            onClick={() => {
              setAdding(false);
              setTitle("");
              // The form goes in the commit after this handler, so New priority takes the focus
              // while Cancel still holds it, and the landing's second look follows that commit.
              if (opener.current !== null) landWhole(opener.current);
            }}
            type="button"
          >
            Cancel
          </button>
        </form>
      ) : null}
    </>
  );
}
