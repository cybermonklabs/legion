import type { IssuePriority } from "../../api/types";
import { outsideAskCard } from "../inbox/ask-card";
import { ASSIGNEE_TRIGGER_SELECTOR } from "../issue/AssigneeControl";
import { PRIORITY_TRIGGER_SELECTOR } from "../issue/PriorityControl";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { useKeymap } from "../shell/keymap";
import { ACTION_WORDS, CHIP_ACTIONS, chipBox } from "./approval-chip-box";
import { EDIT_TITLE_BUTTON } from "./IssueTitleRow";
import { focusedRowOptions } from "./row-options";
import { usableControl } from "./usable-control";

/**
 * What the header's keys act on. Every target is a control the header already renders - the
 * pin inside its overflow menu, which is drawn hidden while shut - so a key does exactly what a
 * click on it does. Scoping the lookup to `[data-issue-header]` keeps a child issue's row - it
 * carries the same accessible names - out of reach.
 */
const HEADER = "[data-issue-header]";
/** The sidebar's box, which holds the issue's approval and its assignee now (the design's
 *  11.2). */
const SIDEBAR = "[data-issue-sidebar]";
const PIN_TOGGLE = 'button[data-issue-action="pin"]';
/** The status list's trigger, found by the box it stands in rather than by its name: the name
 *  carries the status's own word now, which the tooltip said before (`IssuePropertiesRow.tsx`,
 *  row 33 of Verification v60), so a name on its own no longer names the control. */
const STATUS_TRIGGER = "[data-header-status] button";

/** The group around `node` that a control of the header opens and shuts (`aria-expanded`) and
 *  names by `aria-controls`: the actions menu's, hidden while the menu is shut
 *  (`IssueActionsMenu.tsx`). The nearest such group is taken, and none where no control names
 *  one, so no other element around `node`, hidden or not, stands in for it. */
function menuGroup(node: Element): Element | null {
  const header = node.closest(HEADER);
  for (
    let group = node.parentElement;
    group !== null && group !== header;
    group = group.parentElement
  ) {
    if (group.id !== "") {
      const opener = `[aria-expanded][aria-controls~="${CSS.escape(group.id)}"]`;
      if (header?.querySelector(opener) != null) return group;
    }
  }
  return null;
}

/** The header control `selector` names while it takes a press by the page's one rule
 *  (`usable-control.ts`), else `null`: the one fact both the key's `run` and the `when` that
 *  offers it read. The pin is read up to the actions menu's group that holds it (`menuGroup`),
 *  which is shut, hidden, while the menu is, since its key presses it there as a click on it in
 *  the open menu does; no other target stands in a group that shuts. */
function headerControl(selector: string): HTMLElement | null {
  const node = document.querySelector(HEADER)?.querySelector<HTMLElement>(selector);
  if (node == null) {
    return null;
  }
  const bound = selector === PIN_TOGGLE ? menuGroup(node) : null;
  return usableControl(node, bound) ? node : null;
}

/**
 * The `action` of the approval chip that holds the focus, or `null` when the focus is on no
 * chip and on neither of a chip's two actions, when the chip draws no such action - no request
 * of its document waits on the reader, or the document is approved, which draws no Approve -
 * or when the action refuses a press while its review is written: inside `NoTooltips`, which
 * holds the page, both are `aria-disabled` then and never `disabled`. Whether the action takes
 * a press is the page's one rule (`usableControl`). Like `headerControl`, the one fact a key's
 * `run` and its `when` both read.
 *
 * It looks in the header and in the sidebar: the issue's approval stands in the sidebar's
 * Review group now (the design's 11.2), and `a` and Shift+R act on it there (11.5).
 */
function focusedApprovalAction(action: keyof typeof ACTION_WORDS): HTMLButtonElement | null {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement)) return null;
  const host = [HEADER, SIDEBAR]
    .map((selector) => document.querySelector(selector))
    .find((each) => each?.contains(active));
  if (host === null || host === undefined) {
    return null;
  }
  const found = chipBox(active, host);
  if (found === null) {
    return null;
  }
  const { box, chip } = found;
  const actions = [...box.querySelectorAll<HTMLButtonElement>(CHIP_ACTIONS)].filter(
    (button) => button !== chip
  );
  if (active !== chip && !actions.some((button) => button === active)) {
    return null;
  }
  const button = actions.find((each) => ACTION_WORDS[action].test(each.textContent ?? ""));
  if (button === undefined) {
    return null;
  }
  return usableControl(button) ? button : null;
}

