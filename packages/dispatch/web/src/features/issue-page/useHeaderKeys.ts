import type { IssuePriority } from "../../api/types";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { outsideAskCard } from "../inbox/ask-card";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { useKeymap } from "../shell/keymap";
import { ACTION_WORDS, CHIP_ACTIONS, chipBox } from "./approval-chip-box";
import { EDIT_TITLE_BUTTON } from "./IssueTitleRow";
import { PROPERTY_LABELS } from "./property-labels";
import { usableControl } from "./usable-control";

const HEADER = "[data-issue-header]";
const PIN_TOGGLE = 'button[data-issue-action="pin"]';
const STATUS_SELECT = `select[aria-label="${PROPERTY_LABELS.status}"]`;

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

function headerControl(selector: string): HTMLElement | null {
  const node = document.querySelector(HEADER)?.querySelector<HTMLElement>(selector);
  if (node == null) {
    return null;
  }
  const bound = selector === PIN_TOGGLE ? menuGroup(node) : null;
  return usableControl(node, bound) ? node : null;
}

function focusedApprovalAction(action: keyof typeof ACTION_WORDS): HTMLButtonElement | null {
  const header = document.querySelector(HEADER);
  const active = document.activeElement;
  if (header == null || !(active instanceof HTMLElement) || !header.contains(active)) {
    return null;
  }
  const found = chipBox(active, header);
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

function outsideInputsAndAskCards(): boolean {
  return !(document.activeElement instanceof HTMLInputElement) && outsideAskCard();
}

export function useHeaderKeys(priorityWrite: IssuePriorityWrite): void {
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "status",
      keys: "s",
      label: "Focus the status",
      run: () => headerControl(STATUS_SELECT)?.focus(),
      when: () => headerControl(STATUS_SELECT) !== null,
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
      when: () => headerControl(PRIORITY_TRIGGER_SELECTOR) !== null && outsideInputsAndAskCards(),
    },
    {
      effect: "moves the reader",
      id: "title",
      keys: "e",
      label: "Edit the title",
      run: () => headerControl(EDIT_TITLE_BUTTON)?.click(),
      when: () => headerControl(EDIT_TITLE_BUTTON) !== null,
    },
    {
      effect: "moves nothing",
      id: "pin",
      keys: "Shift+P",
      label: "Pin or unpin the issue",
      run: () => headerControl(PIN_TOGGLE)?.click(),
      when: () => headerControl(PIN_TOGGLE) !== null && outsideInputsAndAskCards(),
    },
    {
      effect: "moves nothing",
      id: "approve",
      keys: "a",
      label: "Approve the focused approval request",
      run: () => focusedApprovalAction("approve")?.click(),
      when: () => focusedApprovalAction("approve") !== null,
    },
    {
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
      label: "Back out of the focused header control",
      run: () => (document.activeElement as HTMLElement | null)?.blur(),
      when: () => {
        const active = document.activeElement;
        return (
          active === headerControl(STATUS_SELECT) ||
          active === document.querySelector(HEADER)?.querySelector(PRIORITY_TRIGGER_SELECTOR)
        );
      },
    },
  ]);
}
