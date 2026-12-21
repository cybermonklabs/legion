import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { rowDepthGuides } from "./row-depth-guides";

test.each([
  [0, []],
  [3, ["0", "1", "2"]],
] as const)("depth %i draws one hidden guide at each ancestor level", (depth, levels) => {
  const view = render(<div>{rowDepthGuides(depth)}</div>);
  try {
    const guides = [...view.container.querySelectorAll("span")];
    expect(guides.map((guide) => guide.style.getPropertyValue("--guide"))).toEqual([...levels]);
    for (const guide of guides) expect(guide).toHaveAttribute("aria-hidden", "true");
  } finally {
    view.unmount();
  }
});
