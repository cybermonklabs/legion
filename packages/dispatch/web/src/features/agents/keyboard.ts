import type { RefObject } from "react";

import type { ListMarks } from "../../components/MultiSelect";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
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
export const AGENT_LIST_ITEM_SELECTOR = "[data-row-key]";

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

export function listItemKey(node: Element | null): string | undefined {
  return closestMatching(node, AGENT_LIST_ITEM_SELECTOR)?.dataset.rowKey;
}

export function listItemNode(list: HTMLElement | null, key: string): HTMLElement | null {
  const item = list?.querySelector(`[data-row-key="${CSS.escape(key)}"]`);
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
      when: () => navigation.items.some((item) => item.stop),
    },
    {
      action: "agents.previous",
      effect: "moves the reader",
      palette: false,
      run: () => step(-1),
      when: () => navigation.items.some((item) => item.stop),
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
      run: leaveAgentComposer,
      when: () => inAgentComposer() || openPickerOfFocusedRow() !== null,
    },
  ]);
}
