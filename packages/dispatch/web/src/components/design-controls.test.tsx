import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import {
  AssignIcon,
  ChevronDownIcon,
  ClockIcon,
  CloseIssueIcon,
  DeclineIcon,
  dsControlBox,
  dsGhostControl,
  dsGhostControlStart,
  dsGhostTrigger,
  dsGhostTriggerFace,
  dsGhostTriggerValue,
  dsTextAction,
  MoreIcon,
  OrderIcon,
} from "./design-controls";

const tokens = (className: string) => className.split(/\s+/u).filter(Boolean);

// Every control of the design language is one height at every width, set by the primary pointer:
// 28 px with a mouse (`h-7`) and 36 px with a finger (`pointer-coarse:h-9`), and carries
// `ds-control`, which keeps that height under the 44 px floor and gives a finger a 44 px press
// square (`styles.css`). No look's height reads the window's width. A value trigger's height is
// a floor, so a long value wraps inside its card rather than run past it.
test("each control look is 28 px with a mouse and 36 px with a finger, with the 44 px press square", () => {
  const fixed = { dsControlBox, dsGhostControl, dsGhostControlStart, dsGhostTrigger, dsTextAction };
  for (const [name, look] of Object.entries(fixed)) {
    expect({ name, has: tokens(look) }).toEqual({
      name,
      has: expect.arrayContaining(["ds-control", "h-7", "pointer-coarse:h-9"]),
    });
    expect({
      name,
      floor: tokens(look).filter((token) => token.startsWith("min-h-")),
      width: tokens(look).filter((token) => /^(max-)?(sm|md|lg|xl):(min-)?h-/u.test(token)),
    }).toEqual({ name, floor: [], width: [] });
  }
  expect(tokens(dsGhostTriggerValue)).toEqual(
    expect.arrayContaining(["ds-control", "min-h-7", "pointer-coarse:min-h-9"])
  );
  expect(tokens(dsGhostTriggerValue)).not.toContain("h-7");
});

test("a ghost control that starts a line hangs its own 8 px of padding outside it", () => {
  expect(tokens(dsGhostControl)).toContain("px-2");
  expect(tokens(dsGhostControlStart)).toEqual([...tokens(dsGhostControl), "-ml-2"]);
  expect(tokens(dsGhostTrigger)).toEqual([...tokens(dsGhostControl), "min-w-0"]);
  expect(tokens(dsGhostTriggerFace)).toEqual(["flex", "items-center"]);
});

// A ghost control that cannot be pressed - the issue header's priority "+" on a closed issue or
// while a save runs - takes the disabled shade and does not fill under the pointer; one that can
// fills with the hairline grey.
test("a ghost control fills under the pointer only while it can be pressed, and looks disabled while it cannot", () => {
  for (const look of [dsGhostControl, dsGhostTriggerValue]) {
    expect(tokens(look)).toEqual(
      expect.arrayContaining([
        "not-refused:hover:bg-page-hair",
        "refused:text-ink-disabled",
        "refused:cursor-not-allowed",
      ])
    );
    expect(tokens(look)).not.toContain("hover:bg-page-hair");
  }
});

// The design language has one icon size, 16 px, and an icon names nothing: the control that
// holds it does.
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
  // No two icons draw alike, so a paused clock is not the running one.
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
