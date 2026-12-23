import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { successText } from "../theme/classes";
import { dangerText } from "../theme/shell-classes";
import { TargetCell } from "./TargetCell";

const percent = (value: number) => `${(value * 100).toFixed(0)}%`;

test("draws a reading over its floor with the difference between them", () => {
  const view = render(<TargetCell format={percent} target={0.9} value={0.94} />);
  try {
    expect(screen.getByText("94%")).toBeInTheDocument();
    expect(screen.getByText("of 90%")).toBeInTheDocument();
    expect(screen.getByText("+4%")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a reading under its ceiling has met its target, and one over it has not", () => {
  const under = render(
    <TargetCell direction="atMost" format={percent} target={0.05} value={0.02} />
  );
  try {
    expect(screen.getByText("2%")).toHaveClass(...successText.split(" "));
    expect(screen.getByText("-3%")).toHaveClass(...successText.split(" "));
  } finally {
    under.unmount();
  }
  const over = render(
    <TargetCell direction="atMost" format={percent} target={0.05} value={0.09} />
  );
  try {
    expect(screen.getByText("9%")).toHaveClass(...dangerText.split(" "));
    expect(screen.getByText("+4%")).toHaveClass(...dangerText.split(" "));
  } finally {
    over.unmount();
  }
});

test("a row with no reading says so rather than reading as zero", () => {
  const view = render(<TargetCell format={percent} target={0.9} value={undefined} />);
  try {
    expect(screen.getByText("no data")).toBeInTheDocument();
    expect(screen.queryByText("of 90%")).toBeNull();
  } finally {
    view.unmount();
  }
});
