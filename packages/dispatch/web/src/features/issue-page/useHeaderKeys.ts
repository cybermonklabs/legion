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
      action: "issue.status",
      effect: "moves the reader",
      label: "Focus the status",
      run: () => headerControl(STATUS_SELECT)?.focus(),
      when: () => headerControl(STATUS_SELECT) !== null,
    },
    {
      action: "issue.priority",
      effect: "moves the reader",
      label: "Focus the priority",
      run: () => headerControl(PRIORITY_TRIGGER_SELECTOR)?.focus(),
      when: () => headerControl(PRIORITY_TRIGGER_SELECTOR) !== null,
    },
    {
      action: "issue.set-priority",
      effect: "moves nothing",
      run: (event) => priorityWrite.submit(Number(event.key) as IssuePriority),
      when: () => headerControl(PRIORITY_TRIGGER_SELECTOR) !== null && outsideInputsAndAskCards(),
    },
    {
      action: "issue.title",
      effect: "moves the reader",
      run: () => headerControl(EDIT_TITLE_BUTTON)?.click(),
      when: () => headerControl(EDIT_TITLE_BUTTON) !== null,
    },
    {
      action: "issue.pin",
      effect: "moves nothing",
      run: () => headerControl(PIN_TOGGLE)?.click(),
      when: () => headerControl(PIN_TOGGLE) !== null && outsideInputsAndAskCards(),
    },
    {
      action: "issue.approve",
      effect: "moves nothing",
      label: "Approve the focused approval request",
      run: () => focusedApprovalAction("approve")?.click(),
      when: () => focusedApprovalAction("approve") !== null,
    },
    {
      action: "issue.request-changes",
      effect: "moves the reader",
      label: "Request changes on the focused approval request",
      run: () => focusedApprovalAction("request-changes")?.click(),
      when: () => focusedApprovalAction("request-changes") !== null,
    },
    {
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
