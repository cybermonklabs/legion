import { expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { installResizeObserver } from "../__tests__/scroll-box";
import { pillClassName, usePillWrapped } from "./Pill";

function WrappingPill() {
  const { ref, wrapped } = usePillWrapped(true);
  return (
    <span
      className={pillClassName("label", false, true, wrapped)}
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
