import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import {
  BUTTON_BASE_CLASS,
  buttonClassName,
  DIALOG_FRAME_CLASS,
  FIELD_ERROR_INPUT_CLASS,
  FIELD_ERROR_TEXT_CLASS,
  FIELD_INPUT_CLASS,
  FIELD_LABEL_CLASS,
  FOCUS_RING_CLASS,
  FOCUS_RING_INSET_CLASS,
  MENU_ITEM_CLASS,
  MENU_LIST_CLASS,
  POPUP_SURFACE_CLASS,
} from "@legion/design/components/recipes";
import {
  createButton,
  createCheckbox,
  createDialogFrame,
  createField,
  createMenuItem,
  createMenuList,
  createModalDialog,
} from "@legion/design/dom";
import * as ts from "typescript";

let doc: Document;
beforeEach(() => {
  doc = document.implementation.createHTMLDocument("DOM controls");
});

describe("button recipes and DOM parity", () => {
  test("focus rings use the shared outside and inset treatments", () => {
    expect(FOCUS_RING_CLASS).toBe(
      "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
    );
    expect(FOCUS_RING_INSET_CLASS).toBe(
      "focus-visible:outline-2 focus-visible:-outline-offset-4 focus-visible:outline-accent"
    );
    expect(BUTTON_BASE_CLASS).toContain("min-h-[var(--size-control-fine)]");
    expect(BUTTON_BASE_CLASS).toContain("pointer-coarse:min-h-[var(--size-control-coarse)]");
    expect(BUTTON_BASE_CLASS).toContain(FOCUS_RING_CLASS);
    expect(BUTTON_BASE_CLASS).toContain("aria-disabled:opacity-60 aria-disabled:cursor-default");
    expect(BUTTON_BASE_CLASS).toContain("disabled:opacity-60 disabled:cursor-default");
  });

  test.each([
    ["primary", "bg-primary text-on-primary border border-transparent"],
    ["secondary", "bg-surface text-text border border-border-strong hover:bg-surface-hover"],
    ["ghost", "bg-transparent text-text border border-transparent hover:bg-surface-hover"],
    ["danger", "bg-surface text-danger border border-danger hover:bg-surface-hover"],
  ] as const)("%s uses its exact shared recipe", (variant, colors) => {
    const button = createButton(doc, { variant, label: "Apply" });
    expect(button.className).toBe(`${BUTTON_BASE_CLASS} ${colors} px-2 py-1`);
    expect(button.className).toBe(buttonClassName({ variant }));
    expect(button.type).toBe("button");
    expect(button.dataset.control).toBe("button");
    expect(button.ownerDocument).toBe(doc);
    expect(button.textContent).toBe("Apply");
  });

  test("defaults to ghost and appends supplied classes and data", () => {
    const options = {
      label: "Insert",
      ariaLabel: "Insert block",
      tabIndex: -1,
      pressed: false,
      haspopup: "menu" as const,
      expanded: false,
      className: "shrink-0",
      controlName: "insert-block",
      dataset: { blockId: "paragraph", control: "ignored" },
    };
    const button = createButton(doc, options);
    expect(button.className).toBe(buttonClassName(options));
    expect(button.className).toBe(`${buttonClassName()} shrink-0`);
    expect(button.getAttribute("aria-label")).toBe("Insert block");
    expect(button.getAttribute("aria-haspopup")).toBe("menu");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(button.getAttribute("aria-pressed")).toBe("false");
    expect(button.tabIndex).toBe(-1);
    expect(button.dataset.control).toBe("insert-block");
    expect(button.dataset.blockId).toBe("paragraph");
    expect(button.hasAttribute("aria-disabled")).toBe(false);
    expect(createButton(doc, {}).hasAttribute("aria-pressed")).toBe(false);
  });

  test("icon-only buttons require a nonempty accessible name", () => {
    expect(() => createButton(doc, { iconOnly: true })).toThrow("requires ariaLabel");
    expect(() => createButton(doc, { iconOnly: true, ariaLabel: " " })).toThrow(
      "requires ariaLabel"
    );
    const button = createButton(doc, { iconOnly: true, ariaLabel: "Fold block" });
    expect(button.getAttribute("aria-label")).toBe("Fold block");
    expect(button.className).toBe(buttonClassName({ iconOnly: true }));
    expect(button.className).toContain(
      "min-w-[var(--size-control-fine)] pointer-coarse:min-w-[var(--size-control-coarse)] p-1"
    );
  });

  test("held buttons keep their tab stop and reject a click until released", () => {
    const picked: MouseEvent[] = [];
    const button = createButton(doc, {
      label: "Apply",
      held: true,
      pressed: true,
      expanded: true,
      haspopup: "dialog",
      onClick: (event) => {
        picked.push(event);
      },
    });
    expect(button.disabled).toBe(false);
    expect(button.tabIndex).toBe(0);
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(button.getAttribute("aria-pressed")).toBe("true");
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(button.getAttribute("aria-haspopup")).toBe("dialog");
    button.click();
    expect(picked).toHaveLength(0);
    button.removeAttribute("aria-disabled");
    button.click();
    expect(picked).toHaveLength(1);
    expect(picked[0]?.type).toBe("click");
  });

  test.each(["pointerdown", "mousedown"])("keepFocus cancels %s only when requested", (type) => {
    const button = createButton(doc, { keepFocus: true });
    const ordinary = createButton(doc, {});
    // Cancellation of each individual press default is the contract under test.
    const kept = new MouseEvent(type, { bubbles: true, cancelable: true });
    const free = new MouseEvent(type, { bubbles: true, cancelable: true });
    let bubbled = false;
    doc.body.append(button, ordinary);
    doc.body.addEventListener(type, () => {
      bubbled = true;
    });
    button.dispatchEvent(kept);
    ordinary.dispatchEvent(free);
    expect(kept.defaultPrevented).toBe(true);
    expect(free.defaultPrevented).toBe(false);
    expect(bubbled).toBe(true);
  });
});

