import { expect, test } from "bun:test";

import { readFileSync } from "node:fs";
import { topLevelBlocks, withoutComments } from "@legion/design/checks/css-source";
import { DisplayMenu } from "@legion/design/components/DisplayMenu";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { useKeymap, useKeymapScope } from "@legion/design/shell/keymap";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

/** A page with keys of its own - `j` and ArrowDown, as a table's next row takes them - and its
 *  display menu, a real panel. Every key the page's binding takes is noted in `taken`. */
function Page({ taken }: { taken: string[] }) {
  const [open, setOpen] = useState(false);
  const [sort, setSort] = useState("newest");
  useKeymapScope("inbox");
  useKeymap("inbox", [
    {
      // It only notes the key it took, so it moves no one's focus.
      effect: "moves nothing",
      id: "next",
      keys: ["j", "ArrowDown"],
      label: "Next row",
      palette: false,
      run: (event) => taken.push(event.key),
    },
  ]);
  return (
    <>
      <button type="button">On the page</button>
      <DisplayMenu
        label="View"
        onOpenChange={setOpen}
        open={open}
        sections={[
          {
            id: "sort",
            label: "Sort by",
            onChange: setSort,
            options: [
              { label: "Newest first", value: "newest" },
              { label: "Urgency", value: "urgency" },
            ],
            value: sort,
          },
        ]}
      />
    </>
  );
}

/** An element `selector` matches, drawn from it: a tag, classes, and attributes with or without
 *  a value, as `.mark-popover.mark-popover-sheet` and `span[data-dispatch="ask"]` name one. Null
 *  for a selector with a combinator, a pseudo-class or a pseudo-element, which names no one
 *  element. */
function drawnFor(selector: string): HTMLElement | null {
  if (/[\s>+~:()*]/.test(selector)) return null;
  const element = document.createElement(/^[a-z][\w-]*/i.exec(selector)?.[0] ?? "div");
  for (const [, name] of selector.matchAll(/\.([\w-]+)/g)) element.classList.add(name);
  for (const [, name, value] of selector.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)) {
    element.setAttribute(name, value ?? "");
  }
  return element.matches(selector) ? element : null;
}

/** Every style rule of `rules`, and of each rule that groups rules of its own (`@media`). */
function styleRules(rules: CSSRuleList): CSSStyleRule[] {
  return [...rules].flatMap((rule) =>
    rule instanceof CSSStyleRule
      ? [rule]
      : "cssRules" in rule
        ? styleRules((rule as CSSGroupingRule).cssRules)
        : []
  );
}

/** The layer `element` stands in, as the page computes it (`getComputedStyle`): NaN for an
 *  element it puts in no layer of its own (`auto`). */
function layerOf(element: Element): number {
  return Number.parseInt(getComputedStyle(element).zIndex, 10);
}

/**
 * The layers `@legion/proof-editor`'s own stylesheet gives what it draws over a document - its
 * selection bar with Comment and Suggest, its mark popovers, its link card - each read as the page
 * computes it, however the stylesheet writes it: with the stylesheet in the document, an element
 * is drawn for each selector of each of its rules (`drawnFor`) inside the editor's root, and that
 * element's layer is read (`layerOf`). Answers the highest, and each rule that sets a z-index no
 * element drawn for it computes - a selector this draws no element for - so no layer goes unread.
 */
function editorLayers(): { top: number; unread: string[] } {
  const sheet = document.createElement("style");
  sheet.textContent = readFileSync(
    Bun.resolveSync("@legion/proof-editor/style.css", import.meta.dir),
    "utf8"
  );
  document.head.append(sheet);
  const root = document.createElement("div");
  root.className = "proof-editor";
  document.body.append(root);
  try {
    const rules = sheet.sheet?.cssRules;
    if (rules === undefined) throw new Error("the editor's stylesheet was not read");
    let top = Number.NEGATIVE_INFINITY;
    const unread: string[] = [];
    for (const rule of styleRules(rules)) {
      let read = false;
      for (const selector of rule.selectorText.split(",")) {
        const element = drawnFor(selector.trim());
        if (element === null) continue;
        root.append(element);
        const layer = layerOf(element);
        element.remove();
        if (Number.isNaN(layer)) continue;
        read = true;
        top = Math.max(top, layer);
      }
      if (!read && rule.style.zIndex !== "") unread.push(rule.selectorText);
    }
    return { top, unread };
  } finally {
    root.remove();
    sheet.remove();
  }
}

/** Materialize Tailwind's theme and layer utilities from the real foundation stylesheet:
 * happy-dom reads ordinary CSS rules, not Tailwind's build-time directives. */
function foundationLayers(): HTMLStyleElement {
  const sheet = document.createElement("style");
  const tokens = readFileSync(
    Bun.resolveSync("@legion/design/css/tokens.css", import.meta.dir),
    "utf8"
  );
  sheet.textContent = topLevelBlocks(withoutComments(tokens))
    .flatMap(({ prelude, body }) => {
      if (prelude === "@theme static") return [`:root { ${body} }`];
      if (/^@utility z-(?:popup|modal|popup-modal)$/.test(prelude)) {
        return [`${prelude.replace("@utility ", ".")} { ${body} }`];
      }
      return [];
    })
    .join("\n");
  document.head.append(sheet);
  return sheet;
}

/** A single pick a page draws, open or shut as the reader leaves it. */
function VersionList() {
  const [open, setOpen] = useState(false);
  return (
    <MultiSelect
      emptyMessage="No version matches that."
      label="Version"
      mode="single"
      onOpenChange={setOpen}
      onPick={() => {}}
      open={open}
      options={["", "1"]}
      searchLabel="Search versions"
    />
  );
}

// An open panel - a list, a menu - is the reader's topmost layer, above the document's floating
// bars. The editor's selection bar is fixed at z-index 190. A panel below it would send a press
// meant for a Version option to Suggest instead.
test("an open list or menu stands above every layer a document's own floating bars take", async () => {
  const user = userEvent.setup();
  const foundation = foundationLayers();
  const view = render(
    <KeymapProvider>
      <Page taken={[]} />
      <VersionList />
    </KeymapProvider>
  );
  try {
    const editor = editorLayers();
    expect(editor.unread, "the editor's layers no element drawn here computes").toEqual([]);
    expect(editor.top, "the editor's stylesheet names no layer").toBeGreaterThanOrEqual(190);
    await user.click(screen.getByRole("button", { name: "View" }));
    const menu = screen.getByRole("dialog", { name: "View" });
    expect(layerOf(menu), "the display menu's layer").toBeGreaterThan(editor.top);
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Version" }));
    const list = screen.getByRole("listbox", { name: "Version options" }).parentElement;
    if (list === null) throw new Error("the Version list is drawn outside its panel");
    expect(layerOf(list), "the Version list's layer").toBeGreaterThan(editor.top);
  } finally {
    view.unmount();
    foundation.remove();
  }
});
