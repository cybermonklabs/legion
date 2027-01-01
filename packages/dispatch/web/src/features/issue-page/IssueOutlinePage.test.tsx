import { afterEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { KEY } from "../decision-card/decision-fixture";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS } from "./page-words";
import { AppProviders, stubReads } from "./slots/stage-fixtures";

let stubs: { mockRestore(): void }[] = [];

afterEach(() => {
  try {
    cleanup();
  } finally {
    for (const stub of stubs) stub.mockRestore();
    stubs = [];
  }
});

const NOT_LOADED = /^(?:Couldn't load this issue|Issue not found)$/u;

const NOT_REFRESHED = "Could not refresh the issue. Showing what was last loaded.";

function drawPage(): {
  readonly client: DispatchQueryClient;
  readonly failNext: (error: Error) => void;
} {
  let failure: Error | undefined;
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockImplementation(async () => {
      if (failure !== undefined) throw failure;
      return issueDetails();
    }),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: KEY,
      legion_registry: "ok",
      people: [],
    }),
  ];
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <MemoryRouter initialEntries={[presetPath(KEY, "decisions")]}>
      <AppProviders client={client}>
        <IssueOutlinePage />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    client,
    failNext: (error) => {
      failure = error;
    },
  };
}

async function readAgain(client: DispatchQueryClient): Promise<void> {
  const { queryKey } = issueQuery(KEY, true);
  await act(() => client.invalidateQueries({ exact: true, queryKey }));
  await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"));
  await afterFrameAndTasks();
}

test("a later read of the issue that gets no answer keeps the page and the words of an open editor, with the line that the issue was not refreshed", async () => {
  const user = userEvent.setup();
  const { client, failNext } = drawPage();
  await screen.findByRole("heading", { level: 1, name: issueDetails().title });
  await user.click(screen.getByRole("button", { name: CONTROL_LABELS.edit_title }));
  const editor = await screen.findByRole("textbox", { name: "Issue title" });
  await user.clear(editor);
  await user.type(editor, "Words still being written");

  failNext(new TypeError("Failed to fetch"));
  await readAgain(client);

  expect(editor.isConnected, "the failed read took the open editor away").toBe(true);
  expect(editor).toHaveValue("Words still being written");
  expect(screen.queryByText(NOT_LOADED)).toBeNull();
  expect(screen.getByText(NOT_REFRESHED)).toBeVisible();
});

test("a later read of the issue that is refused takes the page away", async () => {
  const { client, failNext } = drawPage();
  const heading = await screen.findByRole("heading", { level: 1, name: issueDetails().title });

  failNext(new ApiError(404, { code: "NOT_FOUND", error: "no such issue" }));
  await readAgain(client);

  expect(heading.isConnected).toBe(false);
  expect(screen.getByText(NOT_LOADED)).toBeVisible();
});
