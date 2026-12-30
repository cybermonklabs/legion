import type { RefObject } from "react";

import type { ListMarks } from "../../components/MultiSelect";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { closestMatching, focusedMatching } from "../shell/roving";
import { useSelectionBarKeys } from "../threads/quote-reply";

const AGENT_ROW_ATTRIBUTE = "data-agent-row";
export const AGENT_ROW_SELECTOR = `[${AGENT_ROW_ATTRIBUTE}]`;
const AGENT_COMPOSER_SELECTOR = "[data-agent-composer]";
const ISSUE_PICKER_ATTRIBUTE = "data-agent-issue-picker";
export const ISSUE_PICKER_SELECTOR = `[${ISSUE_PICKER_ATTRIBUTE}]`;
const ISSUE_SEARCH_ATTRIBUTE = "data-agent-issue-search";
export const ISSUE_LIST_MARKS: ListMarks = {
  search: { [ISSUE_SEARCH_ATTRIBUTE]: "" },
  trigger: { [ISSUE_PICKER_ATTRIBUTE]: "" },
};
const AGENT_FOLD_ATTRIBUTE = "data-agent-fold";
const AGENT_FOLD_SELECTOR = `[${AGENT_FOLD_ATTRIBUTE}]`;
const AGENT_LIST_SELECTOR = "[data-agents-list]";

export function issuePanelOf(toggle: Element): HTMLElement | null {
  return document.getElementById(toggle.getAttribute("aria-controls") ?? "");
}

export function issueSearchOf(toggle: Element): HTMLElement | null {
  return issuePanelOf(toggle)?.querySelector<HTMLElement>(`[${ISSUE_SEARCH_ATTRIBUTE}]`) ?? null;
}

export type AgentListItem =
  | { readonly kind: "row"; readonly id: string }
  | { readonly kind: "fold"; readonly group: string };

export interface AgentListNavigation {
  readonly items: readonly AgentListItem[];
  readonly focusRow: (sessionId: string) => void;
}

export function foldToggleOf(row: HTMLElement): HTMLElement | null {
  return (
    row
      .closest(AGENT_LIST_SELECTOR)
      ?.querySelector<HTMLElement>(
        `[${AGENT_FOLD_ATTRIBUTE}="${row.dataset.agentSection}"] button`
      ) ?? null
  );
}

function focusedItem(items: readonly AgentListItem[]): number {
  const row = closestMatching(document.activeElement, AGENT_ROW_SELECTOR)?.dataset.agentRow;
  if (row !== undefined) {
    return items.findIndex((item) => item.kind === "row" && item.id === row);
  }
  const fold = closestMatching(document.activeElement, AGENT_FOLD_SELECTOR)?.dataset.agentFold;
  if (fold === undefined) return -1;
  return items.findIndex((item) => item.kind === "fold" && item.group === fold);
}

function sessionBeside(items: readonly AgentListItem[], at: number, delta: 1 | -1): string | null {
  if (at === -1) {
    const rows = items.filter((item) => item.kind === "row");
    return (delta === 1 ? rows[0] : rows.at(-1))?.id ?? null;
  }
  for (let index = at + delta; index >= 0 && index < items.length; index += delta) {
    const item = items[index];
    if (item?.kind === "row") return item.id;
  }
  return null;
}

function focusedAgentRow(): HTMLElement | null {
  return focusedMatching(AGENT_ROW_SELECTOR);
}

export function leaveAgentComposer(): void {
  const row = closestMatching(document.activeElement, AGENT_ROW_SELECTOR);
  row?.querySelector<HTMLElement>(`${ISSUE_PICKER_SELECTOR}[aria-expanded="true"]`)?.click();
  row?.focus();
}

function openPickerOfFocusedRow(): HTMLElement | null {
  return (
    focusedAgentRow()?.querySelector<HTMLElement>(
      `${ISSUE_PICKER_SELECTOR}[aria-expanded="true"]`
    ) ?? null
  );
}

function inAgentComposer(): boolean {
  return closestMatching(document.activeElement, AGENT_COMPOSER_SELECTOR) !== null;
}

export function useAgentsKeymap(
  navigation: AgentListNavigation,
  searchInputRef: RefObject<HTMLInputElement | null>
): void {
  const step = (delta: 1 | -1) => {
    const next = sessionBeside(navigation.items, focusedItem(navigation.items), delta);
    if (next !== null) navigation.focusRow(next);
  };
  const inOpenRow = (act: (row: HTMLElement) => void) => {
    const row = focusedAgentRow();
    if (row === null) return;
    const toggle = row.querySelector<HTMLElement>("[data-agent-toggle]");
    if (toggle?.getAttribute("aria-expanded") === "false") toggle.click();
    const acted = abortOnReaderAct();
    requestAnimationFrame(() => {
      if (!claimUnacted(acted)) return;
      act(row);
    });
  };
  useKeymapScope("agents");
  useSelectionBarKeys("agents", { asks: false });
  useKeymap("agents", [
    {
      action: "agents.search",
      effect: "moves the reader",
      run: () => searchInputRef.current?.focus(),
      when: () => searchInputRef.current !== null,
    },
    {
      action: "agents.next",
      effect: "moves the reader",
      palette: false,
      run: () => step(1),
      when: () => navigation.items.some((item) => item.kind === "row"),
    },
    {
      action: "agents.previous",
      effect: "moves the reader",
      palette: false,
      run: () => step(-1),
      when: () => navigation.items.some((item) => item.kind === "row"),
    },
    {
      action: "agents.compose",
      effect: "moves the reader",
      run: () =>
        inOpenRow((row) =>
          row.querySelector<HTMLTextAreaElement>(`${AGENT_COMPOSER_SELECTOR} textarea`)?.focus()
        ),
      when: () => focusedAgentRow() !== null,
    },
    {
      action: "agents.issue-picker",
      effect: "moves the reader",
      run: () =>
        inOpenRow((row) => {
          const toggle = row.querySelector<HTMLElement>(ISSUE_PICKER_SELECTOR);
          if (toggle?.getAttribute("aria-expanded") === "true") {
            issueSearchOf(toggle)?.focus();
            return;
          }
          toggle?.click();
        }),
      when: () => {
        const row = focusedAgentRow();
        return (
          row?.hasAttribute("data-agent-can-pick-issue") === true &&
          row.querySelector<HTMLButtonElement>(ISSUE_PICKER_SELECTOR)?.disabled !== true
        );
      },
    },
    {
      action: "agents.pin",
      effect: "moves nothing",
      run: () => focusedAgentRow()?.querySelector<HTMLElement>("[data-agent-pin] button")?.click(),
      when: () => focusedAgentRow() !== null,
    },
    {
      action: "agents.select",
      effect: "moves nothing",
      palette: false,
      run: () => focusedAgentRow()?.querySelector<HTMLElement>("[data-agent-select]")?.click(),
      when: () => focusedAgentRow() !== null,
    },
    {
      action: "agents.back",
      effect: "moves the reader",
      inEditable: true,
      run: leaveAgentComposer,
      when: () => inAgentComposer() || openPickerOfFocusedRow() !== null,
    },
  ]);
}
