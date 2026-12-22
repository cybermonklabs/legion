import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, type Ref, type RefObject, useLayoutEffect, useRef, useState } from "react";
import type { BarActionProps } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { barActionOrMoreIn, controlPadding } from "../../components/control-names";
import { ACTION_BOUND_MS, landWhole } from "../../components/focus-place";
import { surfaceMutedHoverBg } from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  surfaceBg,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { usePriorityWrites } from "./priority-writes";

const NEW_PRIORITY_LABEL = "New priority";

/** `false`, once the bound after a write's end that left open whether it was made has passed:
 *  until then the write is the reader's, through the read that would draw it. Called as the write
 *  ends, so the bound (`ACTION_BOUND_MS`, as `openEndingBound` counts it) runs from now. */
function noLandingPastBound(): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  window.setTimeout(() => resolve(false), ACTION_BOUND_MS);
  return promise;
}

/** Each button here, at the size of the toolbar it stands by (`controlPadding`'s `toolbar`), so
 *  each is the size of the controls it stands beside: from 1280 px up the one height of a
 *  toolbar's controls. */
const BUTTON = `rounded-lg border text-sm ${controlPadding.toolbar} ${borderDefault} ${surfaceMutedHoverBg}`;

/** The table's New priority action, or More where the bar holds its actions there. */
export function newPriorityActionIn(root: Element | null): HTMLElement | null {
  return barActionOrMoreIn(root, NEW_PRIORITY_LABEL);
}

/**
 * The one-line form a priority is added with: its title, **Add priority** and **Cancel**. Its
 * opener owns the write (`onAdd`), which outlives the form: the form closes as the write goes
 * out, and a closed form is no longer drawn. The form keeps a line of its own wherever it stands.
 * Its title box, Add priority and Cancel wrap inside the form where the line cannot hold them.
 * A title of blanks alone sends nothing: Add priority is disabled, and Enter in the title box
 * leaves the form open and the focus in the box.
 */
function NewPriorityForm({
  formRef,
  keptTitle,
  onAdd,
  onClose,
}: {
  formRef?: Ref<HTMLFormElement>;
  keptTitle: RefObject<string>;
  onAdd: (title: string) => void;
  onClose: () => void;
}): ReactNode {
  const [title, setTitle] = useState(() => keptTitle.current);
  return (
    <form
      aria-label={NEW_PRIORITY_LABEL}
      className="flex basis-full flex-wrap items-center gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        const named = title.trim();
        if (named === "") return;
        onAdd(named);
      }}
      ref={formRef}
    >
      <input
        aria-label="Title of the new priority"
        className={`w-full min-w-0 flex-none rounded-lg border text-sm sm:w-auto sm:min-w-64 sm:flex-1 ${controlPadding.toolbar} ${borderDefault} ${surfaceBg} ${textPrimaryOnCanvas}`}
        maxLength={ISSUE_TITLE_MAX}
        onChange={(event) => {
          const typed = event.target.value;
          keptTitle.current = typed;
          setTitle(typed);
        }}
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
      <button className={BUTTON} onClick={onClose} type="button">
        Cancel
      </button>
    </form>
  );
}

/**
 * **New priority** in the priorities table's control bar: the action the bar draws (`TableToolbar`,
 * a quiet button of its line, and an item of **More** below 640 px of the bar's width), and the
 * form it opens, which the page draws under the bar, outside it. Only a reader who may write a
 * priority (`usePriorityWrites`) is offered the action; every other reader is offered none, and
 * the form is never drawn for them.
 */
export function useNewPriority({
  opener,
  formRef,
  onAdd,
}: {
  opener: () => HTMLElement | null;
  formRef?: Ref<HTMLFormElement>;
  onAdd?: (landed: Promise<boolean>) => void;
}): { action?: BarActionProps; form: ReactNode } {
  const { add, canWrite } = usePriorityWrites();
  const [adding, setAdding] = useState(false);
  // The action toggles the form without clearing its title; Cancel and Add clear it.
  const keptTitle = useRef("");
  if (!canWrite) return { form: null };
  // Cancel and Add put the keyboard focus back on New priority (or More) before the form goes,
  // with no scroll of the engine's own (`landWhole`). The landing's second look follows that
  // commit. A refused Add moves the focus no further.
  const close = () => {
    keptTitle.current = "";
    setAdding(false);
    const button = opener();
    if (button !== null) landWhole(button);
  };
  return {
    action: {
      icon: PLUS_GLYPH,
      label: NEW_PRIORITY_LABEL,
      onPress: () => setAdding((was) => !was),
    },
    form: adding ? (
      <NewPriorityForm
        formRef={formRef}
        keptTitle={keptTitle}
        onAdd={(named) => {
          // The press's own promise, which TanStack settles for every press: a `mutate`'s own
          // callbacks run for the newest press alone, and only while this button is drawn. Read
          // as whether the write is the reader's to land, so a refusal reaches no page as an
          // unhandled rejection, as `mutate` swallows it; the shell's pending-writes line follows
          // the write as for a `mutate` (`useKeyedWrite`).
          const landed = add.mutateAsync({ title: named }).then(
            () => true,
            (refusal: unknown) => (endedWithoutVerdict(refusal) ? noLandingPastBound() : false)
          );
          close();
          onAdd?.(landed);
        }}
        onClose={close}
      />
    ) : null,
  };
}

/**
 * The way the first priority is added, on the page alone where no priority is written yet, which
 * is the one place a fresh deployment can write its first: a button that opens the one-line form
 * beside it, on a line of its own. It stands in no control bar. Drawn only for a reader who may
 * write a priority (`usePriorityWrites`); every other reader is shown nothing here.
 * After the empty page's first Add, the page hands the focus on to the table's New priority
 * action (or More), where the empty state's button or form held the focus as it went (`onAdd`,
 * `onGone`).
 */
export function NewPriority({
  onAdd,
  onGone,
}: {
  /** Called once for each Add that sends a priority, after the focus is back on New priority,
   *  with whether that press's write is the reader's to land: a promise that resolves `true` once
   *  Dispatch takes it, and `false` once Dispatch refuses it with its verdict, which owes no
   *  landing; for a write that ended without Dispatch's verdict (`endedWithoutVerdict`: the
   *  reader's Stop trying, a spent key, a refusal after an unanswered attempt), which Dispatch may
   *  hold, it resolves `false` only once the press's bound from that end has passed, so the read
   *  that would draw it comes first. It never rejects. It settles for every press, the newest or
   *  not, whether or not this New priority is still drawn. */
  onAdd?: (landed: Promise<boolean>) => void;
  /** Called as this New priority leaves the page, with whether the keyboard focus was on its
   *  button or in its form at that moment: read in a layout effect's cleanup, which React runs
   *  for a removed subtree before it takes that subtree's elements out of the page. That is once,
   *  except in development, where React's StrictMode (`main.tsx`) runs the cleanup once more as
   *  this New priority is first drawn, so it is called then too, before the real going, which
   *  comes last. The empty state's going for any reason other than the read that brings a
   *  priority ends every landing owed. */
  onGone?: (heldFocus: boolean) => void;
}): ReactNode {
  const opener = useRef<HTMLButtonElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const { action, form } = useNewPriority({ opener: () => opener.current, formRef, onAdd });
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
        focused !== null &&
          (focused === opener.current || formRef.current?.contains(focused) === true)
      );
    },
    []
  );
  if (action === undefined) return null;
  return (
    <>
      <button className={BUTTON} onClick={action.onPress} ref={opener} type="button">
        {action.label}
      </button>
      {form}
    </>
  );
}
