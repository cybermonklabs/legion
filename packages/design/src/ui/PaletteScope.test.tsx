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
  ButtonLink,
  Checkbox,
  ChoiceMark,
  Combobox,
  ComboboxChip,
  ComboboxChipRemove,
  ComboboxChips,
  ComboboxClear,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  ComboboxStatus,
  ComboboxTextarea,
  ComboboxTrigger,
  Dialog,
  DialogClose,
  DialogDescription,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  DisclosureButton,
  EarlyDialogPopup,
  EarlyPopoverPopup,
  Field,
  GrowingTextarea,
  IconButton,
  InlineTextarea,
  Input,
  Listbox,
  ListboxAction,
  ListboxOption,
  ListboxSearch,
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
  PaletteEnd,
  PaletteScope,
  PickerTrigger,
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
  Radio,
  RadioGroup,
  Select,
  SelectGroup,
  SelectGroupLabel,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Skeleton,
  Switch,
  Tab,
  TabList,
  TabPanel,
  Tabs,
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
    "ButtonLink",
    <ButtonLink href="/start" key="link" variant="secondary">
      Sign in
    </ButtonLink>,
  ],
  ["Skeleton", <Skeleton key="skeleton" />],
  ["EarlyPopoverPopup", <EarlyPopoverPopup key="early" />],
  [
    "Field",
    <Field description="One line" error="Too long" key="field" label="Title">
      <Input />
      <Textarea />
    </Field>,
  ],
  ["GrowingTextarea", <GrowingTextarea id="notes" key="growing" />],
  [
    "InlineTextarea",
    <InlineTextarea
      focusShownBy="outline"
      key="inline"
      label="Title"
      onChange={() => {}}
      value=""
    />,
  ],
  ["Checkbox", <Checkbox checked key="checkbox" label="Shown" />],
  [
    "ChoiceMark",
    <span key="marks">
      <ChoiceMark aria-label="One" type="radio" />
      <ChoiceMark aria-label="Several" type="checkbox" />
    </span>,
  ],
  [
    "DisclosureButton",
    <DisclosureButton key="disclosure" open={false}>
      Show diff
    </DisclosureButton>,
  ],
  ["Switch", <Switch checked key="switch" label="Live" />],
  [
    "Listbox",
    <div key="listbox">
      <ListboxSearch aria-controls="labels" aria-label="Search labels" />
      <Listbox aria-label="Labels" id="labels" multiple>
        <ListboxOption active detail="3" mark="box" selected>
          api
        </ListboxOption>
        <ListboxOption active={false} mark="check" selected={false}>
          docs
        </ListboxOption>
        <ListboxAction>Clear</ListboxAction>
      </Listbox>
    </div>,
  ],
  [
    "Radio",
    <RadioGroup defaultValue="new" key="radio" label="Order">
      <Radio label="Newest" value="new" />
      <Radio label="Oldest" value="old" />
    </RadioGroup>,
  ],
  [
    "Tabs",
    <Tabs defaultValue="open" key="tabs">
      <TabList aria-label="Issues">
        <Tab value="open">Open</Tab>
        <Tab value="closed">Closed</Tab>
      </TabList>
      <TabPanel value="open">Two issues</TabPanel>
    </Tabs>,
  ],
  [
    "Select",
    <Select defaultOpen defaultValue="new" key="select">
      <SelectTrigger aria-label="Order">
        <SelectValue />
      </SelectTrigger>
      <SelectPopup>
        <SelectGroup>
          <SelectGroupLabel>Order</SelectGroupLabel>
          <SelectItem value="new">Newest</SelectItem>
        </SelectGroup>
      </SelectPopup>
    </Select>,
  ],
  [
    "PickerTrigger",
    <span key="picker">
      <PickerTrigger>Version 2</PickerTrigger>
      <PickerTrigger look="compact">Labels</PickerTrigger>
    </span>,
  ],
  [
    "Combobox",
    <Combobox defaultOpen defaultValue={["Ada"]} items={["Ada", "Grace"]} key="combobox" multiple>
      <ComboboxChips>
        <ComboboxChip>
          Ada
          <ComboboxChipRemove aria-label="Remove Ada">x</ComboboxChipRemove>
        </ComboboxChip>
      </ComboboxChips>
      <ComboboxInput aria-label="People" />
      <ComboboxTrigger>People</ComboboxTrigger>
      <ComboboxClear>Clear</ComboboxClear>
      <ComboboxPopup>
        <ComboboxStatus>Two people</ComboboxStatus>
        <ComboboxEmpty>No one</ComboboxEmpty>
        <ComboboxList>
          {(name: string) => <ComboboxItem key={name}>{name}</ComboboxItem>}
        </ComboboxList>
      </ComboboxPopup>
    </Combobox>,
  ],
  [
    "Combobox over a text area, with its list in the page",
    <Combobox inline items={["Ada"]} key="inline-combobox">
      <ComboboxTextarea aria-label="Comment" />
      <ComboboxPopup>
        <ComboboxList>
          {(name: string) => <ComboboxItem key={name}>{name}</ComboboxItem>}
        </ComboboxList>
      </ComboboxPopup>
    </Combobox>,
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
  [
    "EarlyDialogPopup",
    <EarlyDialogPopup aria-label="Rename" key="early" onPressBackdrop={() => {}}>
      Rename
    </EarlyDialogPopup>,
  ],
];

