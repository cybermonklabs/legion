import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { precedes } from "../__tests__/document-order";
import { CappedGroup } from "./CappedGroup";

function labels(count: number) {
  return Array.from({ length: count }, (_, index) => `label-${index + 1}`);
}

function shown(): string[] {
  return screen.queryAllByText(/^label-\d+$/).map((entry) => entry.textContent ?? "");
}

function Labels({ count, max }: { count: number; max?: number }) {
  return (
    <CappedGroup label="labels" max={max} name="labels">
      {labels(count).map((label) => (
        <span key={label}>{label}</span>
      ))}
    </CappedGroup>
  );
}

// If this test fails because it is brittle, delete it.
test("a group of ten draws all ten and no control", () => {
  const view = render(<Labels count={10} />);
  try {
    expect(shown()).toEqual(labels(10));
    expect(screen.queryByRole("button")).toBeNull();
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("a group of eleven draws ten and +1, which opens the rest in place and folds them back", async () => {
  const user = userEvent.setup();
  const view = render(<Labels count={11} />);
  try {
    expect(shown()).toEqual(labels(10));
    const more = screen.getByRole("button", { name: "+1, show all 11 labels" });
    expect(more).toHaveTextContent("+1");
    expect(more).toHaveAttribute("aria-expanded", "false");
    const group = document.getElementById(more.getAttribute("aria-controls") ?? "");
    expect(group).toContainElement(screen.getByText("label-1"));

    await user.click(more);
    expect(shown()).toEqual(labels(11));
    const fewer = screen.getByRole("button", { name: "Show fewer labels" });
    expect(fewer).toBe(more);
    expect(fewer).toHaveFocus();
    expect(fewer).toHaveTextContent("Show fewer");
    expect(fewer).toHaveAttribute("aria-expanded", "true");
    expect(precedes(screen.getByText("label-11"), fewer)).toBe(true);

    await user.click(fewer);
    expect(shown()).toEqual(labels(10));
    expect(screen.getByRole("button", { name: "+1, show all 11 labels" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the +N control is the shared button and keeps the mark a layout reading looks for", () => {
  const view = render(<Labels count={11} />);
  try {
    const more = screen.getByRole("button", { name: "+1, show all 11 labels" });
    expect(more).toHaveAttribute("data-layout-more", "");
    expect(more.firstElementChild).toBeNull();
    expect(more.className).not.toContain("focus-visible:ring-2");
    expect(more.className).toContain("min-h-11");
    expect(more.className).toContain("sm:min-h-7");
  } finally {
    view.unmount();
  }
});

test("a cap below ten is the group's own, and the control's name starts with what it shows", () => {
  const view = render(<Labels count={5} max={3} />);
  try {
    expect(shown()).toEqual(labels(3));
    const more = screen.getByRole("button", { name: "+2, show all 5 labels" });
    expect(more).toHaveTextContent("+2");
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("given a list name, the group is a named list whose control sits in an item of its own", async () => {
  const user = userEvent.setup();
  const view = render(
    <CappedGroup label="agents" list="Selected agents" name="agents">
      {labels(12).map((label) => (
        <span key={label}>{label}</span>
      ))}
    </CappedGroup>
  );
  try {
    const list = screen.getByRole("list", { name: "Selected agents" });
    expect(shown()).toEqual(labels(10));
    const items = within(list).getAllByRole("listitem");
    expect(items).toHaveLength(11);
    const more = screen.getByRole("button", { name: "+2, show all 12 agents" });
    expect(within(items[10] as HTMLElement).getByRole("button")).toBe(more);

    await user.click(more);
    expect(shown()).toEqual(labels(12));
    expect(within(list).getAllByRole("listitem")).toHaveLength(13);
    expect(screen.getByRole("button", { name: "Show fewer agents" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("given open and onOpenChange, the group is opened by its host and comes back open", async () => {
  const user = userEvent.setup();
  const presses: boolean[] = [];
  function Host() {
    const [open, setOpen] = useState(false);
    const [mounted, setMounted] = useState(true);
    return (
      <>
        <button onClick={() => setMounted(!mounted)} type="button">
          Toggle mount
        </button>
        {mounted ? (
          <CappedGroup
            label="labels"
            name="labels"
            onOpenChange={(next) => {
              presses.push(next);
              setOpen(next);
            }}
            open={open}
          >
            {labels(12).map((label) => (
              <span key={label}>{label}</span>
            ))}
          </CappedGroup>
        ) : null}
      </>
    );
  }
  const view = render(<Host />);
  try {
    await user.click(screen.getByRole("button", { name: "+2, show all 12 labels" }));
    expect(presses).toEqual([true]);
    expect(shown()).toEqual(labels(12));

    await user.click(screen.getByRole("button", { name: "Toggle mount" }));
    expect(shown()).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Toggle mount" }));
    expect(shown()).toEqual(labels(12));
    expect(screen.getByRole("button", { name: "Show fewer labels" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Show fewer labels" }));
    expect(presses).toEqual([true, false]);
    expect(shown()).toEqual(labels(10));
  } finally {
    view.unmount();
  }
});
