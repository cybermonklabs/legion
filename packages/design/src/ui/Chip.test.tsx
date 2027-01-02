import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ComponentPropsWithRef } from "react";
import { Chip, ChipLink, ChipSize, ChipText } from "./Chip";
import { PaletteScope } from "./PaletteScope";
import { TooltipsOff } from "./TooltipsOff";

function RouterLink({ to, children, ...props }: ComponentPropsWithRef<"a"> & { to: string }) {
  return (
    <a {...props} href={`/app${to}`}>
      {children}
    </a>
  );
}

test("a chip says whether it is selected, and a chip that is no choice says nothing of it", () => {
  const press = mock(() => {});
  const { rerender } = render(<Chip label="Unread" onClick={press} selected={false} />);
  const chip = screen.getByRole("button", { name: "Unread", pressed: false });
  fireEvent.click(chip);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(<Chip label="Unread" selected />);
  expect(chip.getAttribute("aria-pressed")).toBe("true");
  rerender(<Chip label="Unread" />);
  expect(chip.getAttribute("aria-pressed")).toBeNull();
});

test("a chip that a press removes is a plain button, also where it is drawn as selected", () => {
  render(<Chip label="Type: Question" removable selected />);
  const chip = screen.getByRole("button", { name: "Type: Question" });
  expect(chip.getAttribute("aria-pressed")).toBeNull();
});

test("a removable chip keeps its mark out of its name and its whole text on its label", () => {
  render(<Chip label="Type: Question" removable title="Type: Question, Approval" />);
  const chip = screen.getByRole("button", { name: "Type: Question" });
  expect(chip.textContent).toBe("Type: Question×");
  expect(screen.getByTitle("Type: Question, Approval").textContent).toBe("Type: Question");
});

test("a value stands beside the label of a chip and is part of its name", () => {
  render(
    <Chip
      label="Failing"
      selected={false}
      size="page"
      value={{ marks: { "data-count": "" }, value: "0" }}
    />
  );
  const chip = screen.getByRole("button", { name: "Failing 0" });
  expect(chip.querySelector("[data-count]")?.textContent).toBe("0");
});

test("a choice can stand with a sign, which adds nothing to its name", () => {
  render(<Chip label="Question" selected={false} sign="question" size="page" tone="question" />);
  const chip = screen.getByRole("button", { name: "Question" });
  expect(chip.firstElementChild?.getAttribute("data-sign")).toBe("question");
  expect(chip.firstElementChild?.getAttribute("aria-hidden")).toBe("true");
  expect(chip.textContent).toBe("Question");
  // @ts-expect-error a chip that is no choice has no sign
  const stated = <Chip label="Question" sign="question" size="page" />;
  expect(stated.props.sign).toBe("question");
});

test("a chip that is no choice states its value, and one that wraps keeps its label whole", () => {
  render(
    <Chip
      label="Owner"
      size="page"
      title="Change the owner"
      value={{ value: "Nightly release pipeline" }}
      wrap
    />
  );
  const chip = screen.getByRole("button", { name: "Owner Nightly release pipeline" });
  expect(chip.hasAttribute("aria-pressed")).toBe(false);
  const words = screen.getByTitle("Change the owner");
  expect(words.textContent).toBe("Owner Nightly release pipeline");
  expect([...words.children].map((part) => part.textContent)).toEqual([
    "Owner",
    "Nightly release pipeline",
  ]);
});

test("a choice chip of a page may wrap its words, and keeps them whole", () => {
  render(
    <Chip
      label="12 issues point at retired components"
      onClick={() => {}}
      selected={false}
      size="page"
      smallOnPhone
      wrap
    />
  );
  const chip = screen.getByRole("button", { name: "12 issues point at retired components" });
  expect(chip.getAttribute("aria-pressed")).toBe("false");
  expect(chip.className).toContain("wrap-anywhere");
  expect(chip.querySelector(".truncate")).toBeNull();
});