describe("menu recipes and DOM parity", () => {
  test("menu lists share the popup recipe, marker and default layer", () => {
    const list = createMenuList(doc);
    expect(MENU_LIST_CLASS).toBe(`${POPUP_SURFACE_CLASS} flex flex-col gap-1 min-w-0`);
    expect(list.className).toBe(`${MENU_LIST_CLASS} z-popup`);
    expect(list.getAttribute("role")).toBe("menu");
    expect(list.getAttribute("data-anchored-panel")).toBe("");
    expect(list.ownerDocument).toBe(doc);
    const inModal = createMenuList(doc, {
      role: "listbox",
      ariaLabel: "Blocks",
      inModal: true,
      className: "overflow-auto",
    });
    expect(inModal.className).toBe(`${MENU_LIST_CLASS} z-popup-modal overflow-auto`);
    expect(inModal.getAttribute("role")).toBe("listbox");
    expect(inModal.getAttribute("aria-label")).toBe("Blocks");
    expect(inModal.getAttribute("data-anchored-panel")).toBe("");
  });

  test("menu items default to menuitem with a managed tab stop", () => {
    const item = createMenuItem(doc, { label: "Heading" });
    expect(item.className).toBe(MENU_ITEM_CLASS);
    expect(item.type).toBe("button");
    expect(item.getAttribute("role")).toBe("menuitem");
    expect(item.tabIndex).toBe(-1);
    expect(item.textContent).toBe("Heading");
    expect(item.hasAttribute("aria-checked")).toBe(false);
    expect(item.hasAttribute("aria-selected")).toBe(false);
    expect(item.hasAttribute("aria-disabled")).toBe(false);
    expect(item.hasAttribute("data-highlighted")).toBe(false);
  });

  test.each(["menuitemcheckbox", "menuitemradio", "option"] as const)(
    "%s retains its state attributes and exact shared classes",
    (role) => {
      const item = createMenuItem(doc, {
        role,
        label: "Heading",
        checked: true,
        selected: true,
        highlighted: true,
        tabIndex: 0,
        className: "text-left",
      });
      expect(item.className).toBe(`${MENU_ITEM_CLASS} text-left`);
      expect(item.getAttribute("role")).toBe(role);
      expect(item.getAttribute("aria-checked")).toBe("true");
      expect(item.getAttribute("aria-selected")).toBe("true");
      expect(item.getAttribute("data-selected")).toBe("");
      expect(item.getAttribute("data-highlighted")).toBe("");
      expect(item.tabIndex).toBe(0);
    }
  );

  test("false checked and selected states stay explicit without presence markers", () => {
    const item = createMenuItem(doc, {
      label: "Heading",
      checked: false,
      selected: false,
      highlighted: false,
    });
    expect(item.getAttribute("aria-checked")).toBe("false");
    expect(item.getAttribute("aria-selected")).toBe("false");
    expect(item.hasAttribute("data-selected")).toBe(false);
    expect(item.hasAttribute("data-highlighted")).toBe(false);
  });

  test("disabled items reject a pick without a native disabled attribute", () => {
    let picks = 0;
    const item = createMenuItem(doc, {
      label: "Heading",
      disabled: true,
      onPick: () => {
        picks++;
      },
    });
    expect(item.getAttribute("aria-disabled")).toBe("true");
    expect(item.disabled).toBe(false);
    item.click();
    expect(picks).toBe(0);
    item.removeAttribute("aria-disabled");
    item.click();
    expect(picks).toBe(1);
  });

  test.each(["pointerdown", "mousedown"])("menu keepFocus cancels %s", (type) => {
    const item = createMenuItem(doc, { label: "Heading", keepFocus: true });
    // Inspect the editor's individual press-default contract, not a synthetic click.
    const event = new MouseEvent(type, { cancelable: true });
    item.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(true);
    const ordinary = createMenuItem(doc, { label: "Heading" });
    const free = new MouseEvent(type, { cancelable: true });
    ordinary.dispatchEvent(free);
    expect(free.defaultPrevented).toBe(false);
  });
});

