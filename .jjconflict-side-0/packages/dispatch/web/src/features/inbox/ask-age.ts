import { ageText } from "@legion/contracts/elapsed-text";

/** Formats an ask's elapsed open time for compact human-blocker surfaces. */
export function formatAskAge(createdAt: string, now = Date.now()): string {
  const openedAt = Date.parse(createdAt);
  if (Number.isNaN(openedAt)) return createdAt;

  return ageText(now - openedAt, "short");
}
