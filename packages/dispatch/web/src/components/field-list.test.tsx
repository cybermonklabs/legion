import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { FieldChoice } from "./field-list";

test("a multi-pick's mark is a checkbox ticked by its fill; a single pick's is a check", () => {
  const view = render(
    <>
      <FieldChoice active={false} mark="box" selected words="ticked" />
      <FieldChoice active={false} mark="box" selected={false} words="unticked" />
      <FieldChoice active={false} mark="check" selected words="chosen" />
      <FieldChoice active={false} mark="check" selected={false} words="other" />
    </>
  );
  try {
    const mark = (name: string) =>
      screen.getByRole("option", { name }).querySelector('[aria-hidden="true"]');
    const sign = (name: string) => mark(name)?.querySelector("svg")?.getAttribute("data-icon");
    expect(mark("ticked")?.className).toContain("bg-primary");
    expect(sign("ticked")).toBe("check");
    expect(mark("unticked")?.className).not.toContain("bg-primary");
    expect(sign("unticked")).toBeUndefined();
    expect(sign("chosen")).toBe("check");
    expect(sign("other")).toBeUndefined();
    for (const name of ["ticked", "unticked", "chosen", "other"]) {
      expect(mark(name)?.textContent).toBe("");
    }
  } finally {
    view.unmount();
  }
});

test("a choice draws its mark, its words and its count", () => {
  const view = render(<FieldChoice active={false} detail="4" mark="box" selected words="api" />);
  try {
    const option = screen.getByRole("option");
    expect(option.textContent).toBe("api4");
    expect(option.querySelector('svg[data-icon="check"]')).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("the keys' active choice looks unlike a hovered one, with tooltips and inside NoTooltips", () => {
  const pair = (
    <>
      <FieldChoice active mark="check" selected={false} words="api" />
      <FieldChoice active={false} mark="check" selected={false} words="docs" />
    </>
  );
  const own = render(pair);
  const page = render(<NoTooltips>{pair}</NoTooltips>);
  try {
    const classes = (view: typeof own, words: string) =>
      (
        Array.from(view.container.querySelectorAll('[role="option"]')).find(
          (option) => option.textContent === words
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
