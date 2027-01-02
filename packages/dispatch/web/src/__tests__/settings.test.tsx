import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CreatedProject, Project } from "@legion/contracts";
import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../api/client";
import { App } from "../app";
import "../features/settings/SettingsPage";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { keyedAttempt } from "./keyed-attempt";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

// If this test fails because it is brittle, delete it.
test("a human creates a project from Settings and it appears in the list of projects", async () => {
  const user = userEvent.setup();
  const core: Project = {
    created_at: "2026-09-01T00:00:00Z",
    key: "CORE",
    name: "Core",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  };
  const listed: Project = {
    created_at: "2026-09-10T00:00:00Z",
    key: "QA",
    name: "Quality",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  };
  const created: CreatedProject = { ...listed, default_assignee: "alice" };
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const getPushPublicKey = spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const listDefaults = spyOn(api, "listProjectDefaultAssignees")
    .mockResolvedValueOnce([{ assignee: "alice", project: "CORE" }])
    .mockResolvedValue([
      { assignee: "alice", project: "CORE" },
      { assignee: "alice", project: "QA" },
    ]);
  const listProjects = spyOn(api, "listProjects")
    .mockResolvedValueOnce([core])
    .mockResolvedValueOnce([core, listed]);
  const createProject = spyOn(api, "createProject").mockResolvedValue(created);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <MemoryRouter initialEntries={["/settings"]}>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </MemoryRouter>
    );

    expect(await screen.findByRole("cell", { name: "CORE" })).toBeDefined();
    await user.click(screen.getByLabelText("Key"));
    await user.paste("qa");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Quality");
    expect(screen.getByLabelText("Name")).toHaveProperty("maxLength", PROJECT_NAME_MAX);
    expect(screen.getByLabelText("Default assignee").textContent).toBe("alice");
    await user.click(screen.getByRole("button", { name: "New project" }));

    await waitFor(() =>
      expect(createProject).toHaveBeenLastCalledWith(
        { default_assignee: "alice", key: "QA", name: "Quality" },
        keyedAttempt
      )
    );
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("cell", { name: "QA" })).toBeDefined();
    const qa = within(await screen.findByRole("row", { name: /QA/ }));
    expect(await qa.findByRole("cell", { name: "alice" })).toBeDefined();
    expect(listDefaults).toHaveBeenCalledTimes(2);
    expect(screen.getByLabelText("Key")).toHaveProperty("value", "");
  } finally {
    cleanup();
    queryClient.clear();
    whoAmI.mockRestore();
    listIssues.mockRestore();
    getPushPublicKey.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listAgentTokens.mockRestore();
    getCredentialPending.mockRestore();
    getCredentialCapabilities.mockRestore();
    listDefaults.mockRestore();
    listProjects.mockRestore();
    createProject.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("creating a project with a taken key shows the server's error inline", async () => {
  const user = userEvent.setup();
  const core: Project = {
    created_at: "2026-09-01T00:00:00Z",
    key: "CORE",
    name: "Core",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  };
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const getPushPublicKey = spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const createProject = spyOn(api, "createProject").mockRejectedValue(
    new ApiError(409, { code: "PROJECT_EXISTS", error: "a project with this key already exists" })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <MemoryRouter initialEntries={["/settings"]}>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </MemoryRouter>
    );

    expect(await screen.findByRole("cell", { name: "CORE" })).toBeDefined();
    await user.click(screen.getByLabelText("Key"));
    await user.paste("CORE");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Core Again");
    await user.click(screen.getByRole("button", { name: "New project" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "a project with this key already exists"
    );
  } finally {
    cleanup();
    queryClient.clear();
    whoAmI.mockRestore();
    listIssues.mockRestore();
    getPushPublicKey.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listAgentTokens.mockRestore();
    getCredentialPending.mockRestore();
    getCredentialCapabilities.mockRestore();
    listDefaults.mockRestore();
    listProjects.mockRestore();
    createProject.mockRestore();
  }
});
