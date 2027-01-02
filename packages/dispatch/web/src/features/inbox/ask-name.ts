import type { Ask, InboxRow } from "@legion/contracts";
import { cutText } from "@legion/contracts/text-cut";

export type OwnedAsk = Ask & Pick<InboxRow, "document" | "issue">;

export type NamedAsk = Pick<InboxRow, "document" | "id" | "issue" | "issue_key" | "question">;

const CONTROL_NAME_QUESTION_CHARS = 48;

const UNOWNED_LABEL = "Document ask";

export interface AskOrdinal {
  index: number;
  total: number;
}

export interface AskOwner {
  key: string;
  label: string;
}

export function askIssueKey(ask: NamedAsk): string | null {
  return ask.issue?.key ?? ask.issue_key ?? null;
}

export function askOwner(ask: NamedAsk): AskOwner {
  const issue = askIssueKey(ask);
  if (issue !== null) return { key: `issue:${issue}`, label: issue };
  if (ask.document !== undefined) {
    return {
      key: `document:${ask.document.project}/${ask.document.slug}`,
      label: ask.document.name,
    };
  }
  return { key: "none", label: UNOWNED_LABEL };
}

export function askOrdinals(rows: readonly NamedAsk[]): ReadonlyMap<string, AskOrdinal> {
  const byOwner = new Map<string, string[]>();
  for (const row of rows) {
    const key = askOwner(row).key;
    const ids = byOwner.get(key);
    if (ids === undefined) byOwner.set(key, [row.id]);
    else ids.push(row.id);
  }
  const ordinals = new Map<string, AskOrdinal>();
  for (const ids of byOwner.values()) {
    if (ids.length < 2) continue;
    for (const [at, id] of ids.entries()) {
      ordinals.set(id, { index: at + 1, total: ids.length });
    }
  }
  return ordinals;
}

export function controlName(
  ask: NamedAsk,
  ordinal: AskOrdinal | undefined,
  question: string
): string {
  const where = askOwner(ask).label;
  const which =
    ordinal === undefined ? where : `${where}, ask ${ordinal.index} of ${ordinal.total}`;
  const words = question.replace(/\s+/g, " ").trim();
  const short =
    words.length > CONTROL_NAME_QUESTION_CHARS
      ? `${cutText(words, CONTROL_NAME_QUESTION_CHARS).trimEnd()}…`
      : words;
  return `${which}: ${short}`;
}
