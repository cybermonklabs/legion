import { Component, type ReactNode, type RefObject } from "react";

import { HeldFloor } from "../../hooks/held-floor";
import { AnchoringHold } from "../shell/native-anchoring";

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
        // The closed reference foot can draw before the Spec during the swap. Native anchoring
        // can then move the window to the replacement layout rather than keep the reader's place.
        this.anchoring.hold(scroll);
        // A second swap measures while the first floor still stands. There is no layout read
        // between releasing it and writing the next, so no intermediate short page is laid out.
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
