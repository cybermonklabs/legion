import { test as bunTest, expect } from "bun:test";
import { cleanup, render, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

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
// its charts, as while the section's code has not loaded; and the plan's word once every section
// has drawn, which lets the page's boot work run.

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

/** One section of a plan whose views have answered, holding `Part`. A unit test's DOM lays it out
 *  nowhere, which the plan reads as lying in the first screen. */
function Section({ box, draw }: { box: boolean; draw: boolean }): ReactNode {
  const element = useRef<HTMLElement>(null);
  const plan = useSectionDraw(element, { box: true, boxMark: "test:section-box", settled: true });
  return (
    <section data-drawn={plan.drawn} ref={element}>
      <SectionCharts draw={plan}>
        <Part box={box} draw={draw} />
      </SectionCharts>
    </section>
  );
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
