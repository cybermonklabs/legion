import { test as bunTest, expect, jest, spyOn } from "bun:test";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { type ReactNode, StrictMode, useRef } from "react";

import { marked } from "../../__tests__/evals-fixture";
import { jump, realClock } from "../../__tests__/fake-clock";
import {
  SectionCharts,
  SectionDrawing,
  useChartsDrawn,
  useHoldBox,
  useHoldDraw,
  useSectionDraw,
} from "./sectionDraw";

// The holds a part of an Evals tab section takes on it (dispatch://INFRA-2918): one on its
// box, which keeps the section from showing its box while an answer that sets its size is out,
// and one on its drawing, which lets the section show its box but keeps the plan from drawing
// its charts, as while the section's code has not loaded; the section that leads the page, which
// draws its charts with its box; and the plan's two words, once the first screen is drawn, which
// lets the shell's later work run, and once every section has drawn, which lets the page's boot
// work run.

/** A row of this file, its sections unmounted inside its body. */
const test = (name: string, body: () => Promise<void> | void): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

/** A part of a section that holds its box back while `box`, and its drawing while `draw`, and
 *  says whether its charts draw. */
function Part({ box, draw }: { box: boolean; draw: boolean }): ReactNode {
  useHoldBox(box);
  useHoldDraw(draw);
  return <p data-charts-drawn={useChartsDrawn()} />;
}

/** One section of a plan whose views have answered, holding `Part`, the page's first where
 *  `leads`. A unit test's DOM lays it out nowhere, which the plan reads as lying in the first
 *  screen; one marked `below` a row may lay out under it (`layBelow`). */
function Section({
  below = false,
  box,
  draw,
  leads = false,
  mark = "test:section-box",
}: {
  below?: boolean;
  box: boolean;
  draw: boolean;
  leads?: boolean;
  /** The name the section marks its box by. */
  mark?: string;
}): ReactNode {
  const element = useRef<HTMLElement>(null);
  const plan = useSectionDraw(element, {
    box: true,
    boxMark: mark,
    leads,
    settled: true,
  });
  return (
    <section data-below={below ? "" : undefined} data-drawn={plan.drawn} ref={element}>
      <SectionCharts draw={plan}>
        <Part box={box} draw={draw} />
      </SectionCharts>
    </section>
  );
}

/** Lays every section marked `below` out under the viewport, and every other element nowhere,
 *  counting each read of an element's place; the function it returns ends that. */
function layBelow(): { reads: () => number; restore: () => void } {
  let reads = 0;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    reads += 1;
    return this.hasAttribute("data-below")
      ? new DOMRect(0, window.innerHeight + 100, 100, 100)
      : new DOMRect();
  });
  return { reads: () => reads, restore: () => spy.mockRestore() };
}

/** Holds every idle callback the page asks for, for the row to run one at a time; `restore` gives
 *  the page back what it had. */
function holdIdleCallbacks(): { run: () => void; restore: () => void } {
  const held: IdleRequestCallback[] = [];
  const page = globalThis as { requestIdleCallback?: unknown; cancelIdleCallback?: unknown };
  const before = { cancel: page.cancelIdleCallback, request: page.requestIdleCallback };
  page.requestIdleCallback = (run: IdleRequestCallback) => held.push(run);
  page.cancelIdleCallback = () => undefined;
  return {
    restore: () => {
      page.requestIdleCallback = before.request;
      page.cancelIdleCallback = before.cancel;
    },
    run: () => act(() => held.shift()?.({ didTimeout: false, timeRemaining: () => 50 })),
  };
}

/** Holds every animation frame the page asks for, for the row to run one at a time: a frame that
 *  one asks for is held behind it. `pending` counts the frames held; `restore` gives the page back
 *  what it had. */
function holdAnimationFrames(): { pending: () => number; run: () => void; restore: () => void } {
  const held = new Map<number, FrameRequestCallback>();
  let last = 0;
  const page = globalThis as { requestAnimationFrame?: unknown; cancelAnimationFrame?: unknown };
  const before = { cancel: page.cancelAnimationFrame, request: page.requestAnimationFrame };
  page.requestAnimationFrame = (run: FrameRequestCallback) => {
    last += 1;
    held.set(last, run);
    return last;
  };
  page.cancelAnimationFrame = (handle: number) => held.delete(handle);
  return {
    pending: () => held.size,
    restore: () => {
      page.requestAnimationFrame = before.request;
      page.cancelAnimationFrame = before.cancel;
    },
    run: () =>
      act(() => {
        const next = held.entries().next();
        if (next.done) return;
        held.delete(next.value[0]);
        next.value[1](performance.now());
      }),
  };
}

