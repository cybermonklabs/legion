import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { realClock } from "../../__tests__/fake-clock";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { ArtifactUploadResponse, Issue, Message } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { stoppedWriteNote } from "../writes/keyed-write";
import { SearchPalette } from "./SearchPalette";
import { searchAnswer } from "./search-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const words = "the sextant rota is nowhere written down";

function theMadeIssue() {
  return searchAnswer([
    {
      href: "/issues/CORE-7",
      id: "CORE-7",
      kind: "issue",
      owner: { key: "CORE-7", kind: "issue", status: "todo", title: words },
      rank: 1,
      snippet: words,
    },
  ]);
}

function issue(key: string): Issue {
  return {
    closed_at: null,
    created_at: "2026-11-06T00:00:00Z",
    external_links: [],
    key,
    labels: [],
    pinned: false,
    priority: null,
    project: "CORE",
    rank: "a",
    route: null,
    status: "triage",
    title: words,
    updated_at: "2026-11-06T00:00:00Z",
  } as unknown as Issue;
}

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return <output data-testid="current-route">{location.pathname}</output>;
}

interface Stubs {
  readonly createAgentMessage: Mock<typeof api.createAgentMessage>;
  readonly createIssue: Mock<typeof api.createIssue>;
  readonly createMessage: Mock<typeof api.createMessage>;
  readonly patchIssue: Mock<typeof api.patchIssue>;
  readonly queryClient: QueryClient;
  readonly restore: () => void;
  readonly search: Mock<typeof api.search>;
  readonly uploadArtifact: Mock<typeof api.uploadArtifact>;
}

function openBar(settings: { label: string; session: string }): Stubs {
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const newIssueSettings = spyOn(api, "getNewIssueSettings").mockResolvedValue(settings);
  const createIssue = spyOn(api, "createIssue").mockResolvedValue(issue("CORE-7"));
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(
    {} as ArtifactUploadResponse
  );
  const patchIssue = spyOn(api, "patchIssue").mockResolvedValue(issue("CORE-7"));
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as Message);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue({} as Message);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: false,
    model_configured: false,
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/issues"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <SearchPalette onClose={() => {}} open />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    createAgentMessage,
    createIssue,
    createMessage,
    patchIssue,
    queryClient,
    restore: () => {
      for (const stub of [
        search,
        newIssueSettings,
        createIssue,
        uploadArtifact,
        patchIssue,
        createMessage,
        createAgentMessage,
        capability,
      ]) {
        stub.mockRestore();
      }
      view.unmount();
      queryClient.clear();
    },
    search,
    uploadArtifact,
  };
}

async function offerFor(user: UserEvent): Promise<HTMLElement> {
  await user.click(screen.getByRole("combobox", { name: "Search" }));
  await user.paste(words);
  await waitFor(() => expect(screen.getByText(/^No results for/u)).toBeTruthy());
  return screen.getByRole("option", { name: `File as a new issue in CORE: ${words}` });
}

test("a question that matched nothing keeps File below, unchosen, and Enter files nothing", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    await user.click(screen.getByRole("combobox", { name: "Search" }));
    await user.paste("which evals are in this project");
    await waitFor(() => expect(screen.getByText(/^No results for/u)).toBeTruthy());
    const file = screen.getByRole("option", { name: /^File as a new issue/u });
    expect(file.getAttribute("aria-selected")).toBe("false");
    await user.keyboard("{Enter}");
    expect(bar.createIssue).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("offers words that matched nothing as a new issue and writes nothing until it is pressed", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    await offerFor(user);
    expect(bar.createIssue).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("Ctrl+Enter, Cmd+Enter, a Ctrl+click and a Cmd+click on File as a new issue file nothing and open no tab, and Enter files it", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  const open = spyOn(window, "open").mockImplementation(() => null);
  try {
    const row = await offerFor(user);
    const box = screen.getByRole("combobox", { name: "Search" });
    await user.keyboard("{ArrowDown}");
    expect(box.getAttribute("aria-activedescendant")).toBe(row.id);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Meta>}{Enter}{/Meta}");
    for (const key of ["Control", "Meta"]) {
      await user.keyboard(`{${key}>}`);
      await user.click(row);
      await user.keyboard(`{/${key}}`);
    }
    const pause = Promise.withResolvers<void>();
    setTimeout(pause.resolve, 50);
    await act(() => pause.promise);
    expect(bar.createIssue).not.toHaveBeenCalled();
    expect(open).not.toHaveBeenCalled();
    expect(box.getAttribute("aria-activedescendant")).toBe(row.id);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(bar.createIssue).toHaveBeenCalledTimes(1));
  } finally {
    open.mockRestore();
    bar.restore();
  }
});

