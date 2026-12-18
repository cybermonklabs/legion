import { beforeAll, expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { openList } from "../../__tests__/list-picks";
import { READING_MATH_TEXT } from "../../__tests__/reading-math";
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

test("spec-version-summary: a named version keeps its multiline summary's math as characters", async () => {
  const view = render(
    <SpecToolbar
      isClosed={false}
      onShowDiffChange={() => {}}
      onVersionChange={() => {}}
      reference={{ key: "CORE-1", kind: "spec" }}
      showDiff={false}
      toolbar={{
        artifactId: "artifact-1",
        connection: "connected",
        copyBlockLink: async () => true,
        isNamingVersion: false,
        pending: undefined,
        requestNamedVersion: () => {},
        versions: [
          {
            authors: [{ id: "alice", kind: "user" }],
            created_at: "2026-09-10T00:00:00Z",
            named: true,
            number: 1,
            summary: READING_MATH_TEXT,
          },
        ],
      }}
      version={undefined}
    />
  );
  try {
    const list = await openList(userEvent.setup(), "Version");
    const option = [...list.querySelectorAll('[role="option"]')].find(
      (item) => item.textContent === `Version 1 — ${READING_MATH_TEXT}`
    );
    expect(option?.textContent).toBe(`Version 1 — ${READING_MATH_TEXT}`);
    expect(list.querySelector("[data-math]")).toBeNull();
  } finally {
    view.unmount();
  }
});
