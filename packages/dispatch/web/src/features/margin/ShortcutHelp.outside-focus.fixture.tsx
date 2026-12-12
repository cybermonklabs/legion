// Defensive source-fault fixture, run explicitly rather than discovered by the normal suite.
// The controlled variant of shell/ShortcutHelp.tsx uses initialFocus={filterRef}; the parent
// applies and restores that source operation and records both hashes. Production's callback
// is not changed by this fixture. Held frames expose actual outside-focus Escape routing,
// not a safe opening or an ordinary Help reader path.
import { expect, spyOn, test } from "bun:test";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { type KeyBindingDescription, useKeymap } from "@legion/design/shell/keymap";
import { afterFrameAndTasks } from "@legion/design/testing/frames";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import {
  DetailsDrawerShell,
  detailsDrawerClient,
} from "../issue-page/details-drawer-fixture";
import { IssueIdentityRow } from "../issue-page/IssueIdentityRow";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { ShortcutHelp } from "../shell/ShortcutHelp";
import { DESKTOP_WIDTH, issue, stubViewport } from "./margin-fixture";

/** The shell's normal question-mark command opens the actual Help component over Details. */
function ListOfKeys(): ReactNode {
  const [snapshot, setSnapshot] = useState<readonly KeyBindingDescription[] | null>(null);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "help",
      keys: "?",
      label: "Keyboard shortcuts",
      run: () => setSnapshot([]),
    },
  ]);
  return <ShortcutHelp onClose={() => setSnapshot(null)} snapshot={snapshot} />;
}

test("defensive element-ref fault: actual Help over Details receives Escape on body", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const client = detailsDrawerClient();
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <DetailsDrawerShell>
            <IssueIdentityRow
              actions={[]}
              issueKey={issue.key}
              parent={null}
              project={issue.project}
            />
            <ListOfKeys />
          </DetailsDrawerShell>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(document.activeElement, "the defensive fixture did not start with body focus").toBe(
      document.body
    );
    await user.click(await screen.findByTestId("issue-details-control"));
    const details = screen.getByTestId("desktop-margin-shell");
    expect(details, "the defensive fixture did not draw actual Details").toBeInTheDocument();
    expect(details.hasAttribute("hidden"), "the reader's control left Details closed").toBe(false);

    // The actual page's Details control preserves the reader's focus as it opens the drawer.
    // If this normal click did not leave body focused, fail rather than manufacture that state.
    expect(
      document.activeElement,
      "body focus before opening Help is unavailable after the reader opened Details"
    ).toBe(document.body);

    const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
    const escapeTargets: (EventTarget | null)[] = [];
    const observeEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") escapeTargets.push(event.target);
    };
    document.addEventListener("keydown", observeEscape, true);
    try {
      await user.keyboard("?");
      expect(screen.getByRole("dialog", { name: "Keyboard shortcuts" })).toBeInTheDocument();
      expect(
        document.activeElement,
        "the controlled element-ref variant did not retain actual body focus with frames held"
      ).toBe(document.body);

      await user.keyboard("{Escape}");
      expect(escapeTargets, "Escape did not originate from the actually focused body").toEqual([
        document.body,
      ]);
      expect(
        screen.queryByRole("dialog", { name: "Keyboard shortcuts" }),
        "the body-targeted Escape left Help open"
      ).toBeNull();
      expect(details, "the body-targeted Escape removed Details under Help").toBeInTheDocument();
      expect(
        details.hasAttribute("hidden"),
        "the body-targeted Escape closed Details under Help"
      ).toBe(false);
    } finally {
      document.removeEventListener("keydown", observeEscape, true);
      frames.mockRestore();
    }
  } finally {
    try {
      view.unmount();
      await afterFrameAndTasks();
    } finally {
      restoreViewport();
      client.clear();
    }
  }
});
