import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { Icon } from "./Icon";
import { ICON_NAMES } from "./icons";

test("the shared icon set includes the external link and copy marks", () => {
  expect([...ICON_NAMES].sort() as string[]).toEqual(
    [
      "assign",
      "chevron-down",
      "clock",
      "close-issue",
      "copy",
      "decline",
      "external-link",
      "more",
      "order",
    ].sort()
  );
});

test.each([...ICON_NAMES])("%s draws at 16 px with the set's stroke", (name) => {
  const { container } = render(<Icon name={name} />);
  const svg = container.querySelector("svg");
  expect(svg?.getAttribute("viewBox")).toBe("0 0 16 16");
  expect(svg?.getAttribute("class")).toContain("size-4");
  expect(svg?.getAttribute("aria-hidden")).toBe("true");
  expect(svg?.getAttribute("stroke-width")).toBe(name === "more" ? "2.25" : "1.5");
  expect(svg?.querySelectorAll("path").length).toBeGreaterThan(0);
});
