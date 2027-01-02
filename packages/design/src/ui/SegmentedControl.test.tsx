import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { BAR_FACE, CONTROL_FACE } from "./control-size";
import { PaletteScope } from "./PaletteScope";
import { type Segment, SegmentedControl } from "./SegmentedControl";

const PARTS: readonly [Segment, Segment] = [
  { label: "All", value: "all" },
  { count: 3, label: "Blocked on you", short: "You", value: "needs-you" },
];

const press = () => {};

test("a segmented control names its group, says which part is chosen and reports a press", () => {
  const change = mock((_value: string) => {});
  render(<SegmentedControl label="Section" onChange={change} parts={PARTS} value="all" />);
  expect(screen.getByRole("group", { name: "Section" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "All", pressed: true })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "All" }));
  fireEvent.click(screen.getByRole("button", { name: "Blocked on you 3", pressed: false }));
  expect(change.mock.calls).toEqual([["all"], ["needs-you"]]);
});

test("a narrow control draws a part's short words and keeps its full name and its count", () => {
  render(<SegmentedControl label="Section" narrow onChange={press} parts={PARTS} value="all" />);
  const part = screen.getByRole("button", { name: "Blocked on you 3" });
  expect(part.textContent).toBe("You · 3");
  expect(screen.getByRole("button", { name: "All" }).textContent).toBe("All");
});

test("a count of 1000 has no separator where it is drawn or in the part's name", () => {
  const [all, blocked] = PARTS;
  const parts = [all, { ...blocked, count: 1000 }] as const;
  const { rerender } = render(
    <SegmentedControl label="Section" onChange={press} parts={parts} value="all" />
  );
  const part = screen.getByRole("button", { name: "Blocked on you 1000" });
  expect(part.textContent).toBe("Blocked on you 1000");
  rerender(<SegmentedControl label="Section" narrow onChange={press} parts={parts} value="all" />);
  expect(screen.getByRole("button", { name: "Blocked on you 1000" })).toBe(part);
  expect(part.textContent).toBe("You · 1000");
});

test.each([
  [0, "Blocked on you: nothing waits", "Blocked on you", "You"],
  [3, "Blocked on you: 3 items wait", "Blocked on you 3", "You · 3"],
])(
  "a part with a title is named by it, wide and narrow, and draws a count of %d only above zero",
  (count, title, wide, narrow) => {
    const [all, blocked] = PARTS;
    const parts = [all, { ...blocked, count, title }] as const;
    const { rerender } = render(
      <SegmentedControl label="Section" onChange={press} parts={parts} value="all" />
    );
    const part = screen.getByRole("button", { name: title });
    expect(part.getAttribute("title")).toBe(title);
    expect(part.textContent).toBe(wide);
    rerender(
      <SegmentedControl label="Section" narrow onChange={press} parts={parts} value="all" />
    );
    expect(screen.getByRole("button", { name: title })).toBe(part);
    expect(part.textContent).toBe(narrow);
  }
);

test("a segmented control hands its caller the values of its own parts, by type", () => {
  type Kind = "ask" | "comment";
  const chosen: Kind[] = [];
  const choose = (kind: Kind) => chosen.push(kind);
  const parts = [
    { label: "Comment", value: "comment" },
    { label: "Ask", value: "ask" },
  ] as const;
  render(<SegmentedControl label="Kind" onChange={choose} parts={parts} value="comment" />);
  fireEvent.click(screen.getByRole("button", { name: "Ask" }));
  expect(chosen).toEqual(["ask"]);
  const wrong = { label: "Kind", onChange: choose, parts, value: "table" } as const;
  // @ts-expect-error a value that no part has cannot be the chosen one
  expect((<SegmentedControl {...wrong} />).props).toEqual(wrong);
});

test("a segmented control passes its caller's marks to the group", () => {
  render(
    <SegmentedControl
      data-kind="section"
      label="Section"
      onChange={press}
      parts={PARTS}
      value="all"
    />
  );
  expect(screen.getByRole("group", { name: "Section" }).getAttribute("data-kind")).toBe("section");
});

test("a segmented control drawn in a palette marks its group, each part and each count with it, as a chip does", () => {
  render(
    <PaletteScope name="page">
      <SegmentedControl label="Plan" onChange={press} parts={PARTS} value="all" />
    </PaletteScope>
  );
  const group = screen.getByRole("group", { name: "Plan" });
  expect(
    [group, ...screen.getAllByRole("button"), screen.getByText("3")].map((part) =>
      part.getAttribute("data-palette")
    )
  ).toEqual(["page", "page", "page", "page"]);
});

test("a page-size segmented control draws each part at a page control's face, with 14 px words and a 44 px width by touch", () => {
  render(<SegmentedControl label="Plan" onChange={press} parts={PARTS} size="page" value="all" />);
  for (const part of screen.getAllByRole("button")) {
    const classes = part.className.split(" ");
    expect(classes).toEqual(
      expect.arrayContaining([...CONTROL_FACE.split(" "), "text-sm", "any-pointer-coarse:min-w-11"])
    );
    expect(classes).not.toContain(BAR_FACE.comfortable.split(" ")[0]);
    expect(classes, "a width floor taken off beats the 44 px width by touch").not.toContain(
      "min-w-0!"
    );
  }
});

test("a narrow page-size segmented control keeps 8 px at each side of a part, and a wide one 12 px", () => {
  const given = {
    label: "Changed",
    onChange: press,
    parts: PARTS,
    size: "page",
    value: "all",
  } as const;
  const sides = () =>
    screen
      .getAllByRole("button")
      .map((part) => part.className.split(" ").filter((name) => name.startsWith("px-")));
  const view = render(<SegmentedControl {...given} narrow />);
  expect(sides()).toEqual([["px-2"], ["px-2"]]);
  view.rerender(<SegmentedControl {...given} />);
  expect(sides()).toEqual([["px-3"], ["px-3"]]);
});

test("a segmented control takes no refusal, because its parts would still act", () => {
  const given = { label: "Kind", onChange: press, parts: PARTS, value: "all" } as const;
  // @ts-expect-error a refused group would be announced, and a press would still choose
  const refused = <SegmentedControl {...given} aria-disabled />;
  expect(refused.props).toEqual({ ...given, "aria-disabled": true });
});

test("a segmented control takes no second name, because its label names the group", () => {
  const given = { label: "Kind", onChange: press, parts: PARTS, value: "all" } as const;
  // @ts-expect-error a name from another element would be announced in place of the label
  const named = <SegmentedControl {...given} aria-labelledby="heading" />;
  expect(named.props).toEqual({ ...given, "aria-labelledby": "heading" });
});
