import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { colorRoles, rolesReadIn } from "../../checks";
import {
  AlertDialog,
  AlertDialogTrigger,
  Button,
  Dialog,
  DialogClose,
  DialogDescription,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  Field,
  IconButton,
  Input,
  Menu,
  MenuCheckboxItem,
  MenuGroup,
  MenuGroupLabel,
  MenuItem,
  MenuPopup,
  MenuRadioGroup,
  MenuRadioItem,
  MenuSeparator,
  MenuSub,
  MenuSubTrigger,
  MenuTrigger,
  PaletteScope,
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
  Textarea,
} from "./index";

const ROLES = colorRoles(readFileSync(join(import.meta.dir, "../theme.css"), "utf8"));

function takesRole(element: Element): boolean {
  return rolesReadIn(element.getAttribute("class") ?? "", ROLES).length > 0;
}

const CONTROLS: readonly (readonly [name: string, controls: ReactNode])[] = [
  ["Button", <Button key="button">Save</Button>],
  [
    "Button in its own looks",
    <span key="looks">
      <Button variant="secondary-compact">Compact</Button>
      <Button variant="secondary-small">Small</Button>
      <Button variant="link">Open</Button>
      <Button variant="link-danger">Revoke</Button>
    </span>,
  ],
  ["IconButton", <IconButton icon="copy" key="icon" label="Copy" />],
  [
    "Field",
    <Field description="One line" error="Too long" key="field" label="Title">
      <Input />
      <Textarea />
    </Field>,
  ],
  [
    "Menu",
    <Menu defaultOpen key="menu">
      <MenuTrigger>Actions</MenuTrigger>
      <MenuPopup aria-label="Actions">
        <MenuItem>Pin</MenuItem>
        <MenuCheckboxItem checked>Shown</MenuCheckboxItem>
        <MenuSeparator />
        <MenuGroup>
          <MenuGroupLabel>Order</MenuGroupLabel>
          <MenuRadioGroup value="new">
            <MenuRadioItem value="new">Newest</MenuRadioItem>
          </MenuRadioGroup>
        </MenuGroup>
        <MenuSub>
          <MenuSubTrigger>Move to</MenuSubTrigger>
        </MenuSub>
      </MenuPopup>
    </Menu>,
  ],
  [
    "Popover",
    <Popover defaultOpen key="popover">
      <PopoverTrigger>Edit</PopoverTrigger>
      <PopoverPopup aria-label="Edit">
        <PopoverClose>Close</PopoverClose>
      </PopoverPopup>
    </Popover>,
  ],
  [
    "Dialog",
    <Dialog defaultOpen key="dialog">
      <DialogTrigger>Rename</DialogTrigger>
      <DialogPopup aria-label="Rename">
        <DialogTitle>Rename</DialogTitle>
        <DialogDescription>One line</DialogDescription>
        <DialogClose>Close</DialogClose>
      </DialogPopup>
    </Dialog>,
  ],
  [
    "AlertDialog",
    <AlertDialog key="alert">
      <AlertDialogTrigger>Remove</AlertDialogTrigger>
    </AlertDialog>,
  ],
];

test.each(CONTROLS)(
  "inside a palette scope each part of %s that takes a colour role carries the palette's mark, and outside one none does",
  async (_name, controls) => {
    const inside = render(<PaletteScope name="page">{controls}</PaletteScope>);
    await act(async () => {});
    const painted = [...document.body.querySelectorAll("*")].filter(takesRole);
    expect(painted).not.toEqual([]);
    expect(
      painted
        .filter((part) => part.getAttribute("data-palette") !== "page")
        .map((part) => part.outerHTML.slice(0, part.outerHTML.indexOf(">") + 1))
    ).toEqual([]);
    inside.unmount();
    render(controls);
    await act(async () => {});
    expect([...document.body.querySelectorAll("*")].filter(takesRole)).toHaveLength(painted.length);
    expect(document.querySelectorAll("[data-palette]")).toHaveLength(0);
  }
);

test("a popup in a portal carries the palette of the scope it opens from, and what the caller draws in it carries none", async () => {
  render(
    <PaletteScope name="page">
      <div data-testid="page">
        <Popover defaultOpen>
          <PopoverTrigger>Edit</PopoverTrigger>
          <PopoverPopup aria-label="Edit">
            <article className="bg-surface text-danger">Card</article>
          </PopoverPopup>
        </Popover>
      </div>
    </PaletteScope>
  );
  await act(async () => {});
  const popup = screen.getByRole("dialog", { name: "Edit" });
  expect(screen.getByTestId("page").contains(popup)).toBe(false);
  expect(popup.getAttribute("data-palette")).toBe("page");
  expect(screen.getByRole("article").hasAttribute("data-palette")).toBe(false);
});

test("a trigger the caller draws carries no mark of its own", () => {
  render(
    <PaletteScope name="page">
      <Menu>
        <MenuTrigger render={<button type="button">Actions</button>} />
      </Menu>
      <Popover>
        <PopoverTrigger render={<button type="button">Edit</button>} />
      </Popover>
      <Dialog>
        <DialogTrigger render={<button type="button">Rename</button>} />
      </Dialog>
      <AlertDialog>
        <AlertDialogTrigger render={<button type="button">Remove</button>} />
      </AlertDialog>
      <Dialog defaultOpen>
        <DialogPopup aria-label="Rename">
          <DialogClose render={<button type="button">Close</button>} />
        </DialogPopup>
      </Dialog>
    </PaletteScope>
  );
  for (const name of ["Actions", "Edit", "Rename", "Remove", "Close"]) {
    expect(screen.getByRole("button", { hidden: true, name }).hasAttribute("data-palette")).toBe(
      false
    );
  }
});

test("a scope with no name ends the one around it: its controls carry no mark, and its text takes the theme's colour", async () => {
  render(
    <PaletteScope name="page">
      <Popover defaultOpen>
        <PopoverTrigger>Edit</PopoverTrigger>
        <PopoverPopup aria-label="Edit">
          <Button>Outer</Button>
          <PaletteScope name={null}>
            <article>
              <Button>Inner</Button>
            </article>
          </PaletteScope>
        </PopoverPopup>
      </Popover>
    </PaletteScope>
  );
  await act(async () => {});
  expect(screen.getByRole("button", { name: "Outer" }).getAttribute("data-palette")).toBe("page");
  expect(screen.getByRole("button", { name: "Inner" }).hasAttribute("data-palette")).toBe(false);
  const ended = screen.getByRole("article").parentElement;
  expect(ended?.outerHTML).toStartWith('<div class="contents text-text"><article>');
  expect(ended?.parentElement).toBe(screen.getByRole("dialog", { name: "Edit" }));
});

test("a scope with no name inside no other draws no element of its own", () => {
  const { container } = render(
    <PaletteScope name={null}>
      <Button>Save</Button>
    </PaletteScope>
  );
  expect(container.firstElementChild).toBe(screen.getByRole("button", { name: "Save" }));
});
