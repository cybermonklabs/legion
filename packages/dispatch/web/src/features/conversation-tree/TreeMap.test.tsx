import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import type { MapEntry } from "./assemble";
import { TreeMap } from "./TreeMap";

function entryAt(depth: number): MapEntry {
  return {
    depth,
    id: `ask/a-${depth}`,
    kind: "question",
    person: true,
    requirements: 0,
    sub: depth > 0,
    waiting: false,
    words: `An ask ${depth} steps in`,
  };
}

test("each entry stands sixteen pixels in for each step, with a guide for each level above it, and never more than four steps in", () => {
  const depths = [0, 1, 2, 3, 4, 5, 6];
  const view = render(
    <TreeMap current={undefined} entries={depths.map(entryAt)} onPick={() => {}} />
  );
  try {
    for (const depth of depths) {
      const link = view.container.querySelector<HTMLElement>(`[data-tree-map="ask/a-${depth}"]`);
      const steps = Math.min(depth, 4);
      expect(link?.style.paddingLeft, `the entry ${depth} steps in`).toBe(`${8 + 16 * steps}px`);
      const guides = [...(link?.querySelectorAll<HTMLElement>("[data-tree-map-guide]") ?? [])];
      expect(
        guides.map((guide) => guide.style.left),
        `the guides of the entry ${depth} steps in`
      ).toEqual(Array.from({ length: steps }, (_, level) => `${10 + 16 * level}px`));
      for (const guide of guides) expect(guide.getAttribute("aria-hidden")).toBe("true");
    }
  } finally {
    view.unmount();
  }
});
