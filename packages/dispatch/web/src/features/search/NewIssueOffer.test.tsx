<<<<<<< HEAD
import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { ArtifactUploadResponse, CommentWithTrees, Issue } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { ArtifactUploadResponse, Issue, Message } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
=======
import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { screen } from "@testing-library/react";

>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { realClock } from "../../__tests__/fake-clock";
<<<<<<< HEAD
import { lateEndings } from "../../__tests__/late-endings";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { lateEndings } from "../../__tests__/late-endings";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
=======
import { ApiError, api } from "../../api/client";
import { keptFiling, resetFiling } from "../going/page/filing-store";
import { panelState, resetPanel } from "../going/panel/panel-store";
import {
  type Bar,
  flush,
  give,
  openBar,
  runOf,
  showPlan,
  startKeys,
  typeWords,
} from "../going/plan-card/plan-bar-fixture";
import { changePlan, planRow } from "../going/plan-card/plan-fixture";
import { resetKeptRun } from "../going/plan-card/run-store";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { warmMarkdownRenderer } from "../refs/markdown-engine";
<<<<<<< HEAD
import { ShellSearch } from "../shell/ShellDialogs";
import { stoppedWriteNote } from "../writes/keyed-write";
import { searchAnswer } from "./search-fixture";
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { KeymapProvider } from "../shell/KeymapProvider";
import { ShellSearch } from "../shell/ShellDialogs";
import { stoppedWriteNote } from "../writes/keyed-write";
import { searchAnswer } from "./search-fixture";
=======
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
  resetPanel();
  resetFiling();
});

const words = "the sextant rota is nowhere written down";

const FILE_ROW = `File as a new issue in DEMO: ${words}`;

const filing = changePlan(
  [
    {
      ...planRow(0, {
        after: { title: "Write down the sextant rota" },
        class: "create_plain",
        created: "DEMO-31",
        issue: undefined,
        item: "DEMO",
        state: "done",
      }),
    },
<<<<<<< HEAD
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
  readonly createDirectPost: Mock<typeof api.createDirectPost>;
  readonly createIssue: Mock<typeof api.createIssue>;
  readonly createComment: Mock<typeof api.createComment>;
  readonly patchIssue: Mock<typeof api.patchIssue>;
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
  const patchIssue = spyOn(api, "patchIssue").mockResolvedValue(issue("CORE-7"));
  const createComment = spyOn(api, "createComment").mockResolvedValue({} as CommentWithTrees);
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue({} as CommentWithTrees);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_change: false,
    model_configured: false,
  });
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
    createComment,
    createDirectPost,
    createIssue,
    patchIssue,
    queryClient,
    restore: () => {
      for (const stub of [
        search,
        newIssueSettings,
        createIssue,
        uploadArtifact,
        patchIssue,
        createComment,
        createDirectPost,
        capability,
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
    await waitFor(() => expect(bar.createComment).toHaveBeenCalledTimes(1));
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

    await waitFor(() => expect(bar.createComment).toHaveBeenCalled());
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
    expect(bar.createComment.mock.calls[0]?.[1]).toEqual({
      body: words,
      delivery: "aside",
      mentions: [{ target: "session:sess-1" }],
    });
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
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
    expect(bar.createComment).not.toHaveBeenCalled();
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
    expect(bar.createComment).not.toHaveBeenCalled();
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
      agentMessages: bar.createDirectPost.mock.calls.length,
      created: bar.createIssue.mock.calls.map((call) => call[0]),
      criteria: bar.uploadArtifact.mock.calls.map((call) => [call[0], call[1]]),
      messages: bar.createComment.mock.calls.map((call) => [call[0], call[1]]),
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
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
  readonly patchIssue: Mock<typeof api.patchIssue>;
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
  const patchIssue = spyOn(api, "patchIssue").mockResolvedValue(issue("CORE-7"));
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as Message);
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue({} as Message);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_change: false,
    model_configured: false,
  });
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
    await waitFor(() => expect(bar.createMessage).toHaveBeenCalledTimes(1));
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

    await waitFor(() => expect(bar.createMessage).toHaveBeenCalled());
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
    expect(bar.createMessage.mock.calls[0]?.[1]).toEqual({
      body: words,
      delivery: "aside",
      target: "session:sess-1",
    });
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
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
=======
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  ],
  { state: "done" }
);

