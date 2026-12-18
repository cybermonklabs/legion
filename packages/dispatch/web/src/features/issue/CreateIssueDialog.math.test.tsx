import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { pickNamed } from "../../__tests__/list-picks";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import type { Issue, Project } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { writesOf } from "../writes/write-store";
import { CreateIssueDialog } from "./CreateIssueDialog";

// The dialog's related-item check draws through the shared renderer, whose engine loads lazily.
beforeAll(warmMarkdownRenderer);

const core: Project = {
  created_at: "2026-09-10T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};

// An issue's title is one line its writer types, so the label of the write that makes it holds
// the title as the characters it is: an inline formula keeps its dollars on any Dispatch.
test("write-label: the dialog's new-issue label holds the title as its characters, dollars included", async () => {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const relatedItems = spyOn(api, "relatedItems").mockResolvedValue({
    outcome: "none",
    related: [],
    search: "keywords_only",
  });
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <CreateIssueDialog
            createIssue={() => Promise.withResolvers<Issue>().promise}
            onClose={() => {}}
          />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const project = await screen.findByRole("button", { name: pickNamed("Project") });
    await waitFor(() => expect(project).toHaveAccessibleName("Project CORE · Core"));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste(READING_MATH_LINE);
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(1));
    expect(writesOf(client).rows()[0]?.label).toBe(`New issue “${READING_MATH_LINE}”`);
  } finally {
    view.unmount();
    writesOf(client).clear();
    client.clear();
    listProjects.mockRestore();
    relatedItems.mockRestore();
  }
});
