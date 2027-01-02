import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  DisplayTree,
  GoingCapability,
  IssueReferenceSummary,
  Project,
} from "@legion/contracts";
import {
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  SEARCH_OPERATOR_EXCLUDE,
  SEARCH_OPERATOR_PHRASE,
} from "@legion/contracts/dispatch-api-constants";
import type {
  SearchOpenedHit,
  SearchOpenedHitInput,
  SearchResult,
  SearchResultsV2,
} from "@legion/contracts/dispatch-api-v2";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import {
  focusManager,
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a date an engine reports from a date box's parts, which user-event cannot type into.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { Window as HappyDOMWindow } from "happy-dom";
import { type ReactNode, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { controlBar } from "../../__tests__/chips-line";
import { correction, correctionFeed } from "../../__tests__/correction-feed";
import { snippetTree } from "../../__tests__/display-trees";
import { jump, realClock, settle, tick } from "../../__tests__/fake-clock";
import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { goingCapabilityQuery, whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { CONTROL } from "../../components/control-names";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap } from "../../hooks/keymap";
import { PHONE_VIEWPORT_QUERY } from "../../hooks/useDialog";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { usePageAddress } from "../../lib/page-address";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { flush, openBar, planSeen, writes } from "../going/plan-card/plan-bar-fixture";
import { resetKeptRun } from "../going/plan-card/run-store";
import { issue as issueFixture, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { COMMENT, formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { ShellSearch } from "../shell/ShellDialogs";
import { ANSWER_PREVIEW_CHARS } from "./AskHitStatus";
import { setSelectedIssues } from "./bar-scope";
import { readOpening } from "./opening";
import { readRecents, recordRecent } from "./recents";
import { searchAnswer } from "./search-fixture";
import { optionId } from "./search-model";
import { useBarScope } from "./useBarScope";
import { KEYSTROKE_DEBOUNCE_MS, MEANING_PAUSE_MS } from "./useTieredSearch";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await import("./GoingCard");
});

const results: SearchResult[] = [
  {
    artifact: { name: "spec.md", slug: "spec" },
    href: "/issues/LEGION-2/spec?q=astrolabe",
    id: "document-2",
    owner: { key: "LEGION-2", kind: "issue", status: "done", title: "Navigation instruments" },
    kind: "document",
    rank: 3,
    snippet: "The <mark>astrolabe</mark> measures altitude.",
  },
  {
    href: "/issues/LEGION-3",
    id: "LEGION-3",
    owner: { key: "LEGION-3", kind: "issue", status: "todo", title: "Instrument research" },
    kind: "issue",
    rank: 2,
    snippet: "Research <mark>astrolabe</mark> history.",
  },
  {
    href: "/issues/LEGION-2/comments/comment-2",
    id: "comment-2",
    owner: { key: "LEGION-2", kind: "issue", status: "done", title: "Navigation instruments" },
    kind: "comment",
    rank: 1,
    snippet: "Discuss the <mark>astrolabe</mark> diagram.",
  },
];

const aborts = { signal: expect.anything() };

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(realClock);

let getIssueSummary: Mock<typeof api.getIssueSummary>;
let getNewIssueSettings: Mock<typeof api.getNewIssueSettings>;
let getApprovalMode: Mock<typeof api.getApprovalMode>;

beforeEach(() => {
  getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation((key) =>
    Promise.resolve({
      documents: [],
      key,
      project: key.split("-")[0] ?? "",
      status: "todo",
      title: `Instrument ${key}`,
    } satisfies IssueReferenceSummary)
  );
  getNewIssueSettings = spyOn(api, "getNewIssueSettings").mockResolvedValue({
    label: "",
    session: "",
  });
  getApprovalMode = spyOn(api, "getApprovalMode").mockResolvedValue({ mode: "ask" });
});

afterEach(() => {
  getIssueSummary.mockRestore();
  getNewIssueSettings.mockRestore();
  getApprovalMode.mockRestore();
});

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return <output data-testid="current-route">{`${location.pathname}${location.search}`}</output>;
}

function RouteChanger(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate("/issues/LEGION-9")} type="button">
      Navigate elsewhere
    </button>
  );
}

function RouteSettler(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate("/projects/LEGION/issues", { replace: true })} type="button">
      Settle the route
    </button>
  );
}

function RouteReturner(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

function SameAddressLink({ to }: { to: string }): ReactNode {
  return <Link to={to}>Open the issue</Link>;
}

interface RenderPaletteOptions {
  control?: ReactNode;
  entries?: string[];
  index?: number;
  onClose?: () => void;
  queryClient?: QueryClient;
}

function renderPalette({
  control,
  entries = ["/"],
  index,
  onClose = () => {},
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
}: RenderPaletteOptions = {}): { queryClient: QueryClient; unmount: () => void } {
  const view = render(
    <MemoryRouter initialEntries={entries} initialIndex={index}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          {control}
          <ShellSearch onClose={onClose} open />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

async function typeAndWait(user: UserEvent, query: string, ms: number): Promise<void> {
  const input = screen.getByRole("combobox", { name: "Search" });
  await user.clear(input);
  await user.click(input);
  await user.paste(query);
  await tick(ms);
}

async function searchFor(user: UserEvent, query: string): Promise<HTMLInputElement> {
  await typeAndWait(user, query, 150);
  await waitFor(() => expect(screen.getAllByRole("option").length).toBeGreaterThan(0));
  return screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
}

test("renders grouped results with marked snippets and dims a done issue", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await waitFor(() =>
      expect(screen.getAllByText("astrolabe", { selector: "mark" }).length).toBeGreaterThan(0)
    );

    const doneGroup = document.querySelector('[aria-label="LEGION-2: Navigation instruments"]');
    expect(screen.getAllByRole("group")).toHaveLength(2);
    expect(screen.getAllByRole("option")).toHaveLength(3);
    expect(screen.getAllByText("astrolabe", { selector: "mark" })).not.toHaveLength(0);
    expect(doneGroup).toHaveAttribute("data-status", "done");
    expect(screen.queryByText(/^Showing the best/)).not.toBeInTheDocument();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("says how many matches a query has when the page holds fewer", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    reachable: 300,
    total: 1328,
  });
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    expect(screen.getAllByRole("option")).toHaveLength(3);
    expect(screen.getByText("Showing the best 3 of 1328 matches")).toBeDefined();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("says a count that stopped at its cap is the cap and more", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    reachable: 300,
    total: 1000,
    total_capped: true,
  });
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    expect(screen.getAllByRole("option")).toHaveLength(3);
    expect(screen.getByText("Showing the best 3 of 1000+ matches")).toBeDefined();
    expect(screen.queryByText("Showing the best 3 of 1000 matches")).not.toBeInTheDocument();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an edited post's hit carries the edited mark, and a post nobody edited does not", async () => {
  const user = userOnFakeClock();
  const edited: SearchResult = {
    edited_at: "2026-10-01T00:00:00Z",
    href: "/issues/LEGION-2/comments/comment-3",
    id: "comment-3",
    kind: "comment",
    owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
    rank: 2,
    snippet: "The <mark>astrolabe</mark> was recalibrated.",
  };
  const standing = results[2] as SearchResult;
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([edited, standing]));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    const option = (result: SearchResult) => document.getElementById(optionId(result));
    await waitFor(() => expect(option(edited)?.textContent).toContain("comment · edited"));
    expect(option(standing)?.textContent).toContain("comment");
    expect(option(standing)?.textContent).not.toContain("edited");
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a deleted post's hit draws the deleted line where its snippet would be", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const deleted: SearchResult = {
    deleted_at: "2026-10-02T00:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
    edited_at: "2026-10-01T00:00:00Z",
    href: "/issues/LEGION-2/comments/comment-4",
    id: "comment-4",
    kind: "comment",
    owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
    rank: 2,
    snippet: "",
  };
  const standing = results[2] as SearchResult;
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([deleted, standing]));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    const option = (result: SearchResult) => document.getElementById(optionId(result));
    const line = () => option(deleted)?.querySelector("[data-post-deleted]");
    await waitFor(() => expect(line()?.textContent).toContain("Deleted by alice"));
    expect(line()?.querySelector("time")).toHaveAttribute("datetime", "2026-10-02T00:00:00Z");
    expect(option(deleted)?.textContent).not.toContain("edited");
    expect(option(standing)?.querySelector("[data-post-deleted]")).toBeNull();
    expect(option(standing)?.textContent).toContain("Discuss the astrolabe diagram.");
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a hit's snippet that opens with its source's byte order mark links the key after it", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const keyed: SearchResult = {
    href: "/issues/LEGION-2/comments/comment-5",
    id: "comment-5",
    kind: "comment",
    owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
    rank: 1,
    snippet: "\ufeffCORE-1 needs <mark>review</mark>",
    snippet_tree: snippetTree("CORE-1 needs <mark>review</mark>"),
  };
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([keyed]));
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key: "CORE",
      name: "Core",
      open_asks: 0,
      proven_sessions: false,
    },
  ]);
  const view = renderPalette();

  try {
    await searchFor(user, "review");
    await waitFor(() =>
      expect(
        [
          ...(document.getElementById(optionId(keyed))?.querySelectorAll("[data-dispatch-ref]") ??
            []),
        ].map((reference) => reference.getAttribute("data-dispatch-ref"))
      ).toEqual(["dispatch://CORE-1"])
    );
  } finally {
    listProjects.mockRestore();
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function EventFeed(): ReactNode {
  useEventFeed();
  return null;
}

test("a post's hit whose refetch fails after its edit and delete carries the edited mark, then the deleted line", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const id = "f6a7b8c9-d0e1-4f2a-8b3c-4d5e6f7a8b9c";
  const hit: SearchResult = {
    href: `/issues/LEGION-2/comments/${id}`,
    id,
    kind: "comment",
    owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
    rank: 2,
    snippet: "The <mark>astrolabe</mark> was recalibrated.",
  };
  const standing = results[2] as SearchResult;
  let failing = false;
  const search = spyOn(api, "search").mockImplementation(async () => {
    if (failing) throw new Error("503");
    return searchAnswer([hit, standing]);
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const feed = correctionFeed(queryClient, { fakeClock: true });
  const view = renderPalette({ control: <EventFeed />, queryClient });
  const option = (result: SearchResult) => document.getElementById(optionId(result));

  try {
    await searchFor(user, "astrolabe");
    await tick(MEANING_PAUSE_MS);
    await waitFor(() => expect(option(hit)?.textContent).toContain("recalibrated"));
    feed.start();
    failing = true;

    await feed.deliver(correction("comment", id, true), [["search"]]);
    expect(option(hit)?.textContent).toContain("comment · edited");

    await feed.deliver(correction("comment", id, false), [["search"]]);
    expect(option(hit)?.querySelector("[data-post-deleted]")?.textContent).toContain(
      "Deleted by alice"
    );
    expect(option(hit)?.textContent).not.toContain("recalibrated");
    expect(option(standing)?.textContent).toContain("Discuss the astrolabe diagram.");
  } finally {
    search.mockRestore();
    view.unmount();
    feed.restore();
    queryClient.clear();
  }
});

test("renders document-owned results under the document and opens their discussion", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([
      {
        artifact: { name: "Navigation design", slug: "navigation-design" },
        href: "/projects/CORE/documents/navigation-design?comment=comment-2",
        id: "comment-2",
        kind: "comment",
        owner: {
          artifact_id: "document-2",
          kind: "document",
          name: "Navigation design",
          project: "CORE",
          slug: "navigation-design",
        },
        rank: 1,
        snippet: "Discuss the <mark>astrolabe</mark> diagram.",
      },
    ])
  );
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");

    const documentGroup = document.querySelector('[aria-label="CORE: Navigation design"]');
    expect(documentGroup).not.toBeNull();
    expect(screen.getByRole("group", { name: "CORE: Navigation design" })).toBeTruthy();
    await user.click(screen.getByRole("option"));
    expect(screen.getByTestId("current-route").textContent).toBe(
      "/projects/CORE/documents/navigation-design?comment=comment-2"
    );
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an ask hit says where it stands and shows its latest answer", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const answer = {
    at: "2026-10-01T00:00:00Z",
    selected: ["Brass", "Steel"],
    text: "Keep **both** frames.",
    user: "alice",
  };
  const resolution = {
    actor: { id: "bob", kind: "user" as const },
    at: "2026-10-02T00:00:00Z",
    kind: "resolved" as const,
    reason: "Settled in the spec.",
  };
  const askHit = (id: string, ask: SearchResult["ask"]): SearchResult => ({
    ask,
    href: `/issues/LEGION-5/asks/${id}`,
    id,
    kind: "ask",
    owner: { key: "LEGION-5", kind: "issue", status: "todo", title: "Orrery" },
    rank: 1,
    snippet: `Which <mark>orrery</mark> frame, ${id}?`,
  });
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([
      askHit("open", { state: "open" }),
      askHit("answered", { answer: { ...answer, selected: [], text: null }, state: "answered" }),
      askHit("closed", { resolution, state: "resolved" }),
      askHit("closed-answered", { answer, resolution, state: "resolved" }),
    ])
  );
  const view = renderPalette();

  try {
    await searchFor(user, "orrery");
    const option = (id: string) =>
      screen.getAllByRole("option").find((row) => row.textContent?.includes(`frame, ${id}?`));
    await waitFor(() => expect(option("closed-answered")).toHaveTextContent("both"));

    expect(option("open")).toHaveTextContent("Open");
    expect(option("answered")).toHaveTextContent("Answered");
    expect(option("answered")).toHaveTextContent("alice · ");
    expect(option("answered")).toHaveTextContent("No option chosen");
    expect(option("closed")).toHaveTextContent("Closed, no answer");
    expect(option("closed")).toHaveTextContent("Resolved by bob · ");
    expect(option("closed")).not.toHaveTextContent("alice");
    expect(option("closed-answered")).toHaveTextContent("Closed after an answer");
    expect(option("closed-answered")).toHaveTextContent("Resolved by bob · ");
    expect(option("closed-answered")).toHaveTextContent("Chose Brass, Steel");
    expect(screen.getAllByRole("option", { name: /^ask / })).toHaveLength(4);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an ask hit shows only the start of a long answer, cut at a word with an ellipsis", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const text = `Keep **both** frames. ${"The meridian ring stays level. ".repeat(80)}zenithward`;
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([
      {
        ask: {
          answer: { at: "2026-10-01T00:00:00Z", selected: [], text, user: "alice" },
          state: "answered",
        },
        href: "/issues/LEGION-5/asks/long",
        id: "long",
        kind: "ask",
        owner: { key: "LEGION-5", kind: "issue", status: "todo", title: "Orrery" },
        rank: 1,
        snippet: "Which <mark>orrery</mark> frame?",
      },
    ])
  );
  const view = renderPalette();

  try {
    await searchFor(user, "orrery");
    const option = screen.getByRole("option");
    await waitFor(() => expect(option.querySelector("strong")?.textContent).toBe("both"));

    const shown = option.textContent ?? "";
    const shownAnswer = shown.slice(shown.indexOf("Keep both frames."));
    expect(ANSWER_PREVIEW_CHARS).toBe(280);
    expect(text.length).toBeGreaterThan(2000);
    expect(shown).not.toContain("zenithward");
    expect(shownAnswer).toBe(
      `Keep both frames. ${"The meridian ring stays level. ".repeat(8)}The meridian…`
    );
    expect(shownAnswer.length).toBeLessThanOrEqual(ANSWER_PREVIEW_CHARS + 1);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a hit in a long-named document previews that document", async () => {
  const user = userOnFakeClock();
  const slug = "a".repeat(2683);
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([
      {
        artifact: { name: "Long notes", slug },
        href: `/issues/LEGION-2/artifacts/${slug}`,
        id: "document-2",
        kind: "document",
        owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
        rank: 2,
        snippet: "The <mark>astrolabe</mark> measures altitude.",
      },
      {
        artifact: { name: "Long handbook", slug },
        href: `/projects/CORE/documents/${slug}`,
        id: "document-3",
        kind: "document",
        owner: {
          artifact_id: "document-3",
          kind: "document",
          name: "Long handbook",
          project: "CORE",
          slug,
        },
        rank: 1,
        snippet: "Keep the <mark>astrolabe</mark> dry.",
      },
    ])
  );
  const whoAmI = spyOn(api, "whoAmI").mockRejectedValue(
    new ApiError(401, { code: "NO_IDENTITY", error: "no identity" })
  );
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: false,
    model_configured: false,
  });
  const testWindow = window as unknown as HappyDOMWindow;
  const pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/LEGION-2");
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    expect(
      screen.getAllByRole("option").map((option) => option.getAttribute("data-dispatch-ref"))
    ).toEqual([`dispatch://LEGION-2/artifact/${slug}`, `dispatch://CORE/artifact/${slug}`]);
  } finally {
    search.mockRestore();
    whoAmI.mockRestore();
    listProjects.mockRestore();
    capability.mockRestore();
    view.unmount();
    view.queryClient.clear();
    testWindow.happyDOM.setURL(pageBefore);
  }
});

