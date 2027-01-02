import type { RefObject } from "react";

import type { ListMarks } from "../../components/MultiSelect";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { WINDOW_ROW_ATTRIBUTE } from "../../components/window-row";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { closestMatching, focusedMatching } from "../../lib/roving";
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
export const AGENT_FOLD_SELECTOR = `[${AGENT_FOLD_ATTRIBUTE}]`;
export const AGENT_LIST_SELECTOR = "[data-agents-list]";

export function issuePanelOf(toggle: Element): HTMLElement | null {
  return document.getElementById(toggle.getAttribute("aria-controls") ?? "");
}

export function issueSearchOf(toggle: Element): HTMLElement | null {
  return issuePanelOf(toggle)?.querySelector<HTMLElement>(`[${ISSUE_SEARCH_ATTRIBUTE}]`) ?? null;
}

export interface AgentListItem {
  readonly key: string;
  readonly stop: boolean;
}

export interface AgentListNavigation {
  readonly items: readonly AgentListItem[];
  readonly focusItem: (key: string) => void;
}

export function foldToggleOf(row: HTMLElement): HTMLElement | null {
  return (
    row
      .closest(AGENT_LIST_SELECTOR)
      ?.querySelector<HTMLElement>(
        `[${AGENT_FOLD_ATTRIBUTE}="${CSS.escape(row.dataset.agentSection ?? "")}"] button`
      ) ?? null
  );
}

export function listItemKey(node: Element | null): string | null {
  const item = closestMatching(node, `[${WINDOW_ROW_ATTRIBUTE}]`);
  return item?.getAttribute(WINDOW_ROW_ATTRIBUTE) ?? null;
}

export function listItemNode(list: HTMLElement | null, key: string): HTMLElement | null {
  const item = list?.querySelector(`[${WINDOW_ROW_ATTRIBUTE}="${CSS.escape(key)}"]`);
  return (
    item?.querySelector<HTMLElement>(`${AGENT_ROW_SELECTOR}, ${AGENT_FOLD_SELECTOR} button`) ?? null
  );
}

function stopBeside(items: readonly AgentListItem[], at: number, delta: 1 | -1): string | null {
  const ahead =
    delta === 1 ? items.slice(at + 1) : items.slice(0, at === -1 ? undefined : at).reverse();
  return ahead.find((item) => item.stop)?.key ?? null;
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
    const focused = listItemKey(document.activeElement);
    const at = navigation.items.findIndex((item) => item.key === focused);
    const next = stopBeside(navigation.items, at, delta);
    if (next !== null) navigation.focusItem(next);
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
      effect: "moves the reader",
      id: "search",
      keys: "/",
      label: "Search agents",
      run: () => searchInputRef.current?.focus(),
      when: () => searchInputRef.current !== null,
    },
    {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next agent",
      palette: false,
      run: () => step(1),
      when: () => navigation.items.some((item) => item.stop),
    },
    {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous agent",
      palette: false,
      run: () => step(-1),
      when: () => navigation.items.some((item) => item.stop),
    },
    {
      effect: "moves the reader",
      id: "compose",
      keys: "Enter",
      label: "Message the focused agent",
      run: () =>
        inOpenRow((row) =>
          row.querySelector<HTMLTextAreaElement>(`${AGENT_COMPOSER_SELECTOR} textarea`)?.focus()
        ),
      when: () => focusedAgentRow() !== null,
    },
    {
      effect: "moves the reader",
      id: "issue-picker",
      keys: "i",
      label: "Pick an issue for the message",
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
      effect: "moves nothing",
      id: "pin",
      keys: "Shift+P",
      label: "Pin or unpin the focused agent",
      run: () => focusedAgentRow()?.querySelector<HTMLElement>("[data-agent-pin] button")?.click(),
      when: () => focusedAgentRow() !== null,
    },
    {
      effect: "moves nothing",
      id: "select",
      keys: "x",
      label: "Select or deselect the focused agent",
      palette: false,
      run: () => focusedAgentRow()?.querySelector<HTMLElement>("[data-agent-select]")?.click(),
      when: () => focusedAgentRow() !== null,
    },
    {
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Close the issue picker, or go back to the agent row",
      run: leaveAgentComposer,
      when: () => inAgentComposer() || openPickerOfFocusedRow() !== null,
    },
  ]);
}
