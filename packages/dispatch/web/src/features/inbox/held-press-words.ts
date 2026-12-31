import type { HeldPress } from "./second-press";

export interface HeldItem {
  readonly changes: boolean;
  readonly documents: readonly { readonly name: string; readonly version: number }[];
  readonly kind: "question" | "request";
}

const AGAIN: Record<HeldPress["action"], string> = {
  answer: "send your answer",
  approve: "approve it",
  "ask back": "send your reply",
  decline: "decline it",
  reply: "send your reply",
  retry: "send it",
};

export function heldPressWords(held: HeldPress | undefined, item: HeldItem): string | null {
  if (held === undefined) return null;
  const { action, because } = held;
  const [only] = item.documents.length === 1 ? item.documents : [];
  const version = because === "version" ? only?.version : undefined;
  const what =
    because === "came"
      ? `this ${item.kind} appeared`
      : only === undefined
        ? `this ${item.kind} changed`
        : `${only.name} changed to version ${only.version}`;
  const again =
    action === "answer" && item.changes
      ? version === undefined
        ? "send your request for changes"
        : `request changes to version ${version}`
      : action === "approve" && version !== undefined
        ? `approve version ${version}`
        : AGAIN[action];
  return `${action === "approve" ? "Not approved" : "Not sent"}: ${what} just as you pressed. Press again to ${again}.`;
}
