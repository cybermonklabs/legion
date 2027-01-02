import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { SegmentedControl, type SegmentedControlProps } from "./SegmentedControl";

test("the app's switch takes the package's properties, at the two sizes the app draws", () => {
  const parts = [
    { label: "Table", value: "table" },
    { label: "Board", value: "board" },
  ] as const;
  const compact: SegmentedControlProps<"table" | "board"> = {
    label: "Compact",
    onChange: () => undefined,
    parts,
    // @ts-expect-error: no switch in the app is drawn at the compact size.
    size: "compact",
    value: "table",
  };
  const view = render(
    <>
      <SegmentedControl
        id="layout"
        label="Layout"
        onChange={() => undefined}
        parts={parts}
        size="page"
        value="table"
      />
      <SegmentedControl {...compact} />
    </>
  );
  try {
    expect(screen.getByRole("group", { name: "Layout" })).toHaveAttribute("id", "layout");
    expect(screen.getByRole("group", { name: "Compact" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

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
