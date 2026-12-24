import { spyOn } from "bun:test";

import type { MyReplyRow } from "../../api/types";
import { whereTheReaderIs } from "../doc/readers-place";
import { replyRow } from "../threads/replies-fixture";

const DISMISSED_ROW_PX = 50;
export const DISMISSED_GAP_PX = 12;
export const DISMISSED_STRIDE_PX = DISMISSED_ROW_PX + DISMISSED_GAP_PX;
export const DISMISSED_BOX_PX = 600;

export function layDismissedRows(boxTestId: string, pageScroll: boolean): () => void {
  const realRect = Element.prototype.getBoundingClientRect;
  const boxSelector = `[data-testid="${boxTestId}"]`;
  const isBox = (element: Element) => element.getAttribute("data-testid") === boxTestId;
  const listIn = (box: Element) =>
    [...box.querySelectorAll("ul")].find((list) => list.querySelector("[data-inbox-row]") !== null);
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (isBox(this)) return new DOMRect(0, 0, 800, DISMISSED_BOX_PX);
    const box = this.closest<HTMLElement>(boxSelector);
    if (box === null) return realRect.call(this);
    const scrollTop = whereTheReaderIs(pageScroll ? null : box);
    const row = this.closest("[data-inbox-row][data-index]");
    if (row !== null) {
      const top = Number(row.getAttribute("data-index")) * DISMISSED_STRIDE_PX;
      if (this.matches('button[role="checkbox"]') && this.closest('[data-row-part="selection"]')) {
        // The shared compact row centers 20 px and 16 px lines separated by 4 px. Its
        // 16 px mark sits in the first line, shifted 10 px lower at desktop width. Model
        // that control rather than giving it the enclosing row's entire rectangle.
        const inset = (DISMISSED_ROW_PX - 40) / 2 + 2 + (pageScroll ? 0 : 10);
        return new DOMRect(16, top - scrollTop + inset, 16, 16);
      }
      return new DOMRect(0, top - scrollTop, 800, DISMISSED_ROW_PX);
    }
    if (this === listIn(box)) return new DOMRect(0, -scrollTop, 800, 0);
    return realRect.call(this);
  });
  const sizes: Record<string, (element: HTMLElement) => number | undefined> = {
    clientHeight: (element) => (isBox(element) ? DISMISSED_BOX_PX : undefined),
    offsetHeight: (element) =>
      isBox(element)
        ? DISMISSED_BOX_PX
        : element.matches("[data-inbox-row][data-index]")
          ? DISMISSED_ROW_PX
          : undefined,
    offsetWidth: (element) => (isBox(element) ? 800 : undefined),
    scrollHeight: (element) => {
      const box =
        pageScroll && element === document.documentElement
          ? document.querySelector(boxSelector)
          : isBox(element)
            ? element
            : null;
      const list = box === null ? undefined : listIn(box);
      if (!list) return undefined;
      const drawn = list.querySelectorAll("[data-inbox-row][data-index]").length;
      const padding =
        (Number.parseFloat(list.style.paddingTop) || 0) +
        (Number.parseFloat(list.style.paddingBottom) || 0);
      return padding + Math.max(0, drawn * DISMISSED_STRIDE_PX - DISMISSED_GAP_PX);
    },
  };
  const descriptors = Object.entries(sizes).map(([name, measure]) => {
    const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return measure(this) ?? descriptor?.get?.call(this) ?? 0;
      },
    });
    return { descriptor, name };
  });
  return () => {
    rect.mockRestore();
    for (const { descriptor, name } of descriptors) {
      if (descriptor) Object.defineProperty(HTMLElement.prototype, name, descriptor);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    }
  };
}

export function dismissedThreads(count: number, from = 1): MyReplyRow[] {
  return Array.from({ length: count }, (_, index) =>
    replyRow(`d${from + index}`, {
      dismissed_at: new Date(Date.UTC(2026, 9, 12, 2) - (from + index) * 1000).toISOString(),
      unread: false,
      unread_count: 0,
    })
  );
}

export function dismissedId(n: number): string {
  return `reply:d${n}`;
}
