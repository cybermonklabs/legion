import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { SegmentedControl } from "./SegmentedControl";

test("the group carries the mark by which the bar's styles find it", () => {
  const view = render(
    <SegmentedControl
      label="Layout"
      onChange={() => undefined}
      parts={[
        { label: "Table", value: "table" },
        { label: "Board", value: "board" },
      ]}
      value="table"
    />
  );
  try {
    expect(screen.getByRole("group", { name: "Layout" })).toHaveAttribute(
      "data-control",
      "segmented-control"
    );
  } finally {
    view.unmount();
  }
});