function page(holds: { box: boolean; draw: boolean }): ReactNode {
  return (
    <SectionDrawing>
      <Section box={holds.box} draw={holds.draw} />
    </SectionDrawing>
  );
}

test("a section held from drawing shows its box but draws nothing, though it lies in the first screen, and draws as the hold goes", () => {
  performance.clearMarks("test:section-box");
  const { container, rerender } = render(page({ box: false, draw: true }));
  const section = container.querySelector("section");
  expect(marked("test:section-box")).toBe(1);
  expect(section).toHaveAttribute("data-drawn", "false");
  expect(container.querySelector("p")).toHaveAttribute("data-charts-drawn", "false");

  rerender(page({ box: false, draw: false }));
  expect(section).toHaveAttribute("data-drawn", "true");
  expect(container.querySelector("p")).toHaveAttribute("data-charts-drawn", "true");
});

test("a section held from showing its box shows none and draws nothing until that hold goes, whatever its drawing's hold", () => {
  performance.clearMarks("test:section-box");
  const { container, rerender } = render(page({ box: true, draw: false }));
  const section = container.querySelector("section");
  expect(marked("test:section-box")).toBe(0);
  expect(section).toHaveAttribute("data-drawn", "false");

  rerender(page({ box: false, draw: true }));
  expect(marked("test:section-box")).toBe(1);
  expect(section).toHaveAttribute("data-drawn", "false");

  rerender(page({ box: false, draw: false }));
  expect(section).toHaveAttribute("data-drawn", "true");
});

test("the plan says every section drawn once, after the last of them has drawn", async () => {
  const told: string[] = [];
  const tell = () => told.push("drawn");
  const twoSections = (second: { box: boolean; draw: boolean }) => (
    <SectionDrawing onEverySectionDrawn={tell}>
      <Section box={false} draw={false} />
      <Section box={second.box} draw={second.draw} />
    </SectionDrawing>
  );
  // The second section shows no box yet: the first has drawn, and the plan waits.
  const { container, rerender } = render(twoSections({ box: true, draw: false }));
  const [first, second] = [...container.querySelectorAll("section")];
  expect(first).toHaveAttribute("data-drawn", "true");
  await Promise.resolve();
  expect(told).toEqual([]);

  // Its box shows, its drawing held: still waiting.
  rerender(twoSections({ box: false, draw: true }));
  expect(second).toHaveAttribute("data-drawn", "false");
  await Promise.resolve();
  expect(told).toEqual([]);

  // It draws: the plan says so, once.
  rerender(twoSections({ box: false, draw: false }));
  expect(second).toHaveAttribute("data-drawn", "true");
  await waitFor(() => expect(told).toEqual(["drawn"]));
  rerender(twoSections({ box: false, draw: false }));
  await Promise.resolve();
  expect(told).toEqual(["drawn"]);
});

test("the section that leads the page draws its charts in the commit that shows its box, and the plan reads no layout for it", () => {
  performance.clearMarks("test:section-box");
  const places = layBelow();
  // Whether the section's charts drew, as the page set each mark.
  const drawnAtMark: (string | null)[] = [];
  const mark = performance.mark.bind(performance);
  const marks = spyOn(performance, "mark").mockImplementation((name, options) => {
    drawnAtMark.push(document.querySelector("p")?.getAttribute("data-charts-drawn") ?? null);
    return mark(name, options);
  });
  try {
    const { container } = render(
      <SectionDrawing>
        <Section box={false} draw={false} leads />
      </SectionDrawing>
    );
    expect(marked("test:section-box")).toBe(1);
    expect(drawnAtMark).toEqual(["true"]);
    expect(container.querySelector("section")).toHaveAttribute("data-drawn", "true");
    expect(places.reads()).toBe(0);
  } finally {
    marks.mockRestore();
    places.restore();
  }
});

test("a section that does not lead the page draws only after its box shows, once the plan has read where it lies", () => {
  const places = layBelow();
  const drawnAtMark: (string | null)[] = [];
  const mark = performance.mark.bind(performance);
  const marks = spyOn(performance, "mark").mockImplementation((name, options) => {
    drawnAtMark.push(document.querySelector("p")?.getAttribute("data-charts-drawn") ?? null);
    return mark(name, options);
  });
  try {
    const { container } = render(page({ box: false, draw: false }));
    expect(drawnAtMark).toEqual(["false"]);
    expect(container.querySelector("section")).toHaveAttribute("data-drawn", "true");
    expect(places.reads()).toBe(1);
  } finally {
    marks.mockRestore();
    places.restore();
  }
});

