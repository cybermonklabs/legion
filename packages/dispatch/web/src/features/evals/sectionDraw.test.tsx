import { test as bunTest, expect, spyOn } from "bun:test";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { type ReactNode, StrictMode, useRef } from "react";

import {
  SectionCharts,
  SectionDrawing,
  useChartsDrawn,
  useHoldBox,
  useHoldDraw,
  useSectionDraw,
} from "./sectionDraw";

// The holds a part of an Evals tab section takes on it (dispatch://INFRA-2918, T33): one on its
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

const marked = (name: string) => performance.getEntriesByName(name, "mark").length;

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
  performance.clearMarks("test:section-box");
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
