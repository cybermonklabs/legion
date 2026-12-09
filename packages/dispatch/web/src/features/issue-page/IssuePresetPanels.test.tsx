import { expect, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import { type ComponentProps, isValidElement, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import type { Artifact, IssueDetails } from "../../api/types";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { type IssuePresetPanels, useOutlineEditing } from "./IssuePresetPanels";
import { presetPath } from "./issue-address";

/**
 * A version picked in the document a row of the outline or of a view is edited in opens that
 * document at the version in place of what the page draws (part N's R1, R2, R4): it hands the
 * document the address it was opened from, the view's own, which Documents' list then goes back
 * to.
 */

const NOTES = artifact("artifact-notes", "notes-md");
const ISSUE: IssueDetails = { ...issueDetails(), artifacts: [NOTES] };

/** What the edited document's editor calls as a version is picked in it (`IssuePresetPanels`'
 *  `onVersionChange`), as the outline's editing hands it over at the location last drawn. */
let pickVersion: (artifact: Artifact, version: number | null) => void = () => {};

/** The outline's editing at the address the router holds, and where the router is, with the
 *  location's state. */
function Page(): ReactNode {
  const { hash, pathname, search, state } = useLocation();
  const { panels } = useOutlineEditing(ISSUE);
  if (isValidElement<ComponentProps<typeof IssuePresetPanels>>(panels)) {
    pickVersion = panels.props.onVersionChange;
  }
  return (
    <output data-state={JSON.stringify(state ?? null)} data-testid="where">
      {`${pathname}${search}${hash}`}
    </output>
  );
}

test("a version picked in a view's edited document opens it carrying the view's address", async () => {
  const at = `${presetPath("CORE-1", "spec")}?q=plan#b-r1`;
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <Page />
    </MemoryRouter>
  );
  try {
    act(() => pickVersion(NOTES, 2));
    const where = screen.getByTestId("where");
    await waitFor(() => expect(where.textContent).toBe("/issues/CORE-1/artifacts/notes-md?v=2"));
    expect(JSON.parse(where.dataset.state ?? "null")).toEqual({ outline: at });
  } finally {
    view.unmount();
  }
});