<<<<<<< HEAD
test("with the answer card preview off, a new issue from the bar gets its route and the words as its first message, as on main", async () => {
  expect(await fileUnderThePreview("off")).toEqual({
    ...filedAlike,
    messages: [
      ["CORE-7", { body: words, delivery: "aside", mentions: [{ target: "session:sess-1" }] }],
    ],
    said: "CORE-7 is made, and its first message went to the session sess-1.",
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
test("with the answer card preview off, a new issue from the bar gets its route and the words as its first message, as on main", async () => {
  expect(await fileUnderThePreview("off")).toEqual({
    ...filedAlike,
    messages: [["CORE-7", { body: words, delivery: "aside", target: "session:sess-1" }]],
    said: "CORE-7 is made, and its first message went to the session sess-1.",
=======
async function pressFile(bar: Bar): Promise<void> {
  await typeWords(bar, words);
  await bar.user.click(await screen.findByRole("option", { name: FILE_ROW }));
  await flush();
}

async function fileIt(bar: Bar, end: Record<string, unknown> = {}): Promise<void> {
  await pressFile(bar);
  bar.runs.set("run-1", {
    ...runOf(bar, "run-1"),
    issues: ["DEMO-31"],
    plan: filing,
    state: "done",
    undoable: true,
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  });
  await give(bar, "run-1", "end", { state: "done", ...end });
}

function said(): string {
  return screen.getByTestId("search-new-issue-said").textContent ?? "";
}

test("words that match nothing are offered as a new issue, and pressing the row files it as one run and writes no issue from the page", async () => {
  const bar = openBar();
  const createIssue = spyOn(api, "createIssue");
  const uploadArtifact = spyOn(api, "uploadArtifact");
  const createMessage = spyOn(api, "createMessage");

  try {
    await pressFile(bar);
    const started = bar.sent.filter((one) => one.path === "/api/v2/going-runs");
    expect(started).toHaveLength(1);
    expect(started[0]?.body).toMatchObject({ kind: "new_issue", line: "file", words });
    expect(createIssue).not.toHaveBeenCalled();
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(createMessage).not.toHaveBeenCalled();
  } finally {
    for (const spy of [createIssue, uploadArtifact, createMessage]) spy.mockRestore();
    bar.restore();
  }
});

test("Ctrl+Enter, Cmd+Enter, a Ctrl+click and a Cmd+click on File as a new issue file nothing and open no tab, and Enter files it", async () => {
  const bar = openBar();
  const open = spyOn(window, "open").mockImplementation(() => null);
  const started = () => bar.sent.filter((one) => one.path === "/api/v2/going-runs");

  try {
    await typeWords(bar, words);
    const row = await screen.findByRole("option", { name: FILE_ROW });
    const box = screen.getByRole("combobox", { name: "Search" });
    await bar.user.keyboard("{ArrowDown}");
    expect(box.getAttribute("aria-activedescendant")).toBe(row.id);
    await bar.user.keyboard("{Control>}{Enter}{/Control}");
    await bar.user.keyboard("{Meta>}{Enter}{/Meta}");
    for (const key of ["Control", "Meta"]) {
      await bar.user.keyboard(`{${key}>}`);
      await bar.user.click(row);
      await bar.user.keyboard(`{/${key}}`);
    }
    await flush();
    expect(started()).toHaveLength(0);
    expect(open).not.toHaveBeenCalled();
    expect(box.getAttribute("aria-activedescendant")).toBe(row.id);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started()).toHaveLength(1);
  } finally {
    open.mockRestore();
    bar.restore();
  }
});

test("once the issue is filed, the bar closes and hands the filing to the page's notice, and the page stays where it was", async () => {
  const bar = openBar();

  try {
    await fileIt(bar);
    expect(bar.onClose).toHaveBeenCalled();
    expect(keptFiling()).toMatchObject({ project: "DEMO", run: "run-1", words });
    expect(screen.queryByTestId("search-new-issue-said")).toBeNull();
    expect(screen.queryByRole("option", { name: "Open DEMO-31" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("while it files, the File row turns into Filing in its project with a spinner, Enter does nothing, and nothing else changes", async () => {
  const bar = openBar();

  try {
    await typeWords(bar, words);
    const before = screen.getAllByRole("option").map((one) => one.id);
    await bar.user.click(await screen.findByRole("option", { name: FILE_ROW }));
    await flush();
    const row = screen.getByRole("option", { name: "Filing in DEMO…" });
    expect(row.id).toBe("search-option-new-issue");
    expect(row.querySelector("[aria-busy='true']")).not.toBeNull();
    expect(screen.getAllByRole("option").map((one) => one.id)).toEqual(before);
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.queryByTestId("search-new-issue-said")).toBeNull();
    const box = screen.getByRole("combobox", { name: "Search" });
    for (let step = 0; step < 6 && box.getAttribute("aria-activedescendant") !== row.id; step++) {
      await bar.user.keyboard("{ArrowDown}");
    }
    expect(screen.getByTestId("search-keyboard-hints").textContent?.startsWith("↵")).toBe(false);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(1);
    expect(bar.onClose).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("while the run still writes the issue's other values, the row says it is filing and the bar stays open", async () => {
  const bar = openBar();

  try {
    await pressFile(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      issues: ["DEMO-31"],
      plan: filing,
      state: "working",
    });
    await give(bar, "run-1", "row", {});
    expect(screen.getByRole("option", { name: "Filing in DEMO…" })).toBeTruthy();
    expect(bar.onClose).not.toHaveBeenCalled();
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "done", undoable: true });
    await give(bar, "run-1", "end", { state: "done" });
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a create that copies an issue says why it filed nothing, links the copied issue, and offers no Undo", async () => {
  const bar = openBar();
  const copied = "possible duplicate of DEMO-7: Write down the sextant rota";

  try {
    await pressFile(bar);
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        [
          {
            ...planRow(0, {
              after: { title: "Write down the sextant rota" },
              class: "create_plain",
              issue: undefined,
              item: "DEMO",
              reason: copied,
              state: "failed",
            }),
          },
        ],
        { state: "done" }
      ),
      state: "failed",
      stop_reason: "CALL_REFUSED: Dispatch refused a call this run made",
    });
    await give(bar, "run-1", "end", {
      reason: "CALL_REFUSED: Dispatch refused a call this run made",
      state: "failed",
    });
    expect(said()).toBe(`Dispatch filed no issue: ${copied}`);
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    expect(bar.onClose).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
    expect(screen.queryByRole("option", { name: /^Open / })).toBeNull();
    const link = screen.getByRole("link", { name: "DEMO-7" });
    expect(link.getAttribute("href")).toBe("/issues/DEMO-7");
    await bar.user.click(link);
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a run that plans no issue says why from its end, and offers no Undo", async () => {
  const bar = openBar();
  const refused = "CALL_REFUSED: Dispatch refused a call this run made";

  try {
    await pressFile(bar);
    bar.runs.set("run-1", { ...runOf(bar, "run-1"), state: "failed", stop_reason: refused });
    await give(bar, "run-1", "end", { reason: refused, state: "failed" });
    expect(said()).toBe(`Dispatch filed no issue: ${refused}`);
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a filing whose run waits with a plan says that nothing is filed yet, and opens the plan at the side", async () => {
  const bar = openBar();
  const keyboard = [0, 1, 2].map((row) =>
    planRow(row, {
      after: { title: `Keyboard: move a card, part ${row + 1}` },
      class: "create_plain",
      issue: undefined,
      item: "DEMO",
      state: "waiting",
    })
  );

  try {
    await pressFile(bar);
    await showPlan(bar, changePlan(keyboard, { state: "waiting" }));
    expect(said()).toBe("Nothing is filed yet: a plan of 3 changes waits for your approval.");
    expect(screen.queryByText("Making the issue…")).toBeNull();
    await bar.user.click(screen.getByRole("button", { name: "Open the plan" }));
    await flush();
    expect(panelState().taking).toMatchObject({ kind: "run", run: { id: "run-1" } });
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("a refused start says the issue could not be made and leaves the row to press again", async () => {
  const bar = openBar();
  const start = bar.answers.get("POST /api/v2/going-runs");
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new ApiError(429, { code: "GOING_RUNS_BUSY", error: "too many runs at once" });
  });

  try {
    await pressFile(bar);
    expect(said()).toContain("Could not make the issue. Too many runs at once.");
    expect(screen.getByRole("option", { name: FILE_ROW })).toBeTruthy();
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    expect(screen.getByRole("option", { name: "Filing in DEMO…" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a start whose answer is lost says the issue may have been made, and Try again sends the same key", async () => {
  const bar = openBar();
  const start = bar.answers.get("POST /api/v2/going-runs");
  bar.answers.set("POST /api/v2/going-runs", () => {
    throw new TypeError("the connection was lost");
  });
  try {
    await pressFile(bar);
    expect(said()).toContain("The issue may have been made");
    if (start !== undefined) bar.answers.set("POST /api/v2/going-runs", start);
    await bar.user.click(screen.getByRole("button", { name: "Try again" }));
    await flush();
    const [first, second] = startKeys(bar);
    expect(first).toBeString();
    expect(second).toBe(first);
    expect(screen.getByRole("option", { name: "Filing in DEMO…" })).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a Dispatch that cannot plan changes offers no new issue", async () => {
  const bar = openBar({ canChange: false });

  try {
    await typeWords(bar, words);
    expect(screen.queryByRole("option", { name: FILE_ROW })).toBeNull();
  } finally {
    bar.restore();
  }
});
