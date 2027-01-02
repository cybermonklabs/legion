import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { thePageLeftItThere } from "../../lib/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useFollowLatest } from "./use-follow-latest";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const COMPOSER_HEIGHT = 140;
const NEWEST_TURN_DOC_TOP = 300;
const RESTING_SCROLL_Y = NEWEST_TURN_DOC_TOP - COMPOSER_HEIGHT;

function installScrollLayoutMocks(
  bottomOf: (element: Element) => number | undefined = () => undefined
): { restore: () => void } {
  const rectSpy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const isComposer = this.getAttribute("aria-label") === "Comment composer";
    const isTurn = this.hasAttribute("data-turn");
    const docTop = isComposer ? 0 : isTurn ? NEWEST_TURN_DOC_TOP : 0;
    const height = isComposer ? COMPOSER_HEIGHT : isTurn ? 50 : 0;
    const top = docTop - window.scrollY;
    return {
      bottom: (bottomOf(this) ?? docTop + height) - window.scrollY,
      height,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top,
      width: 100,
      x: 0,
      y: top,
    };
  });
  const originalScrollTo = window.scrollTo;
  window.scrollTo = (options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) {
      Object.defineProperty(window, "scrollY", { configurable: true, value: top, writable: true });
    }
  };
  return {
    restore: () => {
      rectSpy.mockRestore();
      window.scrollTo = originalScrollTo;
    },
  };
}

function Harness({
  composerAtFoot = false,
  enabled = true,
  itemSeqs,
  onFirstPlacement,
  ownSendCount,
}: {
  composerAtFoot?: boolean;
  enabled?: boolean;
  itemSeqs: number[];
  onFirstPlacement?: () => void;
  ownSendCount: number;
}): ReactNode {
  const [turnList, setTurnList] = useState<HTMLElement | null>(null);
  useFollowLatest({
    enabled,
    latestItemSeq: itemSeqs.at(0),
    turnList,
    onFirstPlacement,
    ownSendCount,
  });
  return (
    <div>
      <form
        aria-label="Comment composer"
        style={composerAtFoot ? { bottom: 64, position: "fixed" } : undefined}
      />
      <div ref={setTurnList}>
        {itemSeqs.map((seq) => (
          <div data-turn={`message:${seq}`} key={seq} />
        ))}
      </div>
    </div>
  );
}

