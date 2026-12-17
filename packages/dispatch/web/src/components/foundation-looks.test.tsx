import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { Chip } from "./Chip";
import { PanelTrigger } from "./PanelTrigger";
import { approvalPillClassName } from "./Pill";
import { StripTitle, stripFloor, stripTitleWidth } from "./strip-text";

/** The looks the design language's controls land with ahead of the pages that draw them
 *  (INFRA-6758 plan, t-foundation): each is drawn here as its first host will draw it. */

const tokens = (element: Element | null | undefined) => (element?.className ?? "").split(/\s+/u);

test("the page's ghost switch draws no border, the muted words at rest and the mark ground when on", () => {
  const view = render(
    <NoTooltips>
      <Chip onClick={() => undefined} pageShape="ghost" selected={false}>
        Oldest first
      </Chip>
      <Chip onClick={() => undefined} pageShape="ghost" selected>
        Newest first
      </Chip>
    </NoTooltips>
  );
  try {
    const rest = screen.getByRole("button", { name: "Oldest first" });
    const on = screen.getByRole("button", { name: "Newest first" });
    expect(tokens(rest)).toEqual(
      expect.arrayContaining(["rounded-full", "text-page-muted", "hover:bg-page-mark"])
    );
    expect(tokens(rest)).not.toContain("border");
    expect(tokens(on)).toEqual(expect.arrayContaining(["bg-page-mark", "text-page-ink"]));
    expect(tokens(on)).not.toContain("border");
  } finally {
    view.unmount();
  }
});

test("an approval pill of the control size is the one control height, a floor its words may wrap past", () => {
  const control = approvalPillClassName("approved", "control").split(" ");
  expect(control).toEqual(expect.arrayContaining(["ds-control", "min-h-7", "max-md:min-h-9"]));
  expect(control).not.toContain("h-7");
  const compact = approvalPillClassName("approved", "compact").split(" ");
  expect(compact).not.toContain("ds-control");
});

function FieldsHost({ fields }: { fields: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <PanelTrigger
      appearance={{ kind: "bar", look: {} }}
      fields={fields}
      label="Filter"
      onOpenChange={setOpen}
      open={open}
    >
      {() => <p>Fields</p>}
    </PanelTrigger>
  );
}

// A field list's panel is the list's own width with no 20 rem cap, and its trigger keeps the
// pressed look, the muted fill, while the panel stands open (the panels design, 4.1).
test("a field list's trigger is pressed while its panel, 294 px wide, stands open", async () => {
  const user = userEvent.setup();
  const view = render(<FieldsHost fields />);
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    expect(tokens(trigger)).not.toContain("bg-surface-muted");
    await user.click(trigger);
    expect(tokens(trigger)).toContain("bg-surface-muted");
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(tokens(panel)).toContain("w-[294px]");
    expect(tokens(panel)).not.toContain("w-64");
  } finally {
    view.unmount();
  }
});

test("any other panel keeps its own frame and a quiet trigger while it stands open", async () => {
  const user = userEvent.setup();
  const view = render(<FieldsHost fields={false} />);
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    await user.click(trigger);
    expect(tokens(trigger)).not.toContain("bg-surface-muted");
    expect(tokens(screen.getByRole("dialog", { name: "Filter" }))).toContain("w-64");
  } finally {
    view.unmount();
  }
});

test("a strip label's floor is its first three characters and an ellipsis, or the whole of a short one", () => {
  expect(stripFloor("INFRA-6758")).toBe("INF…");
  expect(stripFloor("TSK-4")).toBe("TSK-4");
  expect(stripTitleWidth).toBe("w-0 min-w-full!");
});

test("a strip title holds its label and one copy of its floor that adds nothing to its name", () => {
  const view = render(
    <StripTitle floor={stripFloor("INFRA-6758")}>
      <a href="/issues/INFRA-6758">INFRA-6758</a>
    </StripTitle>
  );
  try {
    expect(screen.getByRole("link").textContent).toBe("INFRA-6758");
    expect(screen.getByRole("link", { name: "INFRA-6758" })).toBeTruthy();
    expect(view.container.firstElementChild?.childElementCount).toBe(2);
  } finally {
    view.unmount();
  }
});
