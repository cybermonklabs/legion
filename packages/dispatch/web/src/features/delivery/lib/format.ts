import { durationText } from "@legion/contracts/elapsed-text";

export function formatMinutes(v: number | null): string {
  return v === null ? "n/a" : durationText(v);
}
