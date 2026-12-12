import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { isRawColorUtility } from "../theme/raw-color-pattern";
import { Button, buttonClassName } from "./Button";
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

// `Button.tsx`, `Field.tsx` and `Layout.tsx` (`DESIGN.md`): what each does for its reader.

test("a button presses, and submits its form only when it says so", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const view = render(
    <form
      onSubmit={(event) => {
        event.preventDefault();
        presses.push("submit");
      }}
    >
      <Button onClick={() => presses.push("save")}>Save</Button>
      <Button type="submit">Send</Button>
    </form>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(presses).toEqual(["save"]);
    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(presses).toEqual(["save", "submit"]);
  } finally {
    view.unmount();
  }
});

test("a loading button is held: it keeps the focus, and neither a press nor a submit gets through", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const view = render(
    <form
      onSubmit={(event) => {
        event.preventDefault();
        presses.push("submit");
      }}
    >
      <Input aria-label="Name" />
      <Button loading onClick={() => presses.push("press")} type="submit">
        Saving…
      </Button>
    </form>
  );
  try {
    const busy = screen.getByRole("button", { name: "Saving…" });
    expect(busy).not.toBeDisabled();
    expect(busy).toHaveAttribute("aria-disabled", "true");
    expect(busy).toHaveAttribute("aria-busy", "true");
    busy.focus();
    expect(busy).toHaveFocus();
    await user.click(busy);
    expect(busy).toHaveFocus();
    await user.type(screen.getByRole("textbox", { name: "Name" }), "a{Enter}");
    expect(presses).toEqual([]);
  } finally {
    view.unmount();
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

test("a select placed by a margin alone still fills its container", () => {
  const view = render(
    <>
      <Select aria-label="Placed" className="mt-2">
        <option>alice</option>
      </Select>
      <Select aria-label="Narrow" className="w-36">
        <option>bob</option>
      </Select>
    </>
  );
  try {
    expect(screen.getByRole("combobox", { name: "Placed" }).parentElement).toHaveClass("w-full");
    expect(screen.getByRole("combobox", { name: "Narrow" }).parentElement).not.toHaveClass(
      "w-full"
    );
  } finally {
    view.unmount();
  }
});

test("a field labels its control, and its error is read with the control", () => {
  const view = render(
    <>
      <Field error="That name is taken." errorId="name-error" htmlFor="name" label="Name">
        <Input aria-describedby="name-error" aria-invalid id="name" />
      </Field>
      <Field htmlFor="who" label="Assignee">
        <Select id="who">
          <option>alice</option>
        </Select>
      </Field>
      <Field htmlFor="jobs" label="Jobs">
        <Textarea id="jobs" mono />
      </Field>
    </>
  );
  try {
    const name = screen.getByRole("textbox", { name: "Name" });
    expect(name).toHaveAccessibleDescription("That name is taken.");
    expect(screen.getByRole("alert")).toHaveTextContent("That name is taken.");
    expect(screen.getByRole("combobox", { name: "Assignee" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Jobs" })).toBeInTheDocument();
    expect(screen.queryAllByRole("alert")).toHaveLength(1);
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
