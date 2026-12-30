import { CONTROL_LABELS } from "./page-words";

export const PAGE_SIZE = 20;

export const SHOW_MORE = new RegExp(`^${CONTROL_LABELS.show_more}`, "u");

export const DRAWN_NUMBER = "\\d{1,3}(?:,\\d{3})*";

export function drawnNumber(value: number): string {
  return value.toLocaleString("en-US");
}

export function numberDrawn(words: string): number {
  return Number(new RegExp(DRAWN_NUMBER, "u").exec(words)?.[0].replaceAll(",", ""));
}

export function showMoreName(left: number | `${number}+`): string {
  const number = typeof left === "number" ? drawnNumber(left) : left;
  return `${CONTROL_LABELS.show_more} · ${number} ${CONTROL_LABELS.show_more_left}`;
}
