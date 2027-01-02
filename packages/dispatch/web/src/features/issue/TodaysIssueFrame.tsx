import type { IssuePriority } from "@legion/contracts";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { takesPageKeys, useKeymap } from "../../hooks/keymap";
import { outsideAskCard } from "../inbox/ask-card";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { IssueHeader, STATUS_TRIGGER_SELECTOR } from "./IssueHeader";
import { IssueTabs } from "./IssueTabs";
import type { IssueFrameProps, PageFrame } from "./issue-frame";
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

function TodaysIssueFrame({ head, over, route }: IssueFrameProps): ReactNode {
  const priorityWrite = useIssuePriority(
    route.key,
    issuePriority(head?.issue ?? { priority: null })
  );
  useSelectionBarKeys("issue");
  useKeymap("issue", [
    {
      action: "issue.status",
      effect: "moves the reader",
      run: () => usableControl(STATUS_TRIGGER_SELECTOR)?.focus(),
      when: () => usableControl(STATUS_TRIGGER_SELECTOR) !== null,
    },
    {
      action: "issue.priority",
      effect: "moves the reader",
      run: () => usableControl(PRIORITY_TRIGGER_SELECTOR)?.focus(),
      when: () => usableControl(PRIORITY_TRIGGER_SELECTOR) !== null,
    },
    {
      action: "issue.set-priority",
      effect: "moves nothing",
      run: (event) => priorityWrite.submit(Number(event.key) as IssuePriority),
      when: () => usableControl(PRIORITY_TRIGGER_SELECTOR) !== null && outsideInputsAndAskCards(),
    },
    {
      action: "issue.labels",
      effect: "moves the reader",
      run: () => usableControl(LABELS_TRIGGER)?.click(),
      when: () => usableControl(LABELS_TRIGGER) !== null,
    },
    {
      action: "issue.title",
      effect: "moves the reader",
      run: () => usableControl(TITLE_BUTTON)?.click(),
      when: () => usableControl(TITLE_BUTTON) !== null,
    },
    {
      action: "issue.pin",
      effect: "moves nothing",
      run: () => usableControl(PIN_TOGGLE)?.click(),
      when: () => usableControl(PIN_TOGGLE) !== null && outsideInputsAndAskCards(),
    },
    {
      action: "issue.back",
      effect: "moves the reader",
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
  if (head === undefined || over === null) return null;
  return createPortal(
    <IssueHeader
      documentArtifact={head.spec}
      documentPageVersion={head.specVersion}
      isClosed={head.issue.closed_at !== null}
      issue={head.issue}
      priorityWrite={priorityWrite}
      state={head.state}
    />,
    over
  );
}

export const TODAYS_FRAME: PageFrame = {
  Frame: TodaysIssueFrame,
  TabRow: IssueTabs,
  dashboard: "today",
  inset: "",
};
