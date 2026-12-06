import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { MOUSE_CSS, SIZE_CSS, sizeUnder } from "../__tests__/control-size";
import type { ControlSize } from "./control-names";
import { StepButton } from "./StepButton";

test("a step takes the page's size: the comfortable padding and 44 px by default, the compact padding with 44 px given up from md", () => {
  const step = (size?: ControlSize) => (
    <StepButton ariaDisabled={false} onClick={() => undefined} size={size}>
      Next ›
    </StepButton>
  );
  const view = render(step());
  // What the step draws under `css`: a window below `md` (`SIZE_CSS` alone), or from it.
  const drawn = (css: string) => sizeUnder(screen.getByRole("button", { name: "Next ›" }), css);
  try {
    const comfortable = { minHeight: "44px", padding: "8px 12px 8px 12px" };
    expect(drawn(SIZE_CSS)).toMatchObject(comfortable);
    expect(drawn(`${SIZE_CSS}${MOUSE_CSS}`)).toMatchObject(comfortable);
    view.rerender(step("comfortable"));
    expect(drawn(SIZE_CSS)).toMatchObject(comfortable);
    expect(drawn(`${SIZE_CSS}${MOUSE_CSS}`)).toMatchObject(comfortable);
    view.rerender(step("compact"));
    expect(drawn(SIZE_CSS)).toMatchObject({ minHeight: "44px", padding: "4px 8px 4px 8px" });
    expect(drawn(`${SIZE_CSS}${MOUSE_CSS}`)).toMatchObject({
      minHeight: "32px",
      padding: "4px 8px 4px 8px",
    });
  } finally {
    view.unmount();
  }
});

test("a step at the page's size stands at 36 px with a finger and 28 px with a mouse, with no padding above or below its words, with its press square, and says busy only while its host reads", () => {
  const view = render(
    <StepButton ariaDisabled={false} onClick={() => undefined} size="page">
      Next ›
    </StepButton>
  );
  const step = () => screen.getByRole("button", { name: "Next ›" });
  // Tailwind's preflight, which takes every element's padding to 0 under the utilities, then
  // `min-h-9`, then `pointer-fine:min-h-7` as a fine pointer applies it, written without the
  // media query happy-dom does not read, as `MOUSE_CSS` writes `md:`.
  const finger = `*{padding:0}${SIZE_CSS}.min-h-9{min-height:2.25rem}`;
  const mouse = `${finger}${String.raw`.pointer-fine\:min-h-7{min-height:1.75rem}`}`;
  try {
    // No padding above or below the words: the bordered box holds its 20 px line within 28 px,
    // where 4 px above and below drew it 30 px tall (dispatch://INFRA-6935, the audit at 3840 px).
    expect(sizeUnder(step(), finger)).toMatchObject({
      minHeight: "36px",
      padding: "0px 12px 0px 12px",
    });
    expect(sizeUnder(step(), mouse)).toMatchObject({
      minHeight: "28px",
      padding: "0px 12px 0px 12px",
    });
    expect(step()).toHaveClass("ds-control");
    expect(step()).not.toHaveAttribute("aria-busy");
    view.rerender(
      <StepButton ariaDisabled busy onClick={() => undefined} size="page">
        Next ›
      </StepButton>
    );
    expect(step()).toHaveAttribute("aria-busy", "true");
    expect(step()).toHaveAttribute("aria-disabled", "true");
  } finally {
    view.unmount();
  }
});
