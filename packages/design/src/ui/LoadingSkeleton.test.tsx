import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { LoadingSkeleton, LoadingText } from "./LoadingSkeleton";

test("switching from the shell to a waiting section replaces rather than duplicates its status", () => {
  const view = render(<LoadingSkeleton label="Loading navigation" surface="navigation" />);
  try {
    const previous = screen.getByRole("status", { name: "Loading navigation" });
    expect(previous.getAttribute("aria-busy")).toBe("true");
    view.rerender(<LoadingText>Loading tasks…</LoadingText>);
    expect(previous.isConnected).toBe(false);
    const message = screen.getByRole("status", { name: "Loading tasks…" });
    expect(message.textContent).toBe("Loading tasks…");
    view.rerender(
      <p>
        Sessions <LoadingText as="span" data-testid="agent-list-loading">Loading sessions…</LoadingText>
      </p>
    );
    const inline = screen.getByRole("status", { name: "Loading sessions…" });
    expect(inline).toBe(screen.getByTestId("agent-list-loading"));
    expect(inline.parentElement?.textContent).toBe("Sessions Loading sessions…");
    expect(inline.tagName).toBe("SPAN");
    view.rerender(<p>Three matching tasks</p>);
    expect(screen.queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
  }
});