/**
 * Whether focus is outside every `<input>`, outside every ask card and off the options of a
 * question the reader stands on. `0`-`3` and `Shift+P` are the two keys that write the issue
 * without focusing a control, so they are the two that have to say where the reader is not: a
 * digit typed straight after picking a question's option belongs to that control's own surface,
 * not to the issue's priority. The registry passes single keys through every control that takes
 * no typed text, so this is the page's own question to answer.
 *
 * A focused `<button>` is deliberately not excluded. Every single-key binding in the registry
 * fires from one: a digit has no native meaning on a button, and after any click - a view, a
 * disclosure, Copy - focus sits on the button that was clicked, which is where a reader reaching
 * for the next shortcut stands. An ask card's buttons are the exception, and that is what
 * `outsideAskCard` covers (`inbox/ask-card.ts`, the one definition both pages read): there, the
 * question's controls own the keys. `e` opens a control rather than write, so a stray press is
 * visible and undoable and it is offered throughout.
 */
function outsideInputsAndAskCards(): boolean {
  return !(document.activeElement instanceof HTMLInputElement) && outsideAskCard();
}

/** Whether the digits are the issue's priority to take: everywhere `outsideInputsAndAskCards`
 *  allows, except on an open question's row of the outline, whose own options `1` to `9` pick
 *  (`row-options.ts`). A question drawn on a row holds its digits as a question drawn in a card
 *  does; the priority keeps them on every other row and on the page itself. */
function digitsAreThePriority(): boolean {
  return outsideInputsAndAskCards() && focusedRowOptions().length === 0;
}

/**
 * The page's picker the focus is on, or null where it is on none: the header's status and its
 * priority, and the sidebar's assignee, which this part draws in the People group (the design's
 * 11.2, and 11.7, which moves it out of the header's properties line). Each is a native select
 * laid over a badge, and each takes the key only while it would take a press
 * (`usable-control.ts`), as every other key of this hook does.
 *
 * A shared list's panel takes Escape itself: it closes the list and gives the focus back to its
 * trigger, and the page is never told. The key reaches the page with the list closed, and then
 * backing out of the control is what it is for
 * (the design's 11.5). Without the sidebar's assignee here, Escape left the reader standing in
 * that one picker with no way out but the pointer or Tab (N's tester's round 6,
 * dispatch://INFRA-3940/comment/d7e30761-f173-4e69-b883-813962002485).
 */
function focusedPicker(): HTMLElement | null {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement)) return null;
  const picker =
    ((active.matches(STATUS_TRIGGER) || active.matches(PRIORITY_TRIGGER_SELECTOR)) &&
      active.closest(HEADER) !== null) ||
    (active.matches(ASSIGNEE_TRIGGER_SELECTOR) && active.closest(SIDEBAR) !== null);
  return picker && usableControl(active) ? active : null;
}

/**
 * The header's keys: the ones today's header binds, each with its target on the new header (`s`
 * focuses the status and `p` the priority, `0` to `3` set the priority, `e` puts the caret in the
 * title, `Shift+P` pins and unpins, and Escape leaves a focused picker - the status, the
 * priority, or the assignee the sidebar draws, `focusedPicker`), and `a` and
 * `Shift+R`, which approve and open Request changes on the focused approval chip or entry.
 *
 * They register into the `issue` scope the view row pushes (`useIssueKeymap.ts`); this hook
 * pushes none. The digits go through the header's one priority write, the one its picker and the
 * palette's Set priority rows use, so a refusal of any of them is said once, by the header.
 *
 * `s`, `p` and `e` are offered exactly while their control takes a press by the page's one rule
 * (`usable-control.ts`, read through `headerControl` here); `Shift+P` exactly while its control
 * does and the focus is where it may write (`outsideInputsAndAskCards`); and the digits while
 * theirs does and the focus is where the issue's priority, rather than a question the reader
 * stands on, takes them (`digitsAreThePriority`). The
 * rule refuses a control that is disabled (a closed issue, a save in flight), and also one that
 * is busy (`aria-disabled`), `aria-hidden` or not drawn. The pin is read only up to the shut
 * actions menu (`headerControl`), so the menu's `hidden` does not refuse it, nor does its not
 * being drawn there: `Shift+P` is offered while the shut menu hides the pin.
 */
