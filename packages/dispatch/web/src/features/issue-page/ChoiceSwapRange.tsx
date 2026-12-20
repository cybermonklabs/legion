import { Component, type ReactNode, type RefObject } from "react";

import { HeldFloor } from "../../hooks/held-floor";

interface ChoiceSwapRangeProps {
  readonly entry: string;
  readonly frame: boolean;
  readonly main: RefObject<HTMLElement | null>;
}

/** The lowest bottom margin edge of the page's blocks, without the floor on their parent.
 *  A fixed child lengthens no document. A `display: contents` child contributes its children,
 *  as `useFootInset`'s `contentFoot` reads them. No floor is removed to take this measurement. */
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

/** Whether the document still needs the floor to contain the reader's place. This is the
 *  document's `standsInRoom` rule (`useFootInset`), read from the content rather than from the
 *  held box: its own foot, with padding and border, must reach the viewport's foot before the
 *  floor can go. A scroll at its start cannot clamp. A minimum height grows these issue pages;
 *  unlike the foot's padding, it gives no height back to a bounded scroller inside them. */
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

/**
 * Holds the measured document height on the persistent `<main>`, which can start higher in the
 * destination shell, across a same-entry layout swap, writing it before React replaces the DOM so
 * no child's layout clamps the scroll (point 6 of "Layout", `web/src/AGENTS.md`, under the
 * no-scroll rule of `components/focus-place.ts`). `standsInRange` is its safe-release predicate:
 * the floor goes once the reader's place no longer needs it, and a navigation releases it too.
 */
export class ChoiceSwapRange extends Component<ChoiceSwapRangeProps> {
  private anchoring: { value: string; priority: string } | null = null;
  private anchorFrame = 0;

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
  private restoreAnchoring(): void {
    cancelAnimationFrame(this.anchorFrame);
    this.anchorFrame = 0;
    if (this.anchoring === null) return;
    const scroll = document.documentElement;
    if (this.anchoring.value === "") scroll.style.removeProperty("overflow-anchor");
    else scroll.style.setProperty("overflow-anchor", this.anchoring.value, this.anchoring.priority);
    this.anchoring = null;
  }


  getSnapshotBeforeUpdate(previous: Readonly<ChoiceSwapRangeProps>): null {
    if (previous.entry !== this.props.entry) {
      this.restoreAnchoring();
      this.floor.release();
    } else if (previous.frame !== this.props.frame) {
      const box = this.props.main.current;
      const scroll = document.documentElement;
      if (box !== null && scroll.scrollTop > 0) {
        this.anchoring ??= {
          value: scroll.style.getPropertyValue("overflow-anchor"),
          priority: scroll.style.getPropertyPriority("overflow-anchor"),
        };
        cancelAnimationFrame(this.anchorFrame);
        this.anchorFrame = 0;
        scroll.style.setProperty("overflow-anchor", "none");
        const height = scroll.scrollHeight;
        // A second swap measures while the first floor still stands. There is no layout read
        // between releasing it and writing the next, so no intermediate short page is laid out.
        this.floor.release();
        this.floor.hold(box, height);
      }
    }
    return null;
  }

  componentDidUpdate(): void {
    if (this.anchoring !== null && this.anchorFrame === 0) {
      this.anchorFrame = requestAnimationFrame(() => {
        this.anchorFrame = requestAnimationFrame(() => this.restoreAnchoring());
      });
    }
    this.floor.watch();
  }

  componentWillUnmount(): void {
    this.restoreAnchoring();
    this.floor.release();
  }

  render(): ReactNode {
    return null;
  }
}
