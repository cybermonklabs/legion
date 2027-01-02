import { afterEach, expect, spyOn, test } from "bun:test";

import { cleanup, render, screen } from "@testing-library/react";
import { useRef } from "react";

import { ChoiceRows } from "./field-list";

afterEach(cleanup);

const numbered = (count: number) =>
  Array.from({ length: count }, (_, at) => `label-${String(at).padStart(3, "0")}`);

function ScrolledChoices({ values }: { values: readonly string[] | undefined }) {
  const list = useRef<HTMLDivElement>(null);
  return (
    <div data-testid="box" style={{ overflowY: "auto" }}>
      {values === undefined ? null : (
        <ChoiceRows
          active={values[0]}
          labelOf={(value) => value}
          list={{ "aria-label": "Versions", ref: list }}
          mark="check"
          note={undefined}
          onChoose={() => {}}
          optionId={(value) => value}
          picked={() => false}
          values={values}
        />
      )}
    </div>
  );
}

test.each([
  ["grows from 51 options", numbered(51)],
  ["opens in a box that is scrolled", undefined],
])("a list of 101 options that %s leaves the reader where they are", (_, before) => {
  const view = render(<ScrolledChoices values={before} />);
  const box = screen.getByTestId("box");
  Object.defineProperty(box, "clientHeight", { value: 288 });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return new DOMRect(0, this.getAttribute("role") === "listbox" ? -box.scrollTop : 0, 294, 0);
  });
  try {
    box.scrollTop = 1_200;
    view.rerender(<ScrolledChoices values={numbered(101)} />);
    expect(box.scrollTop).toBe(1_200);
    expect(screen.getByRole("option", { name: "label-045" })).toBeTruthy();
    expect(screen.queryByRole("option", { name: "label-100" })).toBeNull();
  } finally {
    rect.mockRestore();
  }
});

test("an option that holds the focus keeps it when its list grows from 100 options to 101", () => {
  const view = render(<ScrolledChoices values={numbered(100)} />);
  Object.defineProperty(screen.getByTestId("box"), "clientHeight", { value: 288 });
  const option = screen.getByRole("option", { name: "label-090" });
  option.focus();
  expect(document.activeElement).toBe(option);
  view.rerender(<ScrolledChoices values={numbered(101)} />);
  expect(document.activeElement).toBe(option);
  expect(screen.queryByRole("option", { name: "label-070" })).toBeNull();
});
