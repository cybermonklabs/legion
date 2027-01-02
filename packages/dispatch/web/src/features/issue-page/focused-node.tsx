import type { Actor, DisplayTree } from "@legion/contracts";
import { createContext, type ReactNode, useContext, useState } from "react";
import { PAGE_FOOT_ATTRIBUTE } from "../refs/page-foot";
import type { TextSource } from "../refs/text-references";
import { DETAILS_OR_PHONE_THREAD } from "./margin-slot";
import type { NodeType } from "./page-words";

export interface FocusedNode {
  readonly author?: Actor;
  readonly id: string;
  readonly item?: { readonly id: string; readonly kind: "ask" | "comment" };
  readonly reference?: string;
  readonly source?: TextSource;
  readonly state?: string;
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly type: NodeType;
}

const FocusedNodeContext = createContext<FocusedNode | undefined>(undefined);

const SetFocusedNodeContext = createContext<(node: FocusedNode | undefined) => void>(() => {});

export function FocusedNodeProvider({ children }: { children: ReactNode }): ReactNode {
  const [focused, setFocused] = useState<FocusedNode | undefined>(undefined);
  return (
    <SetFocusedNodeContext.Provider value={setFocused}>
      <FocusedNodeContext.Provider value={focused}>{children}</FocusedNodeContext.Provider>
    </SetFocusedNodeContext.Provider>
  );
}

export function useFocusedNode(): FocusedNode | undefined {
  return useContext(FocusedNodeContext);
}

export function useSetFocusedNode(): (node: FocusedNode | undefined) => void {
  return useContext(SetFocusedNodeContext);
}

const PAGE_FOOT = `[${PAGE_FOOT_ATTRIBUTE}]`;

function inside(box: Element, target: EventTarget | null): boolean {
  return target instanceof Node && box.contains(target);
}

export function watchFocusLeaving(
  box: HTMLElement,
  holds: (to: Element) => boolean,
  letGo: () => void,
  signal: AbortSignal
): void {
  let inFoot: AbortController | undefined;
  signal.addEventListener("abort", () => inFoot?.abort());
  const keep = (to: EventTarget | null) => {
    inFoot?.abort();
    if (to instanceof Element && (holds(to) || to.closest(DETAILS_OR_PHONE_THREAD) !== null)) {
      return;
    }
    const foot = to instanceof Element ? to.closest<HTMLElement>(PAGE_FOOT) : null;
    if (foot === null) {
      letGo();
      return;
    }
    const watch = new AbortController();
    inFoot = watch;
    foot.addEventListener(
      "focusout",
      (event) => {
        const next = event.relatedTarget;
        if (inside(foot, next)) return;
        if (next !== null) {
          keep(next);
          return;
        }
        queueMicrotask(() => {
          const settled = document.activeElement;
          if (!watch.signal.aborted && !inside(foot, settled)) keep(settled);
        });
      },
      { signal: watch.signal }
    );
  };
  box.addEventListener("focusin", () => inFoot?.abort(), { signal });
  box.addEventListener("focusout", (event) => keep(event.relatedTarget), { signal });
}