describe("field recipes and DOM parity", () => {
  test("labels, inputs and errors use shared recipes and linked ids", () => {
    const field = createField(doc, {
      id: "link-address",
      label: "Address",
      type: "url",
      value: "https://design.test/",
      placeholder: "Address",
      ariaLabel: "Link address",
      className: "grow",
    });
    expect(field.root.className).toBe("flex min-w-0 flex-col gap-1 grow");
    expect(field.label?.className).toBe(FIELD_LABEL_CLASS);
    expect(field.label?.htmlFor).toBe("link-address");
    expect(field.label?.textContent).toBe("Address");
    expect(field.input.id).toBe("link-address");
    expect(field.input.className).toBe(FIELD_INPUT_CLASS);
    expect(field.input.type).toBe("url");
    expect(field.input.value).toBe("https://design.test/");
    expect(field.input.placeholder).toBe("Address");
    expect(field.input.getAttribute("aria-label")).toBe("Link address");
    expect(field.input.getAttribute("aria-invalid")).toBe("false");
    expect(field.input.hasAttribute("aria-describedby")).toBe(false);
    expect(field.error.className).toBe(FIELD_ERROR_TEXT_CLASS);
    expect(field.error.hidden).toBe(true);
    if (!field.label) throw new Error("expected label");
    expect(Array.from(field.root.children)).toEqual([field.label, field.input, field.error]);
    expect(field.input.ownerDocument).toBe(doc);
  });

  test("setError replaces the boundary and toggles error text and ARIA together", () => {
    const field = createField(doc, { label: "Address" });
    field.setError("Enter a valid address.");
    expect(field.error.textContent).toBe("Enter a valid address.");
    expect(field.error.hidden).toBe(false);
    expect(field.input.getAttribute("aria-invalid")).toBe("true");
    expect(field.input.getAttribute("aria-describedby")).toBe(field.error.id);
    expect(field.input.classList.contains(FIELD_ERROR_INPUT_CLASS)).toBe(true);
    expect(field.input.classList.contains("border-border-strong")).toBe(false);
    field.setError("Address is required.");
    expect(field.error.textContent).toBe("Address is required.");
    field.setError(null);
    expect(field.error.textContent).toBe("");
    expect(field.error.hidden).toBe(true);
    expect(field.input.getAttribute("aria-invalid")).toBe("false");
    expect(field.input.hasAttribute("aria-describedby")).toBe(false);
    expect(field.input.classList.contains(FIELD_ERROR_INPUT_CLASS)).toBe(false);
    expect(field.input.className).toBe(FIELD_INPUT_CLASS);
    field.setError("Required.");
    field.setError("");
    expect(field.error.hidden).toBe(true);
    expect(field.input.getAttribute("aria-invalid")).toBe("false");
    expect(field.input.hasAttribute("aria-describedby")).toBe(false);
  });

  test("unlabelled fields have unique ids and support text and search", () => {
    const first = createField(doc, { ariaLabel: "Address" });
    const second = createField(doc, { type: "search", ariaLabel: "Find block" });
    expect(first.label).toBeUndefined();
    expect(first.input.type).toBe("text");
    expect(first.input.id).not.toBe("");
    expect(first.input.id).not.toBe(second.input.id);
    expect(first.error.id).not.toBe(second.error.id);
    expect(second.input.type).toBe("search");
    expect(Array.from(first.root.children)).toEqual([first.input, first.error]);
  });
});

