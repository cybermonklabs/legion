import { expect, test } from "bun:test";
import { Priority, Urgency } from "@legion/design/components/forms/Priority";
import { render, screen } from "@testing-library/react";

test.each([
  [0, "P0", "text-danger"],
  [1, "P1", "text-text"],
  [2, "P2", "text-text-muted"],
  [3, "P3", "text-text-muted"],
  [null, "No priority", "text-text-muted"],
] as const)("priority %s renders %s with %s", (level, word, tone) => {
  const view = render(<Priority value={{ level }} />);
  try {
    expect(screen.getByText(word)).toBeVisible();
    const mark = view.container.querySelector("svg");
    expect(mark).toHaveClass("size-4", tone);
    expect(mark).toHaveAttribute("viewBox", "0 0 16 16");
    expect(mark).toHaveAttribute("stroke-width", "1.5");
    expect(mark).toHaveAttribute("aria-hidden", "true");
    expect(mark?.childElementCount).toBeGreaterThan(0);
  } finally {
    view.unmount();
  }
});

test("an inherited priority keeps its source key visible", () => {
  const view = render(<Priority value={{ level: 1, inheritedFrom: "INFRA-123" }} />);
  try {
    expect(screen.getByText("P1")).toBeVisible();
    expect(screen.getByText("(INFRA-123)")).toBeVisible();
  } finally {
    view.unmount();
  }
});

test.each([
  ["blocking", "Blocking", "text-danger"],
  ["high", "High", "text-text"],
  ["medium", "Medium", "text-text-muted"],
  ["low", "Low", "text-text-muted"],
] as const)("urgency %s renders %s with %s", (value, word, tone) => {
  const view = render(<Urgency value={value} />);
  try {
    expect(screen.getByText(word)).toBeVisible();
    expect(screen.getByText(word)).toHaveClass(tone);
  } finally {
    view.unmount();
  }
});

test("urgency is a separate form even when the priority value carries it", () => {
  const view = render(<Priority value={{ level: 3, urgency: "blocking" }} />);
  try {
    expect(screen.getByText("P3")).toBeVisible();
    expect(screen.queryByText("Blocking")).not.toBeInTheDocument();
    view.rerender(
      <>
        <Priority value={{ level: 3, urgency: "blocking" }} />
        <Urgency value="blocking" />
      </>
    );
    expect(screen.getByText("P3")).toBeVisible();
    expect(screen.getByText("Blocking")).toHaveClass("text-danger");
  } finally {
    view.unmount();
  }
});
