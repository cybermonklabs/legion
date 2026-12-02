import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import type { GraphReferences, IssueReferences } from "../../api/types";
import { pageFailedText } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { ArtifactRoutePanel } from "./ArtifactRoutePanel";
import { artifact } from "./decisions-filter/decisions-fixtures";
import { NoTooltips } from "./NoTooltips";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "./page-structure";
import { CONTROL_LABELS, EMPTY_STATE_LINES } from "./page-words";

/**
 * The artifact an `/artifacts/<slug>` address opens is a region named by what it holds
 * (the root spec's R3, R21): nothing on the page is named Artifacts, and it is no `tabpanel`, since
 * the issue page has no tablist for one to belong to. A slug the issue does not hold draws the
 * page's own line, never the slug (part N's R2).
 */
test("an opened artifact the issue does not hold draws the page's line, not its slug, and no tabpanel", () => {
  const view = render(
    <MemoryRouter>
      <ArtifactRoutePanel
        artifact={undefined}
        artifactRoute={{ key: "CORE-1", kind: "artifact", slug: "notes-md" }}
        isClosed={false}
      >
        {null}
      </ArtifactRoutePanel>
    </MemoryRouter>
  );
  try {
    expect(view.getByRole("region", { name: EMPTY_STATE_LINES.document_missing })).toBeTruthy();
    expect(view.getByText(EMPTY_STATE_LINES.document_missing)).toBeTruthy();
    expect(view.container.textContent).not.toContain("notes-md");
    expect(view.container.textContent).not.toMatch(/\bartifact/iu);
    expect(view.queryAllByRole("region", { name: "Artifacts" })).toHaveLength(0);
    expect(view.queryAllByRole("tabpanel")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// Part N's R13: the page draws only its own colours, so the line for a slug the issue does not
// hold is in the page's failed red, and not in today's rose.
test("the line for an artifact the issue does not hold is in the page's failed red", () => {
  const view = render(
    <MemoryRouter>
      <ArtifactRoutePanel
        artifact={undefined}
        artifactRoute={{ key: "CORE-1", kind: "artifact", slug: "notes-md" }}
        isClosed={false}
      >
        {null}
      </ArtifactRoutePanel>
    </MemoryRouter>
  );
  try {
    const line = view.getByText(EMPTY_STATE_LINES.document_missing);
    expect(line).toHaveClass(pageFailedText);
    for (const today of dangerText.split(" ")) expect(line).not.toHaveClass(today);
  } finally {
    view.unmount();
  }
});

/** A document of no role that is not the spec, whose header offers Correct title and Remove. */
const NOTES = artifact("artifact-notes", "notes-md");

// Part N's R9: the opened document's name is its author's, and Correct title, Remove and the
// title form's Save and Cancel say the page's own words. On the new page, inside `NoTooltips`,
// the heading carries the author's mark and each control the page's, itself; today's page draws
// the same header outside `NoTooltips`, and there none of them carries a mark.
test("an opened document's heading and controls carry the page's marks inside NoTooltips alone", async () => {
  answerRequests(
    http.get("/api/v1/issues/:key/references", () =>
      Response.json({
        linked_from: [],
        links: [],
        members: [],
        truncated: false,
      } satisfies IssueReferences)
    ),
    http.get("/api/v1/references", ({ request }) =>
      Response.json({
        edges: [],
        node: graphNode({
          id: new URL(request.url).searchParams.get("to") ?? "",
          kind: "artifact",
        }),
      } satisfies GraphReferences)
    )
  );
  for (const newPage of [true, false]) {
    const user = userEvent.setup();
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const panel = (
      <ArtifactRoutePanel
        artifact={NOTES}
        artifactRoute={{ key: "CORE-1", kind: "artifact", slug: NOTES.slug }}
        isClosed={false}
      >
        {null}
      </ArtifactRoutePanel>
    );
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {newPage ? <NoTooltips>{panel}</NoTooltips> : panel}
        </QueryClientProvider>
      </MemoryRouter>
    );
    const where = newPage ? "on the new page" : "on today's page";
    try {
      const head = within(view.getByTestId("artifact-header"));
      const heading = head.getByRole("heading", { name: NOTES.name });
      expect(heading.hasAttribute(AUTHOR_TEXT_ATTRIBUTE), `the heading's mark ${where}`).toBe(
        newPage
      );
      const correct = head.getByRole("button", { name: CONTROL_LABELS.correct_title });
      const controls = [
        correct,
        head.getByRole("button", { name: CONTROL_LABELS.remove_document }),
      ];
      // Save and Cancel are drawn while Correct title's form is open.
      await user.click(correct);
      controls.push(
        head.getByRole("button", { name: "Save" }),
        head.getByRole("button", { name: "Cancel" })
      );
      for (const control of controls) {
        expect(
          control.hasAttribute(PAGE_CHROME_ATTRIBUTE),
          `${control.textContent}'s mark ${where}`
        ).toBe(newPage);
      }
    } finally {
      view.unmount();
    }
  }
});
