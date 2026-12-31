import { Component, type ReactNode, type RefObject, useState } from "react";

import { abortOnReaderAct } from "../../components/reader-acts";
import { HeldFloor } from "../../hooks/held-floor";
import { ReferenceDisclosure } from "../issue/reference-disclosure";
import { AnchoringHold } from "../shell/native-anchoring";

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
  private restoreUntil: AbortController | undefined;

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

  getSnapshotBeforeUpdate(previous: Readonly<ChoiceSwapRangeProps>): number | null {
    if (previous.entry !== this.props.entry) {
      this.restoreUntil?.abort();
      this.anchoring.release();
      this.floor.release();
    } else if (previous.frame !== this.props.frame) {
      this.restoreUntil?.abort();
      const box = this.props.main.current;
      const scroll = document.documentElement;
      if (box !== null && scroll.scrollTop > 0) {
        const height = scroll.scrollHeight;
        this.anchoring.hold(scroll);
        this.floor.release();
        this.floor.hold(box, height);
      }
      // The review margin scrolls independently, even when the document is at the top.
      const margin = document.getElementById("review-margin");
      if (margin && margin.scrollTop > 0) return margin.scrollTop;
    }
    return null;
  }

  componentDidUpdate(
    previous: Readonly<ChoiceSwapRangeProps>,
    _state: unknown,
    marginTop?: number | null
  ): void {
    this.floor.watch();
    if (previous.entry !== this.props.entry || previous.frame === this.props.frame) return;
    if (!this.anchoring.held && marginTop == null) return;
    const acts = abortOnReaderAct();
    this.restoreUntil = acts;
    acts.signal.addEventListener("abort", () => this.anchoring.release(), { once: true });
    if (marginTop == null) return;
    // The destination can mount without cards. A clamped write to an empty margin
    // fires no scroll event, so retry as its contents acquire their layout.
    const pending = new MutationObserver(() => restore());
    const restore = () => {
      pending.disconnect();
      const margin = document.getElementById("review-margin");
      if (margin === null) {
        pending.observe(this.props.main.current?.parentElement ?? document.body, {
          childList: true,
          subtree: true,
        });
        return;
      }
      if (margin.scrollTop !== marginTop) margin.scrollTop = marginTop;
      if (margin.scrollTop !== marginTop) {
        pending.observe(margin, {
          attributeFilter: ["class", "style"],
          childList: true,
          subtree: true,
        });
      }
    };
    acts.signal.addEventListener("abort", () => pending.disconnect(), { once: true });
    document.addEventListener(
      "scroll",
      (event) => {
        if (event.target instanceof HTMLElement && event.target.id === "review-margin") restore();
      },
      { capture: true, signal: acts.signal }
    );
    restore();
  }

  componentWillUnmount(): void {
    this.restoreUntil?.abort();
    this.anchoring.release();
    this.floor.release();
  }

  render(): ReactNode {
    return null;
  }
}
