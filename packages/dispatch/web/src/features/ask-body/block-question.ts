import { createContext, useLayoutEffect, useState } from "react";

export const BlockQuestionSlot = createContext<HTMLElement | null>(null);

function words(text: string): string[] {
  const plain = text
    .replace(/!\[[^\]]*\]\([^)]*\)/gu, " ")
    .replace(/\]\([^)]*\)/gu, "]")
    .toLowerCase();
  return plain.match(/[\p{L}\p{N}]{4,}/gu) ?? [];
}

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
