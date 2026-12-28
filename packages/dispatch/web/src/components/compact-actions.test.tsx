import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { DisclosureToggle } from "./DisclosureToggle";
import { ShowMore } from "./ShowMore";

function Results() {
  const [open, setOpen] = useState(false);
  const [count, setCount] = useState(1);
  return (
    <>
      <DisclosureToggle controls="results" expanded={open} label="More results" onToggle={() => setOpen(!open)} />
      <div hidden={!open} id="results">
        <span>{count} results</span>
        <ShowMore fetching={false} hasMore={count < 2} onFetch={() => setCount(count + 1)} />
      </div>
    </>
  );
}

test("a disclosure keeps its key focus and Show more disappears after the last page", async () => {
  const user = userEvent.setup();
  const view = render(<Results />);
  try {
    const toggle = screen.getByRole("button", { name: "More results" });
    expect(toggle).toHaveAttribute("aria-controls", "results");
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
    await user.tab();
    await user.keyboard("{Enter}");
    expect(toggle).toHaveFocus();
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    await user.click(screen.getByRole("button", { name: "Show more" }));
    expect(screen.getByText("2 results")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a pending load rejects a second press without disabling keyboard focus", async () => {
  const user = userEvent.setup();
  let calls = 0;
  const view = render(<ShowMore fetching hasMore onFetch={() => calls++} />);
  try {
    const loading = screen.getByRole("button", { name: "Loading…" });
    await user.click(loading);
    expect(calls).toBe(0);
    expect(loading).toHaveAttribute("aria-disabled", "true");
    expect(loading).toHaveFocus();
  } finally {
    view.unmount();
  }
});
