import { beforeAll, expect, mock, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import type { DocumentToolbar } from "../doc/ProofDocument";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SpecToolbar } from "./SpecToolbar";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderToolbar(copied: boolean) {
  const toolbar: DocumentToolbar = {
    artifactId: "artifact-1",
    connection: "connected",
    copyBlockLink: async () => copied,
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
  };
  return render(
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

test("T1: a past version has version controls but no connection dot", async () => {
  const user = userEvent.setup();
  const onVersionChange = mock();
  const onShowDiffChange = mock();
  const requestNamedVersion = mock();
  render(
    <SpecToolbar
      isClosed={false}
      onShowDiffChange={onShowDiffChange}
      onVersionChange={onVersionChange}
      reference={{ key: "CORE-1", kind: "spec" }}
      showDiff={false}
      toolbar={{
        artifactId: "spec-1",
        connection: undefined,
        copyBlockLink: async () => false,
        isNamingVersion: false,
        pending: undefined,
        requestNamedVersion,
        versions: [
          {
            authors: [{ id: "alice", kind: "user" }],
            created_at: "2026-09-09T00:00:00Z",
            named: false,
            number: 1,
            summary: null,
          },
        ],
      }}
      version={1}
    />
  );
  expect(screen.queryByRole("status")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Version Version 1" }));
  await user.click(await screen.findByRole("option", { name: "Current version" }));
  expect(onVersionChange).toHaveBeenCalledWith(null);
  await user.click(screen.getByRole("button", { name: "Name version" }));
  expect(requestNamedVersion).toHaveBeenCalledTimes(1);
  await user.click(screen.getByRole("button", { name: "Diff vs current" }));
  expect(onShowDiffChange).toHaveBeenCalledWith(true);
  expect(screen.getByRole("button", { name: /^Copy reference/ })).toBeEnabled();
});