describe("dialog frame recipes and DOM parity", () => {
  test("a modal frame links its title and returns its ordered content regions", () => {
    const frame = createDialogFrame(doc, { title: "Edit link", className: "w-full" });
    expect(frame.root.className).toBe(`${DIALOG_FRAME_CLASS} z-modal w-full`);
    expect(frame.root.getAttribute("role")).toBe("dialog");
    expect(frame.root.getAttribute("aria-modal")).toBe("true");
    expect(frame.root.getAttribute("data-anchored-panel")).toBe("");
    if (!frame.title) throw new Error("expected title");
    expect(frame.title.textContent).toBe("Edit link");
    expect(frame.title.id).not.toBe("");
    expect(frame.root.getAttribute("aria-labelledby")).toBe(frame.title.id);
    expect(frame.root.hasAttribute("aria-label")).toBe(false);
    expect(frame.status.getAttribute("role")).toBe("status");
    expect(Array.from(frame.root.children)).toEqual([
      frame.title,
      frame.body,
      frame.status,
      frame.actions,
    ]);
    expect(frame.root.ownerDocument).toBe(doc);
    const other = createDialogFrame(doc, { title: "Other" });
    expect(frame.title?.id).not.toBe(other.title?.id);
  });

  test("non-modal floating boxes use the popup layer and an accessible label", () => {
    const frame = createDialogFrame(doc, {
      modal: false,
      role: "alertdialog",
      ariaLabel: "Link address",
    });
    expect(frame.root.className).toBe(`${DIALOG_FRAME_CLASS} z-popup`);
    expect(frame.root.getAttribute("role")).toBe("alertdialog");
    expect(frame.root.getAttribute("aria-label")).toBe("Link address");
    expect(frame.root.hasAttribute("aria-modal")).toBe(false);
    expect(frame.root.hasAttribute("aria-labelledby")).toBe(false);
    expect(frame.root.getAttribute("data-anchored-panel")).toBe("");
    expect(frame.title).toBeUndefined();
    expect(Array.from(frame.root.children)).toEqual([frame.body, frame.status, frame.actions]);
  });
});

