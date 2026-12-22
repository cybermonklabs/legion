import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef } from "react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import {
  FieldChoice,
  FieldFoot,
  FieldGroup,
  FieldMark,
  FieldValue,
  fieldRowClass,
  walkFieldList,
} from "./field-list";

test("a field's value reads Any while nothing is picked, else the values whole", () => {
  const empty = render(<FieldValue values={[]} />);
  const picked = render(<FieldValue noun={["person", "people"]} values={["ana", "bo", "cy"]} />);
  try {
    expect(empty.container.textContent).toBe("Any");
    // A box laid out nowhere (this DOM) keeps the whole list; the list is its tooltip either way.
    expect(picked.container.textContent).toBe("ana, bo, cy");
    expect(picked.container.firstElementChild).toHaveAttribute("title", "ana, bo, cy");
  } finally {
    empty.unmount();
    picked.unmount();
  }
});

test("a field row stands on the label, value and mark tracks at the one control height", () => {
  const tokens = (open: boolean) => fieldRowClass(open).split(/\s+/u);
  expect(tokens(false)).toEqual(
    expect.arrayContaining(["grid-cols-[88px_140px_16px]", "field-control"])
  );
  // Filled while its choices are open, as a hovered row is.
  expect(tokens(true)).toContain("bg-surface-muted");
  expect(tokens(false)).not.toContain("bg-surface-muted");
});

test("a multi-pick's mark is a checkbox ticked by its fill; a single pick's is a check", () => {
  const view = render(
    <>
      <FieldMark checked multiple />
      <FieldMark checked={false} multiple />
      <FieldMark checked multiple={false} />
      <FieldMark checked={false} multiple={false} />
    </>
  );
  try {
    const [ticked, unticked, chosen, other] = Array.from(view.container.children);
    expect(ticked?.className).toContain("bg-primary");
    expect(ticked?.textContent).toBe("✓");
    expect(unticked?.className).not.toContain("bg-primary");
    expect(unticked?.textContent).toBe("");
    expect(chosen?.textContent).toBe("✓");
    expect(other?.textContent).toBe("");
  } finally {
    view.unmount();
  }
});

test("a group is a fieldset named by its heading", () => {
  const view = render(
    <FieldGroup heading="Who" id="who" rule={false}>
      <button type="button">Assignee</button>
    </FieldGroup>
  );
  try {
    expect(screen.getByRole("group", { name: "Who" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a choice draws its mark, its words and its count", () => {
  const view = render(
    <FieldChoice active={false} detail="4" mark={<FieldMark checked multiple />} words="api" />
  );
  try {
    expect(screen.getByRole("button").textContent).toBe("✓api4");
  } finally {
    view.unmount();
  }
});

// The choice the keys mark active is drawn apart from the one under the pointer: hover only fills
// the row, so an active row carries a look no hovered row has.
test("the keys' active choice looks unlike a hovered one, with tooltips and inside NoTooltips", () => {
  const pair = (
    <>
      <FieldChoice active mark={null} words="api" />
      <FieldChoice active={false} mark={null} words="docs" />
    </>
  );
  const own = render(pair);
  const page = render(<NoTooltips>{pair}</NoTooltips>);
  try {
    const classes = (view: typeof own, words: string) =>
      (
        Array.from(view.container.querySelectorAll("button")).find(
          (button) => button.textContent === words
        )?.className ?? ""
      ).split(/\s+/u);
    expect(classes(own, "api")).toContain("bg-callout-info");
    expect(classes(own, "docs")).not.toContain("bg-callout-info");
    expect(classes(own, "docs")).toContain("hover:bg-surface-muted");
    expect(classes(page, "api")).toEqual(expect.arrayContaining(["bg-page-mark", "ring-page-ink"]));
    expect(classes(page, "docs")).not.toContain("ring-page-ink");
  } finally {
    own.unmount();
    page.unmount();
  }
});

function Rows() {
  const root = useRef<HTMLDivElement>(null);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the test's list hears the keys its rows bubble up.
    <div onKeyDown={(event) => walkFieldList(event, root.current)} ref={root}>
      <button data-field-row="" type="button">
        One
      </button>
      <button data-field-row="" type="button">
        Two
      </button>
      <div hidden>
        <button data-field-row="" type="button">
          Hidden
        </button>
      </div>
      <FieldFoot onPress={() => undefined}>Clear filters</FieldFoot>
    </div>
  );
}

test("Down, Up, Home and End walk a field list's shown rows", async () => {
  const user = userEvent.setup();
  const view = render(<Rows />);
  try {
    screen.getByRole("button", { name: "One" }).focus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("button", { name: "Two" })).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("button", { name: "Clear filters" })).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("button", { name: "Clear filters" })).toHaveFocus();
    await user.keyboard("{Home}");
    expect(screen.getByRole("button", { name: "One" })).toHaveFocus();
    await user.keyboard("{End}");
    expect(screen.getByRole("button", { name: "Clear filters" })).toHaveFocus();
    await user.keyboard("{ArrowUp}");
    expect(screen.getByRole("button", { name: "Two" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});