test("a chip that nobody may press is text with the same words and the page's palette", () => {
  render(
    <PaletteScope name="page">
      <ChipText label="Owner" value={{ value: "Ada" }} wrap />
    </PaletteScope>
  );
  expect(screen.queryByRole("button")).toBeNull();
  const value = screen.getByText("Ada");
  expect(value.closest("[data-palette]")?.textContent).toBe("Owner Ada");
});

test("the size of a chip adds no words, name or control to the page", () => {
  const { container } = render(<ChipSize label="Rewritten" />);
  expect(container.textContent).toBe("");
  expect(screen.queryByText("Rewritten")).toBeNull();
  expect(screen.queryByRole("button", { hidden: true })).toBeNull();
  expect(container.firstElementChild?.getAttribute("aria-hidden")).toBe("true");
});

test("a chip that is text carries its marks, and its title stands on the whole chip while tooltips are on", () => {
  const chip = <ChipText label="api" marks={{ "data-list-part": "labels" }} title="api" />;
  const { container, rerender } = render(chip);
  const drawn = () => container.querySelector('[data-list-part="labels"]');
  expect(drawn()?.textContent).toBe("api");
  expect(drawn()?.getAttribute("title")).toBe("api");
  rerender(<TooltipsOff>{chip}</TooltipsOff>);
  expect(drawn()?.hasAttribute("title")).toBe(false);
});

test("a chip that is text takes parts of its caller's in place of a label", () => {
  const wrong = (
    // @ts-expect-error one chip has one source of words
    <ChipText label="spec.md v4">spec.md v4</ChipText>
  );
  expect(wrong.props).toMatchObject({ label: "spec.md v4" });
  render(
    <ChipText>
      spec.md v4<span className="sr-only"> awaits your answer</span>
    </ChipText>
  );
  expect(screen.getByText("spec.md v4").textContent).toBe("spec.md v4 awaits your answer");
});

test("a chip that is text goes without its side padding only in a line of words", () => {
  const wrong = (
    // @ts-expect-error a chip that stands beside controls keeps their padding
    <ChipText label="Owner" size="page" tight />
  );
  expect(wrong.props).toMatchObject({ size: "page", tight: true });
});

test("a chip that a press takes away has no value, which the cross would seem to clear", () => {
  const both = (
    // @ts-expect-error the cross takes the whole chip away, not its value
    <Chip label="Owner" removable={{ title: "Remove" }} size="page" value={{ value: "Ada" }} />
  );
  expect(both.props).toMatchObject({ label: "Owner", value: { value: "Ada" } });
});

test("a question's colour is for a choice alone, and a draft's dashed edge for text alone", () => {
  const wrong = [
    // @ts-expect-error a chip that is no choice states nothing in the question's colour
    <Chip key="1" label="Question" size="page" tone="question" />,
    // @ts-expect-error a draft has nothing to press
    <Chip key="2" label="Not requested" size="page" tone="draft" />,
    // @ts-expect-error a choice is never a draft
    <Chip key="3" label="Not requested" selected={false} size="page" tone="draft" />,
    // @ts-expect-error text that nobody may press asks nothing
    <ChipText key="4" label="Question" tone="question" />,
  ];
  expect(wrong).toHaveLength(4);
});

test("a chip takes the palette and the tooltips of the page around it", () => {
  const chip = <Chip label="Mine" selected={false} size="page" title="Threads that you wrote in" />;
  const { rerender } = render(<PaletteScope name="page">{chip}</PaletteScope>);
  const drawn = () => screen.getByRole("button", { name: "Mine" });
  expect(drawn().getAttribute("data-palette")).toBe("page");
  expect(screen.getByTitle("Threads that you wrote in").textContent).toBe("Mine");
  rerender(<TooltipsOff>{chip}</TooltipsOff>);
  expect(drawn().hasAttribute("data-palette")).toBe(false);
  expect(screen.queryByTitle("Threads that you wrote in")).toBeNull();
});

