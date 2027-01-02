import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { type ReactNode, useCallback, useState } from "react";
import { dialogBackdropLook } from "./dialog-look";
import {
  AlertDialog,
  AlertDialogPopup,
  Dialog,
  DialogPopup,
  type DialogPopupProps,
  DialogTitle,
} from "./index";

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
  expect(under).toContain("max-h-[calc(100dvh_-_var(--spacing)*12_-_var(--dialog-foot,0px))]");
  expect(under).not.toContain("max-w-2xl");
});

test("a card near the top keeps its width and its corners at every size", () => {
  const card = classesOf({ placement: "top-card", width: "sm" });
  expect(card).toEqual(expect.arrayContaining(["top-20", "max-w-sm", "rounded-lg"]));
});

test("a full sheet covers the window, leaves the room at its edges to its parts, and draws no line, corner or shadow", () => {
  const sheet = classesOf({ placement: "full" });
  expect(sheet).toEqual(expect.arrayContaining(["inset-0", "flex", "flex-col"]));
  expect(
    sheet.filter((name) => /^(?:border(?:-[lrtb])?$|rounded|shadow|max-w-|p-)/.test(name))
  ).toEqual([]);
  expect(classesOf({ placement: "right" })).toContain("p-4");
});

test("a narrow side sheet leaves some of the page beside it at every size", () => {
  for (const [width, steps] of [
    ["2xs", 60],
    ["xs", 80],
  ] as const) {
    const sheet = classesOf({ placement: "right", width });
    expect(sheet).toContain(`max-w-[min(var(--spacing)*${steps},100%_-_var(--spacing)*8)]`);
    expect(sheet.filter((name) => name.startsWith("md:"))).toEqual([]);
  }
});

test("a popup without the package's padding carries none of it", () => {
  expect(classesOf({ padded: false })).not.toContain("p-4");
  expect(classesOf({})).toContain("p-4");
});

test("an open dialog marks the page that it hides as behind it, and a closed one leaves no mark", () => {
  const draw = (open: boolean) => (
    <>
      <main>The page</main>
      <Dialog open={open}>
        <DialogPopup>
          <DialogTitle>Rename</DialogTitle>
        </DialogPopup>
      </Dialog>
    </>
  );
  const { container, rerender } = render(draw(true));
  const page = container.querySelector("main");
  const hiddenBy = () => page?.closest('[aria-hidden="true"]')?.hasAttribute("data-behind-modal");
  expect(hiddenBy()).toBe(true);
  rerender(draw(false));
  expect(hiddenBy()).toBeUndefined();
  expect(document.querySelector("[data-behind-modal]")).toBeNull();
});

test("a picture covers the window with no surface of its own, and the page behind it is dimmed to 80 %", () => {
  const picture = classesOf({ backdrop: 80, placement: "picture" });
  expect(picture).toEqual(expect.arrayContaining(["inset-0", "p-4", "cursor-zoom-out"]));
  expect(picture.filter((name) => /^(?:bg-|border|rounded|shadow|max-w-)/.test(name))).toEqual([]);
  expect(dialogBackdropLook(80)).toContain("bg-backdrop/80");
  expect(classesOf({ placement: "full" })).toContain("bg-surface");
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

test("a press beside a dialog takes its focus only where the press closes it", () => {
  const pressTakesFocus = (dialog: ReactNode) => {
    const view = render(dialog);
    const look = dialogBackdropLook(undefined);
    const backdrop = [...document.querySelectorAll("div")].find(
      (drawn) => drawn.className === look
    );
    if (backdrop === undefined) throw new Error("The dialog drew no backdrop");
    const taken = fireEvent.mouseDown(backdrop);
    view.unmount();
    return taken;
  };
  const popup = <DialogPopup aria-label="Rename">Save</DialogPopup>;
  expect(pressTakesFocus(<Dialog open>{popup}</Dialog>)).toBe(true);
  expect(
    pressTakesFocus(
      <Dialog disablePointerDismissal open>
        {popup}
      </Dialog>
    )
  ).toBe(false);
  expect(
    pressTakesFocus(
      <AlertDialog open>
        <AlertDialogPopup aria-label="Delete" cancelRef={{ current: null }}>
          Delete
        </AlertDialogPopup>
      </AlertDialog>
    )
  ).toBe(false);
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
