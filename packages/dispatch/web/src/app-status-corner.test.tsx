import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { render, screen, waitFor } from "@testing-library/react";
import { wholeText } from "./__tests__/whole-text";
import { renderApp } from "./app-sign-out-fixture";

test("a dialog of the design package hides the page from a screen reader and leaves the corner readable", async () => {
  const app = renderApp({
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  await screen.findByText(wholeText("Signed in as alice"));
  const dialog = render(
    <Dialog open>
      <DialogPopup aria-label="Rename">
        <button type="button">Save</button>
      </DialogPopup>
    </Dialog>
  );
  try {
    const skip = document.querySelector('a[href="#main-content"]');
    await waitFor(() => expect(skip).toHaveAttribute("aria-hidden", "true"));
    const corner = screen.getByTestId("status-corner");
    expect(corner.closest('[aria-hidden="true"]')).toBeNull();
    expect(corner.className).toContain("z-(--layer-notice)");
  } finally {
    dialog.unmount();
    app.teardown();
  }
});
