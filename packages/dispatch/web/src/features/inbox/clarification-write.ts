import type { Write } from "../writes/write-rows";

export function clarificationSubject(askId: string): string {
  return `clarification:${askId}`;
}

export function keptClarificationText(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { body: text } = body as { readonly body?: unknown };
  return typeof text === "string" ? text : undefined;
}

export function clarificationOf(
  row: Write,
  body: unknown
): { askId: string; words: string } | undefined {
  if (typeof body !== "object" || body === null) return undefined;
  const { ask_id: askId } = body as { readonly ask_id?: unknown };
  const words = keptClarificationText(body);
  if (
    typeof askId !== "string" ||
    words === undefined ||
    row.subject !== clarificationSubject(askId)
  ) {
    return undefined;
  }
  return { askId, words };
}
