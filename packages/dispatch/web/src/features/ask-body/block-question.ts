import { createContext, useLayoutEffect, useState } from "react";

import { loadedEngine } from "../refs/markdown-engine";

export const BlockQuestionSlot = createContext<HTMLElement | null>(null);

function words(text: string): string {
  return (
    text
      .replace(/!\[[^\]]*\]\([^)]*\)/gu, " ")
      .replace(/\]\([^)]*\)/gu, "]")
      .replace(/dispatch:\/\/(?=[A-Z][A-Z0-9]*-\d+\b)/gu, "")
      .match(/[\p{L}\p{N}]+/gu)
      ?.join(" ") ?? ""
  );
}

function drawsWording(content: Element, wanted: string, parsed: string): boolean {
  const question = content.cloneNode(true) as Element;
  for (const extra of question.querySelectorAll(":scope > ul, .ProseMirror-widget")) extra.remove();
  for (const lineBreak of question.querySelectorAll("br")) lineBreak.replaceWith(" ");
  const text = Array.from(question.children, (child) => child.textContent).join(" ");
  const drawn = words(text || question.textContent || "");
  return drawn === wanted || (parsed !== "" && drawn === parsed);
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

export function useBlockDraws(frame: Element | null, wording: string | undefined): boolean {
  const [drawn, setDrawn] = useState<{ content: Element; wording: string }>();
  useLayoutEffect(() => {
    if (frame === null || wording === undefined) {
      setDrawn(undefined);
      return undefined;
    }
    const wanted = words(wording);
    const markdown = loadedEngine()?.parse(wording);
    const parsed = markdown ? words(markdown.textBetween(0, markdown.content.size, " ", " ")) : "";
    const check = (): void => {
      const content = frame.querySelector(":scope > [data-proof-block-content]");
      if (!content?.isConnected || !drawsWording(content, wanted, parsed)) {
        setDrawn(undefined);
        return;
      }
      setDrawn((last) =>
        last?.content === content && last.wording === wording ? last : { content, wording }
      );
    };
    check();
    const watch = new MutationObserver(check);
    watch.observe(frame, { characterData: true, childList: true, subtree: true });
    return () => watch.disconnect();
  }, [frame, wording]);
  return (
    frame === null ||
    (drawn?.wording === wording &&
      drawn?.content.isConnected === true &&
      drawn.content.parentElement === frame)
  );
}
