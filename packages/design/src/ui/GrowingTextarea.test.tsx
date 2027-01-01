import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { GrowingTextarea } from "./GrowingTextarea";

test("a growing text area is named by its caller's label and reports what is typed", () => {
  const change = mock((_value: string) => {});
  const ref = createRef<HTMLTextAreaElement>();
  render(
    <>
      <label htmlFor="notes">Notes</label>
      <GrowingTextarea
        aria-describedby="notes-help"
        aria-invalid
        data-testid="notes"
        id="notes"
        onChange={(event) => change(event.target.value)}
        placeholder="What changed"
        ref={ref}
        value=""
      />
      <p id="notes-help">Up to 2,000 characters</p>
    </>
  );
  const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Notes" });
  expect(ref.current).toBe(field);
  expect(field.getAttribute("aria-describedby")).toBe("notes-help");
  expect(field.getAttribute("aria-invalid")).toBe("true");
  expect(field.getAttribute("data-testid")).toBe("notes");
  expect(field.placeholder).toBe("What changed");
  expect(field.getAttribute("rows")).toBe("1");
  fireEvent.change(field, { target: { value: "First line" } });
  expect(change.mock.calls).toEqual([["First line"]]);
});

test("a growing text area with no visible label is named by its label prop", () => {
  render(<GrowingTextarea label="Notes" />);
  expect(screen.getByRole("textbox", { name: "Notes" }).tagName).toBe("TEXTAREA");
});