test.each(CONTROLS)(
  "inside a palette scope each part of %s that takes a colour role carries the palette's mark, and outside one none does",
  async (_name, controls) => {
    const inside = render(<PaletteScope name="page">{controls}</PaletteScope>);
    await act(async () => {});
    const painted = [...document.body.querySelectorAll("*")].filter(takesRole);
    expect(painted).not.toEqual([]);
    const unmarked = painted.filter((part) => part.getAttribute("data-palette") !== "page");
    expect(unmarked.map((part) => part.className)).toEqual([]);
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
      <Select>
        <SelectTrigger aria-label="Order" render={<button type="button">Newest</button>} />
      </Select>
      <Combobox items={["Ada"]}>
        <ComboboxTrigger aria-label="People" render={<button type="button">Ada</button>} />
      </Combobox>
      <Dialog>
        <DialogTrigger render={<button type="button">Rename</button>} />
      </Dialog>
      <AlertDialog>
        <AlertDialogTrigger render={<button type="button">Remove</button>} />
      </AlertDialog>
      <Dialog defaultOpen>
        <DialogPopup aria-label="New name">
          <DialogClose render={<button type="button">Close</button>} />
        </DialogPopup>
      </Dialog>
    </PaletteScope>
  );
  for (const name of ["Actions", "Edit", "Order", "People", "Rename", "Remove", "Close"]) {
    const trigger =
      document.querySelector(`button[aria-label="${name}"]`) ?? screen.getByText(name);
    expect(trigger.hasAttribute("data-palette")).toBe(false);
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

test("a palette's end takes the mark from the controls in it and draws no element, so they stay their parent's own children", () => {
  render(
    <PaletteScope name="page">
      <article>
        <PaletteEnd>
          <Button>Inner</Button>
        </PaletteEnd>
        <Button>Outer</Button>
      </article>
    </PaletteScope>
  );
  const inner = screen.getByRole("button", { name: "Inner" });
  expect(inner.hasAttribute("data-palette")).toBe(false);
  expect(inner.parentElement).toBe(screen.getByRole("article"));
  expect(screen.getByRole("button", { name: "Outer" }).getAttribute("data-palette")).toBe("page");
});

test("a scope with no name inside no other draws no element of its own", () => {
  const { container } = render(
    <PaletteScope name={null}>
      <Button>Save</Button>
    </PaletteScope>
  );
  expect(container.firstElementChild).toBe(screen.getByRole("button", { name: "Save" }));
});
