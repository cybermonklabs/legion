import { beforeAll, expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { NameVersionDialog } from "../doc/NameVersionDialog";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SpecToolbar } from "./SpecToolbar";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function toolbarView(toolbar: DocumentToolbar) {
  return (
    <SpecToolbar
      isClosed={false}
      onShowDiffChange={() => {}}
      onVersionChange={() => {}}
      reference={{ key: "CORE-1", kind: "spec" }}
      showDiff={false}
      toolbar={toolbar}
      version={undefined}
    />
  );
}

function renderToolbar(copied: boolean) {
  return render(
    toolbarView({
      connection: "connected",
      copyBlockLink: async () => copied,
      isNamingVersion: false,
      pending: undefined,
      requestNamedVersion: () => {},
      versions: [],
    })
  );
}

test("SpecToolbar reports whether copying a document link succeeded", async () => {
  const user = userEvent.setup();
  for (const [copied, message] of [
    [true, "Copied"],
    [false, "Copy failed - select the text"],
  ] as const) {
    const view = renderToolbar(copied);
    try {
      await user.click(screen.getByRole("button", { name: "Copy link to block" }));
      expect((await screen.findByText(message)).textContent).toBe(message);
    } finally {
      view.unmount();
    }
  }
});

test("Name keeps the focus once its dialog closes while the version is named", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const saved: string[] = [];
  // Model the commit that closes the dialog while the toolbar still reads the save as pending.
  function NamingToolbar() {
    const [open, setOpen] = useState(false);
    const [saving, setSaving] = useState(false);
    return (
      <>
        {toolbarView({
          connection: "connected",
          copyBlockLink: async () => false,
          isNamingVersion: saving,
          pending: undefined,
          requestNamedVersion: () => setOpen(true),
          versions: [],
        })}
        <NameVersionDialog
          error={null}
          onClose={() => setOpen(false)}
          onSave={(summary) => {
            saved.push(summary);
            setSaving(true);
            setOpen(false);
            void answer.promise.then(() => setSaving(false));
          }}
          open={open}
          saving={saving}
        />
      </>
    );
  }
  const view = render(<NamingToolbar />);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const opener = screen.getByRole("button", { name: "Name version" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    const summary = within(dialog).getByRole("textbox", { name: "What changed?" });
    act(() => summary.focus());
    await user.keyboard("Tightened the intro{Enter}");
    expect(saved).toEqual(["Tightened the intro"]);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.activeElement === opener ? "Name" : document.activeElement?.tagName).toBe(
      "Name"
    );
    expect(opener).toHaveAttribute("aria-disabled", "true");

    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(opener);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(saved).toHaveLength(1);
    expect(opener).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve());
    view.unmount();
  }
});
