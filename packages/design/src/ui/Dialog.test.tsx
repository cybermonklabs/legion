import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { useCallback, useState } from "react";
import { Dialog, DialogPopup, type DialogPopupProps, EarlyDialogPopup } from "./index";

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

test("a card near the top keeps its width and its corners at every size", () => {
  const card = classesOf({ placement: "top-card", width: "sm" });
  expect(card).toEqual(expect.arrayContaining(["top-20", "max-w-sm", "rounded-lg"]));
});

test("a flush dialog has no space inside its frame, drawn with Base UI or before it", () => {
  const early = (flush: boolean): string[] => {
    const view = render(
      <EarlyDialogPopup aria-label="Rename" flush={flush} onPressBackdrop={() => undefined}>
        <button type="button">Save</button>
      </EarlyDialogPopup>
    );
    const drawn = screen.getByRole("dialog", { name: "Rename" }).className.split(/\s+/);
    view.unmount();
    return drawn;
  };
  expect([classesOf({}).includes("p-4"), early(false).includes("p-4")]).toEqual([true, true]);
  expect([classesOf({ flush: true }).includes("p-4"), early(true).includes("p-4")]).toEqual([
    false,
    false,
  ]);
});

test("a full sheet covers the window, leaves the room at its edges to its parts, and draws no line, corner or shadow", () => {
  const sheet = classesOf({ placement: "full" });
  expect(sheet).toEqual(expect.arrayContaining(["inset-0", "flex", "flex-col"]));
  expect(
    sheet.filter((name) => /^(?:border(?:-[lrtb])?$|rounded|shadow|max-w-|p-)/.test(name))
  ).toEqual([]);
  expect(classesOf({ placement: "right" })).toContain("p-4");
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

test("a dialog hides an editor as a whole and changes nothing inside it, also around a live region there", () => {
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  editor.innerHTML = `<p>The plan.</p>
    <section contenteditable="false"><p>Which engine?</p><p aria-live="polite">Saved</p></section>`;
  const notice = document.createElement("div");
  notice.innerHTML = `<p>Beside the notice</p><p aria-live="polite">A new version is ready</p>`;
  document.body.append(editor, notice);
  const before = editor.innerHTML;
  const drawn = (open: boolean) => (
    <Dialog open={open}>
      <DialogPopup aria-label="Rename">
        <button type="button">Save</button>
      </DialogPopup>
    </Dialog>
  );
  try {
    const view = render(drawn(true));
    expect(editor.getAttribute("aria-hidden")).toBe("true");
    expect(editor.innerHTML).toBe(before);
    expect([...notice.children].map((part) => part.getAttribute("aria-hidden"))).toEqual([
      "true",
      null,
    ]);
    view.rerender(drawn(false));
    expect(editor.getAttribute("aria-hidden")).toBeNull();
    expect(editor.innerHTML).toBe(before);
  } finally {
    editor.remove();
    notice.remove();
  }
});
