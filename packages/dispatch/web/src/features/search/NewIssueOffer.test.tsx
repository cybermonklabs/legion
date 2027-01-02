import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { ArtifactUploadResponse, Issue, Message } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { realClock } from "../../__tests__/fake-clock";
import { lateEndings } from "../../__tests__/late-endings";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ShellSearch } from "../shell/ShellDialogs";
import { stoppedWriteNote } from "../writes/keyed-write";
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

const ANSWER_CARD_KEY = userPreferenceStorageKey("alice", "search.answer-card");

interface Stubs {
  readonly createAgentMessage: Mock<typeof api.createAgentMessage>;
  readonly createIssue: Mock<typeof api.createIssue>;
  readonly createMessage: Mock<typeof api.createMessage>;
  readonly createSearchIntakeMessage: Mock<typeof api.createSearchIntakeMessage>;
  readonly patchIssue: Mock<typeof api.patchIssue>;
  readonly newIssueSettings: Mock<typeof api.getNewIssueSettings>;
  readonly queryClient: QueryClient;
  readonly restore: () => void;
  readonly search: Mock<typeof api.search>;
  readonly uploadArtifact: Mock<typeof api.uploadArtifact>;
}

function openBar(settings: { label: string; session: string }, answerCard?: "off" | "on"): Stubs {
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const newIssueSettings = spyOn(api, "getNewIssueSettings").mockResolvedValue(settings);
  const createIssue = spyOn(api, "createIssue").mockResolvedValue(issue("CORE-7"));
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(
    {} as ArtifactUploadResponse
  );
  const patchIssue = spyOn(api, "patchIssue").mockImplementation(async (key, input) => ({
    ...issue(key),
    route: input.search_route ? `session:${input.search_route}` : null,
  }));
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as Message);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue({} as Message);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_change: false,
    model_configured: false,
  });
  const createSearchIntakeMessage = spyOn(api, "createSearchIntakeMessage").mockResolvedValue(
    {} as Message
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (answerCard !== undefined) {
    window.localStorage.setItem(ANSWER_CARD_KEY, answerCard);
    queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
    queryClient.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: "alice",
    });
  }
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/issues"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <ShellSearch onClose={() => {}} open />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    createAgentMessage,
    createIssue,
    createMessage,
    createSearchIntakeMessage,
    newIssueSettings,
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
        createSearchIntakeMessage,
      ]) {
        stub.mockRestore();
      }
      view.unmount();
      queryClient.clear();
      if (answerCard !== undefined) window.localStorage.removeItem(ANSWER_CARD_KEY);
    },
    search,
    uploadArtifact,
  };
}

async function offerFor(user: UserEvent): Promise<HTMLElement> {
  await user.click(screen.getByRole("combobox", { name: "Search" }));
  await user.paste(words);
  return await waitFor(() => screen.getByText(`Make a new issue from “${words}”`));
}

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

test(`Make a new issue from “${words}” hands the focus on at its press`, async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  const answer = Promise.withResolvers<Issue>();
  bar.createIssue.mockImplementation(() => answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await user.click(await offerFor(user));
    await waitFor(() => expect(bar.createIssue).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("option", { name: `Make a new issue from “${words}”` })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Search" }));
    await act(async () => answer.resolve(issue("CORE-7")));
    await waitFor(() => expect(bar.createSearchIntakeMessage).toHaveBeenCalledTimes(1));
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

    await waitFor(() => expect(bar.createSearchIntakeMessage).toHaveBeenCalled());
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
    expect(bar.patchIssue.mock.calls[0]?.[1]).toEqual({ search_route: "sess-1" });
    expect(bar.createSearchIntakeMessage.mock.calls[0]?.[1]).toEqual({
      body: words,
      session: "sess-1",
    });
    expect(bar.createMessage).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
  } finally {
    bar.restore();
  }
});

test("an older API that leaves the Search route unchanged gets no intake", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    bar.patchIssue.mockResolvedValue(issue("CORE-7"));
    await user.click(await offerFor(user));

    await screen.findByText(/CORE-7 is made/);
    expect(bar.patchIssue).toHaveBeenCalledTimes(1);
    expect(bar.createSearchIntakeMessage).not.toHaveBeenCalled();
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE/issues");
  } finally {
    bar.restore();
  }
});

