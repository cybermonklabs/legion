import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactElement, ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { issue, specArtifact } from "../margin/margin-fixture";
import { useOutlineEditing } from "./IssuePresetPanels";
import type { PageIssue } from "./slot-props";

/** The issue as the new page holds it (dispatch://INFRA-6679 K2): each artifact with its newest
 *  version alone and `version_count`, which is every version the page is told of. */
const brief: PageIssue = {
  ...issue,
  artifacts: [
    {
      ...specArtifact,
      version_count: 3,
      versions: [{ created_at: "2026-09-09T00:00:00Z", named: false, number: 3, summary: null }],
    },
  ],
};

/** The document as its own read answers it: every version, which the editor's version picker
 *  draws. */
const whole: Artifact = {
  ...specArtifact,
  versions: [1, 2, 3].map((number) => ({
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    named: false,
    number,
    summary: null,
  })),
};

function renderEditing(queryClient: QueryClient) {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  return renderHook(() => useOutlineEditing(brief), { wrapper });
}

/** The document the body's panel draws the editor for (`IssuePresetPanels.editedDocument`). */
function edited(panels: ReactNode): Artifact | undefined {
  return (panels as ReactElement<{ editedDocument: Artifact | undefined }>).props.editedDocument;
}

// The page's issue read holds each artifact's newest version alone, and the editor draws every
// version of the document it edits, so the panel takes the document from its own read - the key
// the editor itself reads it by (`["artifact", <id>]`), so the opening costs no second request -
// and the page reads the whole issue nowhere.
test("the editor opens on the document's own read, and the panel sends no issue read", async () => {
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(whole);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderEditing(queryClient);
  try {
    // Nothing is edited: no document is read, and the panel draws no editor.
    expect(edited(view.result.current.panels)).toBeUndefined();
    expect(getArtifact).not.toHaveBeenCalled();
    act(() => view.result.current.onEditing(specArtifact.id));
    await waitFor(() => expect(edited(view.result.current.panels)).toBeDefined());
    expect(getArtifact).toHaveBeenCalledTimes(1);
    expect(getArtifact.mock.calls[0]?.[0]).toBe(specArtifact.id);
    // The document the panel draws is the whole one, every version of it.
    expect(edited(view.result.current.panels)?.versions?.length).toBe(3);
    expect(getIssue, "the panel read the whole issue").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssue.mockRestore();
    getArtifact.mockRestore();
  }
});
