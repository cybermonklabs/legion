import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Dialog, DialogPopup, type DialogPopupProps } from "./index";

function popupWith(props: Partial<DialogPopupProps>) {
  const view = render(
    <Dialog open>
      <DialogPopup {...props} aria-label="Rename">
        <button type="button">Save</button>
      </DialogPopup>
    </Dialog>
  );
  const popup = screen.getByRole("dialog", { name: "Rename" });
  return { classes: popup.className.split(/\s+/), popup, view };
}

test("a popup that draws its own surface carries none of the package's colours", () => {
  const own = popupWith({ className: "bg-page-pane text-page-ink", surface: false });
  expect(own.classes).not.toContain("bg-surface");
  expect(own.classes).not.toContain("text-text");
  expect(own.classes).toContain("bg-page-pane");
  own.view.unmount();
  const drawn = popupWith({});
  expect(drawn.classes).toContain("bg-surface");
  drawn.view.unmount();
});

test("the top placement spans the width under 1280 px and caps it above", () => {
  const { classes, view } = popupWith({ placement: "top", width: "lg" });
  expect(classes).toEqual(expect.arrayContaining(["inset-x-0", "w-full", "xl:max-w-lg"]));
  expect(classes).not.toContain("max-w-lg");
  expect(classes).not.toContain("rounded-lg");
  view.unmount();
});

test("a drawer at the side spans the width under 768 px and caps it above", () => {
  const { classes, view } = popupWith({ placement: "right", width: "md" });
  expect(classes).toEqual(expect.arrayContaining(["w-full", "md:max-w-md"]));
  expect(classes).not.toContain("max-w-md");
  view.unmount();
});

test("a full-window popup draws no padding, corners, border or shadow of its own", () => {
  const { classes, view } = popupWith({ placement: "full", surface: false });
  expect(classes).toContain("inset-0");
  expect(classes.filter((name) => /^(?:p-|rounded|border$|shadow|max-w-|w-)/.test(name))).toEqual(
    []
  );
  view.unmount();
});

test("a narrow side sheet is 20 rem wide and leaves 2 rem of the page beside it at every width", () => {
  const { classes, view } = popupWith({ placement: "right", width: "xs" });
  expect(classes).toEqual(
    expect.arrayContaining(["w-80", "max-w-[calc(100%_-_var(--spacing)*8)]"])
  );
  expect(classes.filter((name) => name === "w-full" || name.startsWith("md:"))).toEqual([]);
  view.unmount();
});

test("a popup for the page's keymap lets letters through and is not a panel", () => {
  const heard: string[] = [];
  const hear = (event: KeyboardEvent) => heard.push(event.key);
  window.addEventListener("keydown", hear);
  const own = popupWith({ pageKeymap: true });
  expect(own.popup.hasAttribute("data-anchored-panel")).toBe(false);
  screen
    .getByRole("button", { name: "Save" })
    .dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "q" }));
  own.view.unmount();
  const shut = popupWith({});
  expect(shut.popup.hasAttribute("data-anchored-panel")).toBe(true);
  screen
    .getByRole("button", { name: "Save" })
    .dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "q" }));
  shut.view.unmount();
  window.removeEventListener("keydown", hear);
  expect(heard).toEqual(["q"]);
});