export function useHeaderKeys(priorityWrite: IssuePriorityWrite): void {
  useKeymap("issue", [
    {
      // Focusing a header control moves the reader's focus, so `s` and `p` move the reader.
      effect: "moves the reader",
      id: "status",
      keys: "s",
      label: "Focus the status",
      run: () => headerControl(STATUS_TRIGGER)?.focus(),
      when: () => headerControl(STATUS_TRIGGER) !== null,
    },
    {
      effect: "moves the reader",
      id: "priority",
      keys: "p",
      label: "Focus the priority",
      run: () => headerControl(PRIORITY_TRIGGER_SELECTOR)?.focus(),
      when: () => headerControl(PRIORITY_TRIGGER_SELECTOR) !== null,
    },
    {
      // The digits write the issue's priority and move nobody's focus or place.
      effect: "moves nothing",
      id: "set-priority",
      keys: ["0", "1", "2", "3"],
      label: "Set priority P0–P3",
      run: (event) => priorityWrite.submit(Number(event.key) as IssuePriority),
      when: () => headerControl(PRIORITY_TRIGGER_SELECTOR) !== null && digitsAreThePriority(),
    },
    {
      // Edit title's click opens the editor, and a focus does not, so the key clicks it: a
      // button that already holds the focus - where Escape and Enter leave it - takes no new
      // focus. The title row draws the button only while the issue is open and its title not
      // edited (`IssueTitleRow.tsx`), so the key is offered exactly while a click opens it. The
      // editor the click opens takes the focus, so the key moves the reader.
      effect: "moves the reader",
      id: "title",
      keys: "e",
      label: "Edit the title",
      run: () => headerControl(EDIT_TITLE_BUTTON)?.click(),
      when: () => headerControl(EDIT_TITLE_BUTTON) !== null,
    },
    {
      // The pin writes the issue and leaves the focus where it was.
      effect: "moves nothing",
      id: "pin",
      keys: "Shift+P",
      label: "Pin or unpin the issue",
      run: () => headerControl(PIN_TOGGLE)?.click(),
      when: () => headerControl(PIN_TOGGLE) !== null && outsideInputsAndAskCards(),
    },
    // `a` and `Shift+R` are the approval's only while the focus is on the chip or entry of a
    // document whose request waits on the reader, or on one of its two actions; anywhere else
    // they are left to other bindings of the page. Each presses the action that chip draws, so a
    // key is taken exactly while that action would take a click.
    //
    // Each is a palette row too, offered on the same focus, as a focused row's own actions are
    // (`agents/keyboard.ts`'s pin, `IssueBoard.tsx`'s `o`): the palette reads its rows while the
    // focus is still on the chip and runs the one chosen once the focus is back on it
    // (`SearchPalette.tsx`), and neither key walks a list or repeats an action with a row.
    {
      // Approve sends the review at once, with no dialog, and the focus stays on the chip.
      effect: "moves nothing",
      id: "approve",
      keys: "a",
      label: "Approve the focused approval request",
      run: () => focusedApprovalAction("approve")?.click(),
      when: () => focusedApprovalAction("approve") !== null,
    },
    {
      // Request changes opens its dialog, which takes the focus.
      effect: "moves the reader",
      id: "request-changes",
      keys: "Shift+R",
      label: "Request changes on the focused approval request",
      run: () => focusedApprovalAction("request-changes")?.click(),
      when: () => focusedApprovalAction("request-changes") !== null,
    },
    {
      // `s` puts the focus in a native select and `p` on the priority list's trigger. There every
      // single-key binding is suspended, and the next keystroke is the control's own: the
      // select's type-ahead, or the list's search, which a character typed on its closed trigger
      // opens. So `t` picks Todo or Testing, or opens the priority list, rather than start a
      // view's chord. Escape is the way back out, as it is on the Inbox rows, the board's cards
      // and the architecture rows. The priority's trigger keeps the focus while it is held
      // (`aria-disabled`), so Escape leaves it then too.
      // Leaving the control blurs it, which takes the focus back to the page.
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back out of the focused picker",
      run: () => focusedPicker()?.blur(),
      when: () => focusedPicker() !== null,
    },
  ]);
}
