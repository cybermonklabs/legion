import { type ReactNode, useLayoutEffect, useRef } from "react";

import { focusLost, focusOwnStop } from "../../components/focus-place";
import type { VerificationTreeProps } from "../issue/issue-frame";

function landed(holder: HTMLElement): boolean {
  const view = holder.querySelector<HTMLElement>("[data-tree-view]");
  if (view === null) return false;
  const hidden = document.activeElement?.closest("[hidden]") ?? null;
  if (focusLost() || hidden !== null) {
    focusOwnStop(view.querySelector<HTMLElement>("[data-view-check]") ?? view);
  }
  return true;
}

export function TreeCheckLanding({ active, children }: VerificationTreeProps): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const holder = box.current;
    if (!active || holder === null || landed(holder)) return undefined;
    const watch = new MutationObserver(() => {
      if (landed(holder)) watch.disconnect();
    });
    watch.observe(holder, { childList: true, subtree: true });
    return () => watch.disconnect();
  }, [active]);
  return (
    <div className="contents" ref={box}>
      {children}
    </div>
  );
}
