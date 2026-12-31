import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { useCallback, useState } from "react";
import { Dialog, DialogPopup, type DialogPopupProps } from "./index";

function classesOf(props: Partial<DialogPopupProps>): string[] {
  const view = render(
    <Dialog open>
      <DialogPopup {...props} aria-label="Rename">
        <button type="button">Save</button>
      </DialogPopup>
    </Dialog>
  );
  const drawn = screen.getByRole("dialog", { name: "Rename" }).className.split(/\s+/);
  view.unmount();
  return drawn;
}

test("the top placement spans the width under 1280 px and caps it above", () => {
  const top = classesOf({ placement: "top", width: "lg" });
  expect(top).toEqual(expect.arrayContaining(["inset-x-0", "w-full", "xl:max-w-lg"]));
  expect(top).not.toContain("max-w-lg");
  expect(top).not.toContain("rounded-lg");
});

test("a dialog under the app's top bar leaves the bar in view under 1280 px and stands with the other dialogs above", () => {
  const under = classesOf({ placement: "under-bar", width: "2xl" });
  expect(under).toEqual(
    expect.arrayContaining(["inset-x-0", "top-12", "w-full", "xl:top-20", "xl:max-w-2xl"])
  );
  expect(under).toContain("max-h-[calc(100dvh_-_var(--spacing)*12)]");
  expect(under).not.toContain("max-w-2xl");
});

test("a card near the top keeps its width and its corners at every size", () => {
  const card = classesOf({ placement: "top-card", width: "sm" });
  expect(card).toEqual(expect.arrayContaining(["top-20", "max-w-sm", "rounded-lg"]));
});

test("a full sheet covers the window and draws no line, corner or shadow", () => {
  const sheet = classesOf({ placement: "full" });
  expect(sheet).toContain("inset-0");
  expect(
    sheet.filter((name) => /^(?:border(?:-[lrtb])?$|rounded|shadow|max-w-)/.test(name))
  ).toEqual([]);
});

test("a narrow side sheet leaves some of the page beside it at every size", () => {
  const sheet = classesOf({ placement: "right", width: "xs" });
  expect(sheet).toContain("max-w-[min(var(--spacing)*80,100%_-_var(--spacing)*8)]");
  expect(sheet.filter((name) => name.startsWith("md:"))).toEqual([]);
});

test("a popup without the package's surface carries none of its colours", () => {
  const own = classesOf({ className: "bg-page-pane", surface: false });
  expect(own).toContain("bg-page-pane");
  for (const colour of ["bg-surface", "border-border", "text-text"]) {
    expect(own).not.toContain(colour);
    expect(classesOf({})).toContain(colour);
  }
});

test("a dialog whose owner draws again keeps its popup's ref", () => {
  const held: boolean[] = [];
  let drawn = 0;
  function Owner({ title }: { title: string }) {
    drawn += 1;
    const [, setPopup] = useState<HTMLElement | null>(null);
    const popup = useCallback((node: HTMLElement | null) => {
      held.push(node !== null);
      setPopup(node);
    }, []);
    return (
      <Dialog open>
        <DialogPopup aria-label={title} ref={popup}>
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    );
  }
  const view = render(<Owner title="Rename" />);
  const popup = screen.getByRole("dialog", { name: "Rename" });
  expect(held).toEqual([true]);
  const before = drawn;
  view.rerender(<Owner title="Rename it" />);
  expect(screen.getByRole("dialog", { name: "Rename it" })).toBe(popup);
  expect(held).toEqual([true]);
  expect(drawn).toBe(before + 1);
});

test("an open dialog takes the page's scrollbar away and keeps its room, and gives both back as it closes", () => {
  const root = document.documentElement;
  Object.defineProperty(root, "clientWidth", {
    configurable: true,
    value: window.innerWidth - 15,
  });
  const drawn = (open: boolean) => (
    <Dialog open={open}>
      <DialogPopup aria-label="Rename">
        <button type="button">Save</button>
      </DialogPopup>
    </Dialog>
  );
  const page = () => ({
    overflow: document.body.style.overflow,
    padding: document.body.style.paddingRight,
  });
  const view = render(drawn(true));
  try {
    expect(page()).toEqual({ overflow: "hidden", padding: "15px" });
    view.rerender(drawn(false));
    expect(page()).toEqual({ overflow: "", padding: "" });
  } finally {
    view.unmount();
    Reflect.deleteProperty(root, "clientWidth");
  }
});