test("does not route or send using a session from an earlier settings response", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  try {
    const offer = await offerFor(user);
    bar.newIssueSettings.mockResolvedValue({ label: "from-the-bar", session: "" });
    await user.click(offer);

    await screen.findByText(/No conversation was started/i);
    expect(bar.createIssue).toHaveBeenCalledTimes(1);
    expect(bar.uploadArtifact).toHaveBeenCalledTimes(1);
    expect(bar.patchIssue).not.toHaveBeenCalled();
    expect(bar.createMessage).not.toHaveBeenCalled();
    expect(bar.createSearchIntakeMessage).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a search intake delivery that the relay suppresses does not open a conversation", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "", session: "sess-1" });
  try {
    bar.createSearchIntakeMessage.mockResolvedValue({
      deliveries: [{ state: "failed" }],
    } as Message);
    await user.click(await offerFor(user));

    await screen.findByText(/No conversation was started/i);
    expect(bar.createIssue).toHaveBeenCalledTimes(1);
    expect(bar.createMessage).not.toHaveBeenCalled();
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE/issues");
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
    expect(bar.createSearchIntakeMessage).not.toHaveBeenCalled();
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

test("an offer that a refused create brings back is not marked, so Enter does not press it again", async () => {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" });
  const answer = Promise.withResolvers<Issue>();
  bar.createIssue.mockImplementation(() => answer.promise);
  try {
    await offerFor(user);
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveAttribute(
      "aria-activedescendant",
      screen.getByRole("option", { name: `Make a new issue from “${words}”` }).id
    );
    await user.keyboard("{Enter}");
    await waitFor(() => expect(bar.createIssue).toHaveBeenCalledTimes(1));
    expect(screen.queryByText(`Make a new issue from “${words}”`)).toBeNull();

    await act(async () =>
      answer.reject(new ApiError(400, { code: "ISSUE_INPUT", error: "the title was refused" }))
    );
    await waitFor(() => screen.getByText(`Make a new issue from “${words}”`));
    expect(input).not.toHaveAttribute("aria-activedescendant");
    await user.keyboard("{Enter}");
    expect(bar.createIssue).toHaveBeenCalledTimes(1);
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
    expect(bar.createSearchIntakeMessage).not.toHaveBeenCalled();
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE/issues");

    expect(screen.queryByText(`Make a new issue from “${words}”`)).toBeNull();
    await user.click(screen.getByText("Open CORE-7"));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
    expect(bar.createIssue).toHaveBeenCalledTimes(1);
  } finally {
    bar.restore();
  }
});

test.each(lateEndings)(
  "a create %s says it may have been made, not that it could not be",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const bar = openBar({ label: "from-the-bar", session: "sess-1" });
    try {
      bar.createIssue.mockRejectedValue(
        new NetworkError("/api/v1/issues", new TypeError("Failed to fetch"))
      );
      const row = await offerFor(user);
      jest.useFakeTimers();
      await userOnFakeClock().click(row);
      await end(bar.queryClient, bar.createIssue);
      expect(screen.getByTestId("search-new-issue-said").textContent).toBe(
        stoppedWriteNote("the new issue", "made", {
          anew: "Pressing Make a new issue again sends it as a new create.",
          stopped,
        })
      );
    } finally {
      realClock();
      bar.restore();
    }
  }
);

test.each(lateEndings)(
  "a write onto the issue %s says it may have landed, not that it was refused",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const bar = openBar({ label: "from-the-bar", session: "sess-1" });
    try {
      bar.uploadArtifact.mockRejectedValue(
        new NetworkError("/api/v1/issues/CORE-7/artifacts", new TypeError("Failed to fetch"))
      );
      const row = await offerFor(user);
      jest.useFakeTimers();
      await userOnFakeClock().click(row);
      await end(bar.queryClient, bar.uploadArtifact);
      expect(screen.getByTestId("search-new-issue-said").textContent).toBe(
        `CORE-7 is made. ${stoppedWriteNote("its first criterion", "made", {
          anew: "Nothing here makes it again: open CORE-7 to see whether it was.",
          stopped,
        })}`
      );
      expect(bar.patchIssue).not.toHaveBeenCalled();
    } finally {
      realClock();
      bar.restore();
    }
  }
);

async function fileUnderThePreview(answerCard: "off" | "on") {
  const user = userEvent.setup();
  const bar = openBar({ label: "from-the-bar", session: "sess-1" }, answerCard);
  try {
    await user.click(await offerFor(user));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
    return {
      agentMessages: bar.createAgentMessage.mock.calls.length,
      created: bar.createIssue.mock.calls.map((call) => call[0]),
      criteria: bar.uploadArtifact.mock.calls.map((call) => [call[0], call[1]]),
      intakes: bar.createSearchIntakeMessage.mock.calls.map((call) => [call[0], call[1]]),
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
  messages: [],
  created: [{ labels: ["from-the-bar"], project: "CORE", title: words }],
  criteria: [
    [{ issue: "CORE-7" }, { content: `:::check{}\n${words}\n:::\n`, name: "verification.md" }],
  ],
  routes: [["CORE-7", { search_route: "sess-1" }]],
};

test("with the answer card preview off, a new issue from the bar gets its route and the words as its Search intake message, never an ordinary message", async () => {
  expect(await fileUnderThePreview("off")).toEqual({
    ...filedAlike,
    intakes: [["CORE-7", { body: words, session: "sess-1" }]],
    said: "CORE-7 is made, and its first message went to the session sess-1.",
  });
});

test("with the answer card preview on, a new issue from the bar gets its route and no first message", async () => {
  expect(await fileUnderThePreview("on")).toEqual({
    ...filedAlike,
    intakes: [],
    said: "CORE-7 is made and routed to the session sess-1.",
  });
});
