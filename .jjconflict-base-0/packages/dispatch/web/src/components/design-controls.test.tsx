import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import {
  AssignIcon,
  ChevronDownIcon,
  ClockIcon,
  CloseIssueIcon,
  DeclineIcon,
  MoreIcon,
  OrderIcon,
} from "./design-controls";

test("each icon is 16 px, drawn in the text's colour and hidden from assistive technology", () => {
  const icons = {
    AssignIcon: <AssignIcon />,
    ChevronDownIcon: <ChevronDownIcon />,
    ClockIcon: <ClockIcon />,
    ClockIconPaused: <ClockIcon paused />,
    CloseIssueIcon: <CloseIssueIcon />,
    DeclineIcon: <DeclineIcon />,
    MoreIcon: <MoreIcon />,
    OrderIcon: <OrderIcon />,
  };
  const drawn = new Set<string>();
  for (const [name, icon] of Object.entries(icons)) {
    const view = render(icon);
    try {
      const svg = view.container.querySelector("svg");
      expect({ name, hidden: svg?.getAttribute("aria-hidden") }).toEqual({ name, hidden: "true" });
      expect({ name, sized: svg?.classList.contains("size-4") }).toEqual({ name, sized: true });
      expect({ name, box: svg?.getAttribute("viewBox") }).toEqual({ name, box: "0 0 16 16" });
      expect({ name, stroke: svg?.getAttribute("stroke") }).toEqual({
        name,
        stroke: "currentColor",
      });
      drawn.add(svg?.innerHTML ?? "");
    } finally {
      view.unmount();
    }
  }
  expect(drawn.size).toBe(Object.keys(icons).length);
});

test("an icon takes the classes its control gives it beside its size", () => {
  const view = render(<ChevronDownIcon className="max-md:hidden" />);
  try {
    expect(view.container.querySelector("svg")?.getAttribute("class")).toContain("max-md:hidden");
  } finally {
    view.unmount();
  }
});
