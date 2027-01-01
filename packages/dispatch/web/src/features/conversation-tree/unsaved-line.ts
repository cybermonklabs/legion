import { readEntry } from "../writes/tab-storage";

interface Words {
  readonly negative?: string;
  readonly text?: string;
}

interface HeldWords extends Words {
  readonly guess?: Words & { readonly typedOver?: object };
  readonly savedNegative?: string;
  readonly savedText?: string;
}

const KEPT_PREFIX = "dispatch.tree-lines.v2:";

export function prefixOf(login: string): string {
  return `${KEPT_PREFIX}${encodeURIComponent(login)}:`;
}

export function keptLinesEntry(login: string, issueKey: string): string {
  return `${prefixOf(login)}${issueKey}`;
}

export const trimmed = (words: string | undefined) => (words ?? "").trim();

export function holdsUnsaved(line: HeldWords): boolean {
  const { guess, negative, savedNegative, savedText, text } = line;
  if (trimmed(text) === "" && trimmed(negative) === "") return false;
  if (guess?.typedOver !== undefined) return true;
  const saved = guess ?? { negative: savedNegative, text: savedText };
  return trimmed(text) !== trimmed(saved.text) || trimmed(negative) !== trimmed(saved.negative);
}

export function holdsUnsavedLine(login: string, issueKey: string): boolean {
  try {
    const held = readEntry(window.localStorage, keptLinesEntry(login, issueKey));
    return Array.isArray(held) && (held as readonly HeldWords[]).some(holdsUnsaved);
  } catch {
    return false;
  }
}
