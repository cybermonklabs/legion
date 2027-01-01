import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { Icon } from "./Icon";
import { ICON_NAMES, SOLID_ICONS } from "./icons";

// If this test fails because it is brittle, delete it.
test.each([...ICON_NAMES])("%s draws at 16 px, filled or with the set's stroke", (name) => {
  const { container } = render(<Icon name={name} />);
  const svg = container.querySelector("svg");
  expect(svg?.getAttribute("viewBox")).toBe("0 0 16 16");
  expect(svg?.getAttribute("class")).toContain("size-4");
  expect(svg?.getAttribute("aria-hidden")).toBe("true");
  expect(svg?.getAttribute("stroke-width")).toBe(
    name === "more" ? "2.25" : name === "pin" ? "1.25" : "1.5"
  );
  const solid = SOLID_ICONS.has(name);
  expect(svg?.getAttribute("fill")).toBe(solid ? "currentColor" : "none");
  expect(svg?.getAttribute("stroke")).toBe(solid ? "none" : "currentColor");
  expect(svg?.querySelectorAll("path").length).toBeGreaterThan(0);
});

test.each([false, true])("an icon with turned %p stands on its head only if so", (turned) => {
  const { container } = render(<Icon name="chevron-down" turned={turned} />);
  const classes = container.querySelector("svg")?.getAttribute("class")?.split(" ") ?? [];
  expect(classes).toContain("size-4");
  expect(classes.includes("rotate-180")).toBe(turned);
});
