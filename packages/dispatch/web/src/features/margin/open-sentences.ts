import { useCallback, useSyncExternalStore } from "react";

import type { Comment } from "../../api/types";

export interface MarkedSentence {
  readonly kind: "replace" | "delete" | "insert";
  readonly before: string;
  readonly marked: string;
  readonly after: string;
  readonly atBlockEdge?: true;
}

interface OpenSentence extends MarkedSentence {
  readonly connected: boolean;
}

interface OpenDocument {
  readonly artifactId: string;
  readonly sentences: ReadonlyMap<string, OpenSentence>;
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
  sentences: ReadonlyMap<string, MarkedSentence> | undefined,
  connected: boolean
): void {
  const was = openDocuments.get(editor);
  if (sentences === undefined) {
    if (!openDocuments.delete(editor)) return;
  } else {
    const kept = new Map<string, OpenSentence>();
    for (const [id, sentence] of sentences) {
      const now = { ...sentence, connected };
      const held = was?.sentences.get(id);
      kept.set(id, held !== undefined && sameSentence(held, now) ? held : now);
    }
    openDocuments.set(editor, { artifactId, sentences: kept });
  }
  for (const onChange of [...hearers]) onChange();
}

function sameSentence(one: OpenSentence, other: OpenSentence): boolean {
  return (
    one.connected === other.connected &&
    one.kind === other.kind &&
    one.before === other.before &&
    one.marked === other.marked &&
    one.after === other.after &&
    one.atBlockEdge === other.atBlockEdge
  );
}

export function useOpenSentence(markId: string | undefined): OpenSentence | undefined {
  return useSyncExternalStore(
    hear,
    useCallback(() => {
      if (markId === undefined) return undefined;
      let lost: OpenSentence | undefined;
      for (const { sentences } of openDocuments.values()) {
        const sentence = sentences.get(markId);
        if (sentence?.connected === true) return sentence;
        lost ??= sentence;
      }
      return lost;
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

export function mayAccept(
  { anchor }: Pick<Comment, "anchor">,
  open: OpenSentence | undefined
): boolean {
  if (open?.connected !== true || anchor === null) return false;
  return withSingleSpaces(open.marked) === withSingleSpaces(anchor.quote);
}

function withSingleSpaces(text: string): string {
  return text.replace(/\s+/g, " ");
}
