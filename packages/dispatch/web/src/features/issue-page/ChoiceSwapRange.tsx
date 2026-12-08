import { Component, type ReactNode, type RefObject } from "react";

interface ChoiceSwapRangeProps {
  readonly entry: string;
  readonly frame: boolean;
  readonly main: RefObject<HTMLElement | null>;
}

/** The inline floor the hold replaces, so a release gives the box exactly its own style back. */
interface HeldRange {
  readonly box: HTMLElement;
  readonly priority: string;
  readonly value: string;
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
 * Keeps the document's measured scroll range through a change of issue-page layout at the same
 * router entry (point 6 of "Layout", `web/src/AGENTS.md`). The shell replaces both its frame and
 * the issue page, whose destination may first draw only a short loading or failure line.
 *
 * The snapshot reads the document element's scroll height immediately before React changes the
 * DOM, as `ViewportAnchor` measures before a commit. It writes that measured height as a floor
 * on the persistent `<main>` before any destination layout can run, including a child's layout
 * effect. A render-time measurement could be stale by the commit; a layout effect is too late,
 * since a child's layout read could already clamp the window. Nothing scrolls back afterwards.
 * The whole measured document height is held: `<main>` can start higher in the destination
 * shell. The floor bridges both shells, so it lives on their common `<main>`, not on the frame's
 * removed column that carries `DOCUMENT_SCROLL_ATTRIBUTE` for the foot's end room.
 *
 * The page's own blocks are watched, as `ReadingPane`'s `FloorHeld` watches the child without its
 * floor. A growth that covers the reader's place, or a scroll up that leaves the retained room
 * below them (`standsInRange`), releases the floor. A short destination, including its failure
 * UI, keeps only space the reader still stands in; no editor-success handle is needed. A lower
 * floor is written on the next frame, outside the resize notification, and the place is checked
 * again there. There is no readiness timer. A new router entry releases it before that page's
 * layout, and unmounting releases the style and every watch.
 *
 * A same-entry choice made in this tab is held too: its destination has the same layout gap, so
 * letting it clamp buys nothing. The actual choice control lives in Settings, not on an issue;
 * going there or changing the issue's own view is a navigation and ends this hold instead.
 */
export class ChoiceSwapRange extends Component<ChoiceSwapRangeProps> {
  private held: HeldRange | null = null;
  private sizes: ResizeObserver | null = null;
  private mutations: MutationObserver | null = null;
  private watched = new Set<Element>();
  private frame = 0;

  getSnapshotBeforeUpdate(previous: Readonly<ChoiceSwapRangeProps>): null {
    if (previous.entry !== this.props.entry) {
      this.release();
    } else if (previous.frame !== this.props.frame) {
      const box = this.props.main.current;
      const scroll = document.documentElement;
      if (box !== null && scroll.scrollTop > 0) {
        const height = scroll.scrollHeight;
        // A second swap measures while the first floor still stands. There is no layout read
        // between releasing it and writing the next, so no intermediate short page is laid out.
        this.release();
        this.held = {
          box,
          priority: box.style.getPropertyPriority("min-height"),
          value: box.style.getPropertyValue("min-height"),
        };
        box.style.setProperty("min-height", `${height}px`);
      }
    }
    return null;
  }

  componentDidUpdate(): void {
    const held = this.held;
    if (held === null || this.sizes !== null) return;
    this.sizes = new ResizeObserver(this.checkNextFrame);
    this.mutations = new MutationObserver(this.followContent);
    this.mutations.observe(held.box, { childList: true, subtree: true });
    window.addEventListener("scroll", this.checkNextFrame, { capture: true, passive: true });
    window.addEventListener("resize", this.checkNextFrame);
    this.followContent();
  }

  componentWillUnmount(): void {
    this.release();
  }

  private followContent = (): void => {
    const box = this.held?.box;
    if (box === undefined) return;
    const next = new Set<Element>();
    const watch = (parent: Element) => {
      for (const child of parent.children) {
        if (getComputedStyle(child).display === "contents") watch(child);
        else next.add(child);
      }
    };
    watch(box);
    for (const child of this.watched) if (!next.has(child)) this.sizes?.unobserve(child);
    for (const child of next) if (!this.watched.has(child)) this.sizes?.observe(child);
    this.watched = next;
    this.checkNextFrame();
  };

  private checkNextFrame = (): void => {
    if (this.frame !== 0) return;
    this.frame = requestAnimationFrame(() => {
      this.frame = 0;
      const box = this.held?.box;
      if (box !== undefined && !standsInRange(box)) this.release();
    });
  };

  private release(): void {
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    this.sizes?.disconnect();
    this.sizes = null;
    this.mutations?.disconnect();
    this.mutations = null;
    this.watched.clear();
    window.removeEventListener("scroll", this.checkNextFrame, { capture: true });
    window.removeEventListener("resize", this.checkNextFrame);
    const held = this.held;
    this.held = null;
    if (held === null) return;
    if (held.value === "") held.box.style.removeProperty("min-height");
    else held.box.style.setProperty("min-height", held.value, held.priority);
  }

  render(): ReactNode {
    return null;
  }
}
