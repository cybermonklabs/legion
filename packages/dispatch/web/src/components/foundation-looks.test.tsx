import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { Chip } from "./Chip";
import { PanelTrigger } from "./PanelTrigger";

test("a page's ordering choices expose the active one without a tooltip", () => {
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
    expect(rest).toHaveAttribute("aria-pressed", "false");
    expect(on).toHaveAttribute("aria-pressed", "true");
    expect(rest).not.toHaveAttribute("title");
    expect(on).not.toHaveAttribute("title");
  } finally {
    view.unmount();
  }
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

test("opening a field list exposes the panel, and Escape returns to the trigger", async () => {
  const user = userEvent.setup();
  const view = render(<FieldsHost fields />);
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    await user.click(trigger);
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(panel).toHaveTextContent("Fields");
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
  }
});

test("an ordinary panel toggles from its trigger", async () => {
  const user = userEvent.setup();
  const view = render(<FieldsHost fields={false} />);
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeVisible();
    await user.click(trigger);
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    view.unmount();
  }
});
