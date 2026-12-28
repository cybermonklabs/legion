import { Component, createContext, type ReactNode, type RefObject, useState } from "react";

import { HeldFloor } from "../../hooks/held-floor";
import { AnchoringHold } from "../shell/native-anchoring";

export const ReferenceDisclosure = createContext<{
  open: boolean;
  toggle: () => void;
} | null>(null);

export function ReaderEntry({ children, entry }: { children: ReactNode; entry: string }): ReactNode {
  const [opened, setOpened] = useState<string>();
  if (opened !== undefined && opened !== entry) setOpened(undefined);
  const open = opened === entry;
  return (
    <ReferenceDisclosure.Provider value={{ open, toggle: () => setOpened(open ? undefined : entry) }}>
      {children}
    </ReferenceDisclosure.Provider>
  );
}

interface ChoiceSwapRangeProps {
  readonly entry: string;
  readonly frame: boolean;
  readonly main: RefObject<HTMLElement | null>;
}

function contentBottom(parent: Element, lowest: number): number {
  let bottom = lowest;
  for (const child of parent.children) {
    const computed = getComputedStyle(child);
    if (computed.display === "contents") {
      bottom = contentBottom(child, bottom);
    } else if (computed.display !== "none" && computed.position !== "fixed") {
      bottom = Math.max(
        bottom,
        child.getBoundingClientRect().bottom + (Number.parseFloat(computed.marginBottom) || 0)
      );
    }
  }
  return bottom;
}

function standsInRange(box: HTMLElement): boolean {
  const scroll = document.documentElement;
  if (!box.isConnected || scroll.scrollTop <= 0) return false;
  const computed = getComputedStyle(box);
  const top = box.getBoundingClientRect().top;
  const before =
    (Number.parseFloat(computed.borderTopWidth) || 0) +
    (Number.parseFloat(computed.paddingTop) || 0);
  const after =
    (Number.parseFloat(computed.paddingBottom) || 0) +
    (Number.parseFloat(computed.borderBottomWidth) || 0);
  return contentBottom(box, top + before) + after < scroll.clientHeight;
}

export class ChoiceSwapRange extends Component<ChoiceSwapRangeProps> {
  private readonly anchoring = new AnchoringHold();

  private readonly floor = new HeldFloor({
    watchedElements: (box) => {
      const next = new Set<Element>();
      const watch = (parent: Element) => {
        for (const child of parent.children) {
          if (getComputedStyle(child).display === "contents") watch(child);
          else next.add(child);
        }
      };
      watch(box);
      return next;
    },
    mutationRoot: (box) => box,
    mutationOptions: { childList: true, subtree: true },
    shouldRelease: (box) => !standsInRange(box),
  });

  getSnapshotBeforeUpdate(previous: Readonly<ChoiceSwapRangeProps>): null {
    if (previous.entry !== this.props.entry) {
      this.anchoring.release();
      this.floor.release();
    } else if (previous.frame !== this.props.frame) {
      const box = this.props.main.current;
      const scroll = document.documentElement;
      if (box !== null && scroll.scrollTop > 0) {
        const height = scroll.scrollHeight;
        this.anchoring.hold(scroll);
        this.floor.release();
        this.floor.hold(box, height);
      }
    }
    return null;
  }

  componentDidUpdate(): void {
    this.floor.watch();
    this.anchoring.releaseAfterRendering();
  }

  componentWillUnmount(): void {
    this.anchoring.release();
    this.floor.release();
  }

  render(): ReactNode {
    return null;
  }
}
