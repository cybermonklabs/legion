import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, render, screen, waitFor } from "@testing-library/react";

import { DismissNotice, FootNotice } from "./FootNotice";

test("Dismiss in a part of its notice gives the focus from any place in the notice to the open dialog", async () => {
  const view = render(
    <>
      <div aria-live="off">
        <FootNotice
          aria-label="The notice"
          className=""
          layer="failure"
          role="status"
          tabIndex={-1}
        >
          <button type="button">Reload</button>
          <section>
            <DismissNotice onDismiss={() => undefined} />
          </section>
        </FootNotice>
      </div>
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    </>
  );
  try {
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toHaveFocus());
    for (const from of [
      screen.getByRole("button", { name: "Reload" }),
      screen.getByRole("status", { name: "The notice" }),
    ]) {
      act(() => from.focus());
      expect(from).toHaveFocus();
      act(() => screen.getByRole("button", { name: "Dismiss" }).click());
      expect(screen.getByRole("dialog", { name: "Rename" })).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});
