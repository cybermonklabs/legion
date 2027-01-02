import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { textMutedOnCanvas } from "../theme/classes";
import { pageQuietText } from "../theme/shell-classes";
import { LoadingLine } from "./LoadingLine";

test("a loading line is a status in the canvas's muted grey when its caller names no tone", () => {
  const { unmount } = render(<LoadingLine className="text-sm">Loading threads…</LoadingLine>);
  try {
    const line = screen.getByRole("status");
    expect(line.textContent).toBe("Loading threads…");
    expect(line).toHaveClass("text-sm", textMutedOnCanvas);
    expect(line).not.toHaveClass(pageQuietText);
  } finally {
    unmount();
  }
});

test("a loading line in the quiet tone is a status in the issue page's quiet grey and in no other grey", () => {
  const { unmount } = render(
    <LoadingLine className="text-xs" tone="quiet">
      Loading activity…
    </LoadingLine>
  );
  try {
    const line = screen.getByRole("status");
    expect(line.textContent).toBe("Loading activity…");
    expect(line).toHaveClass("text-xs", pageQuietText);
    expect(line).not.toHaveClass(textMutedOnCanvas);
  } finally {
    unmount();
  }
});
