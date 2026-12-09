import { useCallback, useLayoutEffect, useRef } from "react";

import { useHistoryEntry } from "../../lib/page-address";

interface AttachmentRange {
  readonly entry: string;
  readonly list: string;
  readonly commit: () => void;
  readonly retain: () => void;
}

function isMeasurable(rect: DOMRectReadOnly): boolean {
  return (
    Number.isFinite(rect.height) && Number.isFinite(rect.width) && rect.height > 0 && rect.width > 0
  );
}

/**
 * Keeps room below a side list when a completed write no longer owes a focus landing. The outer
 * box holds a measured height; its one child, the section, always draws at its natural height,
 * as ReadingPane's FloorHeld measures its child without clearing the floor. No completed row or
 * control stays mounted. Only a successful, unsolicited removal calls `retain`, before the row
 * leaves the DOM, so a layout read during the removal cannot first clamp a scroll.
 *
 * The release rule is useFootInset's standsInRoom arithmetic, applied to the window and the
 * list's scrolling ancestors: losing the room must leave every current offset in range. Scroll,
 * resize and content growth check it again; none blindly drops room from under the reader. The
 * watches exist only while room is held. A navigation, a change of side list or unmount clears
 * the local floor and stops every watch. A second write measures the same box, not another copy
 * of its room.
 */
export function useAttachmentRange(list: string) {
  const { key: entry } = useHistoryEntry();
  const live = useRef<AttachmentRange | null>(null);
  const ref = useCallback(
    (box: HTMLDivElement | null) => {
      const content = box?.firstElementChild;
      if (box === null || !(content instanceof HTMLElement)) return;
      let height = 0;
      let pending = false;
      let frame = 0;
      let sizes: ResizeObserver | undefined;
      let mutations: MutationObserver | undefined;
      const watched = new Set<Element>();
      const release = () => {
        cancelAnimationFrame(frame);
        frame = 0;
        sizes?.disconnect();
        sizes = undefined;
        watched.clear();
        mutations?.disconnect();
        mutations = undefined;
        window.removeEventListener("scroll", checkNextFrame, true);
        window.removeEventListener("resize", checkNextFrame);
        if (height === 0) return;
        height = 0;
        box.style.removeProperty("min-height");
      };
      const scrollers = () => {
        const scrolls: HTMLElement[] = [];
        for (let parent = box.parentElement; parent !== null; parent = parent.parentElement) {
          if (parent === document.body || parent === document.documentElement) break;
          const { overflowY } = getComputedStyle(parent);
          if (overflowY === "auto" || overflowY === "scroll" || overflowY === "hidden") {
            scrolls.push(parent);
          }
        }
        scrolls.push(document.documentElement);
        return scrolls;
      };
      const check = () => {
        if (height === 0 || pending) return;
        if (!box.isConnected) {
          release();
          return;
        }
        const drawn = content.getBoundingClientRect();
        if (!isMeasurable(drawn)) return;
        const room = Math.max(0, Math.ceil(height - drawn.height));
        if (room === 0) {
          release();
          return;
        }
        const needed = scrollers().some(
          (scroll) =>
            scroll.scrollTop > 0 &&
            scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < room
        );
        if (!needed) release();
      };
      function checkNextFrame() {
        if (height === 0 || frame !== 0) return;
        frame = requestAnimationFrame(() => {
          frame = 0;
          check();
        });
      }
      const followContent = () => {
        if (sizes === undefined) return;
        const next = new Set<Element>([content]);
        // A sibling's growth can make room unnecessary even inside a fixed-height scroller.
        // Watch the blocks along the list's ancestry, not the whole page's descendants.
        for (let parent = box.parentElement; parent !== null; parent = parent.parentElement) {
          next.add(parent);
          for (const child of parent.children) next.add(child);
        }
        for (const element of watched) if (!next.has(element)) sizes?.unobserve(element);
        for (const element of next) if (!watched.has(element)) sizes?.observe(element);
        watched.clear();
        for (const element of next) watched.add(element);
        checkNextFrame();
      };
      const range: AttachmentRange = {
        entry,
        list,
        commit: () => {
          pending = false;
          check();
        },
        retain: () => {
          if (
            !box.isConnected ||
            !scrollers().some((scroll) => scroll.clientHeight > 0 && scroll.scrollTop > 0)
          ) {
            return;
          }
          const measured = box.getBoundingClientRect();
          if (!isMeasurable(measured)) return;
          pending = true;
          height = measured.height;
          box.style.setProperty("min-height", `${height}px`);
          if (sizes !== undefined) return;
          sizes = new ResizeObserver(checkNextFrame);
          mutations = new MutationObserver((records) => {
            const changed = records.some((record) => {
              if (record.type !== "childList" || !(record.target instanceof Element)) return false;
              if (record.target !== box && record.target.contains(box)) return true;
              // A former parent no longer contains a removed or reparented box.
              for (const removed of record.removedNodes) {
                if (removed.contains(box)) return true;
              }
              return false;
            });
            if (changed) followContent();
            else checkNextFrame();
          });
          mutations.observe(document.body, { characterData: true, childList: true, subtree: true });
          followContent();
          window.addEventListener("scroll", checkNextFrame, { capture: true, passive: true });
          window.addEventListener("resize", checkNextFrame);
        },
      };
      live.current = range;
      return () => {
        if (live.current === range) live.current = null;
        release();
      };
    },
    [entry, list]
  );
  useLayoutEffect(() => {
    live.current?.commit();
  });
  const retain = useCallback(() => {
    const range = live.current;
    // A write can finish after navigation reused this ListSection for another list or entry.
    if (range?.entry === entry && range.list === list) range.retain();
  }, [entry, list]);
  return { ref, retain };
}
