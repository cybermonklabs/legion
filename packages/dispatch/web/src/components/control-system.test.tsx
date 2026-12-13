import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { isRawColorUtility } from "../theme/raw-color-pattern";
import { Button, buttonClassName } from "./Button";
import { controlPadding } from "./control-names";
import {
  Field,
  fieldLookClassName,
  Input,
  inputClassName,
  Select,
  selectClassName,
  Textarea,
} from "./Field";
import { Card, PageHeader, SectionHeader } from "./Layout";

// `Button.tsx`, `Field.tsx` and `Layout.tsx` (`DESIGN.md`): what each draws and what it does, and
// that each takes its size from the page's `ControlSize` and its colours from the theme's tokens.

test("a button presses, submits only when it says so, and is disabled while loading", async () => {
  const user = userEvent.setup();
  const presses: number[] = [];
  const view = render(
    <form onSubmit={() => presses.push(2)}>
      <Button onClick={() => presses.push(1)}>Save</Button>
      <Button loading>Saving…</Button>
    </form>
  );
  try {
    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toHaveAttribute("type", "button");
    await user.click(save);
    expect(presses).toEqual([1]);
    const busy = screen.getByRole("button", { name: "Saving…" });
    expect(busy).toBeDisabled();
    expect(busy).toHaveAttribute("aria-busy", "true");
  } finally {
    view.unmount();
  }
});

test("a toggle button says whether it is pressed", () => {
  const view = render(<Button aria-pressed>Board</Button>);
  try {
    expect(screen.getByRole("button", { name: "Board" })).toHaveAttribute("aria-pressed", "true");
  } finally {
    view.unmount();
  }
});

test("a button and a field at one size take that size's height from controlPadding", () => {
  for (const size of ["comfortable", "compact", "toolbar"] as const) {
    for (const utility of controlPadding[size].split(" ")) {
      expect(buttonClassName({ size }).split(" ")).toContain(utility);
      expect(inputClassName({ size }).split(" ")).toContain(utility);
      expect(selectClassName({ size }).split(" ")).toContain(utility);
    }
  }
});

test("the field's look is the input's own, without its size", () => {
  for (const surface of ["canvas", "recessed"] as const) {
    const lookOnly = fieldLookClassName({ surface }).split(/\s+/).filter(Boolean);
    const input = inputClassName({ surface }).split(/\s+/);
    for (const utility of lookOnly) expect(input).toContain(utility);
    for (const utility of "min-h-11 px-3 py-2".split(" ")) expect(lookOnly).not.toContain(utility);
  }
});

test("no variant, size or surface writes a raw palette colour", () => {
  const strings = [
    ...(["danger", "ghost", "primary", "secondary"] as const).flatMap((variant) => [
      buttonClassName({ variant }),
      buttonClassName({ iconOnly: true, variant }),
    ]),
    inputClassName({ surface: "canvas" }),
    inputClassName({ surface: "recessed" }),
    selectClassName(),
    fieldLookClassName({ surface: "recessed" }),
  ];
  for (const classes of strings) {
    for (const utility of classes.split(/\s+/).filter(Boolean)) {
      expect({ raw: isRawColorUtility(utility), utility }).toEqual({ raw: false, utility });
    }
  }
});

test("a field labels its control and puts an error in its hint's place", () => {
  const view = render(
    <>
      <Field error="That name is taken." hint="Shown in the sidebar." htmlFor="name" label="Name">
        <Input id="name" />
      </Field>
      <Field htmlFor="who" label="Assignee">
        <Select id="who">
          <option>alice</option>
        </Select>
      </Field>
      <Field hint="One per line." htmlFor="jobs" label="Jobs">
        <Textarea id="jobs" mono />
      </Field>
    </>
  );
  try {
    expect(screen.getByRole("textbox", { name: "Name" })).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("That name is taken.");
    expect(screen.queryByText("Shown in the sidebar.")).toBeNull();
    expect(screen.getByRole("combobox", { name: "Assignee" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Jobs" })).toHaveClass("font-mono");
    expect(screen.getByText("One per line.")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a page head and a section head draw their headings at their levels", () => {
  const view = render(
    <section>
      <PageHeader actions={<Button>New</Button>} description="Every machine." title="Machines" />
      <SectionHeader id="projects" title="Projects" />
      <Card>One machine</Card>
    </section>
  );
  try {
    expect(screen.getByRole("heading", { level: 1, name: "Machines" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Projects" })).toHaveAttribute(
      "id",
      "projects"
    );
    expect(screen.getByText("Every machine.")).toBeInTheDocument();
    expect(screen.getByText("One machine")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
