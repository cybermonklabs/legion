import { beforeAll, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import type { DocumentToolbar } from "../doc/ProofDocument";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SpecToolbar } from "./SpecToolbar";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderToolbar(
  copied: boolean,
  {
    isClosed = false,
    ...naming
  }: Partial<Pick<DocumentToolbar, "isNamingVersion" | "requestNamedVersion">> & {
    readonly isClosed?: boolean;
  } = {}
) {
  const toolbar: DocumentToolbar = {
    connection: "connected",
    copyBlockLink: async () => copied,
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
    ...naming,
  };
  return render(
    <SpecToolbar
      isClosed={isClosed}
      onShowDiffChange={() => {}}
      onVersionChange={() => {}}
      reference={{ key: "CORE-1", kind: "spec" }}
      showDiff={false}
      toolbar={toolbar}
      version={undefined}
    />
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

// INFRA-5613 R1: while the version it names is saving, Name is held rather than disabled, so the
// name dialog, which closes while the save is out, gives the focus back to it, and a press of it
// opens nothing. A closed issue's document takes no name: there it is disabled.
test("SpecToolbar holds Name while its version saves, and disables it on a closed issue", async () => {
  const user = userEvent.setup();
  let requested = 0;
  const requestNamedVersion = () => {
    requested += 1;
  };
  const saving = renderToolbar(false, { isNamingVersion: true, requestNamedVersion });
  try {
    const name = screen.getByRole("button", { name: "Name version" });
    expect(name).not.toBeDisabled();
    expect(name).toHaveAttribute("aria-disabled", "true");
    act(() => name.focus());
    expect(name).toHaveFocus();
    await user.click(name);
    expect(requested).toBe(0);
  } finally {
    saving.unmount();
  }
  const idle = renderToolbar(false, { requestNamedVersion });
  try {
    const name = screen.getByRole("button", { name: "Name version" });
    expect(name).not.toHaveAttribute("aria-disabled");
    await user.click(name);
    expect(requested).toBe(1);
  } finally {
    idle.unmount();
  }
  const closed = renderToolbar(false, { isClosed: true, requestNamedVersion });
  try {
    expect(screen.getByRole("button", { name: "Name version" })).toBeDisabled();
  } finally {
    closed.unmount();
  }
});
