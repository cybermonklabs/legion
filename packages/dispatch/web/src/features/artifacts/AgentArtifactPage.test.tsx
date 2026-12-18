import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { AgentArtifactPage } from "./AgentArtifactPage";

test("agent-artifact-page-title: the browser title keeps the artifact name's math as characters", async () => {
  document.title = "Before opening the artifact";
  const artifact: Artifact = {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: null,
    kind: "image",
    name: READING_MATH_LINE,
    primary: false,
    project: "",
    ref_key: "agent/session-1/notes",
    session_id: "session-1",
    slug: "notes",
    versions: [],
  };
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockResolvedValue(artifact);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({
      id: artifact.id,
      kind: "artifact",
      ref: "dispatch://agent/session-1/artifact/notes",
    }),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(
    ["agents"],
    [
      {
        capabilities: [],
        dir: "/workspace",
        host: "host",
        last_activity: null,
        last_seen: 1,
        machine_id: "host",
        open_asks: 0,
        roles: [],
        session_id: "session-1",
        state: "live",
        title: "Planner",
      },
    ]
  );
  const view = render(
    <MemoryRouter initialEntries={["/agents/session-1/artifacts/notes"]}>
      <QueryClientProvider client={client}>
        <AgentArtifactPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByTestId("artifact-header");
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(document.head.querySelector("title")?.textContent).toBe(
      `${READING_MATH_LINE} · Dispatch`
    );
    expect(document.head.querySelector("title [data-math]")).toBeNull();
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getAgentArtifact.mockRestore();
  }
});
