import { createContext, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

export const BlockQuestionSlot = createContext<HTMLElement | null>(null);

function words(text: string): string[] {
  const plain = text
    .replace(/!\[[^\]]*\]\([^)]*\)/gu, " ")
    .replace(/\]\([^)]*\)/gu, "]")
    .replace(/\bdispatch:\/\//giu, "")
    .toLowerCase();
  return plain.match(/[\p{L}\p{N}]+/gu) ?? [];
}

function drawnHeight(text: Element, width: number): number {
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
  const [drawn, setDrawn] = useState<{ frame: Element; wording: string }>();
  useLayoutEffect(() => {
    if (frame === null || wording === undefined) return undefined;
    const wanted = words(wording);
    const previous = words(replaced ?? "");
    let start = 0;
    while (start < wanted.length && previous[start] === wanted[start]) start++;
    let tail = 0;
    while (
      tail < Math.min(wanted.length, previous.length) - start &&
      previous.at(-1 - tail) === wanted.at(-1 - tail)
    ) {
      tail++;
    }
    const changed = wanted.slice(Math.max(0, start - 2), wanted.length - tail + 2);
    const before = new Set(previous);
    const telling = [...new Set(wanted)].filter((word) => !before.has(word));
    const check = (): void => {
      const content = frame.querySelector(":scope > [data-proof-block-content]");
      const text = Array.from(content?.children ?? [], (child) => child.textContent).join(" ");
      const actual = words(text || content?.textContent || "");
      const present = new Set(actual);
      const matches =
        telling.length === 0
          ? changed.length === 0 || ` ${actual.join(" ")} `.includes(` ${changed.join(" ")} `)
          : telling.every((word) => present.has(word));
      setDrawn((last) => {
        if (!matches || content === null) return undefined;
        return last?.frame === frame && last.wording === wording ? last : { frame, wording };
      });
    };
    check();
    const watch = new MutationObserver(check);
    watch.observe(frame, { characterData: true, childList: true, subtree: true });
    return () => watch.disconnect();
  }, [frame, wording, replaced]);
  return frame === null || (drawn?.frame === frame && drawn.wording === wording);
}

interface Placement {
  readonly askId: string;
  readonly draft: string | undefined;
  readonly editorReady: boolean;
  readonly growing: boolean;
  readonly original: string | undefined;
  readonly root: Element | null;
  readonly slot: HTMLElement | null;
}

export function useBlockQuestionPlacement({
  askId,
  draft,
  editorReady,
  growing,
  original,
  root,
  slot,
}: Placement): {
  readonly wording: string | undefined;
  readonly ref: (box: HTMLElement | null) => void;
} {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const [held, setHeld] = useState<{ askId: string; text: string }>();
  const previousStep = useRef(0);
  const received = original ?? draft;
  const wording = received ?? (held?.askId === askId ? held.text : undefined);
  useLayoutEffect(() => {
    if (slot === null) {
      setHeld(undefined);
    } else if (received !== undefined) {
      setHeld({ askId, text: received });
    }
  }, [askId, received, slot]);

  const frame = slot?.parentElement;
  useLayoutEffect(() => {
    if (frame == null || box === null || !box.isConnected) return undefined;
    const editor = frame.querySelector(":scope > [data-proof-block-content]");
    if (editor === null) return undefined;
    previousStep.current = 0;
    box.style.height = `${drawnHeight(editor, box.getBoundingClientRect().width)}px`;
    box.style.overflow = "clip";
    frame.setAttribute("data-ask-original", "");
    return () => {
      frame.removeAttribute("data-ask-original");
      box.style.removeProperty("height");
      box.style.removeProperty("overflow");
    };
  }, [box, frame]);

  useLayoutEffect(() => {
    if (box === null || frame == null || !box.isConnected) return undefined;
    const drawing = box.firstElementChild;
    if (drawing === null) return undefined;
    const returning = !growing && original === undefined && draft === undefined;
    const motion = window.matchMedia?.("(prefers-reduced-motion: reduce)");
    const options = root?.querySelector("fieldset:has([data-ask-option])");
    let pending = 0;
    const draw = (): void => {
      pending = 0;
      if (!box.isConnected) return;
      const current = box.getBoundingClientRect();
      const editor = frame.querySelector(":scope > [data-proof-block-content]");
      if (editor === null || (returning && !editorReady)) return;
      const natural = drawing.getBoundingClientRect().height;
      const height = returning
        ? drawnHeight(editor, current.width)
        : growing ? Math.max(current.height, natural) : natural;
      if (height <= 0) return;
      const difference = height - current.height;
      const reduced = motion?.matches === true;
      const fits = Math.abs(difference) <= 0.5;
      const optionsHeight = options?.parentElement?.getBoundingClientRect().height;
      const optionsFit =
        optionsHeight === undefined ||
        Math.abs(optionsHeight - (options?.getBoundingClientRect().height ?? 0)) <= 0.5;
      if (returning && (reduced || (fits && optionsFit))) {
        flushSync(() => setHeld(undefined));
      } else if (!fits) {
        const limit = previousStep.current === 0 ? 8 : Math.min(8, previousStep.current + 1);
        const step = Math.min(limit, Math.max(0.5, Math.abs(difference) / 8));
        previousStep.current = reduced ? 0 : step;
        box.style.height = `${reduced ? height : current.height + Math.sign(difference) * step}px`;
        if (!reduced) schedule();
      } else {
        previousStep.current = 0;
        if (returning) schedule();
      }
    };
    function schedule(): void {
      if (pending === 0) pending = requestAnimationFrame(draw);
    }
    const resize = new ResizeObserver(schedule);
    resize.observe(drawing);
    resize.observe(frame);
    motion?.addEventListener("change", schedule);
    schedule();
    return () => {
      cancelAnimationFrame(pending);
      resize.disconnect();
      motion?.removeEventListener("change", schedule);
    };
  }, [box, draft, editorReady, frame, growing, original, root]);

  return { ref: setBox, wording };
}
