import type { AskTurn } from "@legion/contracts";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { UNASSIGNED_FILTER_VALUE } from "../../api/inbox-one-read";
import { askTurn } from "./ask-turn";
import { answeredWaitingOn, askWaitingOnPerson, type InboxListRow } from "./list-row";
import { isSnoozed } from "./snooze";

export type InboxSection = AskTurn | "later";

export const INBOX_SECTIONS = ["human", "agent", "later"] as const;

const SECTION_TITLES: Record<InboxSection, string> = {
  agent: "Waiting on agents",
  human: DISPATCH_NAMES.waiting_on_you,
  later: "Snoozed",
};

export function isMine(row: InboxListRow, viewer: string): boolean {
  if (row.kind !== "ask") return true;
  return askWaitingOnPerson(row.ask) === viewer;
}

export function isUnassigned(row: InboxListRow): boolean {
  return row.kind === "ask" && askWaitingOnPerson(row.ask) === null;
}

export function selectionKeepsThreads(selection: readonly string[], viewer: string): boolean {
  return selection.length === 0 || selection.includes(viewer);
}

export function inAssigneeFilter(
  row: InboxListRow,
  selection: readonly string[],
  viewer: string
): boolean {
  if (row.kind === "thread") return selectionKeepsThreads(selection, viewer);
  if (selection.length === 0) return true;
  if (row.kind === "answered" && selection.includes(viewer)) return true;
  const person =
    row.kind === "answered" ? answeredWaitingOn(row.answered) : askWaitingOnPerson(row.ask);
  if (person === null) return selection.includes(UNASSIGNED_FILTER_VALUE);
  return selection.includes(person);
}

export function isOwnList(selection: readonly string[], viewer: string): boolean {
  return selection.length === 1 && selection[0] === viewer;
}

export function sectionTitles(
  selection: readonly string[],
  viewer: string
): Record<InboxSection, string> {
  if (isOwnList(selection, viewer)) return SECTION_TITLES;
  return { ...SECTION_TITLES, human: "Waiting on a person" };
}

export function sectionOf(row: InboxListRow, now: number): InboxSection | undefined {
  if (row.kind !== "ask") return "human";
  if (isSnoozed(row.ask, now)) return "later";
  return askTurn(row.ask.waiting_on);
}