test(`File as a new issue in CORE: ${words} hands the focus on at its press`, async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  const answer = Promise.withResolvers<Issue>();
  bar.createIssue.mockImplementation(() => answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await user.click(await offerFor(user));
    await waitFor(() => expect(bar.createIssue).toHaveBeenCalledTimes(1));
    expect(
      screen.queryByRole("option", { name: `File as a new issue in CORE: ${words}` })
    ).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Search" }));
    await act(async () => answer.resolve(issue("CORE-7")));
    await waitFor(() => expect(bar.patchIssue).toHaveBeenCalledTimes(1));
  } finally {
    stopFixup();
    bar.restore();
  }
});

test("accepting writes the words as the issue's first criterion, labels it, routes it and opens it", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    await user.click(await offerFor(user));

    await waitFor(() => expect(bar.patchIssue).toHaveBeenCalled());
    expect(bar.createIssue.mock.calls[0]?.[0]).toEqual({
      labels: ["from-the-bar"],
      project: "CORE",
      title: words,
    });
    expect(bar.uploadArtifact.mock.calls[0]?.[0]).toEqual({ issue: "CORE-7" });
    expect(bar.uploadArtifact.mock.calls[0]?.[1]).toEqual({
      content: `:::check{}\n${words}\n:::\n`,
      name: "verification.md",
    });
    expect(bar.patchIssue.mock.calls[0]?.[1]).toEqual({ route: "session:sess-1" });
    expect(
      bar.createMessage,
      "the first message a new issue no longer writes"
    ).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
  } finally {
    bar.restore();
  }
});

test("words of several lines file their first line as the title and the other lines as the spec", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "", session: "" });
  const lines = "  Fix the export\nIt drops the header row.\n\nSee CORE-3.  ";
  try {
    await user.click(screen.getByRole("combobox", { name: "Search" }));
    await user.paste(lines);
    await user.click(
      await waitFor(() =>
        screen.getByRole("option", { name: /^File as a new issue in CORE: Fix the export/ })
      )
    );
    await waitFor(() => expect(bar.createIssue).toHaveBeenCalledTimes(1));
    expect(bar.createIssue.mock.calls[0]?.[0]).toEqual({
      project: "CORE",
      spec: "It drops the header row.\n\nSee CORE-3.",
      title: "Fix the export",
    });
  } finally {
    bar.restore();
  }
});

test("with no session configured it makes the issue and says no conversation was started", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "" });
  try {
    await user.click(await offerFor(user));

    await waitFor(() =>
      expect(screen.getByTestId("search-new-issue-said").textContent).toContain(
        "No conversation was started"
      )
    );
    expect(screen.getByTestId("search-new-issue-said").textContent).toContain("CORE-7 is made");
    expect(bar.patchIssue).not.toHaveBeenCalled();
    expect(bar.createMessage).not.toHaveBeenCalled();
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE/issues");
    await user.click(screen.getByText("Open CORE-7"));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
  } finally {
    bar.restore();
  }
});

