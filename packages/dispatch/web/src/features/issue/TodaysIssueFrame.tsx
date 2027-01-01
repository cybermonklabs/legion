import type { ReactNode } from "react";

import type { IssuePriority } from "../../api/types";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { outsideAskCard } from "../inbox/ask-card";
import { takesPageKeys, useKeymap } from "../shell/keymap";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { IssueHeader, STATUS_TRIGGER_SELECTOR } from "./IssueHeader";
import type { IssueFrameProps, IssuePageFrame } from "./issue-frame";
import { issuePriority } from "./issue-priority";
import { useIssuePriority } from "./useIssuePriority";

const HEADER = "[data-issue-header]";
const LABELS_TRIGGER = 'button[aria-label="Edit labels"]';
const PIN_TOGGLE = 'button[aria-label="Pin issue"], button[aria-label="Unpin issue"]';
const TITLE_BUTTON = 'button[aria-label="Edit title"]';

function usableControl(selector: string): HTMLElement | null {
  const node = document.querySelector(HEADER)?.querySelector<HTMLElement>(selector);
  if (node == null || node.matches('[aria-disabled="true"]')) {
    return null;
  }
  const refused =
    node.getAttribute("aria-disabled") === "true" ||
    (node instanceof HTMLButtonElement && node.disabled);
  return refused ? null : node;
}

function outsideInputsAndAskCards(): boolean {
  return !takesPageKeys(document.activeElement) && outsideAskCard();
}

export function TodaysIssueFrame({ children, head, page, route }: IssueFrameProps): ReactNode {
  const priorityWrite = useIssuePriority(
    route.key,
    issuePriority(head?.issue ?? { priority: null })
  );
  useSelectionBarKeys("issue");
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "status",
      keys: "s",
      label: "Focus the status",
      run: () => usableControl(STATUS_TRIGGER_SELECTOR)?.focus(),
      when: () => usableControl(STATUS_TRIGGER_SELECTOR) !== null,
    },
    {
      effect: "moves the reader",
      id: "priority",
      keys: "p",
      label: "Focus the priority",
      run: () => usableControl(PRIORITY_TRIGGER_SELECTOR)?.focus(),
      when: () => usableControl(PRIORITY_TRIGGER_SELECTOR) !== null,
    },
    {
      effect: "moves nothing",
      id: "set-priority",
      keys: ["0", "1", "2", "3"],
      label: "Set priority P0–P3",
      run: (event) => priorityWrite.submit(Number(event.key) as IssuePriority),
      when: () => usableControl(PRIORITY_TRIGGER_SELECTOR) !== null && outsideInputsAndAskCards(),
    },
    {
      effect: "moves the reader",
      id: "labels",
      keys: "l",
      label: "Edit labels",
      run: () => usableControl(LABELS_TRIGGER)?.click(),
      when: () => usableControl(LABELS_TRIGGER) !== null,
    },
    {
      effect: "moves the reader",
      id: "title",
      keys: "e",
      label: "Edit the title",
      run: () => usableControl(TITLE_BUTTON)?.click(),
      when: () => usableControl(TITLE_BUTTON) !== null,
    },
    {
      effect: "moves nothing",
      id: "pin",
      keys: "Shift+P",
      label: "Pin or unpin the issue",
      run: () => usableControl(PIN_TOGGLE)?.click(),
      when: () => usableControl(PIN_TOGGLE) !== null && outsideInputsAndAskCards(),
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
  if (head === undefined) return children;
  return (
    <section
      className={route.kind === "threads" ? "flex min-h-0 flex-1 flex-col" : undefined}
      ref={page}
    >
      <IssueHeader
        documentArtifact={head.spec}
        documentPageVersion={head.specVersion}
        isClosed={head.issue.closed_at !== null}
        issue={head.issue}
        priorityWrite={priorityWrite}
        state={head.state}
      />
      {children}
    </section>
  );
}

export const TODAYS_FRAME: IssuePageFrame = { Frame: TodaysIssueFrame, dashboard: "today" };