test("puts the newest turn at the top of the viewport when the composer is fixed at the foot", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    Object.defineProperty(window, "scrollY", { configurable: true, value: 4_500, writable: true });
    unmount = render(<Harness composerAtFoot itemSeqs={[1]} ownSendCount={0} />).unmount;

    expect(window.scrollY).toBe(NEWEST_TURN_DOC_TOP);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("a short conversation lands where its own end lets it, as if nothing stood at the page's foot", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks((element) => {
    if (element.hasAttribute("data-page-foot")) return 1_000;
    return element.getAttribute("aria-label") === "Conversation" ? 900 : undefined;
  });
  const page = document.documentElement;
  const sizes = { clientHeight: 800, scrollHeight: 1_100 };
  for (const [name, value] of Object.entries(sizes)) {
    Object.defineProperty(page, name, { configurable: true, value });
  }
  let unmount: (() => void) | undefined;

  try {
    Object.defineProperty(window, "scrollY", { configurable: true, value: 0, writable: true });
    unmount = render(
      <>
        <section aria-label="Conversation">
          <Harness composerAtFoot itemSeqs={[1]} ownSendCount={0} />
        </section>
        <div data-page-foot="" />
      </>
    ).unmount;

    expect(window.scrollY).toBe(200);
  } finally {
    unmount?.();
    layout.restore();
    for (const name of Object.keys(sizes)) Reflect.deleteProperty(page, name);
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("scrolls to reveal an own send even when the seq change lands on a later render", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    const view = render(<Harness itemSeqs={[1]} ownSendCount={0} />);
    unmount = view.unmount;
    expect(window.scrollY).toBe(RESTING_SCROLL_Y);

    Object.defineProperty(window, "scrollY", { configurable: true, value: 4_500, writable: true });
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });
    act(() => {
      view.rerender(<Harness itemSeqs={[1]} ownSendCount={1} />);
    });

    expect(window.scrollY).toBe(RESTING_SCROLL_Y);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("does not mistake a later arrival for the send once ownSendCount is recorded", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    const view = render(<Harness itemSeqs={[1]} ownSendCount={0} />);
    unmount = view.unmount;
    expect(window.scrollY).toBe(RESTING_SCROLL_Y);

    act(() => {
      view.rerender(<Harness itemSeqs={[2, 1]} ownSendCount={0} />);
    });
    expect(window.scrollY).toBe(RESTING_SCROLL_Y);

    Object.defineProperty(window, "scrollY", { configurable: true, value: 4_500, writable: true });
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });
    act(() => {
      view.rerender(<Harness itemSeqs={[2, 1]} ownSendCount={1} />);
    });
    expect(window.scrollY).toBe(RESTING_SCROLL_Y);

    Object.defineProperty(window, "scrollY", { configurable: true, value: 4_500, writable: true });
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });
    act(() => {
      view.rerender(<Harness itemSeqs={[3, 2, 1]} ownSendCount={1} />);
    });
    expect(window.scrollY).toBe(4_500);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("does not follow another turn arriving while the reader is away", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    const view = render(<Harness itemSeqs={[1]} ownSendCount={0} />);
    unmount = view.unmount;
    expect(window.scrollY).toBe(RESTING_SCROLL_Y);

    Object.defineProperty(window, "scrollY", { configurable: true, value: 4_500, writable: true });
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });

    act(() => {
      view.rerender(<Harness itemSeqs={[2, 1]} ownSendCount={0} />);
    });

    expect(window.scrollY).toBe(4_500);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("follows another turn when the reader returns to the document top", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    const view = render(<Harness itemSeqs={[1]} ownSendCount={0} />);
    unmount = view.unmount;
    Object.defineProperty(window, "scrollY", { configurable: true, value: 0, writable: true });
    act(() => {
      window.dispatchEvent(new Event("scroll"));
      view.rerender(<Harness itemSeqs={[2, 1]} ownSendCount={0} />);
    });

    expect(window.scrollY).toBe(RESTING_SCROLL_Y);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("does not follow another turn after a small reader scroll", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    const view = render(<Harness itemSeqs={[1]} ownSendCount={0} />);
    unmount = view.unmount;
    const readerPosition = RESTING_SCROLL_Y + 37;
    Object.defineProperty(window, "scrollY", {
      configurable: true,
      value: readerPosition,
      writable: true,
    });

    act(() => {
      view.rerender(<Harness itemSeqs={[2, 1]} ownSendCount={0} />);
    });

    expect(window.scrollY).toBe(readerPosition);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("tells the caller once, after the first placement, and not on later follows", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;
  const placedAt: number[] = [];
  const onFirstPlacement = () => placedAt.push(window.scrollY);

  try {
    Object.defineProperty(window, "scrollY", { configurable: true, value: 0, writable: true });
    const view = render(
      <Harness itemSeqs={[]} onFirstPlacement={onFirstPlacement} ownSendCount={0} />
    );
    unmount = view.unmount;
    expect(placedAt).toEqual([]);

    act(() => {
      view.rerender(
        <Harness itemSeqs={[1]} onFirstPlacement={onFirstPlacement} ownSendCount={0} />
      );
    });
    expect(placedAt).toEqual([RESTING_SCROLL_Y]);

    act(() => {
      view.rerender(
        <Harness itemSeqs={[2, 1]} onFirstPlacement={onFirstPlacement} ownSendCount={0} />
      );
    });
    act(() => {
      view.rerender(
        <Harness itemSeqs={[2, 1]} onFirstPlacement={onFirstPlacement} ownSendCount={1} />
      );
    });
    act(() => {
      view.rerender(
        <Harness
          enabled={false}
          itemSeqs={[2, 1]}
          onFirstPlacement={onFirstPlacement}
          ownSendCount={1}
        />
      );
    });
    act(() => {
      view.rerender(
        <Harness itemSeqs={[3, 2, 1]} onFirstPlacement={onFirstPlacement} ownSendCount={1} />
      );
    });

    expect(placedAt).toEqual([RESTING_SCROLL_Y]);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("the jump to the newest turn is the page's own move, and the reader's scroll is not", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installScrollLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    Object.defineProperty(window, "scrollY", { configurable: true, value: 4_500, writable: true });
    unmount = render(<Harness itemSeqs={[1]} ownSendCount={0} />).unmount;

    expect(window.scrollY).toBe(RESTING_SCROLL_Y);
    expect(thePageLeftItThere(null)).toBe(true);

    Object.defineProperty(window, "scrollY", { configurable: true, value: 900, writable: true });

    expect(thePageLeftItThere(null)).toBe(false);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

const COLUMN_TOP = 120;
const COLUMN_HEIGHT = 600;

function installColumnLayoutMocks(): {
  column: HTMLElement;
  container: HTMLElement;
  restore: () => void;
  scrolls(top: number): void;
} {
  let scrolled = 0;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => COLUMN_HEIGHT });
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => 10_000 });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  column.scrollTo = ((options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) {
      scrolled = top;
    }
  }) as typeof column.scrollTo;
  const container = document.createElement("div");
  column.append(container);
  document.body.append(column);
  const rectSpy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const isColumn = this === column;
    const isComposer = this.getAttribute("aria-label") === "Comment composer";
    const isTurn = this.hasAttribute("data-turn");
    const height = isColumn ? COLUMN_HEIGHT : isComposer ? COMPOSER_HEIGHT : isTurn ? 50 : 0;
    const top = isColumn ? COLUMN_TOP : COLUMN_TOP + (isTurn ? NEWEST_TURN_DOC_TOP : 0) - scrolled;
    return {
      bottom: top + height,
      height,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top,
      width: 100,
      x: 0,
      y: top,
    } as DOMRect;
  });
  return {
    column,
    container,
    restore: () => {
      rectSpy.mockRestore();
      column.remove();
    },
    scrolls(top: number) {
      scrolled = top;
      column.dispatchEvent(new Event("scroll"));
    },
  };
}

test("the newest turn is pinned in the reading column, and the reader's own scroll there is kept", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const layout = installColumnLayoutMocks();
  let unmount: (() => void) | undefined;

  try {
    Object.defineProperty(window, "scrollY", { configurable: true, value: 0, writable: true });
    layout.column.scrollTop = 4_500;
    const view = render(<Harness itemSeqs={[1]} ownSendCount={0} />, {
      container: layout.container,
    });
    unmount = view.unmount;

    expect(layout.column.scrollTop).toBe(RESTING_SCROLL_Y);
    expect(window.scrollY).toBe(0);
    expect(thePageLeftItThere(layout.column)).toBe(true);

    act(() => {
      layout.scrolls(4_500);
      view.rerender(<Harness itemSeqs={[2, 1]} ownSendCount={0} />);
    });

    expect(layout.column.scrollTop).toBe(4_500);

    act(() => {
      layout.scrolls(0);
      view.rerender(<Harness itemSeqs={[3, 2, 1]} ownSendCount={0} />);
    });

    expect(layout.column.scrollTop).toBe(RESTING_SCROLL_Y);
  } finally {
    unmount?.();
    layout.restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});
