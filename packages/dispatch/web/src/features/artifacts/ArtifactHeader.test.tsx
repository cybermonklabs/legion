import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { highlightRing } from "../../theme/classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { listed } from "../refs/agent-name-fixture";
import { ArtifactHeader } from "./ArtifactHeader";
import { DELETION_IS_RECOVERABLE, REMOVAL_IS_PERMANENT } from "./DocumentWayBack";

afterEach(cleanup);

const artifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

function renderHeader(
  highlight: boolean,
  shown = artifact,
  toolbar?: DocumentToolbar,
  isClosed = false
) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <ArtifactHeader
          artifact={shown}
          highlight={highlight}
          isClosed={isClosed}
          showVersionPicker
          {...(toolbar === undefined ? {} : { toolbar })}
          version={undefined}
        >
          <p>the document</p>
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

test("the header carries data-highlighted for as long as it carries the ring", async () => {
  await onFakeClock(async () => {
    const view = renderHeader(true);

    try {
      const header = screen.getByTestId("artifact-header");
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      await tick(1_900);
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      await tick(200);
      expect(header.className).not.toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(false);
    } finally {
      view.unmount();
    }
  });
});

test("a header with no landing highlight carries neither the ring nor the mark", () => {
  const view = renderHeader(false);

  try {
    const header = screen.getByTestId("artifact-header");
    expect(header.className).not.toContain(highlightRing);
    expect(header.hasAttribute("data-highlighted")).toBe(false);
  } finally {
    view.unmount();
  }
});

const notes: Artifact = {
  ...artifact,
  name: "Notes",
  primary: false,
  ref_key: "CORE-1/notes",
  slug: "notes",
};

function documentToolbar(artifactId: string, documentDelete: boolean) {
  const base: DocumentToolbar = {
    artifactId,
    connection: "connected",
    copyBlockLink: () => Promise.resolve(true),
    isNamingVersion: false,
    pending: undefined,
    requestNamedVersion: () => {},
    versions: [],
  };
  return { ...base, documentDelete };
}

test("an enabled closed issue allows deleting its document but not correcting its title", async () => {
  const user = userEvent.setup();
  renderHeader(false, notes, documentToolbar(notes.id, true), true);

  expect(screen.getByRole("button", { name: "Correct title" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await user.click(screen.getByRole("button", { name: "Delete" }));
  expect(screen.getByRole("dialog", { name: "Delete Notes?" })).toHaveTextContent(
    DELETION_IS_RECOVERABLE
  );
});

test("an enabled project document offers recoverable delete", async () => {
  const user = userEvent.setup();
  const projectNotes = { ...notes, issue_key: null, ref_key: "CORE/notes" };
  renderHeader(false, projectNotes, documentToolbar(projectNotes.id, true));

  await user.click(screen.getByRole("button", { name: "Delete" }));
  const dialog = screen.getByRole("dialog", { name: "Delete Notes?" });
  expect(dialog).toHaveTextContent(DELETION_IS_RECOVERABLE);
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
});

test.each([
  { mode: "an explicit false", artifactId: notes.id, enabled: false },
  { mode: "another document's true", artifactId: "previous-artifact", enabled: true },
])("a toolbar with $mode keeps permanent removal", async ({ artifactId, enabled }) => {
  const user = userEvent.setup();
  renderHeader(false, notes, documentToolbar(artifactId, enabled));

  await user.click(screen.getByRole("button", { name: "Delete" }));
  expect(screen.getByRole("dialog", { name: "Delete Notes?" })).toHaveTextContent(
    REMOVAL_IS_PERMANENT
  );
});

test.each([
  { label: "a primary document", shown: artifact },
  { label: "a role document", shown: { ...notes, role: "plan" } },
])("an enabled toolbar cannot offer Delete for $label", ({ shown }) => {
  renderHeader(false, shown, documentToolbar(shown.id, true));

  expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
});

test("an enabled toolbar cannot offer Delete for a session artifact", async () => {
  const session = { ...notes, issue_key: null, project: "", session_id: "session-1" };
  const states = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed("session-1", "Writing agent")])
  );
  const view = renderHeader(false, session, documentToolbar(session.id, true));

  try {
    await screen.findByRole("link", { name: "Writing agent" });
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    states.mockRestore();
  }
});
