import { useCallback, useLayoutEffect, useRef } from "react";

import { HeldFloor } from "../../hooks/held-floor";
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
 * Holds the list's measured room from just before an accepted unsolicited row removal that owes
 * no focus landing, so the removal clamps no scroll (point 6 of "Layout", `web/src/AGENTS.md`,
 * under the no-scroll rule of `packages/design/src/components/focus-place.ts`). It measures the
 * natural-height child without clearing the floor, and releases the room once every current offset
 * stays in range without it, by `useFootInset`'s `standsInRoom` arithmetic.
 */
export function useAttachmentRange(list: string) {
  const { key: entry } = useHistoryEntry();
  const live = useRef<AttachmentRange | null>(null);
  const ref = useCallback(
    (box: HTMLDivElement | null) => {
      const content = box?.firstElementChild;
      if (box === null || !(content instanceof HTMLElement)) return;
      let pending = false;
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
      const floor = new HeldFloor({
        watchedElements: (box) => {
          const next = new Set<Element>([content]);
          // A sibling's growth can make room unnecessary even inside a fixed-height scroller.
          // Watch the blocks along the list's ancestry, not the whole page's descendants.
          for (let parent = box.parentElement; parent !== null; parent = parent.parentElement) {
            next.add(parent);
            for (const child of parent.children) next.add(child);
          }
          return next;
        },
        mutationRoot: () => document.body,
        mutationOptions: { characterData: true, childList: true, subtree: true },
        refollow: (records, box) =>
          records.some((record) => {
            if (record.type !== "childList" || !(record.target instanceof Element)) return false;
            if (record.target !== box && record.target.contains(box)) return true;
            // A former parent no longer contains a removed or reparented box.
            for (const removed of record.removedNodes) {
              if (removed.contains(box)) return true;
            }
            return false;
          }),
        shouldRelease: (box, height) => {
          if (pending) return false;
          if (!box.isConnected) return true;
          const drawn = content.getBoundingClientRect();
          if (!isMeasurable(drawn)) return false;
          const room = Math.max(0, Math.ceil(height - drawn.height));
          if (room === 0) return true;
          const needed = scrollers().some(
            (scroll) =>
              scroll.scrollTop > 0 &&
              scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < room
          );
          return !needed;
        },
      });
      const range: AttachmentRange = {
        entry,
        list,
        commit: () => {
          pending = false;
          floor.check();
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
          floor.hold(box, measured.height);
          floor.watch();
        },
      };
      live.current = range;
      return () => {
        if (live.current === range) live.current = null;
        floor.release();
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
