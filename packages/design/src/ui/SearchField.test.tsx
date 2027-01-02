import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { PaletteScope } from "./PaletteScope";
import { SearchField } from "./SearchField";

test("a search field is a named search box that reports what is typed", () => {
  const change = mock((_value: string) => {});
  const ref = createRef<HTMLInputElement>();
  render(
    <SearchField
      label="Author"
      onChange={(event) => change(event.target.value)}
      placeholder="Author"
      ref={ref}
      value=""
    />
  );
  const field = screen.getByRole("searchbox", { name: "Author" });
  expect(ref.current as HTMLElement | null).toBe(field);
  fireEvent.change(field, { target: { value: "ada" } });
  expect(change.mock.calls).toEqual([["ada"]]);
});

test("a search field that drives a list keeps the role and the row its caller names", () => {
  render(
    <SearchField
      aria-activedescendant="row-2"
      aria-controls="rows"
      aria-expanded
      label="Search"
      onChange={() => {}}
      role="combobox"
      value=""
    />
  );
  const field = screen.getByRole("combobox", { name: "Search", expanded: true });
  expect(field.getAttribute("aria-activedescendant")).toBe("row-2");
  expect(field.getAttribute("aria-controls")).toBe("rows");
});

// If this test fails because it is brittle, delete it.
test("a search field fills its place, or takes the rest of a line", () => {
  const { rerender } = render(<SearchField label="Author" />);
  const field = screen.getByRole("searchbox", { name: "Author" });
  expect(field.className.split(" ")).toContain("w-full");
  rerender(<SearchField beside label="Author" />);
  expect(field.className.split(" ")).toContain("flex-1");
});

test("a search field takes no refusal, because a person could still type in it", () => {
  // @ts-expect-error a refused field would be announced, and would still take what is typed
  const refused = <SearchField aria-disabled label="Author" />;
  expect(refused.props).toEqual({ "aria-disabled": true, label: "Author" });
});

test("a search field takes no second name, because its label names it", () => {
  // @ts-expect-error a name from another element would be announced in place of the label
  const named = <SearchField aria-labelledby="heading" label="Author" />;
  expect(named.props).toEqual({ "aria-labelledby": "heading", label: "Author" });
});

test("a search field inside a page's palette carries the palette's mark, and none outside it", () => {
  const { rerender } = render(<SearchField label="Author" />);
  const mark = () => screen.getByRole("searchbox", { name: "Author" }).getAttribute("data-palette");
  expect(mark()).toBeNull();
  rerender(
    <PaletteScope name="page">
      <SearchField label="Author" />
    </PaletteScope>
  );
  expect(mark()).toBe("page");
});
