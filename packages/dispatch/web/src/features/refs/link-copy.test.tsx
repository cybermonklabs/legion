import { expect, spyOn, test } from "bun:test";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymap } from "../../hooks/keymap";
import { copyFocusedLink } from "./link-copy";

async function withClipboard(
  writeText: (text: string) => Promise<void>,
  run: () => Promise<void>
): Promise<void> {
  const original = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  try {
    await run();
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: original });
  }
}

function PageWithLinks({ onCopyRow }: { onCopyRow: () => void }): ReactNode {
  useKeymap("global", [
    { effect: "moves nothing", id: "copy-ref", keys: "y", label: "Copy reference", run: onCopyRow },
  ]);
  return (
    <>
      <a data-dispatch-ref="dispatch://CORE-7" href="/issues/CORE-7">
        CORE-7
      </a>
      <a href="https://example.com/a">a page elsewhere</a>
      <button type="button">Not a link</button>
    </>
  );
}

test("y on a focused link copies its address before the page's own y, and the page's y runs elsewhere", async () => {
  const user = userEvent.setup();
  const copied = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  let rowCopies = 0;
  await withClipboard(copied, async () => {
    const view = render(
      <KeymapProvider first={copyFocusedLink}>
        <PageWithLinks onCopyRow={() => (rowCopies += 1)} />
      </KeymapProvider>
    );
    try {
      screen.getByRole("link", { name: "CORE-7" }).focus();
      await user.keyboard("y");
      await waitFor(() => expect(copied).toHaveBeenCalledWith("dispatch://CORE-7"));
      screen.getByRole("link", { name: "a page elsewhere" }).focus();
      await user.keyboard("y");
      await waitFor(() => expect(copied).toHaveBeenLastCalledWith("https://example.com/a"));
      expect(rowCopies).toBe(0);
      screen.getByRole("button", { name: "Not a link" }).focus();
      await user.keyboard("y");
      expect(rowCopies).toBe(1);
      expect(copied).toHaveBeenCalledTimes(2);
    } finally {
      view.unmount();
    }
  });
});