test("does not query below two characters", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const view = renderPalette();

  try {
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("a");
    await tick(KEYSTROKE_DEBOUNCE_MS + MEANING_PAUSE_MS);

    expect(search).not.toHaveBeenCalled();
    expect(screen.getByText("Type at least 2 characters")).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("names the limit instead of querying over it, and queries at it", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const view = renderPalette();

  try {
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("x".repeat(SEARCH_QUERY_MAX + 1));

    expect(
      screen.getByText(
        `Search with a short phrase: ${SEARCH_QUERY_MAX + 1} characters is over the ${SEARCH_QUERY_MAX}-character limit`
      )
    ).not.toBeNull();
    await tick(KEYSTROKE_DEBOUNCE_MS + MEANING_PAUSE_MS);
    expect(search).not.toHaveBeenCalled();

    await user.clear(input);
    await user.click(input);
    await user.paste("x".repeat(SEARCH_QUERY_MAX));
    await waitFor(() =>
      expect(search).toHaveBeenCalledWith(
        "x".repeat(SEARCH_QUERY_MAX),
        { keywords_only: true },
        aborts
      )
    );
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("arrow keys move aria-activedescendant and Enter navigates to the active href", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    const [first, second] = screen.getAllByRole("option");
    if (first === undefined || second === undefined)
      throw new Error("the palette listed fewer than two options");
    expect(input).toHaveAttribute("aria-activedescendant", first.id);

    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", second.id);

    await user.keyboard("{ArrowUp}");
    await user.keyboard("{Enter}");

    expect(screen.getByTestId("current-route").textContent).toBe(
      "/issues/LEGION-2/spec?q=astrolabe"
    );
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the list of hits is a listbox named for what it lists, the one the search box controls", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    const list = screen.getByRole("listbox", { name: "Search results" });
    expect(input).toHaveAttribute("aria-controls", list.id);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("arrow keys, Enter and Backspace inside an IME composition move no highlight, route or chip", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issueFixture,
    artifacts: [{ ...specArtifact, issue_key: "LEGION-2", project: "LEGION" }],
    key: "LEGION-2",
    number: 2,
    project: "LEGION",
    status: "done",
    title: "Navigation instruments",
  });
  const view = renderPalette({ entries: ["/issues/LEGION-2/spec"] });
  const box = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
  const chip = () => screen.getByTestId("search-scope").textContent;

  try {
    expect(chip()).toContain("Acting on LEGION-2");
    expect(pressInputMethodKey(box, "Backspace", COMPOSING)).toBe(true);
    expect(chip()).toContain("Acting on LEGION-2");

    await searchFor(user, "astrolabe");
    const [first, second] = screen.getAllByRole("option");
    if (first === undefined || second === undefined)
      throw new Error("the palette listed fewer than two options");
    expect(box).toHaveAttribute("aria-activedescendant", first.id);
    for (const key of ["ArrowDown", "ArrowUp", "Enter"]) {
      expect(pressInputMethodKey(box, key, COMPOSING), `${key} composing`).toBe(true);
      expect(box, `${key} composing`).toHaveAttribute("aria-activedescendant", first.id);
    }
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-2/spec");

    await user.clear(box);
    await user.keyboard("{Backspace}");
    expect(chip()).toContain("Acting on the project LEGION");
  } finally {
    search.mockRestore();
    getIssue.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("Tab inside an IME composition moves no chip, where a plain Tab would", async () => {
  const user = userOnFakeClock();
  const editable = document.createElement("div");
  editable.setAttribute("contenteditable", "true");
  const block = document.createElement("p");
  block.setAttribute(BLOCK_ID_ATTRIBUTE, "b-1");
  block.textContent = "The sextant sights the horizon.";
  editable.append(block);
  document.body.append(editable);
  editable.focus();
  const caret = document.createRange();
  caret.setStart(block.firstChild ?? block, 0);
  caret.collapse(true);
  window.getSelection()?.removeAllRanges();
  window.getSelection()?.addRange(caret);
  const view = renderPalette({ entries: ["/issues/LEGION-2/spec"] });
  const box = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
  const chip = () => screen.getByTestId("search-scope").textContent;

  try {
    await user.click(box);
    expect(chip()).toContain("Acting on LEGION-2");
    expect(pressInputMethodKey(box, "Tab", COMPOSING)).toBe(true);
    expect(chip()).toContain("Acting on LEGION-2");

    await user.keyboard("{Tab}");
    expect(chip()).toContain("Acting on the block “The sextant sights the horizon.”");
  } finally {
    view.unmount();
    view.queryClient.clear();
    editable.remove();
    window.getSelection()?.removeAllRanges();
  }
});

test("keys that end an IME composition in Safari, at keyCode 229, move no highlight and open no row", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const box = await searchFor(user, "astrolabe");
    const [first, second] = screen.getAllByRole("option");
    if (first === undefined || second === undefined)
      throw new Error("the palette listed fewer than two options");
    expect(box).toHaveAttribute("aria-activedescendant", first.id);
    for (const key of ["ArrowDown", "ArrowUp", "Enter"]) {
      const kept = pressInputMethodKey(box, key, KEY_CODE_229);
      expect(kept, `${key} at keyCode 229`).toBe(true);
      expect(box, `${key} at keyCode 229`).toHaveAttribute("aria-activedescendant", first.id);
    }
    expect(screen.getByTestId("current-route").textContent).toBe("/");
    await user.keyboard("{ArrowDown}");
    expect(box).toHaveAttribute("aria-activedescendant", second.id);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function issueHit(key: string): SearchResult {
  return {
    href: `/issues/${key}`,
    id: key,
    kind: "issue",
    owner: { key, kind: "issue", status: "todo", title: `Instrument ${key}` },
    rank: 1,
    snippet: `The <mark>astrolabe</mark> of ${key}.`,
  };
}

test("a refetch that re-ranks the hits leaves the highlight on the hit the reader sees", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([first, second]));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    const shown = input.getAttribute("aria-activedescendant");
    expect(shown).toBe(screen.getAllByRole("option")[0]?.id ?? "");

    search.mockResolvedValue(searchAnswer([second, first]));
    await act(async () => {
      await view.queryClient.refetchQueries();
    });
    await waitFor(() => expect(screen.getAllByRole("option")[0]?.id).not.toBe(shown));
    expect(input).toHaveAttribute("aria-activedescendant", shown);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function bothTiers(
  words: SearchResult[],
  fused: SearchResult[]
): (query: string, options?: { keywords_only?: boolean }) => Promise<SearchResultsV2> {
  return (_query, options = {}) =>
    Promise.resolve(searchAnswer(options.keywords_only === true ? words : fused));
}

test("a pause searches by meaning too, and its order re-ranks the list under the highlight", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const search = spyOn(api, "search").mockImplementation(
    bothTiers([first, second], [second, first])
  );
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    expect(optionIds()).toEqual([optionId(first), optionId(second)]);
    expect(input).toHaveAttribute("aria-activedescendant", optionId(first));
    expect(search.mock.calls).toHaveLength(1);
    expect(search.mock.calls[0]?.[1]).toEqual({ keywords_only: true });

    await tick(500);
    await waitFor(() => expect(search.mock.calls).toHaveLength(2), { timeout: 3000 });
    expect(search.mock.calls[1]?.[0]).toBe("astrolabe");
    expect(search.mock.calls[1]?.[1]).toEqual({});
    await waitFor(() => expect(optionIds()).toEqual([optionId(second), optionId(first)]));
    expect(input).toHaveAttribute("aria-activedescendant", optionId(first));

    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-3");
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a re-rank that drops the highlighted hit leaves no row highlighted, and Enter opens nothing", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const search = spyOn(api, "search").mockImplementation(bothTiers([first, second], [first]));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(second));

    await tick(500);
    await waitFor(() => expect(optionIds()).toEqual([optionId(first)]), { timeout: 3000 });
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/");

    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(first));
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-3");
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a background refresh that fails keeps the hits the query has, and the highlight on its hit", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([first, second]));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    await user.keyboard("{ArrowDown}");
    const arrowed = input.getAttribute("aria-activedescendant");
    expect(arrowed).toBe(screen.getAllByRole("option")[1]?.id ?? "");

    search.mockRejectedValue(new Error("503"));
    await act(async () => {
      await view.queryClient.refetchQueries();
    });
    await waitFor(() =>
      expect(
        view.queryClient.getQueryState(["search", "astrolabe", { keywords_only: true }])?.status
      ).toBe("error")
    );
    expect(screen.getAllByRole("option")).toHaveLength(2);
    expect(screen.queryByText("Search failed.")).not.toBeInTheDocument();
    expect(input).toHaveAttribute("aria-activedescendant", arrowed);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function PaletteHost(): ReactNode {
  const [open, setOpen] = useState(true);
  return <ShellSearch onClose={() => setOpen(false)} open={open} />;
}

function renderPaletteHost(
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
): { queryClient: QueryClient; unmount: () => void } {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <PaletteHost />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

const CLOSE_ROW = "search-option-action-global-close";

function registerClose(ran: string[]): () => void {
  return appKeymap.register("global", [
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => ran.push("close"),
    },
  ]);
}

function optionIds(): string[] {
  return screen.queryAllByRole("option").map((option) => option.id);
}

test("a query found inside an action's label lists the action below the hits, and Enter opens the first hit", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const hit = issueHit("LEGION-3");
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([hit]));
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    await waitFor(() => expect(optionIds()).toEqual([optionId(hit), CLOSE_ROW]));
    expect(input).toHaveAttribute("aria-activedescendant", optionId(hit));

    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-3");
    expect(ran).toEqual([]);
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("while the search is in flight no action found inside its label is highlighted, so Enter runs nothing", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const hit = issueHit("LEGION-3");
  const answer = Promise.withResolvers<SearchResultsV2>();
  const search = spyOn(api, "search").mockReturnValue(answer.promise);
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    await waitFor(() => expect(search).toHaveBeenCalled());
    expect(optionIds()).toEqual([CLOSE_ROW]);
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("dialog", { name: "Search" })).toBeTruthy();
    expect(ran).toEqual([]);

    await act(async () => answer.resolve(searchAnswer([hit])));
    await waitFor(() => expect(input).toHaveAttribute("aria-activedescendant", optionId(hit)));
    expect(screen.getByTestId("current-route").textContent).not.toBe("/issues/LEGION-3");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-3");
    expect(ran).toEqual([]);
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a search that finds nothing still leaves an action found inside its label unhighlighted", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    await screen.findByText('No results for "issue"');
    expect(optionIds()).toEqual([CLOSE_ROW]);
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("dialog", { name: "Search" })).toBeTruthy();
    expect(ran).toEqual([]);
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an arrow pressed before the search answers reaches no action found inside its label", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const hit = issueHit("LEGION-3");
  const answer = Promise.withResolvers<SearchResultsV2>();
  const search = spyOn(api, "search").mockReturnValue(answer.promise);
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Enter}");
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await tick(150);
    await waitFor(() => expect(search).toHaveBeenCalled());
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowUp}");
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(ran).toEqual([]);

    await act(async () => answer.resolve(searchAnswer([hit])));
    await waitFor(() => expect(input).toHaveAttribute("aria-activedescendant", optionId(hit)));
    expect(screen.getByTestId("current-route").textContent).not.toBe("/issues/LEGION-3");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-3");
    expect(ran).toEqual([]);
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("once the search has answered with no hit, Down takes the first action found inside its label", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    await screen.findByText('No results for "issue"');
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", CLOSE_ROW);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(ran).toEqual(["close"]));
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("while the search is out the arrows walk only the actions the query starts, which keep the highlight as hits arrive", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = appKeymap.register("global", [
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => ran.push("close"),
    },
    {
      effect: "moves nothing",
      id: "report",
      keys: [],
      label: "Issue the report",
      run: () => ran.push("report"),
    },
    {
      effect: "moves nothing",
      id: "triage",
      keys: [],
      label: "Issue triage",
      run: () => ran.push("triage"),
    },
  ]);
  const hit = issueHit("LEGION-3");
  const answer = Promise.withResolvers<SearchResultsV2>();
  const search = spyOn(api, "search").mockReturnValue(answer.promise);
  const view = renderPaletteHost();
  const [report, triage] = [
    "search-option-action-global-report",
    "search-option-action-global-triage",
  ];

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    await waitFor(() => expect(search).toHaveBeenCalled());
    expect(optionIds()).toEqual([report, triage, CLOSE_ROW]);
    expect(input).toHaveAttribute("aria-activedescendant", report);
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", triage);
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", report);
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveAttribute("aria-activedescendant", triage);

    await act(async () => answer.resolve(searchAnswer([hit])));
    await waitFor(() => expect(optionIds()).toEqual([report, triage, optionId(hit), CLOSE_ROW]));
    expect(input).toHaveAttribute("aria-activedescendant", triage);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(ran).toEqual(["triage"]));
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("once the search has failed, Down takes the first action found inside its label", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const search = spyOn(api, "search").mockRejectedValue(new Error("503"));
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    expect(await screen.findByRole("alert")).toHaveTextContent("Search failed.");
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", CLOSE_ROW);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(ran).toEqual(["close"]));
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("with the planning off, a signed-in person's bar still lists Close issue, and Enter runs it", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: true, model: "stand-in" },
    can_answer: false,
    can_change: false,
    model_configured: true,
  });
  const view = renderPaletteHost(signedInClient());

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("close issue");
    await tick(150);
    await waitFor(() => expect(capability).toHaveBeenCalled());
    await waitFor(() => expect(optionIds()).toEqual([CLOSE_ROW]));
    expect(input).toHaveAttribute("aria-activedescendant", CLOSE_ROW);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(ran).toEqual(["close"]));
  } finally {
    search.mockRestore();
    capability.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a background refetch keeps the actions the query starts and the hits walkable, and a highlight already among the More actions moving", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = appKeymap.register("global", [
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => ran.push("close"),
    },
    {
      effect: "moves nothing",
      id: "report",
      keys: [],
      label: "Issue the report",
      run: () => ran.push("report"),
    },
  ]);
  const hit = issueHit("LEGION-3");
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([hit]));
  const view = renderPaletteHost();
  const report = "search-option-action-global-report";
  const refetchHeld = async (calls: number) => {
    const answer = Promise.withResolvers<SearchResultsV2>();
    search.mockReturnValue(answer.promise);
    act(() => {
      void view.queryClient.refetchQueries();
    });
    await waitFor(() => expect(search).toHaveBeenCalledTimes(calls));
    return answer;
  };

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    await tick(150);
    await waitFor(() => expect(optionIds()).toEqual([report, optionId(hit), CLOSE_ROW]));
    expect(input).toHaveAttribute("aria-activedescendant", report);

    const first = await refetchHeld(2);
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(hit));
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", report);
    await user.keyboard("{ArrowUp}");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(hit));
    await act(async () => first.resolve(searchAnswer([hit])));
    await waitFor(() => expect(view.queryClient.isFetching()).toBe(0));
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", CLOSE_ROW);

    const second = await refetchHeld(3);
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", report);
    await act(async () => second.resolve(searchAnswer([hit])));
    expect(ran).toEqual([]);
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a query that starts an action's label lists it above the hits, and Enter runs it", async () => {
  const user = userOnFakeClock();
  const ran: string[] = [];
  const unregister = registerClose(ran);
  const hit = issueHit("LEGION-3");
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([hit]));
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("clo");
    await tick(150);
    await waitFor(() => expect(optionIds()).toEqual([CLOSE_ROW, optionId(hit)]));
    expect(input).toHaveAttribute("aria-activedescendant", CLOSE_ROW);

    await user.keyboard("{Enter}");
    await waitFor(() => expect(ran).toEqual(["close"]));
    expect(screen.getByTestId("current-route").textContent).toBe("/");
  } finally {
    search.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the bar's foot has History, which opens the person's conversations and closes the bar", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    onClose: () => {
      closed += 1;
    },
  });

  try {
    const foot = screen.getByTestId("search-keyboard-hints");
    await user.click(within(foot).getByRole("button", { name: "History" }));
    expect(screen.getByTestId("current-route").textContent).toBe("/command-bar");
    expect(closed).toBeGreaterThan(0);
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("Escape calls onClose", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    onClose: () => {
      closed += 1;
    },
  });

  try {
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("Escape closes the palette with the focus outside it", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    onClose: () => {
      closed += 1;
    },
  });

  try {
    (document.activeElement as HTMLElement | null)?.blur();
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("closes the palette when navigation changes", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    control: <RouteChanger />,
    onClose: () => {
      closed += 1;
    },
  });

  try {
    await user.click(screen.getByText("Navigate elsewhere"));
    await waitFor(() => expect(closed).toBe(1));
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("leaves the palette open when the route settles itself with a replace", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    control: <RouteSettler />,
    entries: ["/projects/LEGION"],
    onClose: () => {
      closed += 1;
    },
  });

  try {
    await user.click(screen.getByText("Settle the route"));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/projects/LEGION/issues")
    );
    expect(closed).toBe(0);
    expect(screen.getByRole("combobox", { name: "Search" })).not.toBeNull();
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("closes the palette when the reader goes back", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    control: <RouteReturner />,
    entries: ["/projects/LEGION", "/issues/LEGION-9"],
    index: 1,
    onClose: () => {
      closed += 1;
    },
  });

  try {
    await user.click(screen.getByText("Go back"));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/projects/LEGION")
    );
    expect(closed).toBe(1);
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("closes the palette when a link points at the address already shown", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    control: <SameAddressLink to="/issues/CORE-1" />,
    entries: ["/issues/CORE-1"],
    onClose: () => {
      closed += 1;
    },
  });

  try {
    await user.click(screen.getByText("Open the issue"));
    await waitFor(() => expect(closed).toBe(1));
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("shows a retryable failure when the search request fails", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockRejectedValue(new Error("500"));
  const view = renderPalette();

  try {
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("astrolabe");
    await tick(150);
    expect(await screen.findByRole("alert")).toHaveTextContent("Search failed.");
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function scriptedTiers(
  words: (sent: number) => Promise<SearchResultsV2>,
  fused: (sent: number) => Promise<SearchResultsV2>
): {
  answer: (query: string, options?: { keywords_only?: boolean }) => Promise<SearchResultsV2>;
  sent: { fused: number; words: number };
} {
  const sent = { fused: 0, words: 0 };
  return {
    answer: (_query, options = {}) => {
      if (options.keywords_only === true) {
        sent.words += 1;
        return words(sent.words);
      }
      sent.fused += 1;
      return fused(sent.fused);
    },
    sent,
  };
}

function searchTimedOut(): Promise<SearchResultsV2> {
  return Promise.reject(
    new ApiError(503, {
      code: "SEARCH_TIMEOUT",
      error:
        "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound",
    })
  );
}

function searchRefusedBusy(): Promise<SearchResultsV2> {
  return Promise.reject(
    new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" }, 1_000)
  );
}

async function refocusAndWait(ms: number): Promise<void> {
  act(() => {
    focusManager.setFocused(false);
    focusManager.setFocused(true);
  });
  await tick(ms);
}

async function reconnectAndWait(ms: number): Promise<void> {
  act(() => {
    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
  });
  await tick(ms);
}

async function refreshForAnEditAndWait(queryClient: QueryClient, ms: number): Promise<void> {
  const edit = correction("comment", "f6a7b8c9-d0e1-4f2a-8b3c-4d5e6f7a8b9c", true);
  act(() => refreshQueries(queryClient, eventRefreshTargets(edit)));
  await tick(ms);
}

function ReopenablePalette(): ReactNode {
  const [open, setOpen] = useState(true);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open search
      </button>
      <ShellSearch onClose={() => setOpen(false)} open={open} />
    </>
  );
}

function renderReopenablePalette(queryClient: QueryClient): {
  queryClient: QueryClient;
  unmount: () => void;
} {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ReopenablePalette />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

test("a keystroke's search answered 503 SEARCH_TIMEOUT is sent once, and the bar shows Search failed. with Retry", async () => {
  const user = userOnFakeClock();
  const tiers = scriptedTiers(searchTimedOut, () => new Promise<SearchResultsV2>(() => {}));
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent.words).toBe(1);
    expect(screen.getByRole("alert")).toHaveTextContent("Search failed.");
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a pause's search answered 503 SEARCH_TIMEOUT is sent once, and the bar shows Search failed. with Retry", async () => {
  const user = userOnFakeClock();
  const tiers = scriptedTiers(searchTimedOut, searchTimedOut);
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent.fused).toBe(1);
    expect(tiers.sent.words).toBe(1);
    expect(screen.getByRole("alert")).toHaveTextContent("Search failed.");
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a search answered 503 SEARCH_TIMEOUT is sent again on neither the tab's focus, the network's return nor a refresh of the live feed, and once on a click on Retry", async () => {
  const user = userOnFakeClock();
  const tiers = scriptedTiers(searchTimedOut, searchTimedOut);
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 1 });

    await refocusAndWait(6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 1 });

    await reconnectAndWait(6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 1 });

    await refreshForAnEditAndWait(view.queryClient, 6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 1 });
    expect(screen.getByRole("alert")).toHaveTextContent("Search failed.");

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 2 });
  } finally {
    focusManager.setFocused(undefined);
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a search answered 503 DATABASE_BUSY is sent again, retries and all, on the tab's focus, the network's return and a refresh of the live feed", async () => {
  const user = userOnFakeClock();
  const tiers = scriptedTiers(searchRefusedBusy, searchRefusedBusy);
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent).toEqual({ fused: 3, words: 3 });

    await refocusAndWait(6_000);
    expect(tiers.sent).toEqual({ fused: 6, words: 6 });

    await reconnectAndWait(6_000);
    expect(tiers.sent).toEqual({ fused: 9, words: 9 });

    await refreshForAnEditAndWait(view.queryClient, 6_000);
    expect(tiers.sent).toEqual({ fused: 12, words: 12 });
    expect(screen.getByRole("alert")).toHaveTextContent("Search failed.");
  } finally {
    focusManager.setFocused(undefined);
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a search whose refetch answered 503 SEARCH_TIMEOUT over its hits is sent again on neither the tab's focus, the network's return nor a refresh of the live feed, and once when its words are typed again and once when the bar is opened again and they are typed", async () => {
  const user = userOnFakeClock();
  const sent: Record<string, { fused: number; words: number }> = {};
  const answer = (
    query: string,
    options: { keywords_only?: boolean } = {}
  ): Promise<SearchResultsV2> => {
    const counts = sent[query] ?? { fused: 0, words: 0 };
    sent[query] = counts;
    const tier = options.keywords_only === true ? "words" : "fused";
    counts[tier] += 1;
    return counts[tier] === 1
      ? Promise.resolve(searchAnswer([issueHit("LEGION-3")]))
      : searchTimedOut();
  };
  const search = spyOn(api, "search").mockImplementation(answer);
  const view = renderReopenablePalette(appQueryClient());

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(sent).toEqual({ astrolabe: { fused: 1, words: 1 } });

    await tick(30_000);
    await refocusAndWait(6_000);
    expect(sent).toEqual({ astrolabe: { fused: 2, words: 2 } });
    expect(screen.queryByText("Search failed.")).not.toBeInTheDocument();

    await refocusAndWait(6_000);
    expect(sent).toEqual({ astrolabe: { fused: 2, words: 2 } });

    await reconnectAndWait(6_000);
    expect(sent).toEqual({ astrolabe: { fused: 2, words: 2 } });

    await refreshForAnEditAndWait(view.queryClient, 6_000);
    expect(sent).toEqual({ astrolabe: { fused: 2, words: 2 } });

    await user.keyboard("s");
    await tick(KEYSTROKE_DEBOUNCE_MS);
    await user.keyboard("{Backspace}");
    await tick(6_000);
    expect(sent).toEqual({
      astrolabe: { fused: 3, words: 3 },
      astrolabes: { fused: 0, words: 1 },
    });

    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Open search" }));
    await typeAndWait(user, "astrolabe", 6_000);
    expect(sent).toEqual({
      astrolabe: { fused: 4, words: 4 },
      astrolabes: { fused: 0, words: 1 },
    });
  } finally {
    focusManager.setFocused(undefined);
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a pause's search answered 503 DATABASE_BUSY with a Retry-After is sent three times, and the bar shows the third answer", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const tiers = scriptedTiers(
    () => Promise.resolve(searchAnswer([first, second])),
    (sent) =>
      sent < 3
        ? Promise.reject(
            new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" }, 1_000)
          )
        : Promise.resolve(searchAnswer([second, first]))
  );
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent.fused).toBe(3);
    await waitFor(() => expect(optionIds()).toEqual([optionId(second), optionId(first)]));
    expect(screen.queryByText("Search failed.")).not.toBeInTheDocument();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a pause's search answered 500 INTERNAL is sent three times, and the bar shows the third answer", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const tiers = scriptedTiers(
    () => Promise.resolve(searchAnswer([first, second])),
    (sent) =>
      sent < 3
        ? Promise.reject(new ApiError(500, { code: "INTERNAL", error: "internal server error" }))
        : Promise.resolve(searchAnswer([second, first]))
  );
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent.fused).toBe(3);
    await waitFor(() => expect(optionIds()).toEqual([optionId(second), optionId(first)]));
    expect(screen.queryByText("Search failed.")).not.toBeInTheDocument();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a search answered 503 SEARCH_TIMEOUT at the pause is sent again on a click on Retry, and the bar shows the second answer", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const tiers = scriptedTiers(
    (sent) => (sent < 2 ? searchTimedOut() : Promise.resolve(searchAnswer([first, second]))),
    searchTimedOut
  );
  const search = spyOn(api, "search").mockImplementation(tiers.answer);
  const view = renderPalette({ queryClient: appQueryClient() });

  try {
    await typeAndWait(user, "astrolabe", 6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 1 });
    expect(screen.getByRole("alert")).toHaveTextContent("Search failed.");

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(optionIds()).toEqual([optionId(first), optionId(second)]));
    await tick(6_000);
    expect(tiers.sent).toEqual({ fused: 1, words: 2 });
    expect(screen.queryByText("Search failed.")).not.toBeInTheDocument();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the operator forms are offered, and the answer says which the query uses", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    query: { broadened: false, operators: [SEARCH_OPERATOR_PHRASE, SEARCH_OPERATOR_EXCLUDE] },
  });
  const view = renderPalette();

  try {
    await searchFor(user, '"brass astrolabe" -steel');
    expect(screen.queryByRole("list", { name: "What the words can do" })).toBeNull();
    await openFilters(user);
    const forms = within(screen.getByRole("dialog", { name: "Filters" })).getByRole("list", {
      name: "What the words can do",
    });
    const inUse = (name: string) =>
      forms.querySelector(`[data-operator="${name}"]`)?.getAttribute("data-in-use");

    expect(forms.textContent).toContain('"two words"');
    expect(forms.textContent).toContain("this OR that");
    expect(forms.textContent).toContain("-word");
    await waitFor(() => expect(inUse("phrase")).toBe("true"));
    expect(inUse("exclude")).toBe("true");
    expect(inUse("or")).toBe("false");
    expect(screen.queryByTestId("search-degraded")).toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("/ in the empty box opens the Filters, and / after words is a letter of the search", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.click(input);
    await user.keyboard("/");
    expect(screen.getByRole("dialog", { name: "Filters" })).toBeTruthy();
    expect(input).toHaveValue("");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull();
    await user.click(input);
    await user.keyboard("a/b");
    expect(input).toHaveValue("a/b");
    expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a broadened answer marks no form in use and says no item met them", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    query: { broadened: true, operators: [SEARCH_OPERATOR_PHRASE, SEARCH_OPERATOR_EXCLUDE] },
  });
  const view = renderPalette();

  try {
    await searchFor(user, '"brass quillfeather" -steel');
    const line = await screen.findByTestId("search-broadened");
    await openFilters(user);
    const forms = within(screen.getByRole("dialog", { name: "Filters" })).getByRole("list", {
      name: "What the words can do",
    });
    const inUse = (name: string) =>
      forms.querySelector(`[data-operator="${name}"]`)?.getAttribute("data-in-use");

    expect(line.textContent).toBe(
      "No item met the phrase, -word or OR as written, so those conditions were dropped."
    );
    expect(inUse("phrase")).toBe("false");
    expect(inUse("exclude")).toBe("false");
    expect(forms.textContent).not.toContain("in use");
    expect(screen.getAllByRole("option")).toHaveLength(3);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an answer whose keyword half left words out says how many, and one that used every word says nothing", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    query: { broadened: false, operators: [], words_left_out: 50 },
  });
  const view = renderPalette();

  try {
    await searchFor(user, "brass astrolabe");
    const line = await screen.findByTestId("search-words-left-out");
    expect(line.textContent).toBe(
      "This search has too many different words, so 50 words were left out of the keyword search. Items that match only what was left out can be missing from the results and the count."
    );
    expect(screen.queryByTestId("search-degraded")).toBeNull();
    search.mockResolvedValue(searchAnswer(results));
    await searchFor(user, "brass quillfeather");
    await waitFor(() => expect(screen.queryByTestId("search-words-left-out")).toBeNull());
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test.each([
  [SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE, "is not running"],
  [SEARCH_DEGRADED_MEANING_TIMEOUT, "timed out"],
])("shows hits with a notice after %s", async (degraded, message) => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    degraded,
  });
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    const line = await screen.findByTestId("search-degraded");

    expect(line.textContent).toBe(
      `Searching words only: meaning search ${message}, so a hit that uses other words may be missing.`
    );
    expect(screen.getAllByRole("option")).toHaveLength(3);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("shows hits with a notice while the search indexes are still being built", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    degraded: SEARCH_DEGRADED_INDEXES_BUILDING,
  });
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    const line = await screen.findByTestId("search-degraded");

    expect(line.textContent).toBe(
      "The search indexes are still being built after a deploy, so a hit may be missing or ranked lower."
    );
    expect(screen.getAllByRole("option")).toHaveLength(3);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("shows hits with a notice when meaning search left part of its search out", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    degraded: SEARCH_DEGRADED_MEANING_PARTIAL,
  });
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    const line = await screen.findByTestId("search-degraded");

    expect(line.textContent).toBe(
      "Part of the meaning search did not run, so some results were found by their words only, and one that uses other words may be missing."
    );
    expect(line.textContent).not.toContain("not running");
    expect(screen.getAllByRole("option")).toHaveLength(3);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

