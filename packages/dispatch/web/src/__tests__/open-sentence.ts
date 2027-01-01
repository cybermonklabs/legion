import { act } from "@testing-library/react";

import type { Comment } from "../api/types";
import { type MarkedSentence, reportSentences } from "../features/margin/open-sentences";

const editor = {};

export function openWithSentences(...suggestions: readonly Pick<Comment, "anchor">[]): void {
  const sentences = new Map<string, MarkedSentence>();
  for (const { anchor } of suggestions) {
    if (anchor === null) continue;
    sentences.set(anchor.mark_id, {
      after: " in the text.",
      before: "It reads ",
      kind: "replace",
      marked: anchor.quote,
    });
  }
  const artifact = suggestions[0]?.anchor?.artifact_id ?? "";
  act(() => reportSentences(editor, artifact, sentences));
}

export function closeOpenDocument(): void {
  act(() => reportSentences(editor, "", undefined));
}
