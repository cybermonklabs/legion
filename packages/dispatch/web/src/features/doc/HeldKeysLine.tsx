import { Button, NOTICE_LAYER } from "@legion/design/ui";
import { WAY_OUT_OF_A_TEXT } from "@legion/proof-editor/list-tab-exit";
import { type ReactNode, useLayoutEffect, useRef } from "react";

import { useTooltips } from "../../components/tooltips";
import { pagePaperBg } from "../../theme/classes";
import {
  borderStrong,
  pageInkText,
  pageLineBorder,
  surfaceBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "../shell/save-before-reload";
import { HELD_KEYS_LINE, type HeldKeys, keepHoldOverReload } from "../shell/typing-hold";

export type TextIs = "coming back" | "there" | "closed" | "of a retired build";

const EDGE_PX = 8;

export function wordsOf(text: TextIs): string {
  switch (text) {
    case "coming back":
      return `The text is coming back. Your keys are not going into it yet. Press ${WAY_OUT_OF_A_TEXT}, to use the page.`;
    case "there":
      return `Your keys are not going into the document. Click into the text to type on, or press ${WAY_OUT_OF_A_TEXT}, to use the page.`;
    case "closed":
      return `This document takes no text now. Click beside it or press ${WAY_OUT_OF_A_TEXT}, to use the page.`;
    case "of a retired build":
      return `Dispatch was updated. Reload the page to type on, or press ${WAY_OUT_OF_A_TEXT}, to use the page.`;
  }
}

function within(value: number, least: number, most: number): number {
  return Math.max(least, Math.min(value, most));
}

export function HeldKeysLine({
  held,
  text,
}: {
  readonly held: HeldKeys | undefined;
  readonly text: TextIs;
}): ReactNode {
  const tooltips = useTooltips();
  const reload = usePersonReload(keepHoldOverReload);
  const line = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = line.current;
    const place = element?.parentElement;
    if (held === undefined || element === null || place == null) return;
    const { left, top } = held.at ?? { left: 0, top: 0 };
    const stand = (): void => {
      const from = place.getBoundingClientRect();
      const { clientHeight, clientWidth } = document.documentElement;
      const mostLeft = clientWidth - element.offsetWidth - EDGE_PX;
      const mostTop = clientHeight - element.offsetHeight - EDGE_PX;
      element.style.left = `${within(from.left + left, EDGE_PX, mostLeft)}px`;
      element.style.top = `${within(from.top + top, EDGE_PX, mostTop)}px`;
    };
    stand();
    const sizes = new ResizeObserver(stand);
    sizes.observe(place);
    sizes.observe(element);
    window.addEventListener("scroll", stand, { capture: true, passive: true });
    window.addEventListener("resize", stand);
    return () => {
      sizes.disconnect();
      window.removeEventListener("scroll", stand, true);
      window.removeEventListener("resize", stand);
      element.removeAttribute("style");
    };
  }, [held]);
  const reloads = text === "of a retired build";
  const look = tooltips
    ? `${surfaceBg} ${borderStrong} ${textSecondaryOnSurface}`
    : `${pagePaperBg} ${pageLineBorder} ${pageInkText}`;
  return (
    <div
      aria-atomic="true"
      aria-live="polite"
      className={
        held === undefined
          ? "sr-only"
          : `fixed ${NOTICE_LAYER} flex max-w-[min(28rem,calc(100vw-1rem))] items-center gap-3 rounded-lg border p-3 text-sm shadow-lg ${look}`
      }
      ref={line}
      {...{ [HELD_KEYS_LINE]: held === undefined ? undefined : "" }}
      role={held === undefined ? undefined : "status"}
    >
      {held === undefined ? null : (
        <p>{reloads && reload.held ? UNSAVED_HOLD_WORDS : wordsOf(text)}</p>
      )}
      {held === undefined || !reloads ? null : (
        <Button onClick={reload.press} type="button" variant="primary">
          Reload
        </Button>
      )}
    </div>
  );
}
