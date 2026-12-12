import { expect, test } from "bun:test";
import { Field, FieldBox, FieldControl } from "@legion/design/components/Field";
import { FOCUS_RING_INSET_CLASS } from "@legion/design/components/recipes";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

test("the label names and focuses its input", async () => {
  const user = userEvent.setup();
  const view = render(<Field label="Title" defaultValue="A title" />);
  try {
    const input = screen.getByRole("textbox", { name: "Title" });
    expect(screen.getByText("Title")).toHaveAttribute("for", input.id);
    await user.click(screen.getByText("Title"));
    expect(input).toHaveFocus();
    await user.type(input, " edited");
    expect(input).toHaveValue("A title edited");
  } finally {
    view.unmount();
  }
});

test("a read-only value remains selectable text", () => {
  const view = render(<Field label="Title" readOnly value="A title" />);
  try {
    const value = screen.getByText("A title");
    expect(value).toHaveClass("select-text");
    expect(value).not.toHaveAttribute("disabled");
    expect(value).toHaveAccessibleName("Title");
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an error supplies the danger boundary, invalid state and description without dropping other descriptions", () => {
  const view = render(
    <>
      <span id="context">Required title</span>
      <Field label="Title" error="Too long" aria-describedby="context" />
    </>
  );
  try {
    const input = screen.getByRole("textbox", { name: "Title" });
    const error = screen.getByText("Too long");
    expect(input).toHaveClass("border-danger");
    expect(input).not.toHaveClass("border-border-strong");
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(input.getAttribute("aria-describedby")?.split(" ")).toContain(error.id);
    expect(input).toHaveAccessibleDescription("Required title Too long");
  } finally {
    view.unmount();
  }
});

test("held keeps the editor focused and read-only rather than disabling it", async () => {
  const user = userEvent.setup();
  const view = render(<Field label="Title" defaultValue="Saved" />);
  try {
    await user.tab();
    const input = screen.getByRole("textbox", { name: "Title" });
    view.rerender(<Field label="Title" defaultValue="Saved" held />);
    expect(input).toHaveFocus();
    expect(input).toHaveAttribute("readonly");
    expect(input).toHaveAttribute("aria-disabled", "true");
    expect(input).not.toBeDisabled();
    expect(input.tabIndex).toBe(0);
    await user.type(input, " changed");
    expect(input).toHaveValue("Saved");
  } finally {
    view.unmount();
  }
});

test.each(["input", "search", "date", "textarea"] as const)(
  "the %s editor mode uses its native element",
  (as) => {
    const view = render(
      as === "textarea" ? <Field label="Value" as="textarea" /> : <Field label="Value" as={as} />
    );
    try {
      const control = screen.getByLabelText("Value");
      if (as === "textarea") expect(control.tagName).toBe("TEXTAREA");
      else expect(control).toHaveAttribute("type", as === "input" ? "text" : as);
    } finally {
      view.unmount();
    }
  }
);

test("insetFocus replaces the external ring on a one-node editor", () => {
  const view = render(<Field label="Title" insetFocus />);
  try {
    const input = screen.getByRole("textbox", { name: "Title" });
    for (const name of FOCUS_RING_INSET_CLASS.split(" ")) expect(input).toHaveClass(name);
    expect(input).not.toHaveClass("focus-visible:outline-offset-2");
  } finally {
    view.unmount();
  }
});

test("status text is linked and the box and control can be composed by a host", () => {
  const view = render(
    <>
      <Field label="Title" statusText="Saved" />
      <FieldBox>
        <label htmlFor="deadline">Deadline</label>
        <FieldControl id="deadline" type="date" />
      </FieldBox>
    </>
  );
  try {
    expect(screen.getByRole("status")).toHaveTextContent("Saved");
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveAccessibleDescription("Saved");
    expect(screen.getByLabelText("Deadline")).toHaveAttribute("type", "date");
  } finally {
    view.unmount();
  }
});