test("a chip that a press takes away says so, with and without tooltips, and draws its cross as a shape", () => {
  const press = mock(() => {});
  const chip = (
    <Chip
      label="Planner"
      onClick={press}
      removable={{ title: "Remove Planner from this broadcast" }}
      size="page"
      title="Planner"
      tone="muted"
    />
  );
  const { rerender } = render(chip);
  const drawn = () => screen.getByRole("button", { name: "Planner" });
  expect(drawn().textContent).toBe("Planner");
  expect(drawn().querySelector('[data-icon="close"]')?.getAttribute("aria-hidden")).toBe("true");
  expect(drawn().getAttribute("title")).toBe("Remove Planner from this broadcast");
  expect(drawn().getAttribute("aria-description")).toBe("Remove Planner from this broadcast");
  expect(drawn().querySelector("[title]")?.getAttribute("title")).toBe("Planner");
  fireEvent.click(drawn());
  expect(press).toHaveBeenCalledTimes(1);
  rerender(<TooltipsOff>{chip}</TooltipsOff>);
  expect(drawn().hasAttribute("title")).toBe(false);
  expect(drawn().querySelector("[title]")).toBeNull();
  expect(drawn().getAttribute("aria-description")).toBe("Remove Planner from this broadcast");
});

test("a held chip stays reachable, sends no press, and passes its caller's attributes on", () => {
  const press = mock(() => {});
  render(
    <Chip
      aria-disabled
      aria-expanded={false}
      data-kind="question"
      label="Question"
      onClick={press}
    />
  );
  const chip = screen.getByRole("button", { name: "Question", expanded: false });
  expect(chip.getAttribute("aria-disabled")).toBe("true");
  expect(chip.hasAttribute("disabled")).toBe(false);
  expect(chip.getAttribute("data-kind")).toBe("question");
  fireEvent.click(chip);
  expect(press).not.toHaveBeenCalled();
});

// If this test fails because it is brittle, delete it.
test("a selected chip takes the look of its tone, and one at rest takes none", () => {
  const { rerender } = render(<Chip label="Urgent" tone="danger" />);
  const chip = screen.getByRole("button", { name: "Urgent" });
  expect(chip.className).toContain("text-ink-muted-strong");
  rerender(<Chip label="Urgent" selected tone="danger" />);
  expect(chip.className).toContain("bg-badge-danger-raised");
  rerender(<Chip label="Urgent" selected />);
  expect(chip.className).toContain("bg-surface-muted-strong");
});

test("the step an issue is at is bold in an edge of its own ink, and a chip that is no link takes no line", () => {
  render(
    <>
      <ChipText label="Test" tone="current" />
      <ChipText label="Plan" tone="label" />
    </>
  );
  const look = (words: string) => screen.getByText(words).parentElement?.className.split(" ") ?? [];
  expect(look("Test")).toEqual(expect.arrayContaining(["border", "border-text", "font-semibold"]));
  expect(look("Plan")).toContain("font-medium");
  expect(look("Plan")).not.toContain("border");
  expect(look("Plan").filter((part) => part.endsWith("underline"))).toEqual([]);
});

test("a chip link keeps the address, the tooltip and the focus on the link, and its marks on the chip", () => {
  const { rerender } = render(
    <ChipLink
      href="/issues/CORE-1"
      label="CORE-1"
      marks={{ "data-kind": "issue" }}
      title="Open CORE-1"
      tone="info"
    />
  );
  const link = screen.getByRole("link", { name: "CORE-1" });
  const chip = link.querySelector("[data-chip]");
  expect(link.getAttribute("href")).toBe("/issues/CORE-1");
  expect(link.title).toBe("Open CORE-1");
  expect(link.hasAttribute("data-design-focus")).toBe(true);
  expect(chip?.getAttribute("data-kind")).toBe("issue");
  expect(chip?.hasAttribute("title")).toBe(false);
  expect(chip?.className.split(" ")).toEqual(
    expect.arrayContaining(["border", "border-callout-info-line", "text-badge-info-ink"])
  );

  rerender(<ChipLink amongControls label="CORE-2" render={<RouterLink to="/issues/CORE-2" />} />);
  const routed = screen.getByRole("link", { name: "CORE-2" });
  expect(routed.getAttribute("href")).toBe("/app/issues/CORE-2");
  expect(routed.className).toContain("md:min-h-8");
});
