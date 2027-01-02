import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { KeymapProvider } from "../../components/KeymapProvider";
import { presetPath } from "./issue-address";
import { framesByHand } from "./outline-fixtures";
import { CONTROL_LABELS } from "./page-words";
import { useIssueKeymap } from "./useIssueKeymap";

const ISSUE = "CORE-1";

function ChordPage(): ReactNode {
  useIssueKeymap(ISSUE);
  return (
    <>
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1}>
        <div aria-level={1} data-node-row="" role="treeitem" tabIndex={0}>
          The first row.
        </div>
      </div>
      <input aria-label="Elsewhere" />
    </>
  );
}

test("a reader who moves to another field before the chord's frames keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const page = render(
    <MemoryRouter initialEntries={[presetPath(ISSUE, "conversation")]}>
      <KeymapProvider>
        <ChordPage />
      </KeymapProvider>
    </MemoryRouter>
  );
  const frames = framesByHand();
  try {
    await user.keyboard("ts");
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(elsewhere);
    await user.keyboard("ab");
    await frames.run();
    expect(document.activeElement, "the chord's frames took the focus from the other field").toBe(
      elsewhere
    );
    expect(elsewhere.value).toBe("ab");
  } finally {
    frames.restore();
    page.unmount();
  }
});
