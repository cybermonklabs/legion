import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "@legion/design/shell/keymap";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

declare module "@legion/design/shell/keymap" {
  interface KeymapScopes {
    "registry-test": true;
  }
}
function Sheet({ onClose }: { onClose: () => void }) {
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogPopup aria-label="Sample dialog">
        <button type="button">Inside</button>
      </DialogPopup>
    </Dialog>
  );
}
function Host() {
  const [open, setOpen] = useState(false);
  useKeymapScope("registry-test");
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open dialog
      </button>
      {open && <Sheet onClose={() => setOpen(false)} />}
    </>
  );
}

test("a binding of an app scope does not fire while a package dialog is open", async () => {
  const user = userEvent.setup();
  const output = document.createElement("output");
  document.body.append(output);
  let count = 0;
  const unregister = appKeymap.register("registry-test", [
    {
      id: "registry-count",
      keys: "x",
      label: "Count",
      effect: "moves nothing",
      inEditable: true,
      run: () => {
        count += 1;
        output.textContent = String(count);
      },
    },
  ]);
  const view = render(
    <KeymapProvider>
      <Host />
    </KeymapProvider>
  );
  try {
    await user.keyboard("x");
    expect(output.textContent).toBe("1");
    const trigger = view.getByRole("button", { name: "Open dialog" });
    await user.click(trigger);
    await user.keyboard("x");
    expect(output.textContent).toBe("1");
    expect(
      view.getByRole("dialog", { name: "Sample dialog" }).contains(document.activeElement)
    ).toBe(true);
    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog")).toBeNull();
    expect(trigger).toHaveFocus();
    await user.keyboard("x");
    expect(output.textContent).toBe("2");
  } finally {
    view.unmount();
    unregister();
    output.remove();
  }
});

test("the registry of the public entry is the one the package's own modules use", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Host />
    </KeymapProvider>
  );
  const output = document.createElement("output");
  document.body.append(output);
  const unregister = appKeymap.register("dialog", [
    {
      id: "inside-action",
      keys: "y",
      label: "Inside action",
      effect: "moves nothing",
      inEditable: true,
      run: () => {
        output.textContent = "handled in dialog";
      },
    },
  ]);
  try {
    await user.keyboard("y");
    expect(output.textContent).toBe("");
    await user.click(view.getByRole("button", { name: "Open dialog" }));
    await user.keyboard("y");
    expect(output.textContent).toBe("handled in dialog");
    act(() => {
      output.textContent = "";
    });
    await user.keyboard("{Escape}y");
    expect(output.textContent).toBe("");
  } finally {
    view.unmount();
    unregister();
    output.remove();
  }
});
