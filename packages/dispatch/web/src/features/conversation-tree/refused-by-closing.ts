import { ApiError, apiErrorMessage } from "../../api/client";
import type { Line } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const { issueClosed, maybeSaved, savedElsewhere, textUnsaved } = TREE_WORDS.notes;

export function refusalWords(error: unknown, fallback: string): string {
  if (error instanceof ApiError && error.code === "ISSUE_CLOSED") return issueClosed;
  return apiErrorMessage(error, fallback).replace(/^op \d+ \([a-z]+\): /u, "");
}

export function refusedByClosing({ failed }: Line): boolean {
  return failed === issueClosed || failed === textUnsaved(issueClosed);
}

export function mayBeAnotherRow({ failed }: Line): boolean {
  return failed === savedElsewhere || failed === maybeSaved;
}

export function mayGoAgain(line: Line): boolean {
  return refusedByClosing(line) || (line.stored === undefined && !mayBeAnotherRow(line));
}