test("the DOM entry's entire local import closure contains no React, Base UI or TSX", () => {
  const src = resolve(import.meta.dir, "../../src");
  const entry = resolve(src, "dom/index.ts");
  const visited = new Set<string>();
  const compilerOptions: ts.CompilerOptions = {
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    target: ts.ScriptTarget.ES2022,
  };
  const walk = (file: string): void => {
    if (visited.has(file)) return;
    visited.add(file);
    expect(file.endsWith(".tsx")).toBe(false);
    const source = ts.createSourceFile(
      file,
      readFileSync(file, "utf8"),
      ts.ScriptTarget.Latest,
      true,
      ts.ScriptKind.TS
    );
    const imports: string[] = [];
    const inspect = (node: ts.Node): void => {
      if (
        (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
        node.moduleSpecifier &&
        ts.isStringLiteralLike(node.moduleSpecifier)
      ) {
        imports.push(node.moduleSpecifier.text);
      } else if (
        ts.isImportEqualsDeclaration(node) &&
        ts.isExternalModuleReference(node.moduleReference) &&
        node.moduleReference.expression &&
        ts.isStringLiteralLike(node.moduleReference.expression)
      ) {
        imports.push(node.moduleReference.expression.text);
      } else if (
        ts.isImportTypeNode(node) &&
        ts.isLiteralTypeNode(node.argument) &&
        ts.isStringLiteralLike(node.argument.literal)
      ) {
        imports.push(node.argument.literal.text);
      } else if (
        ts.isCallExpression(node) &&
        (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
          (ts.isIdentifier(node.expression) && node.expression.text === "require"))
      ) {
        const argument = node.arguments[0];
        if (!argument || !ts.isStringLiteralLike(argument)) {
          throw new Error(`Unresolved dynamic import in ${file}`);
        }
        imports.push(argument.text);
      }
      ts.forEachChild(node, inspect);
    };
    inspect(source);
    for (const specifier of imports) {
      expect({ file, specifier }).not.toMatchObject({
        specifier: expect.stringMatching(/^(?:react|react-dom|@base-ui\/react)(?:\/|$)/),
      });
      expect(specifier.endsWith(".tsx")).toBe(false);
      if (!specifier.startsWith(".") && !specifier.startsWith("@legion/design/")) continue;
      const resolved = ts.resolveModuleName(
        specifier,
        file,
        compilerOptions,
        ts.sys
      ).resolvedModule;
      if (!resolved) throw new Error(`Cannot resolve ${specifier} from ${dirname(file)}`);
      walk(resolved.resolvedFileName);
    }
  };
  walk(entry);
  expect(visited.has(resolve(src, "components/recipes.ts"))).toBe(true);
  for (const name of ["button", "checkbox", "menu", "field", "dialog"]) {
    expect(visited.has(resolve(src, `dom/${name}.ts`))).toBe(true);
  }
});

describe("checkbox and native modal dialog DOM factories", () => {
  test("createCheckbox preserves defaultChecked and disabled semantics", () => {
    const ticked = createCheckbox(doc, { checked: true, disabled: true, ariaLabel: "Done" });
    expect(ticked.tagName).toBe("INPUT");
    expect(ticked.type).toBe("checkbox");
    expect(ticked.defaultChecked).toBe(true);
    expect(ticked.disabled).toBe(true);
    expect(ticked.getAttribute("aria-label")).toBe("Done");
    const plain = createCheckbox(doc);
    expect(plain.defaultChecked).toBe(false);
    expect(plain.disabled).toBe(false);
  });

  test("createModalDialog returns a native dialog element on the modal z-layer", () => {
    const dialog = createModalDialog(doc, { ariaLabel: "Picture", className: "fixed inset-0" });
    expect(dialog.tagName).toBe("DIALOG");
    expect(dialog.getAttribute("aria-label")).toBe("Picture");
    expect(dialog.className).toBe("z-modal fixed inset-0");
  });
});