// A section's planning effect is cleaned up and run again whenever its box mark or its plan
// changes (as on StrictMode's second mount): it plans itself anew, never left out of the plan.
test("a section below the screen whose box mark changes stays in the plan and draws in the page's idle time", async () => {
  const places = layBelow();
  const idle = holdIdleCallbacks();
  const told: string[] = [];
  const twoSections = (mark: string) => (
    <SectionDrawing
      onEverySectionDrawn={() => told.push("every section")}
      onFirstScreenDrawn={() => told.push("first screen")}
    >
      <Section box={false} draw={false} leads />
      <Section below box={false} draw={false} mark={mark} />
    </SectionDrawing>
  );
  try {
    const { container, rerender } = render(twoSections("test:below-box"));
    await waitFor(() => expect(told).toEqual(["first screen"]));
    rerender(twoSections("test:below-box-again"));
    const below = container.querySelector("section[data-below]");
    expect(below).toHaveAttribute("data-drawn", "false");

    idle.run();
    expect(below).toHaveAttribute("data-drawn", "true");
    await waitFor(() => expect(told).toEqual(["first screen", "every section"]));
  } finally {
    idle.restore();
    places.restore();
  }
});

// The dev build renders the page under StrictMode (main.tsx), which mounts the plan, undoes that
// mount and mounts it again: the plan the second mount starts plans the sections and tells.
test("under StrictMode the sections draw, and the plan says the first screen and every section drawn", async () => {
  const places = layBelow();
  const idle = holdIdleCallbacks();
  const told: string[] = [];
  try {
    const { container } = render(
      <StrictMode>
        <SectionDrawing
          onEverySectionDrawn={() => told.push("every section")}
          onFirstScreenDrawn={() => told.push("first screen")}
        >
          <Section box={false} draw={false} leads />
          <Section below box={false} draw={false} />
        </SectionDrawing>
      </StrictMode>
    );
    const [first, second] = [...container.querySelectorAll("section")];
    expect(first).toHaveAttribute("data-drawn", "true");
    await waitFor(() => expect(told).toEqual(["first screen"]));
    expect(second).toHaveAttribute("data-drawn", "false");

    idle.run();
    expect(second).toHaveAttribute("data-drawn", "true");
    await waitFor(() => expect(told).toEqual(["first screen", "every section"]));
  } finally {
    idle.restore();
    places.restore();
  }
});

test("the plan says the first screen drawn once every section shows its box, one below the screen still waiting, and every section drawn only once that one has", async () => {
  const places = layBelow();
  const idle = holdIdleCallbacks();
  const told: string[] = [];
  const twoSections = (below: { box: boolean }) => (
    <SectionDrawing
      onEverySectionDrawn={() => told.push("every section")}
      onFirstScreenDrawn={() => told.push("first screen")}
    >
      <Section box={false} draw={false} leads />
      <Section below box={below.box} draw={false} />
    </SectionDrawing>
  );
  try {
    // The section below the screen shows no box yet: the first screen is not drawn.
    const { container, rerender } = render(twoSections({ box: true }));
    const [first, second] = [...container.querySelectorAll("section")];
    expect(first).toHaveAttribute("data-drawn", "true");
    await Promise.resolve();
    expect(told).toEqual([]);

    // Its box shows: the first screen is drawn, and it waits for the page's idle time.
    rerender(twoSections({ box: false }));
    await waitFor(() => expect(told).toEqual(["first screen"]));
    expect(second).toHaveAttribute("data-drawn", "false");

    idle.run();
    expect(second).toHaveAttribute("data-drawn", "true");
    await waitFor(() => expect(told).toEqual(["first screen", "every section"]));
  } finally {
    idle.restore();
    places.restore();
  }
});

test("a plan whose one section leads the page says the first screen and every section drawn once that section shows its box", async () => {
  const told: string[] = [];
  const leading = (box: boolean) => (
    <SectionDrawing
      onEverySectionDrawn={() => told.push("every section")}
      onFirstScreenDrawn={() => told.push("first screen")}
    >
      <Section box={box} draw={false} leads />
    </SectionDrawing>
  );
  const { rerender } = render(leading(true));
  await Promise.resolve();
  expect(told).toEqual([]);
  rerender(leading(false));
  await waitFor(() => expect(told).toEqual(["first screen", "every section"]));
});