async function openFilters(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: /^Filters(?: · \d+)?$/ }));
}

function bar(): HTMLElement {
  return controlBar("the search bar");
}

test("the bar's controls are one control row, and nothing above the hits draws a second box", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    const dialog = screen.getByRole("dialog", { name: "Search" });
    const rows = dialog.querySelectorAll(`[data-control="${CONTROL.controlRow}"]`);
    const boxes = dialog.querySelectorAll(`[data-control="${CONTROL.searchBox}"]`);

    expect(rows).toHaveLength(1);
    expect(boxes).toHaveLength(1);
    expect(boxes[0]).toBe(input);
    expect(rows[0]?.contains(input)).toBe(true);
    expect(rows[0]?.querySelector(`[data-control="${CONTROL.panelTrigger}"]`)).toBe(
      screen.getByRole("button", { name: "Filters" })
    );
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a chip narrows the search, reads back in the person's words, and comes off again", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    expect(search).toHaveBeenLastCalledWith("astrolabe", { keywords_only: true }, aborts);

    await openFilters(user);
    await user.click(screen.getByRole("button", { name: "Status" }));
    await user.click(screen.getByRole("option", { name: "In progress" }));
    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith(
        "astrolabe",
        { keywords_only: true, status: "in_progress" },
        aborts
      )
    );

    const chip = within(bar()).getByRole("button", { name: "Remove Status In progress filter" });
    expect(chip.textContent).toContain("Status In progress");
    expect(chip.textContent).not.toContain("status:in_progress");
    expect(within(bar()).getByRole("button", { name: "Filters · 1" })).toBeTruthy();
    expect(chip.getAttribute("data-control")).toBe(CONTROL.chip);
    expect(chip.closest(`[data-control="${CONTROL.controlRow}"]`)).not.toBeNull();

    await user.click(chip);
    await waitFor(() => expect(screen.queryByText("Status In progress")).toBeNull());
    await openFilters(user);
    expect(screen.getByRole("button", { name: "Status" })).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a date typed in Updated since narrows the search only once its year is whole", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await openFilters(user);
    const box = screen.getByLabelText("Updated since");
    // reports is set as it would report it.
    fireEvent.change(box, { target: { value: "0002-11-22" } });
    expect(screen.getByLabelText("Updated since")).toBe(box);
    expect(screen.queryByRole("button", { name: /^Remove Updated since/ })).toBeNull();
    // The same box once the year's last digit is typed.
    fireEvent.change(box, { target: { value: "2026-11-22" } });
    await waitFor(() =>
      expect(within(bar()).getByRole("button", { name: /^Remove Updated since/ })).not.toBeNull()
    );
    expect(screen.queryByLabelText("Updated since")).toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a filter changed under the same words marks the first hit, and not the one marked before", async () => {
  const user = userOnFakeClock();
  const [first, second] = [issueHit("LEGION-3"), issueHit("LEGION-4")];
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([first, second]));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(second));

    await openFilters(user);
    await user.click(screen.getByRole("button", { name: "Status" }));
    await user.click(screen.getByRole("option", { name: "In progress" }));
    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith(
        "astrolabe",
        { keywords_only: true, status: "in_progress" },
        aborts
      )
    );
    await waitFor(() => expect(input).toHaveAttribute("aria-activedescendant", optionId(first)));
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a project picked in the panel narrows the search and reads back as its chip", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key: "INFRA",
      name: "Infra",
      open_asks: 0,
      proven_sessions: false,
    },
  ]);
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await openFilters(user);
    await user.click(await screen.findByRole("button", { name: "Project" }));
    await user.click(await screen.findByRole("option", { name: "INFRA" }));

    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith(
        "astrolabe",
        { keywords_only: true, project: ["INFRA"] },
        aborts
      )
    );
    expect(
      within(bar()).getByRole("button", { name: "Remove Project INFRA filter" })
    ).not.toBeNull();
  } finally {
    listProjects.mockRestore();
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function textBoxes(): Element[] {
  return [
    ...document.querySelectorAll('input[type="search"], input[type="text"], input:not([type])'),
  ];
}

function picks(name: RegExp): HTMLElement[] {
  return [
    ...screen.queryAllByRole("button", { name }),
    ...screen.queryAllByRole("option", { name }),
  ];
}

test("the bar's Project and Status lists each hold a text box that narrows their options", async () => {
  const user = userOnFakeClock();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(
    ["INFRA", "CORE"].map((key) => ({
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key,
      name: key === "INFRA" ? "Infra" : "Core",
      open_asks: 0,
      proven_sessions: false,
    }))
  );
  const view = renderPalette();

  try {
    const lists = [
      { menu: "Project", word: "COR", kept: /^CORE\b/, gone: /^INFRA\b/ },
      { menu: "Status", word: "progress", kept: /^In progress\b/, gone: /^Todo\b/ },
    ];
    for (const { menu, word, kept, gone } of lists) {
      await openFilters(user);
      const before = new Set(textBoxes());
      await user.click(await screen.findByRole("button", { name: menu }));
      await waitFor(() => expect(picks(gone).length).toBeGreaterThan(0));
      const own = textBoxes().filter((box) => !before.has(box));
      expect(own, `the ${menu} list holds no text box of its own`).toHaveLength(1);
      await user.type(own[0] as HTMLElement, word);
      await waitFor(() =>
        expect(picks(gone), `"${word}" leaves ${gone} in the ${menu} list`).toHaveLength(0)
      );
      expect(picks(kept).length, `"${word}" takes ${kept} out of the ${menu} list`).toBeGreaterThan(
        0
      );
      await user.keyboard("{Escape}");
      await user.keyboard("{Escape}");
    }
  } finally {
    listProjects.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the bar's Project list says its projects are loading, then that they could not be loaded, and never that there are none", async () => {
  const user = userOnFakeClock();
  const read = Promise.withResolvers<Project[]>();
  const listProjects = spyOn(api, "listProjects").mockReturnValue(read.promise);
  const view = renderPalette();

  try {
    await openFilters(user);
    await user.click(await screen.findByRole("button", { name: "Project" }));
    const list = await screen.findByRole("listbox", { name: "Project options" });
    const panel = list.parentElement as HTMLElement;
    expect(list).toHaveTextContent("Loading projects…");
    expect(within(panel).queryByText("No projects yet")).toBeNull();

    await act(async () => {
      read.reject(new Error("projects unreachable"));
      await read.promise.catch(() => undefined);
    });
    expect(await within(panel).findByText("Could not load projects.")).toBeTruthy();
    expect(within(panel).queryByText("Loading projects…")).toBeNull();
    expect(within(panel).queryByText("No projects yet")).toBeNull();
  } finally {
    listProjects.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("after Shift+Tab out of the Project list, Escape closes the panel, and the next Escape the bar", async () => {
  const user = userOnFakeClock();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key: "INFRA",
      name: "Infra",
      open_asks: 0,
      proven_sessions: false,
    },
  ]);
  let closed = 0;
  const view = renderPalette({
    onClose: () => {
      closed += 1;
    },
  });

  try {
    await openFilters(user);
    await user.click(await screen.findByRole("button", { name: "Project" }));
    const box = await screen.findByRole("combobox", { name: "Search projects" });
    act(() => box.focus());
    await user.tab({ shift: true });
    expect(screen.queryByRole("listbox", { name: "Project options" })).toBeNull();
    expect(screen.getByRole("button", { name: "Project" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull();
    expect(screen.getByRole("button", { name: "Filters" })).toHaveFocus();
    expect(closed).toBe(0);
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    listProjects.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("with a plan waiting one press away, Escape in the Author list closes the list, then the panel, then the bar, and Enter there picks the person, never approving or stopping the plan", async () => {
  const planBar = openBar();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice@example.com" },
    { login: "bob@example.com" },
  ]);
  const untouched = () => {
    expect(writes(planBar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([]);
    expect(writes(planBar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([]);
    expect(screen.getByTestId("kept-run")).toBeTruthy();
    expect(planBar.onClose).not.toHaveBeenCalled();
  };
  const typeInAuthor = async () => {
    await openFilters(planBar.user);
    await planBar.user.click(screen.getByRole("button", { name: "Author" }));
    await screen.findByRole("option", { name: "alice@example.com" });
    await planBar.user.click(screen.getByRole("combobox", { name: "Search people" }));
    await planBar.user.paste("ali");
    await flush();
  };
  try {
    await planSeen(planBar);
    planBar.reopen();
    await flush();
    untouched();
    await typeInAuthor();
    await planBar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByRole("combobox", { name: "Search people" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Filters" })).toBeTruthy();
    untouched();
    await planBar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull();
    untouched();
    await typeInAuthor();
    await planBar.user.keyboard("{Enter}");
    await flush();
    expect(
      within(bar()).getByRole("button", { name: "Remove Author alice@example.com filter" })
    ).toBeTruthy();
    untouched();
    if (screen.queryByRole("dialog", { name: "Filters" }) !== null) {
      await planBar.user.keyboard("{Escape}");
      await flush();
      expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull();
      untouched();
    }
    await planBar.user.keyboard("{Escape}");
    await flush();
    expect(planBar.onClose).toHaveBeenCalled();
    expect(writes(planBar, "PUT", "/api/v2/going-runs/run-1/plan-review")).toEqual([]);
    expect(writes(planBar, "PUT", "/api/v2/going-runs/run-1/state")).toEqual([]);
  } finally {
    listUsers.mockRestore();
    planBar.restore();
    resetKeptRun();
  }
});

test("the author is one of the people, or a typed text, and comes off again", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice@example.com" },
    { login: "bob@example.com" },
  ]);
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    for (const [typed, row, author] of [
      ["ali", "alice@example.com", "alice@example.com"],
      ["Session-01A", "Use Session-01A", "Session-01A"],
    ] as const) {
      await openFilters(user);
      expect(screen.queryByRole("searchbox", { name: "Author" })).toBeNull();
      await user.click(screen.getByRole("button", { name: "Author" }));
      await screen.findByRole("option", { name: "alice@example.com" });
      await user.click(screen.getByRole("combobox", { name: "Search people" }));
      await user.paste(typed);
      expect(search).toHaveBeenLastCalledWith("astrolabe", { keywords_only: true }, aborts);
      await user.click(screen.getByRole("option", { name: row }));
      await waitFor(() =>
        expect(search).toHaveBeenLastCalledWith(
          "astrolabe",
          { author, keywords_only: true },
          aborts
        )
      );

      const chip = within(bar()).getByRole("button", { name: `Remove Author ${author} filter` });
      expect(chip.textContent).toContain(`Author ${author}`);
      await user.click(chip);
      await waitFor(() =>
        expect(search).toHaveBeenLastCalledWith("astrolabe", { keywords_only: true }, aborts)
      );
    }
  } finally {
    listUsers.mockRestore();
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the page's project is the search's context, not a chip narrowing it", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issueFixture,
    artifacts: [{ ...specArtifact, issue_key: "LEGION-2", project: "LEGION" }],
    key: "LEGION-2",
    number: 2,
    project: "LEGION",
    status: "done",
    title: "Navigation instruments",
  });
  const view = renderPalette({ entries: ["/issues/LEGION-2/spec"] });

  try {
    await searchFor(user, "astrolabe");

    expect(search).toHaveBeenLastCalledWith(
      "astrolabe",
      { keywords_only: true, number_project: "LEGION" },
      aborts
    );
    expect(screen.queryByRole("button", { name: /^Remove Project/ })).toBeNull();
    await openFilters(user);
    expect(screen.getByRole("button", { name: "Project" })).not.toBeNull();
  } finally {
    search.mockRestore();
    getIssue.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

const [specHit, researchHit, discussionHit] = results;

function recordedTiers(
  words: SearchResult[],
  fused: SearchResult[]
): (query: string, options?: { keywords_only?: boolean }) => Promise<SearchResultsV2> {
  return (_query, options = {}) => {
    const keystroke = options.keywords_only === true;
    return Promise.resolve({
      ...searchAnswer(keystroke ? words : fused),
      offset: 3,
      search_id: keystroke ? "keystroke-search" : "full-search",
    });
  };
}

function storedHit(searchId: string, input: SearchOpenedHitInput): Promise<SearchOpenedHit> {
  return Promise.resolve({ ...input, opened_at: "2026-11-30T12:00:00Z", search_id: searchId });
}

function signedInClient(): QueryClient {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  return queryClient;
}

function listedOption(id: string): HTMLElement {
  const option = document.getElementById(id);
  if (option === null) throw new Error(`the bar lists no option ${id}`);
  return option;
}

test("opening a hit of the keystroke answer reports its record id and the hit's place in it", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockImplementation(
    recordedTiers(results, [researchHit, discussionHit, specHit])
  );
  const opened = spyOn(api, "reportOpenedHit").mockImplementation(storedHit);
  const view = renderPalette({ queryClient: signedInClient() });

  try {
    await searchFor(user, "astrolabe");
    expect(search.mock.calls).toHaveLength(1);
    expect(optionIds()).toEqual([
      optionId(specHit),
      optionId(discussionHit),
      optionId(researchHit),
    ]);

    await user.click(listedOption(optionId(discussionHit)));

    expect(screen.getByTestId("current-route").textContent).toBe(discussionHit.href);
    expect(opened.mock.calls).toEqual([
      [
        "keystroke-search",
        { id: "comment-2", kind: "comment", rank: 6 },
        expect.objectContaining({ key: expect.any(String), login: "alice" }),
      ],
    ]);
  } finally {
    search.mockRestore();
    opened.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("opening a hit of the full answer reports its record id and the hit's place in it", async () => {
  const user = userOnFakeClock();
  const later = issueHit("LEGION-4");
  const search = spyOn(api, "search").mockImplementation(
    recordedTiers(results, [researchHit, discussionHit, later, specHit])
  );
  const opened = spyOn(api, "reportOpenedHit").mockImplementation(storedHit);
  const view = renderPalette({ queryClient: signedInClient() });

  try {
    await searchFor(user, "astrolabe");
    await tick(MEANING_PAUSE_MS);
    await waitFor(
      () =>
        expect(optionIds()).toEqual([
          optionId(researchHit),
          optionId(discussionHit),
          optionId(specHit),
          optionId(later),
        ]),
      { timeout: 3000 }
    );

    await user.click(listedOption(optionId(specHit)));

    expect(screen.getByTestId("current-route").textContent).toBe(specHit.href);
    expect(opened.mock.calls).toEqual([
      [
        "full-search",
        { id: "document-2", kind: "document", rank: 7 },
        expect.objectContaining({ key: expect.any(String), login: "alice" }),
      ],
    ]);
  } finally {
    search.mockRestore();
    opened.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("closing the bar with no hit opened reports nothing", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockImplementation(recordedTiers(results, results));
  const opened = spyOn(api, "reportOpenedHit").mockImplementation(storedHit);
  const view = renderPaletteHost();

  try {
    await searchFor(user, "astrolabe");
    await tick(MEANING_PAUSE_MS);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Search" })).not.toBeInTheDocument();

    await tick(5000);
    expect(opened).not.toHaveBeenCalled();
  } finally {
    search.mockRestore();
    opened.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an opened hit refused as an unknown search is sent once more a second later, after the bar has closed", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockImplementation(recordedTiers(results, results));
  const unknownSearch = new ApiError(404, {
    code: "SEARCH_RECORD_NOT_FOUND",
    error: "no search record has this id",
  });
  const refused = Promise.withResolvers<SearchOpenedHit>();
  const opened = spyOn(api, "reportOpenedHit")
    .mockImplementationOnce(() => refused.promise)
    .mockImplementation(() => Promise.reject(unknownSearch));
  const view = renderPaletteHost();

  try {
    const input = await searchFor(user, "astrolabe");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(specHit));
    await user.keyboard("{Enter}");

    expect(screen.getByTestId("current-route").textContent).toBe(specHit.href);
    expect(screen.queryByRole("dialog", { name: "Search" })).not.toBeInTheDocument();
    expect(opened).toHaveBeenCalledTimes(1);
    await act(async () => {
      refused.reject(unknownSearch);
      await settle();
    });

    act(() => {
      jest.advanceTimersByTime(999);
    });
    expect(opened).toHaveBeenCalledTimes(1);
    await jump(1);
    expect(opened).toHaveBeenCalledTimes(2);
    const [first, second] = opened.mock.calls;
    expect(first?.slice(0, 2)).toEqual([
      "keystroke-search",
      { id: "document-2", kind: "document", rank: 4 },
    ]);
    expect(second?.slice(0, 2)).toEqual(first?.slice(0, 2));
    expect(second?.[2].key).toEqual(expect.any(String));
    expect(second?.[2].key).not.toBe(first?.[2].key);

    await tick(10_000);
    expect(opened).toHaveBeenCalledTimes(2);
  } finally {
    search.mockRestore();
    opened.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("an answer with no search id reports no opened hit", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({ ...searchAnswer(results), offset: 3 });
  const opened = spyOn(api, "reportOpenedHit").mockImplementation(storedHit);
  const view = renderPaletteHost();

  try {
    await searchFor(user, "astrolabe");
    await user.click(listedOption(optionId(discussionHit)));
    expect(screen.getByTestId("current-route").textContent).toBe(discussionHit.href);
    expect(screen.queryByRole("dialog", { name: "Search" })).not.toBeInTheDocument();

    await tick(5000);
    expect(opened).not.toHaveBeenCalled();
  } finally {
    search.mockRestore();
    opened.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function taskFormHit(issue: number, tree: DisplayTree, eligible?: number[]): SearchResult {
  return {
    artifact: { name: "spec.md", slug: "spec" },
    href: `/issues/LEGION-${issue}/spec?q=charlie`,
    id: `document-${issue}`,
    kind: "document",
    owner: {
      key: `LEGION-${issue}`,
      kind: "issue",
      status: "todo",
      title: "Navigation instruments",
    },
    rank: 1 - issue / 100,
    snippet: "- [x] <!-- -->\n  # Heading <mark>CHARLIE</mark>",
    snippet_tree: tree,
    ...(eligible === undefined ? {} : { snippet_tree_task_comments: eligible }),
  };
}

function plainCommentThenForm(): DisplayTree {
  const [paragraph] = formTree("inline-drawing-plain-paragraph").content as DisplayTree[];
  const form = formTree("task-form-checked-heading");
  return { ...form, content: [paragraph, ...(form.content as DisplayTree[])] };
}

test("a hit's snippet hides only the comments the server names as the task form's", async () => {
  const user = userOnFakeClock();
  const named = taskFormHit(2, formTree("task-form-checked-heading"), [0]);
  const namedReference = taskFormHit(3, withoutFormComments(formTree("task-form-checked-heading")));
  const unnamed = taskFormHit(4, formTree("task-form-checked-heading"));
  const onlyTheForm = taskFormHit(5, plainCommentThenForm(), [1]);
  const onlyTheFormReference = taskFormHit(6, withoutFormComments(plainCommentThenForm()));
  const hits = [named, namedReference, unnamed, onlyTheForm, onlyTheFormReference];
  const before = hits.map((hit) => structuredClone(hit.snippet_tree));
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(hits));
  const view = renderPalette();

  try {
    await searchFor(user, "charlie");
    const previews = await waitFor(() =>
      hits.map((hit) => {
        const found = document
          .getElementById(optionId(hit))
          ?.querySelector<HTMLElement>("[data-markdown-preview]");
        expect(found?.textContent).toContain("Heading CHARLIE");
        return found as HTMLElement;
      })
    );
    const [drawnNamed, drawnNamedReference, drawnUnnamed, drawnOnly, drawnOnlyReference] = previews;
    const commentsIn = (preview: HTMLElement) =>
      (preview.textContent ?? "").split(COMMENT).length - 1;
    expect(drawnNamed.innerHTML).toBe(drawnNamedReference.innerHTML);
    expect(commentsIn(drawnNamed), "the comment the server names").toBe(0);
    expect(commentsIn(drawnUnnamed), "a hit that names none").toBe(1);
    expect(drawnOnly.innerHTML).toBe(drawnOnlyReference.innerHTML);
    expect(commentsIn(drawnOnly), "the comment the server does not name").toBe(1);
    expect(
      hits.map((hit) => hit.snippet_tree),
      "each hit's tree reads as it did before"
    ).toEqual(before);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

async function askAfterAPause() {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: false,
    model_configured: false,
  });
  const view = renderPalette({ queryClient: signedInClient() });
  try {
    await searchFor(user, "where does the astrolabe log stand");
    await tick(MEANING_PAUSE_MS);
    await settle();
    return {
      capabilityReads: capability.mock.calls.length,
      card: screen.queryByTestId("going-answer"),
      note: screen.queryByTestId("going-cannot-answer"),
    };
  } finally {
    search.mockRestore();
    capability.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
}

test("a paused question reads the capability and says no model answers", async () => {
  const on = await askAfterAPause();
  expect(on.capabilityReads).toBe(1);
  expect(on.note?.textContent).toBe("Answers are off on this Dispatch: it has no answering model.");
});

async function askAServerThatSays(
  capabilityAnswer: Record<string, unknown>
): Promise<{ card: HTMLElement | null; note: HTMLElement | null; slot: HTMLElement | null }> {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const said: Record<string, unknown> = {
    answer: { configured: true, model: "stand-in" },
    can_change: true,
    model_configured: true,
    ...capabilityAnswer,
  };
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue(said as GoingCapability);
  const asked = spyOn(api, "createGoingRequest").mockImplementation(
    () => new Promise(() => undefined)
  );
  const view = renderPalette({ queryClient: signedInClient() });
  try {
    await searchFor(user, "where does the astrolabe log stand");
    await tick(MEANING_PAUSE_MS);
    await settle();
    return {
      card: screen.queryByTestId("going-answer"),
      note: screen.queryByTestId("going-cannot-answer"),
      slot: screen.queryByTestId("going-answer-slot"),
    };
  } finally {
    search.mockRestore();
    capability.mockRestore();
    asked.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
}

test("a server that says nothing about answering still draws the answer card", async () => {
  const said = await askAServerThatSays({});
  expect(said.slot).not.toBeNull();
  expect(said.note).toBeNull();
});

test("a server that says it answers nothing draws no answer box at all", async () => {
  const said = await askAServerThatSays({ can_answer: false });
  expect(said.slot).toBeNull();
  expect(said.card).toBeNull();
  expect(said.note).toBeNull();
});

test("a capability read that fails says in words that the bar only searches, and Retry reads it again", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const capability = spyOn(api, "getGoingCapability").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "try later" })
  );
  const view = renderPalette({ queryClient: signedInClient() });
  try {
    await searchFor(user, "set LEGION-3 to P1");
    await settle();
    const note = screen.getByTestId("search-capability-failed");
    expect(note.textContent).toContain(
      "Could not check whether the bar can ask or change things, so it only searches."
    );
    capability.mockResolvedValue({
      answer: { configured: false, model: "" },
      can_answer: false,
      can_change: true,
      model_configured: false,
    });
    await user.click(within(note).getByRole("button", { name: "Retry" }));
    await tick(150);
    await settle();
    expect(capability).toHaveBeenCalledTimes(2);
    expect(screen.queryByTestId("search-capability-failed")).toBeNull();
    expect(document.getElementById("search-option-do")).not.toBeNull();
  } finally {
    search.mockRestore();
    capability.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the bar with no run keeps a Close for a reader with no keyboard", async () => {
  const closed = jest.fn();
  const view = renderPalette({ onClose: closed });
  try {
    const close = document.querySelector("[data-bar-close]");
    if (close === null) throw new Error("the bar has no way out");
    expect(close.className).toContain("touch-floor:flex");
    expect(close.className).toContain("hidden");
    await userOnFakeClock().click(
      within(close as HTMLElement).getByRole("button", { name: "Close" })
    );
    expect(closed).toHaveBeenCalled();
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

test("on a phone the bar fills the screen below its top edge, so nothing under it shows below it", () => {
  const view = renderPalette();
  try {
    const shown = screen.getByRole("dialog", { name: "Search" });
    expect(shown.className.split(" ")).toContain(
      "h-[calc(100dvh_-_var(--spacing)*12_-_var(--dialog-foot,0px))]"
    );
    expect(shown.className.split(" ")).toContain("top-12");
    expect(shown.className.split(" ")).toContain("md:h-auto");
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

async function underTheCapability<T>(run: () => Promise<T>): Promise<T> {
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: false,
    model_configured: false,
  });
  try {
    return await run();
  } finally {
    capability.mockRestore();
  }
}

interface EnterAfterMeaning {
  readonly activeDescendant: string | null;
  readonly route: string | null;
  readonly selected: string | null;
}

function enterAfterAnEmptyKeywordAnswer(): Promise<EnterAfterMeaning> {
  return underTheCapability(async () => {
    const user = userOnFakeClock();
    const found = issueHit("LEGION-3");
    const search = spyOn(api, "search").mockImplementation(bothTiers([], [found]));
    const view = renderPalette({ queryClient: signedInClient() });
    try {
      await typeAndWait(user, "astrolabe", 150);
      await waitFor(() => expect(search.mock.calls).toHaveLength(1));
      await tick(MEANING_PAUSE_MS);
      await waitFor(() => expect(optionIds()).toContain(optionId(found)), { timeout: 3000 });
      const option = listedOption(optionId(found));
      const shown = {
        activeDescendant: screen
          .getByRole("combobox", { name: "Search" })
          .getAttribute("aria-activedescendant"),
        selected: option.getAttribute("aria-selected"),
      };
      await user.keyboard("{Enter}");
      return { ...shown, route: screen.getByTestId("current-route").textContent };
    } finally {
      search.mockRestore();
      view.unmount();
      view.queryClient.clear();
    }
  });
}

test("a hit that only the meaning search finds after an empty keyword answer takes the highlight and Enter opens it", async () => {
  expect(await enterAfterAnEmptyKeywordAnswer()).toEqual({
    activeDescendant: optionId(issueHit("LEGION-3")),
    route: "/issues/LEGION-3",
    selected: "true",
  });
});

function cutHitText(): Promise<string> {
  return underTheCapability(async () => {
    const user = userOnFakeClock();
    const cut: SearchResult = {
      ...issueHit("LEGION-3"),
      snippet: "Research <mark>astrolabe</mark> history.",
      snippet_tree: {
        ...snippetTree("Research <mark>astrolabe</mark> history."),
        attrs: { cutEnd: true, cutStart: true },
      },
    };
    const search = spyOn(api, "search").mockResolvedValue(searchAnswer([cut]));
    const view = renderPalette({ queryClient: signedInClient() });
    try {
      await searchFor(user, "astrolabe");
      return listedOption(optionId(cut)).textContent ?? "";
    } finally {
      search.mockRestore();
      view.unmount();
      view.queryClient.clear();
    }
  });
}

test("a cut snippet draws an ellipsis at each cut end", async () => {
  const text = await cutHitText();
  expect(text).toContain("…Research");
  expect(text).toContain("history.…");
});

function linkLooks(): Promise<{ answer: string | null; snippet: string | null }> {
  return underTheCapability(async () => {
    await warmMarkdownRenderer();
    const user = userOnFakeClock();
    const linked: SearchResult = {
      ask: {
        answer: {
          at: "2026-10-01T00:00:00Z",
          selected: [],
          text: "Read [the answer plan](https://example.com/answer).",
          user: "alice",
        },
        state: "answered",
      },
      href: "/issues/LEGION-5/asks/linked",
      id: "linked",
      kind: "ask",
      owner: { key: "LEGION-5", kind: "issue", status: "todo", title: "Orrery" },
      rank: 1,
      snippet: "Read the plan for the <mark>orrery</mark>",
      snippet_tree: {
        content: [
          {
            attrs: { blockId: "b-000001" },
            content: [
              { text: "Read ", type: "text" },
              {
                marks: [{ attrs: { href: "https://example.com/plan" }, type: "link" }],
                text: "the plan",
                type: "text",
              },
              { text: " for the ", type: "text" },
              { marks: [{ type: "searchHighlight" }], text: "orrery", type: "text" },
            ],
            type: "paragraph",
          },
        ],
        type: "doc",
      },
    };
    const search = spyOn(api, "search").mockResolvedValue(searchAnswer([linked]));
    const view = renderPalette({ queryClient: signedInClient() });
    try {
      await searchFor(user, "orrery");
      const option = listedOption(optionId(linked));
      const look = (text: string) =>
        Array.from(option.querySelectorAll("[data-markdown-link]"))
          .find((link) => link.textContent?.trim() === text)
          ?.getAttribute("data-link-look") ?? null;
      await waitFor(() =>
        expect(
          Array.from(option.querySelectorAll("[data-markdown-link]"), (link) =>
            link.textContent?.trim()
          )
        ).toEqual(["the plan", "the answer plan"])
      );
      return { answer: look("the answer plan"), snippet: look("the plan") };
    } finally {
      search.mockRestore();
      view.unmount();
      view.queryClient.clear();
    }
  });
}

test("links in a hit's snippet and in its ask's answer read as text", async () => {
  expect(await linkLooks()).toEqual({ answer: "text", snippet: "text" });
});

test("the box asks while the model setting or the login is not known yet, and says Search… only once the server says it has no model", async () => {
  const noModel: GoingCapability = {
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: false,
    model_configured: false,
  };
  const model: GoingCapability = {
    answer: { configured: true, model: "stand-in" },
    can_answer: true,
    can_change: true,
    model_configured: true,
  };
  const words = () => screen.getByRole("combobox", { name: "Search" }).getAttribute("placeholder");
  let say: (capability: GoingCapability) => void = () => undefined;
  const capability = spyOn(api, "getGoingCapability").mockImplementation(
    () =>
      new Promise((resolve) => {
        say = resolve;
      })
  );
  const view = renderPalette({ queryClient: signedInClient() });
  try {
    await tick(0);
    expect(words(), "the model setting is not known yet").toBe("Search or ask…");
    say(noModel);
    await tick(0);
    expect(words(), "the server has no model").toBe("Search…");
    act(() => {
      view.queryClient.setQueryData(goingCapabilityQuery().queryKey, model);
    });
    await tick(0);
    expect(words(), "the server has a model").toBe("Search or ask…");
  } finally {
    capability.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
  const whoAmI = spyOn(api, "whoAmI").mockImplementation(() => new Promise(() => undefined));
  const known = spyOn(api, "getGoingCapability").mockResolvedValue(model);
  const unsigned = renderPalette();
  try {
    await tick(0);
    expect(words(), "the login is not known yet").toBe("Search or ask…");
  } finally {
    whoAmI.mockRestore();
    known.mockRestore();
    unsigned.unmount();
    unsigned.queryClient.clear();
  }
});

test("with the box empty, Recent lists the five items read last, and the store keeps the older ones", async () => {
  const stored = userPreferenceStorageKey("alice", "search.recents");
  window.localStorage.removeItem(stored);
  for (const at of [1, 2, 3, 4, 5, 6, 7]) {
    recordRecent("alice", { label: `CORE-${at} Item ${at}`, path: `/issues/CORE-${at}` });
  }
  const view = renderPalette({ queryClient: signedInClient() });
  const prefix = "search-option-recent-";
  const listed = () =>
    [...document.querySelectorAll<HTMLElement>(`[id^="${prefix}"]`)].map((option) =>
      option.id.slice(prefix.length)
    );
  try {
    await waitFor(() => expect(listed().length).toBeGreaterThan(0));
    expect(listed()).toEqual([
      "/issues/CORE-7",
      "/issues/CORE-6",
      "/issues/CORE-5",
      "/issues/CORE-4",
      "/issues/CORE-3",
    ]);
    expect(readRecents("alice").map((item) => item.path)).toContain("/issues/CORE-2");
  } finally {
    view.unmount();
    view.queryClient.clear();
    window.localStorage.removeItem(stored);
  }
});

test("the box says what it takes, and Shift+Enter writes a new line where Enter would open a row", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const box = await searchFor(user, "astrolabe");
    expect(box).toHaveAttribute("placeholder", "Search…");
    await user.keyboard("{Shift>}{Enter}{/Shift}diagram");
    expect(box.value).toBe("astrolabe\ndiagram");
    expect(screen.getByTestId("current-route").textContent).toBe("/");
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("Backspace inside the words deletes a letter, and at their start widens the scope", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issueFixture,
    key: "LEGION-2",
    number: 2,
    project: "LEGION",
    title: "Navigation instruments",
  });
  const view = renderPalette({ entries: ["/issues/LEGION-2/spec"] });
  const chip = () => screen.getByTestId("search-scope").textContent;

  try {
    const box = await searchFor(user, "astrolabe");
    await user.keyboard("{Backspace}");
    expect(box.value).toBe("astrolab");
    expect(chip()).toContain("Acting on LEGION-2");
    await user.keyboard("{ArrowLeft>8/}{Backspace}");
    expect(box.value).toBe("astrolab");
    expect(chip()).toContain("Acting on the project LEGION");
  } finally {
    search.mockRestore();
    getIssue.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("the search forms show only behind Filters, whatever the words", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();
  const forms = () => screen.queryByRole("list", { name: "What the words can do" });

  try {
    await searchFor(user, "brass astrolabe");
    expect(forms()).toBeNull();
    await searchFor(user, '"brass astrolabe');
    expect(forms()).toBeNull();
    await openFilters(user);
    expect(forms()).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("a hit's second line shows only when its words add to the title above it", async () => {
  const user = userOnFakeClock();
  const repeats: SearchResult = {
    href: "/issues/LEGION-3",
    id: "LEGION-3",
    kind: "issue",
    owner: { key: "LEGION-3", kind: "issue", status: "todo", title: "Instrument research" },
    rank: 2,
    snippet: "<mark>Instrument</mark> research",
  };
  const adds: SearchResult = {
    href: "/issues/LEGION-4",
    id: "LEGION-4",
    kind: "issue",
    owner: { key: "LEGION-4", kind: "issue", status: "todo", title: "Instrument history" },
    rank: 1,
    snippet: "The <mark>instrument</mark> maker's log from the first voyage",
  };
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([repeats, adds]));
  const view = renderPalette();
  const hiddenLine = (name: RegExp) =>
    screen.getByRole("option", { name }).querySelector(".sr-only")?.textContent ?? null;

  try {
    await searchFor(user, "instrument");
    expect(hiddenLine(/^issue Instrument research/)).toContain("Instrument research");
    expect(hiddenLine(/^issue The instrument maker's log/)).toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function onAPhone(): () => void {
  const matchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => undefined,
      matches: query === PHONE_VIEWPORT_QUERY,
      media: query,
      removeEventListener: () => undefined,
    }) as unknown as MediaQueryList) as typeof window.matchMedia;
  return () => {
    window.matchMedia = matchMedia;
  };
}

const instrumentOwner = {
  key: "LEGION-4",
  kind: "issue" as const,
  status: "todo" as const,
  title: "Instrument history",
};

const instrumentLog: SearchResult = {
  href: "/issues/LEGION-4",
  id: "LEGION-4",
  kind: "issue",
  owner: instrumentOwner,
  rank: 1,
  snippet: "The <mark>instrument</mark> maker's log from the first voyage",
};

const instrumentLost: SearchResult = {
  href: "/issues/LEGION-4#comment-1",
  id: "comment-1",
  kind: "comment",
  owner: instrumentOwner,
  rank: 2,
  snippet: "A second <mark>instrument</mark> was lost at sea",
};

const instrumentCase: SearchResult = {
  href: "/issues/LEGION-5",
  id: "LEGION-5",
  kind: "issue",
  owner: { key: "LEGION-5", kind: "issue", status: "todo", title: "Instrument case" },
  rank: 3,
  snippet: "Instrument case",
};

const ALL_HITS_ROW = "search-option-all-hits";

test("on a phone an issue shows its first hit alone, so its title and at most one second line", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([instrumentLog, instrumentLost])
  );
  const desktop = onAPhone();
  const view = renderPalette();

  try {
    await searchFor(user, "instrument");
    expect(screen.getByRole("option", { name: /maker's log/ })).toBeTruthy();
    expect(screen.queryByRole("option", { name: /lost at sea/ })).toBeNull();
  } finally {
    desktop();
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

function ScopeProbe(): ReactNode {
  const address = usePageAddress();
  const [openedAt] = useState(() => readOpening(address));
  const scope = useBarScope(openedAt);
  return <output data-testid="scope-context">{JSON.stringify(scope.context)}</output>;
}

function probedContext(entries: readonly string[]): Record<string, unknown> {
  const view = renderPalette({ control: <ScopeProbe />, entries: [...entries] });
  try {
    return JSON.parse(screen.getByTestId("scope-context").textContent ?? "{}") as Record<
      string,
      unknown
    >;
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
}

test("a run's context carries the issues ticked on the page and the agent session it shows", () => {
  setSelectedIssues(["LEGION-1", "LEGION-2"]);
  try {
    expect(probedContext(["/projects/LEGION/issues"]).issues).toEqual(["LEGION-1", "LEGION-2"]);
  } finally {
    setSelectedIssues([]);
  }
  const onAList = probedContext(["/projects/LEGION/issues"]);
  expect(onAList.issues).toEqual([]);
  expect(onAList.session).toBe("");
  const session = "01a2c13c-25fe-72f3-997c-fe1d775a159c";
  expect(probedContext([`/agents/${session}/live`]).session).toBe(session);
});

test("a run's context carries the text the person selected, as the reference of its block", () => {
  const holder = document.createElement("div");
  const paragraph = document.createElement("p");
  paragraph.setAttribute(BLOCK_ID_ATTRIBUTE, "r1");
  paragraph.textContent = "The sextant sights the horizon.";
  holder.append(paragraph);
  document.body.append(holder);
  const range = document.createRange();
  const words = paragraph.firstChild ?? paragraph;
  range.setStart(words, 0);
  range.setEnd(words, (words.textContent ?? "").length);
  window.getSelection()?.removeAllRanges();
  window.getSelection()?.addRange(range);
  try {
    expect(probedContext(["/issues/LEGION-2/spec"]).block).toBe("dispatch://LEGION-2/spec#b-r1");
    window.getSelection()?.removeAllRanges();
    expect(probedContext(["/issues/LEGION-2/spec"]).block).toBe("");
  } finally {
    window.getSelection()?.removeAllRanges();
    holder.remove();
  }
});

test("issues selected on a list are what the bar's chip names, and four or more end in a count", () => {
  for (const [selected, words] of [
    [[], "Acting on the project LEGION"],
    [["LEGION-1", "LEGION-2"], "Acting on LEGION-1 and LEGION-2"],
    [
      ["LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"],
      "Acting on LEGION-1, LEGION-2, LEGION-3 and 1 more",
    ],
  ] as const) {
    setSelectedIssues(selected);
    const view = renderPalette({ entries: ["/projects/LEGION/issues"] });
    try {
      expect(screen.getByTestId("search-scope").textContent).toBe(words);
    } finally {
      setSelectedIssues([]);
      view.unmount();
      view.queryClient.clear();
    }
  }
});

test("on a phone a last row shows every hit with the first hidden one chosen, by arrow keys and Enter or by a tap, until new words", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([instrumentLog, instrumentLost, instrumentCase])
  );
  const desktop = onAPhone();
  const view = renderPalette();

  try {
    const input = await searchFor(user, "instrument");
    expect(optionIds()).toEqual([optionId(instrumentLog), optionId(instrumentCase), ALL_HITS_ROW]);
    expect(screen.getByRole("option", { name: "Show all 3 hits" }).id).toBe(ALL_HITS_ROW);

    await user.keyboard("{ArrowUp}");
    expect(input).toHaveAttribute("aria-activedescendant", ALL_HITS_ROW);
    await user.keyboard("{Enter}");
    expect(optionIds()).toEqual([
      optionId(instrumentLog),
      optionId(instrumentLost),
      optionId(instrumentCase),
    ]);
    expect(input).toHaveAttribute("aria-activedescendant", optionId(instrumentLost));

    await user.type(input, "s");
    await tick(150);
    await waitFor(() =>
      expect(optionIds()).toEqual([optionId(instrumentLog), optionId(instrumentCase), ALL_HITS_ROW])
    );
    await user.click(screen.getByRole("option", { name: "Show all 3 hits" }));
    expect(optionIds()).toEqual([
      optionId(instrumentLog),
      optionId(instrumentLost),
      optionId(instrumentCase),
    ]);
    expect(input).toHaveAttribute("aria-activedescendant", optionId(instrumentLost));
  } finally {
    desktop();
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("on a phone with no hidden hit, and on a desktop, the list has no row to show all hits", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(
    searchAnswer([instrumentLog, instrumentCase])
  );
  const desktop = onAPhone();
  const view = renderPalette();

  try {
    await searchFor(user, "instrument");
    expect(optionIds()).toEqual([optionId(instrumentLog), optionId(instrumentCase)]);
  } finally {
    desktop();
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }

  const wide = spyOn(api, "search").mockResolvedValue(
    searchAnswer([instrumentLog, instrumentLost, instrumentCase])
  );
  const wideView = renderPalette();
  try {
    await searchFor(user, "instrument");
    expect(optionIds()).toEqual([
      optionId(instrumentLog),
      optionId(instrumentLost),
      optionId(instrumentCase),
    ]);
  } finally {
    wide.mockRestore();
    wideView.unmount();
    wideView.queryClient.clear();
  }
});

const PARSER: SearchResult = {
  ...issueHit("LEGION-8"),
  owner: { key: "LEGION-8", kind: "issue", status: "todo", title: "Set the parser to P1" },
  snippet: "Set the parser to P1",
};

function changingBar(hits: SearchResult[]): {
  readonly search: Mock<typeof api.search>;
  readonly sent: Mock<typeof api.send>;
  readonly restore: () => void;
} {
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(hits));
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: true,
    model_configured: false,
  });
  const sent = spyOn(api, "send").mockImplementation(
    (() => new Promise(() => undefined)) as typeof api.send
  );
  return {
    restore: () => {
      search.mockRestore();
      capability.mockRestore();
      sent.mockRestore();
      resetKeptRun();
    },
    search,
    sent,
  };
}

test("an exact title that reads as a change, entered before its search answers, opens its issue and plans nothing", async () => {
  const user = userOnFakeClock();
  const bar = changingBar([issueHit("LEGION-3"), PARSER]);
  const view = renderPalette({ queryClient: signedInClient() });
  try {
    await tick(0);
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.click(input);
    await user.paste("set the parser to P1");
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    expect(bar.search).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    await tick(KEYSTROKE_DEBOUNCE_MS);
    expect(bar.sent.mock.calls).toEqual([]);
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-8");
  } finally {
    bar.restore();
    view.unmount();
    view.queryClient.clear();
  }
});

test("change words entered before their search answers are kept, and plan the change once the server names the line Do", async () => {
  const user = userOnFakeClock();
  const bar = changingBar([]);
  const searched = Promise.withResolvers<void>();
  bar.search.mockImplementation(async () => {
    await searched.promise;
    return searchAnswer([issueHit("LEGION-3")]);
  });
  const view = renderPalette({ queryClient: signedInClient() });
  try {
    await tick(0);
    const input = screen.getByRole("combobox", { name: "Search" });
    await user.click(input);
    await user.paste("set the parser to P1");
    await user.keyboard("{Enter}");
    await tick(KEYSTROKE_DEBOUNCE_MS);
    expect(bar.search).toHaveBeenCalledTimes(1);
    expect(bar.sent.mock.calls).toEqual([]);
    await act(async () => searched.resolve());
    await tick(0);
    expect(bar.sent.mock.calls).toEqual([]);
    await tick(600, 50);
    await waitFor(() =>
      expect(bar.sent.mock.calls.map(([request]) => request.body)).toEqual([
        expect.objectContaining({ line: "do", words: "set the parser to P1" }),
      ])
    );
    expect(screen.getByTestId("current-route").textContent).toBe("/");
  } finally {
    searched.resolve();
    bar.restore();
    view.unmount();
    view.queryClient.clear();
  }
});

for (const words of ["1042", "legion-1042", "LEGION 1042"]) {
  test(`the issue that ${words} names goes before an issue titled ${words}, and Enter opens it`, async () => {
    const user = userOnFakeClock();
    const numbered = issueHit("LEGION-1042");
    const other = issueHit("LEGION-3");
    const titled: SearchResult = {
      ...issueHit("LEGION-7"),
      owner: { key: "LEGION-7", kind: "issue", status: "todo", title: words },
      snippet: words,
    };
    const search = spyOn(api, "search").mockResolvedValue(searchAnswer([numbered, other, titled]));
    const view = renderPalette();
    try {
      const input = await searchFor(user, words);
      expect(optionIds()).toEqual([optionId(numbered), optionId(titled), optionId(other)]);
      expect(input).toHaveAttribute("aria-activedescendant", optionId(numbered));
      await user.keyboard("{Enter}");
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-1042");
    } finally {
      search.mockRestore();
      view.unmount();
      view.queryClient.clear();
    }
  });
}

const ISSUE_ANSWER = "LEGION-2 has two open sub-issues.";
const PROJECT_ANSWER = "The project LEGION has nine open issues.";

async function answerUnderScope(widen: boolean): Promise<{
  readonly chip: string;
  readonly contexts: readonly unknown[];
  readonly state: string | undefined;
  readonly text: string;
}> {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issueFixture,
    key: "LEGION-2",
    number: 2,
    project: "LEGION",
    title: "Navigation instruments",
  });
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: true, model: "stand-in" },
    can_change: true,
    model_configured: true,
  } as GoingCapability);
  const contexts: unknown[] = [];
  const asked = spyOn(api, "createGoingRequest").mockImplementation(((input: {
    readonly context?: unknown;
  }) => {
    contexts.push(input.context);
    return Promise.resolve({ id: `going-${contexts.length}` });
  }) as unknown as typeof api.createGoingRequest);
  const held = Promise.withResolvers<void>();
  const stream = spyOn(api, "eventStream").mockImplementation(async (path: string) => {
    const first = path.includes("going-1");
    if (first) await held.promise;
    const said = JSON.stringify({ text: first ? ISSUE_ANSWER : PROJECT_ANSWER });
    const body = `id: 1\nevent: text\ndata: ${said}\n\nid: 2\nevent: end\ndata: {"words":6,"items":0}\n\n`;
    return new Response(
      new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(body));
          controller.close();
        },
      })
    );
  });
  const cancel = spyOn(api, "cancelGoingRequest").mockResolvedValue(undefined as never);
  const view = renderPalette({ entries: ["/issues/LEGION-2"], queryClient: signedInClient() });
  const chip = () => screen.getByTestId("search-scope").textContent ?? "";
  try {
    await tick(50);
    expect(chip()).toContain("LEGION-2");
    await searchFor(user, "what is still open here");
    await tick(MEANING_PAUSE_MS + 50, 50);
    expect(contexts, "the card asked under the issue").toHaveLength(1);
    if (widen) {
      await user.click(screen.getByRole("button", { name: /^Act on the whole project/ }));
      await tick(50);
      expect(chip(), "the chip after the widening").toContain("the project LEGION");
    }
    await act(async () => held.resolve());
    await tick(MEANING_PAUSE_MS + 50, 50);
    return {
      chip: chip(),
      contexts,
      state: screen.queryByTestId("going-answer")?.dataset.state,
      text: screen.queryByTestId("going-answer-text")?.textContent ?? "",
    };
  } finally {
    search.mockRestore();
    getIssue.mockRestore();
    capability.mockRestore();
    asked.mockRestore();
    stream.mockRestore();
    view.unmount();
    cancel.mockRestore();
    view.queryClient.clear();
  }
}

test("control: an answer asked under an issue ends under that issue with the issue's answer", async () => {
  const shown = await answerUnderScope(false);
  expect(shown.chip).toContain("LEGION-2");
  expect(shown.text).toBe(ISSUE_ANSWER);
  expect(shown.state).toBe("ended");
});

test("an answer asked under an issue is asked again under the project when the person widens the scope, and ends with the project's answer", async () => {
  const shown = await answerUnderScope(true);
  expect(shown.chip).toContain("the project LEGION");
  expect(shown.contexts.map((context) => Reflect.get(context as object, "issue"))).toEqual([
    "LEGION-2",
    "",
  ]);
  expect(shown.text).toBe(PROJECT_ANSWER);
  expect(shown.state).toBe("ended");
});

async function cachedDecisionAnswer(widenAgain: boolean): Promise<{
  readonly chip: string;
  readonly issues: readonly unknown[];
  readonly lines: number;
  readonly state: string | undefined;
  readonly text: string;
}> {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issueFixture,
    key: "LEGION-2",
    number: 2,
    project: "LEGION",
    title: "Navigation instruments",
  });
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: true, model: "stand-in" },
    can_change: true,
    model_configured: true,
  } as GoingCapability);
  const named = spyOn(api, "nameGoingLine").mockResolvedValue({
    decided: true,
    file_second: false,
    line: "ask",
  } as never);
  const issues: unknown[] = [];
  const asked = spyOn(api, "createGoingRequest").mockImplementation(((input: {
    readonly context?: unknown;
  }) => {
    issues.push(Reflect.get(input.context as object, "issue"));
    return Promise.resolve({ id: `going-${issues.length}` });
  }) as unknown as typeof api.createGoingRequest);
  const held = Promise.withResolvers<void>();
  const stream = spyOn(api, "eventStream").mockImplementation(async (path: string) => {
    const at = Number(path.match(/going-(\d+)/)?.[1] ?? "0");
    if (at === 3) await held.promise;
    const said = JSON.stringify({ text: issues[at - 1] === "" ? PROJECT_ANSWER : ISSUE_ANSWER });
    const body = `id: 1\nevent: text\ndata: ${said}\n\nid: 2\nevent: end\ndata: {"words":6,"items":0}\n\n`;
    return new Response(
      new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(body));
          controller.close();
        },
      })
    );
  });
  const cancel = spyOn(api, "cancelGoingRequest").mockResolvedValue(undefined as never);
  const client = signedInClient();
  const chip = () => screen.getByTestId("search-scope").textContent ?? "";
  const widen = async () => {
    await user.click(screen.getByRole("button", { name: /^Act on the whole project/ }));
    await tick(MEANING_PAUSE_MS + 50, 50);
    expect(chip(), "the chip after the widening").toContain("the project LEGION");
  };
  const first = renderPalette({ entries: ["/issues/LEGION-2"], queryClient: client });
  let second: ReturnType<typeof renderPalette> | undefined;
  try {
    await tick(50);
    await searchFor(user, "what is still open here");
    await tick(MEANING_PAUSE_MS + 50, 50);
    await widen();
    expect(issues, "the first opening asked under the issue, then the project").toEqual([
      "LEGION-2",
      "",
    ]);
    first.unmount();
    second = renderPalette({ entries: ["/issues/LEGION-2"], queryClient: client });
    await tick(50);
    expect(chip(), "the next opening is on the issue again").toContain("LEGION-2");
    await searchFor(user, "what is still open here");
    await tick(MEANING_PAUSE_MS + 50, 50);
    expect(issues.at(-1), "the next opening's card asked under the issue").toBe("LEGION-2");
    if (widenAgain) await widen();
    await act(async () => held.resolve());
    await tick(MEANING_PAUSE_MS + 50, 50);
    return {
      chip: chip(),
      issues,
      lines: named.mock.calls.length,
      state: screen.queryByTestId("going-answer")?.dataset.state,
      text: screen.queryByTestId("going-answer-text")?.textContent ?? "",
    };
  } finally {
    search.mockRestore();
    getIssue.mockRestore();
    capability.mockRestore();
    named.mockRestore();
    asked.mockRestore();
    stream.mockRestore();
    first.unmount();
    second?.unmount();
    cancel.mockRestore();
    client.clear();
  }
}

test("control: with the line decided before, an answer asked again under the issue ends under the issue with the issue's answer", async () => {
  const shown = await cachedDecisionAnswer(false);
  expect(shown.chip).toContain("LEGION-2");
  expect(shown.text).toBe(ISSUE_ANSWER);
  expect(shown.state).toBe("ended");
});

test("with the project's line decided before, an answer asked under the issue does not end as the answer under the project after the person widens the scope again", async () => {
  const shown = await cachedDecisionAnswer(true);
  expect(shown.chip).toContain("the project LEGION");
  const issueAnswerShownAsCurrent = shown.text === ISSUE_ANSWER && shown.state !== "stale";
  expect(
    issueAnswerShownAsCurrent,
    `card: ${shown.state} "${shown.text}", asked under ${JSON.stringify(shown.issues)}, lines named ${shown.lines}`
  ).toBe(false);
});
