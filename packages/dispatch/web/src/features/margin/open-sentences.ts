import { useCallback, useSyncExternalStore } from "react";

import type { Comment } from "../../api/types";

export interface MarkedSentence {
  readonly kind: "replace" | "delete" | "insert";
  readonly before: string;
  readonly marked: string;
  readonly after: string;
}

interface OpenDocument {
  readonly artifactId: string;
  readonly sentences: ReadonlyMap<string, MarkedSentence>;
}

const openDocuments = new Map<object, OpenDocument>();
const hearers = new Set<() => void>();

function hear(onChange: () => void): () => void {
  hearers.add(onChange);
  return () => hearers.delete(onChange);
}

export function reportSentences(
  editor: object,
  artifactId: string,
  sentences: ReadonlyMap<string, MarkedSentence> | undefined
): void {
  const was = openDocuments.get(editor);
  if (sentences === undefined) {
    if (!openDocuments.delete(editor)) return;
  } else {
    const kept = new Map(sentences);
    for (const [id, sentence] of kept) {
      const held = was?.sentences.get(id);
      if (held !== undefined && sameSentence(held, sentence)) kept.set(id, held);
    }
    openDocuments.set(editor, { artifactId, sentences: kept });
  }
  for (const onChange of [...hearers]) onChange();
}

function sameSentence(one: MarkedSentence, other: MarkedSentence): boolean {
  return (
    one.kind === other.kind &&
    one.before === other.before &&
    one.marked === other.marked &&
    one.after === other.after
  );
}

export function useOpenSentence(markId: string | undefined): MarkedSentence | undefined {
  return useSyncExternalStore(
    hear,
    useCallback(() => {
      if (markId === undefined) return undefined;
      for (const { sentences } of openDocuments.values()) {
        const sentence = sentences.get(markId);
        if (sentence !== undefined) return sentence;
      }
      return undefined;
    }, [markId])
  );
}

export function useDocumentOpen(artifactId: string | undefined): boolean {
  return useSyncExternalStore(
    hear,
    useCallback(
      () => [...openDocuments.values()].some((open) => open.artifactId === artifactId),
      [artifactId]
    )
  );
}

export function acceptSentence(
  { anchor, suggestion }: Pick<Comment, "anchor" | "suggestion">,
  open: MarkedSentence | undefined
): MarkedSentence | undefined {
  if (open === undefined || anchor === null || suggestion === null) return undefined;
  return withSingleSpaces(open.marked) === withSingleSpaces(anchor.quote) ? open : undefined;
}

function withSingleSpaces(text: string): string {
  return text.replace(/\s+/g, " ");
}