// Chromium may run an idle callback before it renders the next frame, so a section drawn in one
// delays the presentation of the first screen. The plan arms its idle drain only once the first
// screen it told drawn has been presented: two animation frames after it told it, as
// `firstScreenDrawn` of `firstPaint.ts` reads the presentation.
test("a section below the screen draws in no idle callback before two animation frames have passed since the first screen was told drawn, and draws in the page's idle time after them", async () => {
  const places = layBelow();
  const idle = holdIdleCallbacks();
  const frames = holdAnimationFrames();
  const told: string[] = [];
  const twoSections = (mark: string) => (
    <SectionDrawing
      onEverySectionDrawn={() => told.push("every section")}
      onFirstScreenDrawn={() => told.push("first screen")}
    >
      <Section box={false} draw={false} leads />
      <Section below box={false} draw={false} mark={mark} />
    </SectionDrawing>
  );
  try {
    const { container, rerender } = render(twoSections("test:below-box"));
    const below = container.querySelector("section[data-below]");
    await waitFor(() => expect(told).toEqual(["first screen"]));

    // The first screen is told drawn and no frame has run: an idle callback draws nothing, and a
    // replan arms none.
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "false");
    rerender(twoSections("test:below-box-again"));
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "false");
    expect(frames.pending()).toBe(1);

    // One frame has passed: the first screen is not presented yet.
    frames.run();
    expect(frames.pending()).toBe(1);
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "false");

    // The second has: the plan replans, and the waiting section draws in the page's idle time.
    frames.run();
    expect(frames.pending()).toBe(0);
    expect(below).toHaveAttribute("data-drawn", "false");
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "true");
    await waitFor(() => expect(told).toEqual(["first screen", "every section"]));
  } finally {
    // Unmounted before the holds are given back: the plan's stop cancels the idle callback it
    // still waits for through the page's `cancelIdleCallback`, which the page lacks once restored.
    cleanup();
    frames.restore();
    idle.restore();
    places.restore();
  }
});

test("a plan stopped before the first screen it told drawn has been presented cancels the frames it waits for", async () => {
  const places = layBelow();
  const idle = holdIdleCallbacks();
  const frames = holdAnimationFrames();
  const told: string[] = [];
  try {
    const { container, unmount } = render(
      <SectionDrawing onFirstScreenDrawn={() => told.push("first screen")}>
        <Section box={false} draw={false} leads />
        <Section below box={false} draw={false} />
      </SectionDrawing>
    );
    const below = container.querySelector("section[data-below]");
    await waitFor(() => expect(told).toEqual(["first screen"]));
    expect(frames.pending()).toBe(1);

    unmount();
    expect(frames.pending()).toBe(0);
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "false");
  } finally {
    cleanup();
    frames.restore();
    idle.restore();
    places.restore();
  }
});

// A box held back (a view that never answers) keeps the first screen from being told drawn, so
// the frames that read its presentation are never asked for: the wait for the presentation ends
// SETTLE_WAIT_MS (1000) after a section first waits to draw, so that no section is kept from
// drawing within the ruling's 2 s.
test("a section below the screen draws in the page's idle time once SETTLE_WAIT_MS has passed and not before, while another section's box is held back and the first screen is never told drawn", async () => {
  jest.useFakeTimers();
  const places = layBelow();
  const idle = holdIdleCallbacks();
  const told: string[] = [];
  try {
    const { container } = render(
      <SectionDrawing
        onEverySectionDrawn={() => told.push("every section")}
        onFirstScreenDrawn={() => told.push("first screen")}
      >
        <Section box={false} draw={false} leads />
        <Section box draw={false} mark="test:held-box" />
        <Section below box={false} draw={false} />
      </SectionDrawing>
    );
    const below = container.querySelector("section[data-below]");

    // `jump(ms)` leaves the clock `ms` + 1 ms on: 999 ms after the section first waited.
    await jump(998);
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "false");

    // 1001 ms: the wait for the presentation has ended, and the section draws in idle time.
    await jump(1);
    idle.run();
    expect(below).toHaveAttribute("data-drawn", "true");
    expect(told).toEqual([]);
  } finally {
    cleanup();
    realClock();
    idle.restore();
    places.restore();
  }
});
