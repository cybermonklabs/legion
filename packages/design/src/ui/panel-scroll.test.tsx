import { expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { uncoveredSpan } from "./index";

test.each([
  ["a part of the panel", false],
  ["a part of a part of the panel", true],
])("a stuck head that is %s covers the rows under it", (_, deep) => {
  const parts = (
    <>
      <p data-testid="head" style={{ position: "sticky", top: 0 }} />
      <ul>
        <li data-testid="row" />
      </ul>
    </>
  );
  render(<div data-testid="panel">{deep ? <div>{parts}</div> : parts}</div>);
  const head = screen.getByTestId("head");
  const rect = spyOn(Element.prototype, "getBoundingClientRect");
  rect.mockImplementation(function (this: Element) {
    return new DOMRect(0, 0, 100, this === head ? 12 : 0);
  });
  try {
    expect(uncoveredSpan(screen.getByTestId("panel"), screen.getByTestId("row")).top).toBe(12);
  } finally {
    rect.mockRestore();
  }
});
