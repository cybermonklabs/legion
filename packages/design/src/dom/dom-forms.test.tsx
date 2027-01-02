import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { render, screen } from "@testing-library/react";
import { Button } from "../ui/Button";
import { Field, Input } from "../ui/Field";
import { IconButton } from "../ui/IconButton";
import { ICON_NAMES } from "../ui/icons";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "../ui/Menu";
import { Popover, PopoverPopup } from "../ui/Popover";
import {
  createButton,
  createField,
  createFileInput,
  createMenuItem,
  createMenuList,
  createPopup,
  highlightMenuItem,
} from "./index";

interface Shape {
  readonly tag: string;
  readonly attributes: Readonly<Record<string, string>>;
  readonly children: readonly (Shape | string)[];
}

function shape(element: Element, ids: Map<string, string> = new Map()): Shape {
  const named = (id: string) => {
    if (!ids.has(id)) ids.set(id, `id-${ids.size}`);
    return ids.get(id) ?? id;
  };
  const attributes = Array.from(element.attributes)
    .map((attribute): [string, string] => {
      if (attribute.name === "class") {
        return [attribute.name, attribute.value.split(/\s+/).filter(Boolean).sort().join(" ")];
      }
      if (attribute.name === "id" || attribute.name === "for") {
        return [attribute.name, named(attribute.value)];
      }
      return [attribute.name, attribute.value];
    })
    .sort(([left], [right]) => left.localeCompare(right));
  return {
    tag: element.tagName.toLowerCase(),
    attributes: Object.fromEntries(attributes),
    children: Array.from(element.childNodes).flatMap((child): (Shape | string)[] => {
      if (child instanceof Element) return [shape(child, ids)];
      const text = child.textContent ?? "";
      return text === "" ? [] : [text];
    }),
  };
}

function drawn(element: Element | null): Element {
  if (element === null) throw new Error("the React control drew nothing");
  return element;
}

function words(className: string): string[] {
  return className
    .split(/\s+/)
    .filter((word) => word !== "")
    .sort();
}

test.each([
  ["primary", "button"],
  ["secondary", "submit"],
  ["ghost", "button"],
  ["success-outline", "button"],
  ["danger-outline", "button"],
] as const)("a %s %s button is the markup of Button", (look, type) => {
  const { container } = render(
    <Button type={type} variant={look}>
      Apply
    </Button>
  );
  expect(shape(createButton(document, { label: "Apply", look, type }))).toEqual(
    shape(drawn(container.firstElementChild))
  );
});

test("a button with a label and an icon is the markup of Button", () => {
  const { container } = render(<Button icon="copy">Copy</Button>);
  expect(shape(createButton(document, { label: "Copy", icon: "copy" }))).toEqual(
    shape(drawn(container.firstElementChild))
  );
});

test.each([...ICON_NAMES])("an icon-only %s button is the markup of IconButton", (icon) => {
  const { container } = render(<IconButton icon={icon} label="Insert" />);
  expect(shape(createButton(document, { icon, name: "Insert" }))).toEqual(
    shape(drawn(container.firstElementChild))
  );
});

test("a button stops a repeated Enter, as Button does, and lets the first Enter and a repeated Tab through", () => {
  const { container } = render(<Button>Apply</Button>);
  const stopped = (button: Element, key: string, repeat: boolean) => {
    const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, repeat });
    button.dispatchEvent(event);
    return event.defaultPrevented;
  };
  const made = createButton(document, { label: "Apply" });
  container.append(made);
  const presses = [
    ["Enter", false],
    ["Enter", true],
    ["Tab", true],
  ] as const;
  const react = drawn(container.firstElementChild);
  expect(presses.map(([key, repeat]) => stopped(made, key, repeat))).toEqual([false, true, false]);
  expect(presses.map(([key, repeat]) => stopped(react, key, repeat))).toEqual([false, true, false]);
});

test("a menu list and its item have the classes, role and name of MenuPopup and MenuItem", async () => {
  render(
    <Menu defaultOpen>
      <MenuTrigger>Insert</MenuTrigger>
      <MenuPopup aria-label="Insert">
        <MenuItem nativeButton render={<button type="button" />}>
          Table
        </MenuItem>
      </MenuPopup>
    </Menu>
  );
  const popup = await screen.findByRole("menu", { name: "Insert" });
  const item = screen.getByRole("menuitem", { name: "Table" });
  const list = createMenuList(document, { name: "Insert" });
  const layer = words(popup.className).filter((word) => word.startsWith("z-("));
  expect(layer).toEqual(["z-(--layer-popup)"]);
  expect(words(list.className)).toEqual(
    words(popup.className).filter((word) => !layer.includes(word))
  );
  expect(list.getAttribute("role")).toBe(popup.getAttribute("role"));
  expect(list.getAttribute("aria-label")).toBe(popup.getAttribute("aria-label"));

  const row = shape(createMenuItem(document, { label: "Table" }));
  const reactRow = shape(item);
  expect(row.tag).toBe(reactRow.tag);
  expect(row.children).toEqual(reactRow.children);
  for (const name of ["class", "data-design-focus", "role", "tabindex", "type"]) {
    expect([name, row.attributes[name]]).toEqual([name, reactRow.attributes[name]]);
  }
  expect(Object.keys(row.attributes).sort()).toEqual([
    "class",
    "data-design-focus",
    "role",
    "tabindex",
    "type",
  ]);
});

