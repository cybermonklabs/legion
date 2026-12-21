import {
  focusNoScroll,
  keepFocusThroughRedraw,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";
import { ASK_CHANGE_ANSWER_SELECTOR } from "../ask-body/AskCompletionCard";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";

/**
 * The reader's own act that ended a change of an ask's recorded answer, by the ask: their Cancel,
 * their Save that landed, or Dispatch's refusal of that Save, which closes the change. Each is
 * kept with that act's own press - Cancel's, or the Save write's from its press, never whatever
 * press is armed when Dispatch answers - and counts only while that press is live. The Inbox
 * reads it only through its own answer to whether the reader caused a loss (`Inbox.tsx`'s
 * `readerTook` and `changeEndedByReader`).
 */
const ended = new Map<string, WritePress>();

/** The ask an id names: an Inbox row's (`rowId`: an ask by its own id, an ask's thread by its
 *  kind and its thread id, which is the ask's id) or the ask's own. An ask's id holds no `:`. */
export function changeAskOf(id: string): string {
  return id.slice(id.indexOf(":") + 1);
}

/** Records `press` as the press of the reader's own act that ended a change of `askId`'s
 *  answer. With no press it records nothing. */
export function recordChangeEnd(askId: string, press: WritePress): void {
  if (press !== null) ended.set(askId, press);
}

/** Whether the press of the reader's own act that ended a change of the answer of the ask `id`
 *  names is still live. */
export function changeEndRecorded(id: string): boolean {
  const askId = changeAskOf(id);
  const press = ended.get(askId);
  if (press === undefined) return false;
  if (press === pressOfWrite()) return true;
  ended.delete(askId);
  return false;
}

/** Lands the focus that the end of a change of `askId`'s answer took away, inside `root`: on that
 *  ask's Change answer, else on the column's scroller, with no scroll, kept through the redraw
 *  by `press`. Answers whether it landed. */
export function landAfterChangeEnd(root: Element, askId: string, press: WritePress): boolean {
  const id = CSS.escape(askId);
  const target =
    root.querySelector<HTMLElement>(
      `[data-ask-card="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}, [data-ask-record="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}`
    ) ?? root.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
  if (target === null || !focusNoScroll(target)) return false;
  keepFocusThroughRedraw(press, target);
  return true;
}