test("the search catching up withdraws the row and leaves the line about the press", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "" });
  try {
    await user.click(await offerFor(user));
    await waitFor(() => expect(screen.getByText("Open CORE-7")).toBeDefined());

    bar.search.mockResolvedValue(theMadeIssue());
    await act(async () => {
      await bar.queryClient.refetchQueries();
    });

    await waitFor(() => expect(screen.queryByText("Open CORE-7")).toBeNull());
    expect(screen.getByTestId("search-new-issue-said").textContent).toContain(
      "CORE-7 is made. No conversation was started"
    );
  } finally {
    bar.restore();
  }
});

test("a write refused after the create reports the issue as made and offers to create no more", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    bar.uploadArtifact.mockRejectedValue(
      new ApiError(400, { code: "ARTIFACT_INPUT", error: "the document was refused" })
    );
    await user.click(await offerFor(user));

    await waitFor(() =>
      expect(screen.getByTestId("search-new-issue-said").textContent).toBe(
        "CORE-7 is made; its first criterion was refused: the document was refused"
      )
    );
    expect(bar.patchIssue).not.toHaveBeenCalled();
    expect(bar.createMessage).not.toHaveBeenCalled();
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE/issues");

    expect(
      screen.queryByRole("option", { name: `File as a new issue in CORE: ${words}` })
    ).toBeNull();
    await user.click(screen.getByText("Open CORE-7"));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
    expect(bar.createIssue).toHaveBeenCalledTimes(1);
  } finally {
    bar.restore();
  }
});

test("a create the person stopped says it may have been made, not that it could not be", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    bar.createIssue.mockRejectedValue(
      new NetworkError("/api/v1/issues", new TypeError("Failed to fetch"))
    );
    const row = await offerFor(user);
    jest.useFakeTimers();
    await userOnFakeClock().click(row);
    await stopTheLateWrite(bar.queryClient);
    expect(screen.getByTestId("search-new-issue-said").textContent).toBe(
      stoppedWriteNote("the new issue", "made", {
        anew: "Pressing File as a new issue again sends it as a new create.",
      })
    );
  } finally {
    realClock();
    bar.restore();
  }
});

test("a write onto the issue the person stopped says it may have landed, not that it was refused", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    bar.uploadArtifact.mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-7/artifacts", new TypeError("Failed to fetch"))
    );
    const row = await offerFor(user);
    jest.useFakeTimers();
    await userOnFakeClock().click(row);
    await stopTheLateWrite(bar.queryClient);
    expect(screen.getByTestId("search-new-issue-said").textContent).toBe(
      `CORE-7 is made. ${stoppedWriteNote("its first criterion", "made", {
        anew: "Nothing here makes it again: open CORE-7 to see whether it was.",
      })}`
    );
    expect(bar.patchIssue).not.toHaveBeenCalled();
  } finally {
    realClock();
    bar.restore();
  }
});

async function fileFromTheBar() {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    await user.click(await offerFor(user));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
    return {
      agentMessages: bar.createAgentMessage.mock.calls.length,
      created: bar.createIssue.mock.calls.map((call) => call[0]),
      criteria: bar.uploadArtifact.mock.calls.map((call) => [call[0], call[1]]),
      messages: bar.createMessage.mock.calls.map((call) => [call[0], call[1]]),
      routes: bar.patchIssue.mock.calls.map((call) => [call[0], call[1]]),
      said: screen.getByTestId("search-new-issue-said").textContent,
    };
  } finally {
    bar.restore();
  }
}

const filedAlike = {
  agentMessages: 0,
  created: [{ labels: ["from-the-bar"], project: "CORE", title: words }],
  criteria: [
    [{ issue: "CORE-7" }, { content: `:::check{}\n${words}\n:::\n`, name: "verification.md" }],
  ],
  routes: [["CORE-7", { route: "session:sess-1" }]],
};

test("a new issue from the bar gets its route and no first message", async () => {
  expect(await fileFromTheBar()).toEqual({
    ...filedAlike,
    messages: [],
    said: "CORE-7 is made and routed to the session sess-1.",
  });
});