test.each([
  ["form", "form", "p-4"],
  ["div", "line", "px-3 py-2"],
] as const)(
  "a %s popup with the room of a %s has the frame of PopoverPopup",
  async (tag, room, padding) => {
    render(
      <Popover open>
        <PopoverPopup anchor={document.body} aria-label="Frame" className={padding} />
      </Popover>
    );
    const frame = words((await screen.findByRole("dialog", { name: "Frame" })).className);
    const placed = ["max-h-(--available-height)", "overflow-y-auto", "z-(--layer-popup)"];
    expect(frame.filter((word) => placed.includes(word))).toEqual(placed);
    const popup = createPopup(document, { room, tag });
    expect(popup.localName).toBe(tag);
    expect(words(popup.className)).toEqual(frame.filter((word) => !placed.includes(word)));
  }
);

test("a highlighted menu item carries the mark its row draws", () => {
  const item = createMenuItem(document, { label: "Table" });
  highlightMenuItem(item, true);
  expect(item.hasAttribute("data-highlighted")).toBe(true);
  expect(item.className.split(" ")).toContain("data-[highlighted]:bg-surface-hover");
  highlightMenuItem(item, false);
  expect(item.hasAttribute("data-highlighted")).toBe(false);
});

test("a field is the markup of Field with an Input", () => {
  const { container } = render(
    <Field label="Address">
      <Input autoComplete="url" inputMode="url" required />
    </Field>
  );
  const field = createField(document, {
    label: "Address",
    inputMode: "url",
    autocomplete: "url",
    required: true,
  });
  expect(shape(field.root)).toEqual(shape(drawn(container.firstElementChild)));
  expect(field.label.htmlFor).toBe(field.input.id);
});

test("a press on a field's frame moves the focus to its input, and a press on the input is its own", () => {
  const field = createField(document, { label: "Address" });
  document.body.append(field.root);
  const frame = drawn(field.input.parentElement);
  const aroundInput = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
  frame.dispatchEvent(aroundInput);
  expect(aroundInput.defaultPrevented).toBe(true);
  expect(document.activeElement === field.input).toBe(true);
  field.input.blur();
  const onInput = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
  field.input.dispatchEvent(onInput);
  expect(onInput.defaultPrevented).toBe(false);
  field.root.remove();
});

test.each([
  ["selection-bar", createButton(document, { label: "Comment", look: "selection-bar" })],
  ["outline-handle", createButton(document, { look: "outline-handle" })],
] as const)("the %s look is a plain button that keeps its own focus treatment", (_, button) => {
  expect(button.type).toBe("button");
  expect(button.hasAttribute("data-design-focus")).toBe(false);
  expect(words(button.className)).not.toContain("rounded-md");
});

test("the outline handle draws its signs as shapes in the text colour, with no character", () => {
  const handle = createButton(document, { look: "outline-handle" });
  expect(handle.textContent).toBe("");
  expect(handle.className).not.toContain("content-");
  const signs = [...handle.querySelectorAll("svg")];
  expect(signs.map((sign) => sign.getAttribute("data-icon"))).toEqual([
    "grip",
    "chevron-down",
    "chevron-right",
  ]);
  for (const sign of signs) {
    expect(sign.getAttribute("aria-hidden")).toBe("true");
    expect(sign.getAttribute(sign.getAttribute("fill") === "none" ? "stroke" : "fill")).toBe(
      "currentColor"
    );
  }
});

test("a button with no name does not compile, except the outline handle", () => {
  const wrong = [
    // @ts-expect-error An icon-only button needs a name.
    () => createButton(document, { icon: "plus" }),
    // @ts-expect-error A button needs a label, an icon and a name, or an own look.
    () => createButton(document, {}),
    // @ts-expect-error A labelled button takes its name from its label.
    () => createButton(document, { label: "Apply", name: "Apply" }),
    // @ts-expect-error The selection bar's buttons have a label.
    () => createButton(document, { look: "selection-bar" }),
    // @ts-expect-error The outline handle draws its own signs and takes no label.
    () => createButton(document, { label: "Fold", look: "outline-handle" }),
  ];
  expect(wrong).toHaveLength(5);
});

test("a file input takes the types it accepts and stays hidden", () => {
  const input = createFileInput(document, { accept: "image/png,image/jpeg" });
  expect(input.type).toBe("file");
  expect(input.accept).toBe("image/png,image/jpeg");
  expect(input.hidden).toBe(true);
});

test("the DOM forms load no React and no component file", () => {
  const transpiler = new Bun.Transpiler({ loader: "ts" });
  const seen = new Set<string>();
  const reached: string[] = [];
  const visit = (file: string) => {
    if (seen.has(file)) return;
    seen.add(file);
    for (const { path } of transpiler.scanImports(readFileSync(file, "utf8"))) {
      reached.push(path);
      if (path.startsWith(".")) visit(join(dirname(file), `${path}.ts`));
    }
  };
  visit(join(import.meta.dir, "index.ts"));
  expect(seen.size).toBeGreaterThan(4);
  expect(reached.filter((path) => !path.startsWith("."))).toEqual([]);
});
