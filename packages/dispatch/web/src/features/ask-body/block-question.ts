import { createContext, useLayoutEffect, useState } from "react";

/** The element in a decision block, just above the document's own text of the question, where the
 *  block's card draws a wording of the question other than the document's (a rewrite's draft, or
 *  the original), so the question keeps its place when the document's text comes back. */
export const BlockQuestionSlot = createContext<HTMLElement | null>(null);

function words(text: string): string[] {
  const plain = text
    .replace(/!\[[^\]]*\]\([^)]*\)/gu, " ")
    .replace(/\]\([^)]*\)/gu, "]")
    .toLowerCase();
  return plain.match(/[\p{L}\p{N}]{4,}/gu) ?? [];
}

/** The height text takes at width as the page lays it out in flow: from its top to the bottom of
 *  its last drawn child, since that child's bottom margin falls outside the text in flow. A
 *  decision block's own text that the card hides while it draws another wording
 *  (`data-ask-original`) is laid out out of flow and unseen for the one read, so nothing else on
 *  the page moves. */
export function drawnHeight(text: Element, width: number): number {
  const frame = text.parentElement;
  const hidden = frame?.hasAttribute("data-ask-original") === true;
  if (hidden) {
    frame?.style.setProperty("--ask-measure-width", `${width}px`);
    frame?.setAttribute("data-ask-measure", "");
  }
  const top = text.getBoundingClientRect().top;
  let bottom = top;
  for (const child of text.children) {
    const box = child.getBoundingClientRect();
    if (box.height > 0) bottom = Math.max(bottom, box.bottom);
  }
  if (hidden) {
    frame?.removeAttribute("data-ask-measure");
    frame?.style.removeProperty("--ask-measure-width");
  }
  return bottom - top;
}

/** Whether a decision block's document text already draws wording, rather than replaced: true
 *  once the block's text holds most of the words of wording that replaced holds none of, or, where
 *  wording only reorders replaced's words, holds wording's words in its order. Its signal is the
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
    const wanted = words(wording);
    const before = new Set(words(replaced ?? ""));
    const telling = [...new Set(wanted)].filter((word) => !before.has(word));
    const check = (): void => {
      const drawn = words(content.textContent ?? "");
      if (telling.length === 0) {
        setDraws(` ${drawn.join(" ")} `.includes(` ${wanted.join(" ")} `));
        return;
      }
      const present = new Set(drawn);
      setDraws(telling.filter((word) => present.has(word)).length >= telling.length * 0.8);
    };
    check();
    const watch = new MutationObserver(check);
    watch.observe(content, { characterData: true, childList: true, subtree: true });
    return () => watch.disconnect();
  }, [frame, wording, replaced]);
  return frame === null || draws;
}
