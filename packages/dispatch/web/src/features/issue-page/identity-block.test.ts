import { expect, spyOn, test } from "bun:test";
import { act, renderHook, waitFor } from "@testing-library/react";

import { nextFrame } from "../../__tests__/frames";
import { giveAnchoringBack, inlineAnchoring, putTheBoxAt } from "../doc/readers-place";
import {
  HEADER_SCROLLS_QUERY,
  holdPageScroll,
  type PageScrollHold,
  useIdentityBlock,
} from "./identity-block";
import { READER_ACTS } from "./reader-acts";

/** Leaves the page `y` pixels down, as a scroll leaves `window.scrollY`. */
function scrolledTo(y: number): void {
  Object.defineProperty(window, "scrollY", { configurable: true, value: y, writable: true });
}

// R11: the identity block draws its shadow once the page has scrolled more than 40 px, as the
// prototype's `#hdr-sticky.stuck` does (`scrollY > 40`), and not at the first pixel; a place
// the page restores past 40 px draws it in the commit that restores it.
test("the header's shadow appears only after 40 px of scroll", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  // happy-dom has no `ResizeObserver`, and the block's height is no part of this case.
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  const block = { current: document.createElement("header") };
  try {
    scrolledTo(0);
    const scrolled = renderHook(() => useIdentityBlock(block));
    expect(scrolled.result.current.condensed).toBe(false);
    act(() => {
      scrolledTo(40);
      window.dispatchEvent(new Event("scroll"));
    });
    expect(scrolled.result.current.condensed).toBe(false);
    act(() => {
      scrolledTo(41);
      window.dispatchEvent(new Event("scroll"));
    });
    expect(scrolled.result.current.condensed).toBe(true);
    scrolled.unmount();
  } finally {
    globalThis.ResizeObserver = original;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

// At 760 px and below the header scrolls away with the page and the filter row is the band that
// stays, so the header is never stuck there and draws no shadow, however far the page has
// scrolled; once the width passes 760 px, the same place draws it.
test("the header draws no shadow where it scrolls away", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  const originalMatchMedia = window.matchMedia;
  // happy-dom has no `ResizeObserver`, and the block's height is no part of this case.
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  // A width the test moves while the hook is mounted: happy-dom delivers no `change` to a list
  // made before its viewport moves, so each list answers the one width and hears it move.
  const changes: ((event: Event) => void)[] = [];
  let narrow = true;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: (type: string, listener: EventListenerOrEventListenerObject | null) => {
        if (type === "change" && typeof listener === "function") changes.push(listener);
      },
      addListener: () => {},
      dispatchEvent: () => true,
      get matches() {
        return query === HEADER_SCROLLS_QUERY && narrow;
      },
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const block = { current: document.createElement("header") };
  try {
    scrolledTo(0);
    const scrolled = renderHook(() => useIdentityBlock(block));
    act(() => {
      scrolledTo(41);
      window.dispatchEvent(new Event("scroll"));
    });
    expect(scrolled.result.current.condensed).toBe(false);
    act(() => {
      narrow = false;
      for (const change of changes) change(new Event("change"));
    });
    expect(scrolled.result.current.condensed).toBe(true);
    scrolled.unmount();
  } finally {
    globalThis.ResizeObserver = original;
    window.matchMedia = originalMatchMedia;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

/** A drawn header whose scroll and later condensed commit the test controls independently. */
function pageForRestore(narrow = false, limit = Number.POSITIVE_INFINITY) {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const held = inlineAnchoring([document.documentElement, document.body]);
  const header = document.createElement("header");
  header.setAttribute("data-issue-header", "");
  header.setAttribute("data-condensed", "false");
  const block = document.createElement("div");
  block.setAttribute("data-identity-block", "");
  header.append(block);
  document.body.append(header);
  const media = Object.assign(new EventTarget(), { matches: narrow }) as MediaQueryList;
  const match = spyOn(window, "matchMedia").mockReturnValue(media);
  const scroll = spyOn(window, "scrollTo").mockImplementation(((options?: ScrollToOptions) => {
    scrolledTo(Math.min(options?.top ?? 0, limit));
  }) as typeof window.scrollTo);
  scrolledTo(0);
  return {
    block,
    header,
    media,
    done(): void {
      header.remove();
      scroll.mockRestore();
      match.mockRestore();
      giveAnchoringBack(held);
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
    },
  };
}

/** Moves the page as Threads' list does: the hold taken, the scroll written, then settled. */
function movePage(top: number): PageScrollHold {
  const hold = holdPageScroll();
  putTheBoxAt(null, top);
  hold.settle();
  return hold;
}

// The header's scroll-priority render can commit before the move's own rendering update or after
// it. Either way the browser's own anchoring stays off until that commit has been laid out.
for (const when of ["before", "after"] as const) {
  test(`a page move keeps anchoring off until a header commit ${when} its own rendering update has been laid out`, async () => {
    const page = pageForRestore();
    let layoutPending = false;
    const layout = spyOn(page.block, "getBoundingClientRect").mockImplementation(() => {
      if (layoutPending) {
        layoutPending = false;
        if (document.documentElement.style.overflowAnchor !== "none") {
          scrolledTo(window.scrollY - 26);
        }
      }
      return new DOMRect(0, 0, 900, 40);
    });
    const hold = movePage(640);
    try {
      expect(window.scrollY).toBe(640);
      // An unrelated header mutation is not the condensed commit the move waits for.
      page.header.setAttribute("class", "contents");
      if (when === "after") {
        // The two frames of the move's own rendering update: the first frame's callbacks run
        // before its layout, so the second is the first after it.
        await nextFrame();
        await nextFrame();
        expect(document.documentElement.style.overflowAnchor).toBe("none");
      }
      layoutPending = true;
      page.header.setAttribute("data-condensed", "true");
      await waitFor(() => expect(document.documentElement.style.overflowAnchor).toBe(""));
      page.block.getBoundingClientRect();
      expect(window.scrollY, "native anchoring changed the moved offset").toBe(640);
      expect(layoutPending, "the hold ended before the header's layout").toBe(false);
    } finally {
      hold.release();
      layout.mockRestore();
      page.done();
    }
  });
}

for (const end of [...READER_ACTS, "unmount", "width-change"]) {
  test(`a pending page move returns anchoring at once on ${end}, and takes no later header commit back`, async () => {
    const page = pageForRestore();
    document.documentElement.style.setProperty("overflow-anchor", "auto", "important");
    const hold = movePage(640);
    try {
      expect(document.documentElement.style.overflowAnchor).toBe("none");
      if (end === "unmount") hold.release();
      else if (end === "width-change") page.media.dispatchEvent(new Event("change"));
      else window.dispatchEvent(new Event(end));
      expect(document.documentElement.style.overflowAnchor).toBe("auto");
      expect(document.documentElement.style.getPropertyPriority("overflow-anchor")).toBe(
        "important"
      );
      // A second cleanup must not overwrite a style changed after ownership ended.
      document.documentElement.style.setProperty("overflow-anchor", "none");
      page.header.setAttribute("data-condensed", "true");
      await nextFrame();
      await nextFrame();
      hold.release();
      expect(document.documentElement.style.overflowAnchor).toBe("none");
      expect(window.scrollY).toBe(640);
    } finally {
      hold.release();
      page.done();
    }
  });
}

// Where no header change is pending, the move still owns the page through its own rendering
// update, at every width: the list's layout there must not move the offset it wrote.
for (const [name, narrow, limit, condensed] of [
  ["a phone's scrolling header", true, 1000, false],
  ["a move clamped at the threshold", false, 40, false],
  ["an already condensed header", false, 1000, true],
] as const) {
  test(`a page move with ${name} keeps its offset through its own rendering update, and the browser anchors the page again after it`, async () => {
    const page = pageForRestore(narrow, limit);
    page.header.setAttribute("data-condensed", String(condensed));
    // The browser's own anchoring, as a model: a change of height above the view moves the page
    // 8 px with it unless the page's anchoring is off.
    const shift = () => {
      if (document.documentElement.style.overflowAnchor !== "none") {
        scrolledTo(window.scrollY - 8);
      }
    };
    const hold = movePage(640);
    try {
      const at = Math.min(640, limit);
      expect(window.scrollY).toBe(at);
      // A layout of the move's own rendering update.
      requestAnimationFrame(shift);
      await nextFrame();
      await nextFrame();
      expect(window.scrollY, "the browser moved the page in the move's own rendering update").toBe(
        at
      );
      shift();
      expect(window.scrollY, "the browser's own anchoring did not come back").toBe(at - 8);
    } finally {
      hold.release();
      page.done();
    }
  });
}
