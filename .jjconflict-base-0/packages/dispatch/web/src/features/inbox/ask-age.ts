import { ageText } from "@legion/contracts/elapsed-text";

export function formatAskAge(createdAt: string, now = Date.now()): string {
  const openedAt = Date.parse(createdAt);
  if (Number.isNaN(openedAt)) return createdAt;

  return ageText(now - openedAt, "short");
}
