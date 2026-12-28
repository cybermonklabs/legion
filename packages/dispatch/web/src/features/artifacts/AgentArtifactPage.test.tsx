import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { noAnswer } from "../../__tests__/kept-page";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { ArtifactWithTrees } from "../../api/types";
import { AgentArtifactPage } from "./AgentArtifactPage";

const artifact: ArtifactWithTrees = {
  created_at: "2026-12-01T00:00:00Z",
  created_by: { id: "ses-1", kind: "session" },
  id: "artifact-1",
  issue_key: null,
  kind: "image",
  name: "shot.png",
  primary: false,
  project: "",
  ref_key: "agent/ses-1/shot-png",
  session_id: "ses-1",
  slug: "shot-png",
  versions: [],
};

test("a refused read takes the artifact, and its name off the tab, until a read succeeds, and a read with no answer keeps both", async () => {
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockResolvedValue(artifact);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "artifact-1", kind: "artifact" }),
  });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/agents/ses-1/artifacts/shot-png"]}>
      <QueryClientProvider client={queryClient}>
        <AgentArtifactPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const drawn = () => screen.queryByRole("heading", { name: "shot.png" });
  const readAgain = () =>
    act(() => queryClient.refetchQueries({ queryKey: ["agent-artifacts", "ses-1", "shot-png"] }));

  try {
    await waitFor(() => expect(document.title).toBe("shot.png · Dispatch"));
    expect(drawn()).not.toBeNull();

    getAgentArtifact.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await readAgain();
    expect(document.title).toBe("Dispatch");
    expect(drawn()).toBeNull();

    getAgentArtifact.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Dispatch");

    getAgentArtifact.mockResolvedValue(artifact);
    await readAgain();
    expect(document.title).toBe("shot.png · Dispatch");

    getAgentArtifact.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("shot.png · Dispatch");
    expect(drawn()).not.toBeNull();
    expect(
      screen.getByText("Could not refresh this artifact. Showing what was last loaded.")
    ).toBeInTheDocument();
  } finally {
    view.unmount();
    queryClient.clear();
    getReferences.mockRestore();
    getAgentArtifact.mockRestore();
  }
});
