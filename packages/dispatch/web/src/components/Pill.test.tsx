import { expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { installResizeObserver } from "../__tests__/scroll-box";
import { pillClassName, usePillWrapped } from "./Pill";

function WrappingPill({ wraps = true }: { wraps?: boolean }) {
  const { ref, wrapped } = usePillWrapped(wraps);
  return (
    <span
      className={pillClassName("label", false, wraps, wrapped)}
      data-testid="pill"
      ref={ref}
      style={{ lineHeight: "16px", paddingBottom: "4px", paddingTop: "4px" }}
    >
      Claimed by a session whose name runs long
    </span>
  );
}

test("a pill that wraps has the full radius on one line and 8 px corners on more, by its drawn height", () => {
  const sizes = installResizeObserver();
  let height = 24;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 120, height)
  );
  const view = render(<WrappingPill />);
  try {
    const pill = screen.getByTestId("pill");
    expect(pill.className).toContain("rounded-full");
    expect(pill.className).not.toContain("rounded-lg");
    height = 44;
    sizes.resize(pill);
    expect(pill.className).toContain("rounded-lg");
    expect(pill.className).not.toContain("rounded-full");
    height = 24;
    sizes.resize(pill);
    expect(pill.className).toContain("rounded-full");
  } finally {
    view.unmount();
    rect.mockRestore();
    sizes.restore();
  }
  expect(sizes.live()).toBe(0);
});

test("a pill that does not wrap keeps the full radius and is never measured", () => {
  const sizes = installResizeObserver();
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 120, 44)
  );
  const view = render(<WrappingPill wraps={false} />);
  try {
    expect(screen.getByTestId("pill").className).toContain("rounded-full");
    expect(rect).not.toHaveBeenCalled();
    expect(sizes.live()).toBe(0);
  } finally {
    view.unmount();
    rect.mockRestore();
    sizes.restore();
  }
});
