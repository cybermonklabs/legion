import { createContext, useLayoutEffect, useState } from "react";

/** The element in a decision block, just above the document's own text of the question, where the
 *  block's card draws a wording of the question other than the document's (a rewrite's draft, or
 *  the original), so the question keeps its place when the document's text comes back. */
export const BlockQuestionSlot = createContext<HTMLElement | null>(null);

function words(text: string): Set<string> {
  const plain = text
    .replace(/!\[[^\]]*\]\([^)]*\)/gu, " ")
    .replace(/\]\([^)]*\)/gu, "]")
    .toLowerCase();
  return new Set(plain.match(/[\p{L}\p{N}]{4,}/gu) ?? []);
}

/** Whether a decision block's document text already draws wording, rather than replaced: true
 *  once the block's text holds the words of wording that replaced holds none of. Its signal is the
 *  words alone, since the document draws links, pictures and references in its own way. Off a
 *  decision block (frame null) it is true. */
export function useBlockDraws(
  frame: Element | null,
  wording: string | undefined,
  replaced: string | undefined
): boolean {
  const [draws, setDraws] = useState(false);
  useLayoutEffect(() => {
    const content = frame?.querySelector(":scope > [data-proof-block-content]");
    if (content == null || wording === undefined) {
      setDraws(false);
      return undefined;
    }
    const before = words(replaced ?? "");
    const telling = [...words(wording)].filter((word) => !before.has(word));
    const check = (): void => {
      const drawn = words(content.textContent ?? "");
      const found = telling.filter((word) => drawn.has(word)).length;
      setDraws(found >= telling.length * 0.8);
    };
    check();
    const watch = new MutationObserver(check);
    watch.observe(content, { characterData: true, childList: true, subtree: true });
    return () => watch.disconnect();
  }, [frame, wording, replaced]);
  return frame === null || draws;
}
