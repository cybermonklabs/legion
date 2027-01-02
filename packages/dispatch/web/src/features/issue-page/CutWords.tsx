import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";

import { MoreWords, useClamp } from "./NodeRow";
import { FOCUSABLE, useOutOfTabOrder } from "./RowText";

export function CutWords({
  children,
  className,
  tabStops = false,
  whole,
}: {
  children: ReactNode;
  className: string;
  tabStops?: boolean;
  whole: boolean;
}): ReactNode {
  const words = useRef<HTMLDivElement | null>(null);
  const clamp = useClamp(words, true);
  useOutOfTabOrder(words, !tabStops);
  const [opened, setOpened] = useState(false);
  const clamped = clamp !== undefined && !opened && !whole;
  useCutOutOfTabOrder(words, tabStops && clamped ? clamp.height : undefined);
  return (
    <>
      <div
        className={`relative ${className} ${clamped ? "overflow-clip" : ""}`}
        data-node-words=""
        ref={words}
        style={clamped ? { maxHeight: clamp.height } : undefined}
      >
        {children}
        {clamped && !clamp.pictures ? (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-[linear-gradient(transparent,var(--color-page-paper))]"
          />
        ) : null}
      </div>
      {clamp === undefined || whole ? null : (
        <MoreWords
          className="self-start"
          hidden={clamp.hidden}
          onToggle={() => setOpened((held) => !held)}
          opened={opened}
          tabStops={tabStops}
        />
      )}
    </>
  );
}

function useCutOutOfTabOrder(box: RefObject<HTMLElement | null>, cut: number | undefined): void {
  useLayoutEffect(() => {
    const element = box.current;
    if (cut === undefined || element === null) return;
    const earlier = new Map<HTMLElement, string | null>();
    const giveBack = (control: HTMLElement): void => {
      const before = earlier.get(control);
      earlier.delete(control);
      if (before === undefined || before === null) control.removeAttribute("tabindex");
      else control.setAttribute("tabindex", before);
    };
    const sync = (): void => {
      const foot = element.getBoundingClientRect().top + cut;
      for (const control of element.querySelectorAll<HTMLElement>(FOCUSABLE)) {
        if (control.getBoundingClientRect().top < foot) {
          if (earlier.has(control)) giveBack(control);
          continue;
        }
        if (!earlier.has(control)) earlier.set(control, control.getAttribute("tabindex"));
        if (control.tabIndex !== -1) control.tabIndex = -1;
      }
    };
    sync();
    const watching = new MutationObserver(sync);
    watching.observe(element, {
      attributeFilter: ["tabindex"],
      attributes: true,
      childList: true,
      subtree: true,
    });
    const resized = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(sync);
    resized?.observe(element);
    return () => {
      watching.disconnect();
      resized?.disconnect();
      for (const control of [...earlier.keys()]) giveBack(control);
    };
  }, [box, cut]);
}
