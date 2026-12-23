/**
 * The hold on a control that cannot be pressed now: while the write or the read its press started
 * is out, while its step has no page to go to, or while it has nothing to do, as Rename with no
 * new name (`SessionGroupsEditor`) and Move with no epic staged (`IssueTableSelection`). It holds
 * by `aria-disabled` and a press that does nothing (`heldPress`, `heldOrDisabled`), by a
 * choice that takes no change (`heldChoice`), by a read-only text field (`heldField`), and
 * through the commit after the write's answer (`useHeldThroughAnswer`).
 * `StepButton`, `PanelTrigger`, `QueryError`'s Retry and the pages' own pressed controls use it,
 * and `RefusableButton`'s `busy` holds by the same rule. A control arms the shared focus hand-off
 * at its own press (`armHeldControl`), even outside a component that hands on its own focus.
 * The hold through a write's answer keeps that press live (`holdHandOff`).
 * A control held with nothing to do keeps no press live (`armHandOff`).
 */
import {
  type ChangeEvent,
  type KeyboardEvent,
  type MouseEvent,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { takesText } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { armHeldControl, holdHandOff, pressIsArmedOwn, type WritePress } from "./focus-place";

/** Arms before a button's click handler or a form's submit. Enter from a text field can click
 *  the form's submit button without focusing it. That click belongs to the field's armed press,
 *  not to a second press on the button. */
export function armHeldClick(event: MouseEvent<HTMLElement>): void {
  const { currentTarget, detail } = event;
  const focused = document.activeElement;
  if (detail === 0 && focused !== currentTarget && pressIsArmedOwn(focused)) return;
  armHeldControl(currentTarget);
}

/**
 * What a button spreads onto itself to be held while it cannot be pressed - its write is out,
 * its step has no page to go to, it has nothing to do - rather than disabled: `aria-disabled`,
 * and a press that does nothing then. The browser takes the focus off a control that disables
 * itself under the reader's press, dropping a keyboard reader onto the page, and a dialog the
 * press opened would hand the focus back to an opener that can no longer take it. Held, the
 * button keeps the focus and its Tab stop, and the `refused:` variant (`styles.css`) paints it
 * as it paints a disabled one. An accepted click, including one from Enter or Space, arms the
 * focus hand-off before `press` runs.
 */
export function heldPress(
  held: boolean,
  press: () => void
): { "aria-disabled": true | undefined; onClick: (event: MouseEvent<HTMLElement>) => void } {
  return {
    "aria-disabled": held || undefined,
    onClick: (event) => {
      if (held) return;
      armHeldClick(event);
      press();
    },
  };
}

/**
 * What a button spreads onto itself when it can be held or have nothing to do. The hold
 * keeps its focus and Tab stop with `aria-disabled`; only an idle button with nothing
 * to do is `disabled`. The button's own click or submit handler still refuses the press.
 * Capture the click so the hand-off is armed before either handler runs.
 */
export function heldOrDisabled(
  held: boolean,
  idle: boolean
): {
  "aria-disabled": true | undefined;
  disabled: boolean;
  onClickCapture: ((event: MouseEvent<HTMLElement>) => void) | undefined;
} {
  return {
    "aria-disabled": held || undefined,
    disabled: !held && idle,
    onClickCapture: held || idle ? undefined : armHeldClick,
  };
}

/** What a controlled checkbox or radio spreads onto itself while its write is out. It keeps
 *  its focus and Tab stop with `aria-disabled` and refuses a change, so its checked state stays
 *  as it was. An accepted change arms the hand-off before the caller's handler runs. */
export function heldChoice(
  held: boolean,
  change: (event: ChangeEvent<HTMLInputElement>) => void
): { "aria-disabled": true | undefined; onChange: (event: ChangeEvent<HTMLInputElement>) => void } {
  return {
    "aria-disabled": held || undefined,
    onChange: (event) => {
      if (held) return;
      armHeldControl(event.currentTarget);
      change(event);
    },
  };
}

/**
 * What a text field spreads onto itself to be held while a write holds the form it is part of:
 * `aria-disabled`, and read-only, so it takes no typing. It is never disabled, so the field the
 * reader submitted from with Enter keeps the focus, as a held button does (`heldPress`).
 * The capture handlers arm the hand-off before the field's own handler or the form's submit.
 * An input method's Enter and keys that only type text, including plain Enter in a textarea,
 * do not arm it.
 */
export function heldField(held: boolean): {
  "aria-disabled": true | undefined;
  onClickCapture: ((event: MouseEvent<HTMLElement>) => void) | undefined;
  onKeyDownCapture: ((event: KeyboardEvent<HTMLElement>) => void) | undefined;
  readOnly: boolean;
} {
  return {
    "aria-disabled": held || undefined,
    onClickCapture: held ? undefined : armHeldClick,
    onKeyDownCapture: held
      ? undefined
      : ({ currentTarget, key, nativeEvent, ctrlKey, metaKey }) => {
          if (inputMethodKey(nativeEvent)) return;
          if (
            (key === "Enter" &&
              (currentTarget instanceof HTMLInputElement || ctrlKey || metaKey)) ||
            ((key === "Enter" || key === " ") && !takesText(currentTarget))
          ) {
            armHeldControl(currentTarget);
          }
        },
    readOnly: held,
  };
}

/**
 * Whether a control whose press started a write is held: from the first render with `pending`
 * until the commit after `pending` turns false. So the pressed control stays focusable, and takes
 * no second press, while its write and the read after it are out. A list that holds the write
 * itself, as the Inbox does a row's snooze (`useAskSnoozeWrites`) and its Assign to me
 * (`AskAssignWritesProvider`), lets go of the row in the answer's own commit, while this hold is
 * still on. The hold keeps the armed hand-off of the press that started the write live while it
 * is on (`holdHandOff`). For a write that captured its press, the hold uses that press. Otherwise
 * it uses the press armed when the first commit drawing `pending` runs its effects, the one that
 * started the write, and stays on that press however the reader presses again while the write is
 * out. The hand-off reads the going of what the press held as the press's doing
 * (`causedByReader`). With nothing armed, the hold arms nothing. A control first drawn while its
 * `pending` is already true - a dialog opened while another press's write is out, a control a row
 * or a head draws again after the selection moved - did not see its write begin, and the press
 * armed then, where one is, need not be the one that started it: it holds only the press its
 * caller passes, and none where its caller passes none, until that period ends. A control drawn
 * again mid-write with no new press so lets that write's press go; its landing then leaves the
 * focus where an update's would.
 */
export function useHeldThroughAnswer(pending: boolean, press?: WritePress): boolean {
  const [answering, setAnswering] = useState(false);
  useEffect(() => {
    if (!pending) return;
    setAnswering(true);
    return () => setAnswering(false);
  }, [pending]);
  const held = pending || answering;
  // Whether the period now held was already running when this control was first drawn. It starts
  // as the first render's `pending`, so the first commit's hold reads it, and is cleared in the
  // commit that ends the period rather than in a render, which React may discard.
  const begunBefore = useRef(pending);
  useLayoutEffect(() => {
    if (!held) begunBefore.current = false;
  }, [held]);
  const holds = press !== undefined ? press : held && begunBefore.current ? null : undefined;
  useEffect(() => (held ? holdHandOff(holds) : undefined), [held, holds]);
  return held;
}
