import type { IssuePriority } from "@legion/contracts";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { STATUS_TRIGGER_SELECTOR } from "../../components/list/status-select";
import { takesPageKeys, useKeymap } from "../../hooks/keymap";
import { outsideAskCard } from "../inbox/ask-card";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { ACTION_WORDS, CHIP_ACTIONS, chipBox } from "./approval-chip-box";
import { ISSUE_ACTIONS_BUTTON } from "./IssueActionsMenu";
import { EDIT_TITLE_BUTTON } from "./IssueTitleRow";
import { usableControl } from "./usable-control";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

const HEADER = "[data-issue-header]";

function headerControl(selector: string): HTMLElement | null {
  const node = document.querySelector(HEADER)?.querySelector<HTMLElement>(selector) ?? null;
  return usableControl(node) ? node : null;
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
  return !takesPageKeys(document.activeElement) && outsideAskCard();
}

export function useHeaderKeys(
  priorityWrite: IssuePriorityWrite,
  { pin, togglePin }: Pick<IssueHeaderWrites, "pin" | "togglePin">
): void {
  useKeymap("issue", [
    {
      action: "issue.status",
      effect: "moves the reader",
      run: () => headerControl(STATUS_TRIGGER_SELECTOR)?.focus(),
      when: () => headerControl(STATUS_TRIGGER_SELECTOR) !== null,
    },
    {
      action: "issue.priority",
      effect: "moves the reader",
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
      run: togglePin,
      when: () =>
        !pin.isPending &&
        headerControl(ISSUE_ACTIONS_BUTTON) !== null &&
        outsideInputsAndAskCards(),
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
        const header = document.querySelector(HEADER);
        return (
          active === header?.querySelector(STATUS_TRIGGER_SELECTOR) ||
          active === header?.querySelector(PRIORITY_TRIGGER_SELECTOR)
        );
      },
    },
  ]);
}
