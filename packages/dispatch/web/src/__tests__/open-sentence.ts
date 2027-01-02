import type { Comment } from "@legion/contracts";
import { act } from "@testing-library/react";

import { type MarkedSentence, reportSentences } from "../features/margin/open-sentences";

const editor = {};

type Anchored = Pick<Comment, "anchor"> & { readonly mark?: MarkedSentence["kind"] };

export const CHANGES = [
  {
    described: "It reads removed old words added new words in the text.",
    mark: "replace",
    name: "changed words",
    quote: "old words",
    replaceWith: "new words",
  },
  {
    described: "It reads removed white space in the text.",
    mark: "delete",
    name: "white space alone",
    quote: "  ",
    replaceWith: "",
  },
  {
    described: "It reads added new words in the text.",
    mark: "insert",
    name: "an inserted text",
    quote: "new words",
    replaceWith: "",
  },
] as const satisfies readonly {
  described: string;
  mark: MarkedSentence["kind"];
  name: string;
  quote: string;
  replaceWith: string;
}[];

function report(
  suggestions: readonly Anchored[],
  { connected, marked }: { readonly connected: boolean; readonly marked?: string }
): void {
  const sentences = new Map<string, MarkedSentence>();
  for (const { anchor, mark } of suggestions) {
    if (anchor === null) continue;
    sentences.set(anchor.mark_id, {
      after: " in the text.",
      before: "It reads ",
      kind: mark ?? "replace",
      marked: marked ?? anchor.quote,
      quoted: marked ?? anchor.quote,
    });
  }
  const artifact = suggestions[0]?.anchor?.artifact_id ?? "";
  act(() => reportSentences(editor, artifact, sentences, connected));
}

export function openWithSentences(...suggestions: readonly Anchored[]): void {
  report(suggestions, { connected: true });
}

const withoutAccept = {
  "the connection is lost": { connected: false },
  "somebody typed in the marked words": { connected: true, marked: "other words" },
} as const;

type WithoutAccept = keyof typeof withoutAccept;

export const WITHOUT_ACCEPT = Object.keys(withoutAccept) as WithoutAccept[];

export function openWithoutAccept(why: WithoutAccept, ...suggestions: readonly Anchored[]): void {
  report(suggestions, withoutAccept[why]);
}

export function closeOpenDocument(): void {
  act(() => reportSentences(editor, "", undefined, false));
}
