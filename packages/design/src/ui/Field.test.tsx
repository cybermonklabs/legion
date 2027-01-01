import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { Field, Input, Textarea } from "./Field";

test("a field's label names its input, and its description and error describe it", () => {
  render(
    <Field description="Three to six letters" error="A key is capital letters" label="Key">
      <Input defaultValue="infra" />
    </Field>
  );
  const input = screen.getByRole("textbox", { name: "Key" });
  expect(input.getAttribute("aria-invalid")).toBe("true");
  const described = (input.getAttribute("aria-describedby") ?? "")
    .split(" ")
    .map((id) => document.getElementById(id)?.textContent);
  expect(described).toEqual(["Three to six letters", "A key is capital letters"]);
});

test("a field with no error is valid and has no description", () => {
  render(
    <Field label="Title">
      <Input />
    </Field>
  );
  const input = screen.getByRole("textbox", { name: "Title" });
  expect(input.hasAttribute("aria-invalid")).toBe(false);
  expect(input.hasAttribute("aria-describedby")).toBe(false);
});

test("a field's hidden label names its input and is kept for screen readers alone", () => {
  render(
    <Field label="Search the reports" labelHidden>
      <Input type="search" />
    </Field>
  );
  const input = screen.getByRole<HTMLInputElement>("searchbox", { name: "Search the reports" });
  expect([...(input.labels ?? [])].map((label) => label.className)).toEqual(["sr-only"]);
});

test("fields that share a hint outside them are each described by it, after their own texts", () => {
  render(
    <>
      <Field describedBy="shared-hint" label="Title">
        <Input />
      </Field>
      <Field
        describedBy="shared-hint"
        description="Three to six letters"
        error="A key is capital letters"
        label="Key"
      >
        <Textarea />
      </Field>
      <p id="shared-hint">Shown in every list</p>
    </>
  );
  const describedBy = (name: string) =>
    (screen.getByRole("textbox", { name }).getAttribute("aria-describedby") ?? "")
      .split(" ")
      .map((id) => document.getElementById(id)?.textContent);
  expect(describedBy("Title")).toEqual(["Shown in every list"]);
  expect(describedBy("Key")).toEqual([
    "Three to six letters",
    "A key is capital letters",
    "Shown in every list",
  ]);
});

test("a field whose refusal is said outside it is invalid and described by those words", () => {
  render(
    <>
      <Field describedBy="refusal" invalid label="Repository">
        <Input />
      </Field>
      <p id="refusal" role="alert">
        Write it as owner/name.
      </p>
    </>
  );
  const input = screen.getByRole("textbox", { name: "Repository" });
  expect(input.getAttribute("aria-invalid")).toBe("true");
  expect(input.getAttribute("aria-describedby")).toBe("refusal");
});

test("mono draws the value of an input and a textarea in the monospace font, and only then", () => {
  render(
    <>
      <Field label="Path">
        <Input mono />
      </Field>
      <Field label="Jobs">
        <Textarea mono />
      </Field>
      <Field label="Title">
        <Input />
      </Field>
      <Field label="Summary">
        <Textarea />
      </Field>
    </>
  );
  const mono = ["Path", "Jobs", "Title", "Summary"].filter((name) =>
    screen.getByRole("textbox", { name }).classList.contains("font-mono")
  );
  expect(mono).toEqual(["Path", "Jobs"]);
});

test("an input ends a value longer than its box with an ellipsis", () => {
  render(
    <Field label="Path">
      <Input />
    </Field>
  );
  const input = screen.getByRole("textbox", { name: "Path" });
  expect(input.classList.contains("text-ellipsis")).toBe(true);
});

test("an input that is off is drawn at half strength", () => {
  render(
    <Field label="Name">
      <Input disabled />
    </Field>
  );
  expect(screen.getByLabelText("Name").classList.contains("disabled:opacity-50")).toBe(true);
});

test("an input with a list of suggestions keeps the browser's arrow unless it is told to hide it", () => {
  render(
    <>
      <Field label="Repository">
        <Input list="repositories" listArrowHidden />
      </Field>
      <Field label="Owner">
        <Input list="owners" />
      </Field>
    </>
  );
  const arrow = "[&::-webkit-calendar-picker-indicator]:";
  const read = (label: string) =>
    ["hidden", "w-0"].filter((look) =>
      screen.getByLabelText(label).classList.contains(`${arrow}${look}`)
    );
  expect(read("Repository")).toEqual(["hidden", "w-0"]);
  expect(read("Owner")).toEqual([]);
});

test("a placeholder takes the empty state's colour, not the value's", () => {
  render(
    <>
      <Field label="Job">
        <Input placeholder="The deploy job (optional)" />
      </Field>
      <Field label="Jobs">
        <Textarea placeholder="One job a line" />
      </Field>
    </>
  );
  for (const name of ["Job", "Jobs"]) {
    const { classList } = screen.getByRole("textbox", { name });
    expect(classList.contains("text-text")).toBe(true);
    expect(classList.contains("placeholder:text-empty-state")).toBe(true);
  }
});

test("a textarea takes its field's name and three lines", () => {
  render(
    <Field label="Summary">
      <Textarea />
    </Field>
  );
  expect(screen.getByRole("textbox", { name: "Summary" }).getAttribute("rows")).toBe("3");
});

test("a press on the input's frame puts the focus in the input, and the caller's ref reaches it", () => {
  const ref = createRef<HTMLInputElement>();
  render(
    <Field label="Title">
      <Input ref={ref} />
    </Field>
  );
  const input = screen.getByRole("textbox", { name: "Title" });
  expect(ref.current).toBe(input as HTMLInputElement);
  const frame = input.parentElement;
  if (frame === null) throw new Error("the input has no frame");
  fireEvent.mouseDown(frame);
  expect(document.activeElement).toBe(input);
});

test("an input outside a field is refused", () => {
  expect(() => render(<Input />)).toThrow("an Input or Textarea is drawn inside a Field");
});
