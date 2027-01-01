import type { HeldPress } from "./second-press";

export interface HeldItem {
  readonly changes: boolean;
  readonly documents: readonly { readonly name: string; readonly version: number }[];
}

export function heldPressWords(held: HeldPress | undefined, item: HeldItem): string | null {
  if (held === undefined) return null;
  const lead = held.action === "approve" ? "Not approved" : "Not sent";
  if (held.because === "came") return `${lead}: this appeared just as you pressed. Press again.`;
  const [only] = item.documents.length === 1 ? item.documents : [];
  const what =
    only === undefined
      ? "a document has a new version"
      : `${only.name} is now version ${only.version}`;
  const again =
    held.action === "approve"
      ? only === undefined
        ? "approve"
        : "approve it"
      : held.action === "answer" && item.changes
        ? "request changes"
        : "send";
  return `${lead}: ${what}. Press again to ${again}.`;
}
