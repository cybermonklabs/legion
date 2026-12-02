import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { DeletedDocument } from "./DeletedDocument";

function makeArtifact(overrides: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-11-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    deleted_at: "2026-12-01T10:00:00Z",
    deleted_by: { id: "bob", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "file",
    name: "archive.tar.gz",
    primary: false,
    project: "CORE",
    ref_key: "CORE-1/archive-tar-gz",
    session_id: null,
    slug: "archive-tar-gz",
    versions: [],
    ...overrides,
  };
}

function renderDeleted(artifact: Artifact) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DeletedDocument artifact={artifact} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

test("a deleted file shows its name, who deleted it and when, and offers no Restore", () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderDeleted(makeArtifact({ kind: "file", name: "archive.tar.gz" }));

  try {
    const page = screen.getByRole("region", { name: "archive.tar.gz" });
    expect(page.textContent).toContain("archive.tar.gz was deleted by bob at ");
    expect(within(page).getByText((_, element) => element?.tagName === "TIME")).toHaveAttribute(
      "datetime",
      "2026-12-01T10:00:00Z"
    );
    expect(within(page).queryByRole("button", { name: "Restore" })).toBeNull();
  } finally {
    view.unmount();
    view.queryClient.clear();
    listAgents.mockRestore();
  }
});

test("a deleted image shows the same file text and offers no Restore", () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderDeleted(
    makeArtifact({ kind: "image", name: "diagram.png", slug: "diagram-png" })
  );

  try {
    const page = screen.getByRole("region", { name: "diagram.png" });
    expect(page.textContent).toContain("diagram.png was deleted by bob at ");
    expect(within(page).queryByRole("button", { name: "Restore" })).toBeNull();
  } finally {
    view.unmount();
    view.queryClient.clear();
    listAgents.mockRestore();
  }
});

test("a deleted document keeps its original text and Restore button unchanged", () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderDeleted(makeArtifact({ kind: "doc", name: "Notes.md", slug: "notes-md" }));

  try {
    const page = screen.getByRole("region", { name: "Notes.md" });
    expect(page.textContent).toContain("Deleted by bob at ");
    expect(page.textContent).not.toContain("Notes.md was deleted");
    expect(within(page).getByRole("button", { name: "Restore" })).not.toBeNull();
  } finally {
    view.unmount();
    view.queryClient.clear();
    listAgents.mockRestore();
  }
});
