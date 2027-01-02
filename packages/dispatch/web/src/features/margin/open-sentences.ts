import type { Anchor, Comment } from "@legion/contracts";
import { useCallback, useSyncExternalStore } from "react";

export interface MarkedSentence {
  readonly kind: "replace" | "delete" | "insert";
  readonly before: string;
  readonly marked: string;
  readonly quoted: string;
  readonly after: string;
  readonly atBlockEdge?: true;
  readonly inCodeBlock?: true;
}

const UNSEEN = /[\p{White_Space}\p{Default_Ignorable_Code_Point}\p{Cc}\u2800]+/gu;

export const unseenAsSpaces = (text: string) =>
  text.replace(UNSEEN, (run) => " ".repeat(run.length));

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
    one.quoted === other.quoted &&
    one.after === other.after &&
    one.atBlockEdge === other.atBlockEdge &&
    one.inCodeBlock === other.inCodeBlock
  );
}

export function useOpenSentence(
  anchor: Pick<Anchor, "artifact_id" | "mark_id"> | null | undefined
): OpenSentence | undefined {
  const artifactId = anchor?.artifact_id;
  const markId = anchor?.mark_id;
  return useSyncExternalStore(
    hear,
    useCallback(() => {
      if (markId === undefined) return undefined;
      let lost: OpenSentence | undefined;
      for (const open of openDocuments.values()) {
        if (open.artifactId !== artifactId) continue;
        const sentence = open.sentences.get(markId);
        if (sentence?.connected === true) return sentence;
        lost ??= sentence;
      }
      return lost;
    }, [artifactId, markId])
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
  return open?.connected === true && open.quoted === anchor?.quote;
}
