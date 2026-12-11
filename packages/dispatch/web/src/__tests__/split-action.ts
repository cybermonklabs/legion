/**
 * The ask card's split control (`components/SplitButton.tsx`), read by its own marks rather than
 * by the words a case expects of it: its primary action, the half that sends whatever it reads,
 * and the line's own Ask back, which `ask-body/AskBody.tsx`'s `questionSends` draws outside the
 * control while that action reads Answer and leaves out while the action itself asks back.
 */

import { expect } from "bun:test";
import { within } from "@testing-library/react";

import { CONTROL } from "../components/control-names";
import { ASK_FORM_WORDS } from "../features/ask-body/ask-body-words";

const SPLIT_CONTROL = `[data-control="${CONTROL.splitButton}"]`;

/** The one split control in `scope`. */
export function splitControl(scope: HTMLElement): HTMLElement {
  const controls = scope.querySelectorAll<HTMLElement>(SPLIT_CONTROL);
  expect(controls).toHaveLength(1);
  return controls[0] as HTMLElement;
}

/** The primary action of the one split control in `scope`, found by the control's action mark
 *  (`data-ask-action`), whatever its words say. */
export function splitAction(scope: HTMLElement): HTMLElement {
  const actions = splitControl(scope).querySelectorAll<HTMLElement>("[data-ask-action]");
  expect(actions).toHaveLength(1);
  return actions[0] as HTMLElement;
}

/** The buttons named Ask back in `scope` that stand outside the split control: the line's own Ask
 *  back beside an action that reads Answer. */
export function lineAskBacks(scope: HTMLElement): HTMLElement[] {
  return within(scope)
    .queryAllByRole("button", { name: ASK_FORM_WORDS.ask_back })
    .filter((button) => button.closest(SPLIT_CONTROL) === null);
}

/** Holds `scope` to its split control's action reading Answer, and the line's one Ask back
 *  outside that control beside it, and answers both: the case asserts each one's hold. */
export function answerBesideAskBack(scope: HTMLElement): {
  readonly action: HTMLElement;
  readonly askBack: HTMLElement;
} {
  const action = splitAction(scope);
  expect(action.textContent).toBe(ASK_FORM_WORDS.answer);
  const askBacks = lineAskBacks(scope);
  expect(askBacks).toHaveLength(1);
  return { action, askBack: askBacks[0] as HTMLElement };
}

/** Holds `scope` to its split control's action asking back itself, with no second Ask back on
 *  the line, and answers that action. */
export function actionAsksBack(scope: HTMLElement): HTMLElement {
  const action = splitAction(scope);
  expect(action.textContent).toBe(ASK_FORM_WORDS.ask_back);
  expect(lineAskBacks(scope)).toHaveLength(0);
  return action;
}
