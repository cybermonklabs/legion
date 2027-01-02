import { afterEach, expect, jest, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";

import { jump } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { expectSameElements } from "../../__tests__/same-elements";
import { useDwell } from "./useDwell";

afterEach(() => {
  jest.useRealTimers();
  restorePageVisibility();
});

function Watched({
  onDwell,
  shouldDwell,
}: {
  onDwell: (element: Element) => unknown;
  shouldDwell?: (element: Element) => boolean;
}): ReactNode {
  const ref = useDwell({ enabled: true, onDwell, resetKey: "one", shouldDwell });
  return (
    <p data-testid="watched" ref={ref}>
      Watched
    </p>
  );
}

function Inside({ onDwell }: { onDwell: (element: Element) => unknown }): ReactNode {
  return <p data-testid="inside" ref={useDwell({ enabled: true, onDwell, resetKey: "one" })} />;
}

test("an element three-quarters on screen for a second dwells, once", () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    const element = view.getByTestId("watched");
    expect(screen.observed()).toContain(element);
    act(() => screen.show(element));
    act(() => {
      jest.advanceTimersByTime(999);
    });
    expect(dwelled).toEqual([]);
    act(() => {
      jest.advanceTimersByTime(1);
    });
    return Promise.resolve().then(() => {
      expectSameElements(dwelled, [element]);
    });
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element that leaves the screen before its second is up does not dwell", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    const element = view.getByTestId("watched");
    act(() => screen.show(element));
    act(() => {
      jest.advanceTimersByTime(600);
    });
    act(() => screen.hide(element));
    act(() => {
      jest.advanceTimersByTime(2_000);
    });
    await Promise.resolve();
    expect(dwelled).toEqual([]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element less than three-quarters on screen does not dwell", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    act(() => screen.show(view.getByTestId("watched"), { height: 100, visible: 70 }));
    act(() => {
      jest.advanceTimersByTime(2_000);
    });
    await Promise.resolve();
    expect(dwelled).toEqual([]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element taller than the screen dwells once it fills three-quarters of the screen", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    const element = view.getByTestId("watched");
    act(() => screen.show(element, { height: 3_000, screen: 800, visible: 200 }));
    act(() => {
      jest.advanceTimersByTime(2_000);
    });
    await Promise.resolve();
    expect(dwelled).toEqual([]);
    act(() => screen.show(element, { height: 3_000, screen: 800, visible: 800 }));
    act(() => {
      jest.advanceTimersByTime(1_000);
    });
    await Promise.resolve();
    expectSameElements(dwelled, [element]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element taller than its own scroller dwells once it fills that scroller", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(
    <div data-testid="scroller" style={{ overflowY: "auto" }}>
      <Watched onDwell={(element) => dwelled.push(element)} />
    </div>
  );
  try {
    const element = view.getByTestId("watched");
    const scroller = view.getByTestId("scroller");
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 519 });
    act(() => screen.show(element, { height: 1_461, screen: 720, visible: 519 }));
    act(() => {
      jest.advanceTimersByTime(1_000);
    });
    await Promise.resolve();
    expectSameElements(dwelled, [element]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element taller than its own scroller does not dwell on a sliver", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(
    <div data-testid="scroller" style={{ overflowY: "auto" }}>
      <Watched onDwell={(element) => dwelled.push(element)} />
    </div>
  );
  try {
    const element = view.getByTestId("watched");
    const scroller = view.getByTestId("scroller");
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 519 });
    act(() => screen.show(element, { height: 1_461, screen: 720, visible: 200 }));
    act(() => {
      jest.advanceTimersByTime(2_000);
    });
    await Promise.resolve();
    expect(dwelled).toEqual([]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test.each([
  {
    dwells: true,
    height: 3_256,
    name: "82 %, between two steps of its own height",
    pane: 717,
    scroll: [40, 300, 460, 500, 560, 588],
  },
  {
    dwells: true,
    height: 3_256,
    name: "80 %, between two steps of its own height",
    pane: 500,
    scroll: [40, 300, 340, 370, 400],
  },
  {
    dwells: true,
    height: 20_000,
    name: "82 %, before the first step of its own height",
    pane: 717,
    scroll: [40, 300, 588],
  },
  {
    dwells: false,
    height: 3_256,
    name: "just under 75 %",
    pane: 500,
    scroll: [40, 300, 340, 374],
  },
  {
    dwells: false,
    height: 3_256,
    name: "70 %, after it filled more",
    pane: 717,
    scroll: [40, 300, 500, 588, 660, 640, 600, 560, 502],
  },
])(
  "an element of $height px that a scroll leaves in a pane of $pane px at $name",
  async ({ dwells, height, pane, scroll }) => {
    jest.useFakeTimers();
    const screen = installIntersectionObserver();
    const dwelled: Element[] = [];
    const view = render(
      <div data-testid="scroller" style={{ overflowY: "auto" }}>
        <Watched onDwell={(element) => dwelled.push(element)} />
      </div>
    );
    try {
      const element = view.getByTestId("watched");
      Object.defineProperty(view.getByTestId("scroller"), "clientHeight", {
        configurable: true,
        value: pane,
      });
      for (const visible of scroll) {
        act(() => screen.frame(element, { height, screen: 900, visible }));
        await jump(16);
      }
      const visible = scroll.at(-1);
      act(() => screen.frame(element, { height, screen: 900, visible }));
      await jump(1_000);
      expectSameElements(dwelled, dwells ? [element] : []);
    } finally {
      view.unmount();
      screen.restore();
    }
    expect(screen.observed().length).toBe(0);
  }
);

function installResizeObserver(): { resize: (target: Element) => void; restore: () => void } {
  const original = globalThis.ResizeObserver;
  const live = new Set<ObserverStub>();
  class ObserverStub {
    readonly targets = new Set<Element>();
    readonly callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      live.add(this);
    }
    observe(target: Element): void {
      this.targets.add(target);
    }
    unobserve(target: Element): void {
      this.targets.delete(target);
    }
    disconnect(): void {
      this.targets.clear();
      live.delete(this);
    }
  }
  globalThis.ResizeObserver = ObserverStub as unknown as typeof ResizeObserver;
  return {
    resize: (target) => {
      for (const observer of [...live]) {
        if (!observer.targets.has(target)) continue;
        observer.callback(
          [{ target } as ResizeObserverEntry],
          observer as unknown as ResizeObserver
        );
      }
    },
    restore: () => {
      globalThis.ResizeObserver = original;
    },
  };
}

test.each([
  {
    after: { height: 21_616, pane: 305 },
    before: { height: 9_016, pane: 305 },
    change: "it grows",
    resized: "element",
  },
  {
    after: { height: 21_616, pane: 320 },
    before: { height: 21_616, pane: 400 },
    change: "its scroller shrinks",
    resized: "scroller",
  },
] as const)(
  "an element in sight that $change dwells a whole second after a scroll leaves it three-quarters of its scroller, and the change alone starts no second",
  async ({ after, before, resized }) => {
    jest.useFakeTimers();
    const screen = installIntersectionObserver();
    const sizes = installResizeObserver();
    const dwelled: Element[] = [];
    const view = render(
      <div data-testid="scroller" style={{ overflowY: "auto" }}>
        <Watched onDwell={(element) => dwelled.push(element)} />
      </div>
    );
    try {
      const element = view.getByTestId("watched");
      const scroller = view.getByTestId("scroller");
      const room = (height: number) =>
        Object.defineProperty(scroller, "clientHeight", { configurable: true, value: height });
      room(before.pane);
      const shown = { height: before.height, screen: 900, visible: 213 };
      act(() => screen.frame(element, shown));
      act(() => screen.frame(element, shown));
      await jump(1_000);
      room(after.pane);
      act(() => {
        screen.frame(element, { ...shown, height: after.height });
        sizes.resize(resized === "element" ? element : scroller);
      });
      act(() => screen.frame(element, { ...shown, height: after.height }));
      await jump(1_000);
      expectSameElements(dwelled, []);
      act(() => screen.frame(element, { ...shown, height: after.height, visible: 244 }));
      act(() => {
        jest.advanceTimersByTime(999);
      });
      await Promise.resolve();
      expectSameElements(dwelled, []);
      act(() => {
        jest.advanceTimersByTime(1);
      });
      await Promise.resolve();
      expectSameElements(dwelled, [element]);
    } finally {
      view.unmount();
      sizes.restore();
      screen.restore();
    }
    expect(screen.observed().length).toBe(0);
  }
);

test("a second that the tab is hidden in ends, and a whole one begins when the tab is shown", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    const element = view.getByTestId("watched");
    act(() => screen.show(element));
    await jump(400);
    setPageHidden(true);
    await jump(3_000);
    expectSameElements(dwelled, []);
    setPageHidden(false);
    await jump(900);
    expectSameElements(dwelled, []);
    await jump(100);
    expectSameElements(dwelled, [element]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element that comes on screen in a hidden tab begins its second when the tab is shown", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    const element = view.getByTestId("watched");
    setPageHidden(true);
    act(() => screen.show(element));
    await jump(3_000);
    expectSameElements(dwelled, []);
    setPageHidden(false);
    await jump(1_000);
    expectSameElements(dwelled, [element]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element that left the screen in a hidden tab begins no second when the tab is shown", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(<Watched onDwell={(element) => dwelled.push(element)} />);
  try {
    const element = view.getByTestId("watched");
    act(() => screen.show(element));
    await jump(400);
    setPageHidden(true);
    act(() => screen.hide(element));
    setPageHidden(false);
    await jump(3_000);
    expectSameElements(dwelled, []);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element that needs no dwell starts no timer", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: Element[] = [];
  const view = render(
    <Watched onDwell={(element) => dwelled.push(element)} shouldDwell={() => false} />
  );
  try {
    act(() => screen.show(view.getByTestId("watched")));
    act(() => {
      jest.advanceTimersByTime(2_000);
    });
    await Promise.resolve();
    expect(dwelled).toEqual([]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("a dwell whose write fails dwells again while the element stays on screen", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  let calls = 0;
  const view = render(
    <Watched
      onDwell={() => {
        calls += 1;
        return calls === 1 ? Promise.reject(new Error("refused")) : Promise.resolve();
      }}
    />
  );
  try {
    await dwellOn(screen, view.getByTestId("watched"));
    expect(calls).toBe(1);
    await jump(1_000);
    expect(calls).toBe(2);
  } finally {
    view.unmount();
    screen.restore();
  }
});

function Pair({
  onDwell,
  showSecond,
}: {
  onDwell: (element: Element) => unknown;
  showSecond: boolean;
}): ReactNode {
  const first = useDwell({ enabled: true, onDwell, resetKey: "first" });
  const second = useDwell({ enabled: showSecond, onDwell, resetKey: "second" });
  return (
    <>
      <p data-testid="first" ref={first}>
        First
      </p>
      {showSecond ? (
        <p data-testid="second" ref={second}>
          Second
        </p>
      ) : null}
    </>
  );
}

// If this test fails because it is brittle, delete it.
test("every watch on the page shares one observer, and one ending leaves the rest", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const Installed = globalThis.IntersectionObserver;
  let built = 0;
  globalThis.IntersectionObserver = class extends Installed {
    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      super(callback, options);
      built += 1;
    }
  };
  const dwelled: string[] = [];
  const onDwell = (element: Element) => dwelled.push(element.getAttribute("data-testid") ?? "");
  const view = render(<Pair onDwell={onDwell} showSecond />);
  try {
    const first = view.getByTestId("first");
    expect(built).toBe(1);
    expectSameElements(screen.observed(), [first, view.getByTestId("second")]);
    view.rerender(<Pair onDwell={onDwell} showSecond={false} />);
    expectSameElements(screen.observed(), [first]);
    await dwellOn(screen, first);
    expect([dwelled, built]).toEqual([["first"], 1]);
  } finally {
    view.unmount();
    screen.restore();
  }
  expect(screen.observed().length).toBe(0);
});

test("an element that is out of the page as its watch begins again dwells once it is back", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const frame = document.body.appendChild(document.createElement("div"));
  const dwelled: Element[] = [];
  function Moved({ resetKey }: { resetKey: string }): ReactNode {
    const ref = useDwell({ enabled: true, onDwell: (element) => dwelled.push(element), resetKey });
    return createPortal(<p ref={ref}>Watched</p>, frame);
  }
  const view = render(<Moved resetKey="one" />);
  try {
    const element = frame.firstElementChild as Element;
    frame.remove();
    view.rerender(<Moved resetKey="two" />);
    document.body.append(frame);
    await dwellOn(screen, element);
    expectSameElements(dwelled, [element]);
  } finally {
    view.unmount();
    frame.remove();
    screen.restore();
  }
});

test("a new resetKey makes an element on screen wait a full second again, and a render with the same key does not", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver(() => ({}));
  const dwelled: Element[] = [];
  function Keyed({ resetKey }: { resetKey: string }): ReactNode {
    const ref = useDwell({ enabled: true, onDwell: (element) => dwelled.push(element), resetKey });
    return (
      <p data-testid="keyed" ref={ref}>
        Keyed
      </p>
    );
  }
  const view = render(<Keyed resetKey="one" />);
  try {
    const element = view.getByTestId("keyed");
    await jump(0);
    await jump(600);
    view.rerender(<Keyed resetKey="one" />);
    await jump(0);
    await jump(400);
    expectSameElements(dwelled, [element]);
    view.rerender(<Keyed resetKey="two" />);
    await jump(0);
    await jump(900);
    expectSameElements(dwelled, [element]);
    await jump(100);
    expectSameElements(dwelled, [element, element]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("a dwell asks and tells the callbacks of the newest render", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const told: string[] = [];
  const view = render(<Watched onDwell={() => told.push("first")} shouldDwell={() => false} />);
  try {
    view.rerender(<Watched onDwell={() => told.push("newest")} shouldDwell={() => true} />);
    await dwellOn(screen, view.getByTestId("watched"));
    expect(told).toEqual(["newest"]);
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("an element behind an open dialog dwells only after a whole second without the dialog, and one inside the dialog dwells at once", async () => {
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const dwelled: string[] = [];
  const page = (open: boolean) => (
    <>
      <Watched onDwell={() => dwelled.push("page")} />
      <Dialog open={open}>
        <DialogPopup aria-label="Over the page">
          <Inside onDwell={() => dwelled.push("dialog")} />
        </DialogPopup>
      </Dialog>
    </>
  );
  const view = render(page(true));
  try {
    const behind = view.getByTestId("watched");
    await dwellOn(screen, view.getByTestId("inside"));
    await dwellOn(screen, behind);
    await jump(1_500);
    expect(dwelled).toEqual(["dialog"]);
    view.rerender(page(false));
    await jump(600);
    view.rerender(page(true));
    await jump(100);
    view.rerender(page(false));
    await jump(900);
    expect(dwelled, "a dialog opened and closed within the second").toEqual(["dialog"]);
    await jump(100);
    expect(dwelled, "a whole second ended after the dialog closed").toEqual(["dialog", "page"]);
  } finally {
    view.unmount();
    screen.restore();
  }
});
