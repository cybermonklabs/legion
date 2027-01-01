import { expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { useGrowingBox } from "./useGrowingBox";

interface Drawn {
  readonly drawn?: boolean;
  readonly filled: boolean;
  readonly growing: boolean;
}

function GrowingBox({ drawn = true, filled, growing }: Drawn): ReactNode {
  const box = useGrowingBox(growing, filled);
  return drawn ? (
    <div data-testid="box" ref={box}>
      <div data-testid="words" />
    </div>
  ) : null;
}

function installGrowingPage() {
  const resize = installResizeObserver();
  const page = { room: 0, words: 40 };
  const dimensions = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const id = this.getAttribute("data-testid");
    const held = this instanceof HTMLElement ? Number.parseFloat(this.style.height) : Number.NaN;
    const height =
      id === "words"
        ? page.words
        : id === "box"
          ? Number.isNaN(held)
            ? page.words + page.room
            : held
          : 0;
    return new DOMRect(0, 0, 100, height);
  });
  return {
    page,
    resizeWords: () => resize.resize(screen.getByTestId("words")),
    restore: () => {
      dimensions.mockRestore();
      resize.restore();
    },
  };
}

test("a box that starts to grow holds the height it had and follows its words up, never down", () => {
  const growing = installGrowingPage();
  const view = render(<GrowingBox filled={false} growing={false} />);
  try {
    const box = screen.getByTestId("box");
    expect(box.style.height).toBe("");
    view.rerender(<GrowingBox filled={false} growing />);
    expect(box.style.height).toBe("40px");
    expect(box.style.overflow).toBe("clip");
    growing.page.words = 60;
    growing.resizeWords();
    expect(box.style.height).toBe("60px");
    growing.page.words = 50;
    growing.resizeWords();
    expect(box.style.height).toBe("60px");
  } finally {
    view.unmount();
    growing.restore();
  }
});

test("a render with the same inputs leaves a growing box as it is, and the end of the growth eases it to its words", () => {
  const growing = installGrowingPage();
  const view = render(<GrowingBox filled growing />);
  try {
    const box = screen.getByTestId("box");
    expect(box.style.height).toBe("40px");
    box.style.height = "7px";
    view.rerender(<GrowingBox filled growing />);
    expect(box.style.height).toBe("7px");
    view.rerender(<GrowingBox filled growing={false} />);
    expect(box.style.height).toBe("40px");
    expect(box.style.transition).toContain("height");
  } finally {
    view.unmount();
    growing.restore();
  }
});

test("words filled in alone do not start the growth again: an emptied box is held at its floor", () => {
  const growing = installGrowingPage();
  const view = render(<GrowingBox filled={false} growing />);
  try {
    const box = screen.getByTestId("box");
    expect(box.style.height).toBe("40px");
    growing.page.words = 0;
    growing.resizeWords();
    expect(box.style.height).toBe("");
    view.rerender(<GrowingBox filled growing />);
    expect(box.style.height).toBe("40px");
    expect(box.style.overflow).toBe("clip");
  } finally {
    view.unmount();
    growing.restore();
  }
});

test("a box drawn again while it grows takes the growth at once, and an empty one is held at its floor", () => {
  const growing = installGrowingPage();
  const view = render(<GrowingBox filled growing />);
  try {
    expect(screen.getByTestId("box").style.height).toBe("40px");
    view.rerender(<GrowingBox drawn={false} filled growing />);
    growing.page.words = 0;
    growing.page.room = 12;
    view.rerender(<GrowingBox filled growing />);
    const box = screen.getByTestId("box");
    expect(box.style.overflow).toBe("clip");
    expect(box.style.height).toBe("12px");
    growing.page.words = 30;
    growing.resizeWords();
    expect(box.style.height).toBe("30px");
  } finally {
    view.unmount();
    growing.restore();
  }
});
