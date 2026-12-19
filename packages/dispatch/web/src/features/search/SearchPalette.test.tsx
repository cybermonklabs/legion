import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { SearchOpenedHit, SearchOpenedHitInput } from "@legion/contracts";
import {
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  SEARCH_OPERATOR_EXCLUDE,
  SEARCH_OPERATOR_PHRASE,
} from "@legion/contracts/dispatch-api-constants";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import {
  focusManager,
  onlineManager,
  type QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a date an engine reports from a date box's parts, which user-event cannot type into.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { Window as HappyDOMWindow } from "happy-dom";
import { http } from "msw";
import { type ReactNode, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { controlBar } from "../../__tests__/chips-line";
import { correction, correctionFeed } from "../../__tests__/correction-feed";
import { snippetTree } from "../../__tests__/display-trees";
import { jump, onRealTurns, realClock, settle, tick } from "../../__tests__/fake-clock";
import {
  COMPOSING,
  KEY_CODE_229,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../__tests__/shared-api";
import { userOnFakeClock } from "../../__tests__/user";
import { type Admission, backgroundAdmission } from "../../api/background-admission";
import { ApiError } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issueCoverageQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { personWaitsOn, READ_SCOPE_QUIET_MS, readInBackground } from "../../api/read-purpose";
import type {
  DisplayTree,
  IssueReferenceSummary,
  Project,
  SearchResponse,
  SearchResult,
} from "../../api/types";
import { CONTROL } from "../../components/control-names";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { thePageLeftItThere } from "../doc/readers-place";
import { issue as issueFixture, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { COMMENT, formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { ANSWER_PREVIEW_CHARS } from "./AskHitStatus";
import { SearchPalette } from "./SearchPalette";
import { searchAnswer } from "./search-fixture";
import { optionId } from "./search-model";
import { KEYSTROKE_DEBOUNCE_MS, MEANING_PAUSE_MS } from "./useTieredSearch";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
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

/** The last argument of every search the bar makes: React Query's own abort signal, which the
 *  bar hands the client so a search it has moved on from is dropped rather than waited for. */
const aborts = { signal: expect.anything() };

/**
 * Every row of this file runs on a held clock.
 *
 * Each keystroke arms two timers of the bar's own (`useTieredSearch.ts`): a 150 ms debounce,
 * after which it searches the words alone, and a 500 ms meaning pause, after which it searches
 * again by meaning and that fused order replaces the list. Which of the two has fired when a
 * row asserts is what the row reads, and on the real clock the machine decides it: a loaded pod
 * crosses the pause inside a press, and the row then reads a list it was not written for. Held,
 * the row decides instead - `searchFor` below moves the clock the debounce's length and stops
 * there, and a row that means the pause to fire moves past 500 ms and says so - so a row reads
 * the same list on a busy pod as on an idle one.
 *
 * The clock is installed here rather than row by row because every row of the file wants it,
 * and `realClock()` below is what brings the real one back on every path out of a row, one that
 * throws included. Each row's user is `userOnFakeClock()`, which this install has to come
 * before: user-event waits between the events of one interaction through `setTimeout`, so a
 * user built any other way never finishes a press under a held clock.
 */
beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(realClock);

/**
 * An issue hit's row is a reference to that issue, which reads the issue's summary to draw it.
 * No test here is about that read, so every key is answered with the issue the row names and no
 * documents.
 */
let getIssueSummary: Mock<typeof api.getIssueSummary>;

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
});

afterEach(() => {
  getIssueSummary.mockRestore();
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

/** A route settling itself the way `ProjectPage` does: a `replace` to the address the page
 *  belongs at, which the reader did not ask for. */
function RouteSettler(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate("/projects/LEGION/issues", { replace: true })} type="button">
      Settle the route
    </button>
  );
}

/** The reader going back: the browser's Back button, or anything that calls `navigate(-1)`. */
function RouteReturner(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

/** A link whose target is the address already shown. React Router makes that click a `replace`
 *  that moves nothing, and the reader has moved, so the palette closes: the Inbox drawer's owner
 *  links are these (dispatch://INFRA-2452). */
function SameAddressLink({ to }: { to: string }): ReactNode {
  return <Link to={to}>Open the issue</Link>;
}

interface RenderPaletteOptions {
  /** Rendered beside the palette, inside the router: what a navigation row clicks. */
  control?: ReactNode;
  entries?: string[];
  index?: number;
  onClose?: () => void;
  /** The client and cache the palette reads through: one that never retries unless a row gives
   *  its own (`appQueryClient`), and that a row can fill before the palette renders. */
  queryClient?: QueryClient;
}

function renderPalette({
  control,
  entries = ["/"],
  index,
  onClose = () => {},
  queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
}: RenderPaletteOptions = {}): { queryClient: QueryClient; unmount: () => void } {
  const view = render(
    <MemoryRouter initialEntries={entries} initialIndex={index}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          {control}
          <SearchPalette onClose={onClose} open />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

/** Types `query` into the box and moves the clock `ms` on from the keystroke: past the 150 ms
 *  debounce, and past the 500 ms pause where `ms` reaches it. */
async function typeAndWait(user: UserEvent, query: string, ms: number): Promise<void> {
  const input = screen.getByRole("combobox", { name: "Search" });
  await user.clear(input);
  await user.click(input);
  await user.paste(query);
  await tick(ms);
}

/** Types `query` into the box and waits for the hits it brings. The 150 ms keystroke debounce
 *  is moved past here, so the search for these words goes out and answers; the 500 ms meaning
 *  pause is left standing, so what a row reads after this is the keyword tier's list. A row
 *  that means the pause to fire moves the clock past it itself. */
async function searchFor(user: UserEvent, query: string): Promise<HTMLInputElement> {
  await typeAndWait(user, query, 150);
  await waitFor(() => expect(screen.getAllByRole("option").length).toBeGreaterThan(0));
  return screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
}

test("renders grouped results with marked snippets and dims a done issue", async () => {
  // Each snippet is Markdown (`MarkdownPreview`), empty until the lazy Markdown engine loads.
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await waitFor(() =>
      expect(screen.getAllByText("astrolabe", { selector: "mark" }).length).toBeGreaterThan(0)
    );

    // The owner rows name their groups and are `aria-hidden`, so a reader hears each owner
    // once; they are found by their label attribute rather than by role.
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

// A comment or a message hit prints the post, so one its author edited says so beside its kind,
// as its byline does; one nobody edited carries no mark.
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

// A deleted post is no hit once its delete commits, which takes its windows with its body; the
// mark is the backstop for a hit of one all the same, whose snippet is empty. The hit draws the deleted line where the snippet would be, naming who deleted it and
// when, and no edited mark beside its kind; a post nobody deleted draws its snippet and no
// deleted line.
test("a deleted post's hit draws the deleted line where its snippet would be", async () => {
  // The standing hit's snippet is Markdown (`MarkdownPreview`), empty until the lazy engine loads,
  // and a wait on this row's held clock can spend its budget in fake time before the engine has
  // loaded, so the row loads it first.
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

// The server spells a snippet to be read whole: one that starts at its source's start keeps the
// U+FEFF the source opens with, its byte order mark, and one cut from later that opens with the
// character has a line feed in front of it (`pieceSpelled` in `pmdoc`). It reads the snippet's
// tree as a whole text (`DisplaySnippetJSON`), past the mark. So the key right after the mark of
// a snippet from its source's start starts the text and is cited.
test("a hit's snippet that opens with its source's byte order mark links the key after it", async () => {
  // The snippet is Markdown (`MarkdownPreview`), empty until the lazy engine loads, and a wait on
  // this row's held clock can spend its budget in fake time before the engine has loaded.
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const keyed: SearchResult = {
    href: "/issues/LEGION-2/comments/comment-5",
    id: "comment-5",
    kind: "comment",
    owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
    rank: 1,
    snippet: "\ufeffCORE-1 needs <mark>review</mark>",
    // The server's reading of the snippet, read whole, starts past the mark.
    snippet_tree: snippetTree("CORE-1 needs <mark>review</mark>"),
  };
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([keyed]));
  // The palette reads the projects for its filters, and a key whose prefix is no project the
  // page holds names nothing (`keyMayNameIssue`), so CORE is one of them.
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

/** The page's event feed, mounted beside the palette as the shell mounts it. */
function EventFeed(): ReactNode {
  useEventFeed();
  return null;
}

// R2 and R3 of dispatch://INFRA-1523, and the architect's ruling of 2026-11-20 00:23Z. The bar
// says a search failed only while it holds no answer, so a refetch that fails behind a held one
// leaves its hits on screen: a post's correction writes its own facts into every answer the cache
// holds (`markCorrectedPost`). The post's hit carries the edited mark once its author edits it,
// and once they delete it the deleted line, with no word of its snippet, in both tiers' answers.
test("a post's hit whose refetch fails after its edit and delete carries the edited mark, then the deleted line", async () => {
  // Each snippet is Markdown (`MarkdownPreview`), empty until the lazy engine loads, and a wait on
  // this row's held clock can spend its budget in fake time before the engine has loaded, so the
  // row loads it first.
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
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const feed = correctionFeed(queryClient, { fakeClock: true });
  const view = renderPalette({ control: <EventFeed />, queryClient });
  const option = (result: SearchResult) => document.getElementById(optionId(result));

  try {
    await searchFor(user, "astrolabe");
    // The pause's search answers too, so the bar holds both tiers' answers and draws the second.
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
  // Each snippet and answer is Markdown (`MarkdownPreview`), empty until the lazy engine loads.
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

// The answer's three-line clamp is CSS only: whatever text reaches the option is its accessible
// name, so a long answer is cut to its start before it renders.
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

    // The cut is on the tree now, not on the markdown, so the 280 characters
    // (ANSWER_PREVIEW_CHARS) are the words a reader sees rather than the source: the four
    // characters of `**both**`'s markers are no longer spent, and the cut lands two words
    // further in. A deliberate change of this task; the bound it is held to is the same one.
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

// A hit's href is the server's, so a hit in a document whose name is past the bound text is held
// to (2683 characters, which a new upload's reference key still holds) is a hover-card trigger
// for that document all the same, an issue's and a project's alike. The hrefs are read against
// the page's origin, which happy-dom's `about:blank` does not have.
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
  // The bar reads the viewer, to list what that person opened lately, and the project list, to
  // offer a project row for every project the words name. This row's page has an origin of its
  // own - the hrefs are read against it - and it is not the suite's, so the shell's own answers
  // to those two routes do not resolve against it: both are answered here at the api client, as
  // the shell answers them, signed out and with no project. Neither adds a row, so the two
  // document hits below are the whole list.
  const whoAmI = spyOn(api, "whoAmI").mockRejectedValue(
    new ApiError(401, { code: "NO_IDENTITY", error: "no identity" })
  );
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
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
    // Past both of the bar's timers, by the bar's own numbers, so a search of one character
    // would have gone out by now if the bar made one - and so this row goes on reaching both
    // tiers if either number ever moves.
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
    // Past both of the bar's timers, by the bar's own numbers: a query over the limit must
    // reach neither the keystroke tier nor the meaning tier, and an advance short of the pause
    // would leave the second half of that unchecked.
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
    // Named rather than indexed with `?.`: `toHaveAttribute` given an `undefined` value checks
    // that the attribute is present and not what it holds, so an option the palette failed to
    // list would pass the two rows below rather than failing them.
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

// The list of hits scrolls once they run past 60% of the screen, its options are out of the tab
// order, and Firefox makes a box that scrolls a Tab stop of its own: the list is a listbox with a
// name, and the one the search box says it controls.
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

// A key that is part of an input method's composition is the composition's, and its default
// stays the browser's: the arrows move no highlight, Enter opens no row, and Backspace on the
// empty box widens no chip. The bar is opened over an issue page, where the plain Backspace on
// the empty box does widen the chip to the project; the page has no writing cursor in a block,
// so Tab narrows nothing there with or without a composition.
test("arrow keys, Enter and Backspace inside an IME composition move no highlight, route or chip", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  // The bar opened over an issue reads that issue once there are words in the box, to offer
  // them to an agent holding it (`SendToAgentOffer.tsx`). No agent holds LEGION-2, so the bar
  // offers no such row and the hits are the whole list.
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
    // Backspace widens the chip on an empty box alone, so it is pressed before the words are
    // typed. A key's `keyDown` answers false where its default was cancelled, which the bar does
    // to each key it spends.
    expect(chip()).toContain("Acting on LEGION-2");
    expect(pressInputMethodKey(box, "Backspace", COMPOSING)).toBe(true);
    expect(chip()).toContain("Acting on LEGION-2");

    await searchFor(user, "astrolabe");
    // Two rows at least, so an arrow the bar took would move the highlight off the first.
    const [first, second] = screen.getAllByRole("option");
    if (first === undefined || second === undefined)
      throw new Error("the palette listed fewer than two options");
    expect(box).toHaveAttribute("aria-activedescendant", first.id);
    for (const key of ["ArrowDown", "ArrowUp", "Enter"]) {
      expect(pressInputMethodKey(box, key, COMPOSING), `${key} composing`).toBe(true);
      expect(box, `${key} composing`).toHaveAttribute("aria-activedescendant", first.id);
    }
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/LEGION-2/spec");

    // The plain Backspace on the emptied box is the bar's: it widens the chip the composing one
    // left alone.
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

// A Tab that is part of an input method's composition is the composition's too: it narrows no
// chip, and its default stays the browser's. The bar is opened with the writing cursor in a block
// of a document behind it, which is where a plain Tab narrows the chip to that block. It is opened
// over an issue page, so the chip names the issue before any key is pressed.
test("Tab inside an IME composition moves no chip, where a plain Tab would", async () => {
  const user = userOnFakeClock();
  // The bar reads the writing cursor on the render that opens it (`scopeAtCursor`), so the cursor
  // is put in a block of a writing surface before the bar is drawn.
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
    // A composition goes on in the box the reader types into, so the box holds the focus first:
    // the bar takes the focus on itself as it opens and hands it to the box a frame later, and
    // until then a Tab is the dialog's own, to its first control (`useDialog`).
    await user.click(box);
    // A key's `keyDown` answers false where its default was cancelled, which the bar does to each
    // key it spends.
    expect(chip()).toContain("Acting on LEGION-2");
    expect(pressInputMethodKey(box, "Tab", COMPOSING)).toBe(true);
    expect(chip()).toContain("Acting on LEGION-2");

    // The plain Tab is the bar's: it narrows the chip to the block the composing one left alone.
    await user.keyboard("{Tab}");
    expect(chip()).toContain("Acting on the block “The sextant sights the horizon.”");
  } finally {
    view.unmount();
    view.queryClient.clear();
    editable.remove();
    window.getSelection()?.removeAllRanges();
  }
});

// Safari sends the key that ends an input method's composition after the composition's end,
// unmarked - `isComposing` false - with keyCode 229 (WebKit bug 165004): that key is the
// composition's as well. In the bar's box an arrow moves no highlight and Enter opens no row, and
// in the filter panel's Author box Enter takes no author, nor does the Enter that Chromium and
// Firefox mark `isComposing` there. The plain arrow after them moves the highlight, and the plain
// Enter in the Author box takes the author.
test("keys that end an IME composition in Safari, at keyCode 229, move no highlight, open no row and take no author, and the Author box's Enter marked composing takes none either", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const box = await searchFor(user, "astrolabe");
    // Two rows at least, so an arrow the bar took would move the highlight off the first.
    const [first, second] = screen.getAllByRole("option");
    if (first === undefined || second === undefined)
      throw new Error("the palette listed fewer than two options");
    expect(box).toHaveAttribute("aria-activedescendant", first.id);
    for (const key of ["ArrowDown", "ArrowUp", "Enter"]) {
      // A key's `keyDown` answers false where its default was cancelled, which the bar does to
      // each key it spends.
      const kept = pressInputMethodKey(box, key, KEY_CODE_229);
      expect(kept, `${key} at keyCode 229`).toBe(true);
      expect(box, `${key} at keyCode 229`).toHaveAttribute("aria-activedescendant", first.id);
    }
    expect(screen.getByTestId("current-route").textContent).toBe("/");
    await user.keyboard("{ArrowDown}");
    expect(box).toHaveAttribute("aria-activedescendant", second.id);

    await openFilters(user);
    const author = screen.getByRole("searchbox", { name: "Author" });
    await user.click(author);
    await user.paste("alice");
    // A chip stands in the bar and at the top of the Filter panel; these reads count both.
    pressInputMethodKey(author, "Enter", COMPOSING);
    expect(
      screen.queryAllByRole("button", { name: "Remove Author alice filter" }),
      "an Enter marked composing took the author"
    ).toEqual([]);
    pressInputMethodKey(author, "Enter", KEY_CODE_229);
    expect(
      screen.queryAllByRole("button", { name: "Remove Author alice filter" }),
      "an Enter at keyCode 229 took the author"
    ).toEqual([]);

    await user.keyboard("{Enter}");
    expect(
      await screen.findAllByRole("button", { name: "Remove Author alice filter" })
    ).toHaveLength(2);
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

    // A focus refetch, or the refresh after a gap in the live socket, answers the same query
    // re-ranked.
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

/** The bar's two searches of one query, each answering its own list: `words` for the keystroke's
 *  search, which asks for the keyword leg alone, and `fused` for the search the pause makes,
 *  which asks for the whole of it. */
function bothTiers(
  words: SearchResult[],
  fused: SearchResult[]
): (query: string, options?: { keywords_only?: boolean }) => Promise<SearchResponse> {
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

    // The pause asks the same query again, without the flag, and the fused order it answers
    // replaces the list. The highlighted row is still in that list, so it keeps the highlight
    // and Enter still opens the row the reader is looking at. The clock crosses the 500 ms
    // pause here deliberately: this row is about what firing it does. The wait's 3 s is of the
    // held clock, which it moves as it polls, so it is the verdict that the pause has searched
    // by 3 s of held time past the tick (setup.ts's 10 s would pass a pause regressed to
    // 4-10 s); no load moves it.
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

    // The pause's order drops the row the reader had arrowed to. Nothing takes its place: the
    // head would be a row they never chose, and the next Enter would open it. The clock
    // crosses the 500 ms pause here deliberately: this row is about what firing it does. The
    // wait's 3 s is of the held clock, as in the row above.
    await tick(500);
    await waitFor(() => expect(optionIds()).toEqual([optionId(first)]), { timeout: 3000 });
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/");

    // The reader's own arrow says which row, and Enter then opens that one.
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

    // The tab-return refresh fails; TanStack keeps the answer it already has.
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

// The shell's part in a chosen action: the palette closes, and the row runs once it has.
function PaletteHost(): ReactNode {
  const [open, setOpen] = useState(true);
  return <SearchPalette onClose={() => setOpen(false)} open={open} />;
}

function renderPaletteHost(): { queryClient: QueryClient; unmount: () => void } {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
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

// `Close issue` stands for any row whose label holds a search word somewhere past its start.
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
    // The keystroke debounce, after which the search for these words goes out and answers.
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
  const answer = Promise.withResolvers<SearchResponse>();
  const search = spyOn(api, "search").mockReturnValue(answer.promise);
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    // The keystroke debounce, after which the search goes out; this one never answers.
    await tick(150);
    await waitFor(() => expect(search).toHaveBeenCalled());
    expect(optionIds()).toEqual([CLOSE_ROW]);
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("dialog", { name: "Search" })).toBeTruthy();
    expect(ran).toEqual([]);

    // The hits arriving take the head; the action row was never adopted while they were out.
    await act(async () => answer.resolve(searchAnswer([hit])));
    await waitFor(() => expect(input).toHaveAttribute("aria-activedescendant", optionId(hit)));
    expect(optionIds()).toEqual([optionId(hit), CLOSE_ROW]);
    // Enter then opens the hit the highlight landed on, rather than the action row below it.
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
    // The keystroke debounce, after which the search goes out and answers with nothing.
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
  const answer = Promise.withResolvers<SearchResponse>();
  const search = spyOn(api, "search").mockReturnValue(answer.promise);
  const view = renderPaletteHost();

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    // Down and Enter in one burst, inside the debounce and again once the request is out.
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Enter}");
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    // Past the debounce now, so the request for these words is out and still unanswered.
    await tick(150);
    await waitFor(() => expect(search).toHaveBeenCalled());
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowUp}");
    expect(input.getAttribute("aria-activedescendant")).toBeNull();
    await user.keyboard("{Enter}");
    expect(ran).toEqual([]);

    // The hits arrive above it and take the head; Enter opens the first one.
    await act(async () => answer.resolve(searchAnswer([hit])));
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
    // The keystroke debounce, after which the search goes out and answers with nothing.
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
  const answer = Promise.withResolvers<SearchResponse>();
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
    // The keystroke debounce, after which the search goes out; this one never answers.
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
    // The keystroke debounce, after which the search goes out and fails.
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
    const answer = Promise.withResolvers<SearchResponse>();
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
    // The palette's 150 ms keystroke debounce, which the search for these words waits out.
    await tick(150);
    await waitFor(() => expect(optionIds()).toEqual([report, optionId(hit), CLOSE_ROW]));
    expect(input).toHaveAttribute("aria-activedescendant", report);

    // A focus or staleTime refetch is out with the hits still shown: the arrows walk the
    // leading row and the hits, and stop short of the More actions.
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

    // Moved there after an answer, a highlight among the More actions keeps moving over the
    // whole list through the next refetch.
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

// A write resumed after a reload can refresh the whole cache inside `readInBackground`, so a
// search that has already answered is read again as a background read. That refetch waits for
// the browser's budget of background starts, here one that hands out none, as where the
// browser's storage refused it: it can wait as long as the page lives. No arrow promotes it, and
// the hits on screen are the search's answer, so the arrows walk the whole list, into the More
// actions, and no background request goes out.
test("a background refetch of an answered search that waits for a budget handing out none leaves the arrows walking into the More actions", async () => {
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
  const sent: (string | null)[] = [];
  const answer = ({ request }: { request: Request }) => {
    sent.push(request.headers.get("Dispatch-Web-Read"));
    return Response.json(searchAnswer([hit]));
  };
  answerRequests(http.get("/api/v1/search", answer), http.get("/api/v1/search/results", answer));
  let waited = 0;
  const admit = spyOn(backgroundAdmission, "admit").mockImplementation(({ signal }) => {
    waited += 1;
    const { promise, reject } = Promise.withResolvers<Admission>();
    signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
    return promise;
  });
  const view = renderPaletteHost();
  const report = "search-option-action-global-report";

  try {
    const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Search" });
    await user.clear(input);
    await user.click(input);
    await user.paste("issue");
    // The palette's 150 ms keystroke debounce, which the search for these words waits out.
    await tick(150);
    await waitFor(() => expect(optionIds()).toEqual([report, optionId(hit), CLOSE_ROW]));
    expect(input).toHaveAttribute("aria-activedescendant", report);
    const asked = [...sent];

    act(() => {
      void readInBackground(view.queryClient, () =>
        view.queryClient.refetchQueries({ queryKey: ["search"] })
      );
    });
    await waitFor(() => expect(waited).toBeGreaterThan(0));
    expect(view.queryClient.isFetching({ queryKey: ["search"] })).toBeGreaterThan(0);
    await user.keyboard("{ArrowDown}");
    expect(input).toHaveAttribute("aria-activedescendant", optionId(hit));
    await user.keyboard("{ArrowDown}");
    expect(
      input,
      "an arrow stopped short of the More actions while only a background refetch was out"
    ).toHaveAttribute("aria-activedescendant", CLOSE_ROW);
    expect(sent, "a background refetch went out past a budget that hands out none").toEqual(asked);
    expect(asked.every((read) => read !== "background")).toBe(true);
    expect(ran).toEqual([]);
  } finally {
    admit.mockRestore();
    unregister();
    view.unmount();
    view.queryClient.clear();
  }
});

// The bar's search the box comes back to before a keystroke's wait ends is still mounted under
// its own words: typed past and taken back, the answer it holds stands, and no new observer
// brings it to a person's scope. A background refresh of it can be out then, waiting for a start
// the budget never hands out: a write resumed after a reload refreshing the cache, an event that
// corrects a post. Each tier's wait asks for its own search by its key as it ends, so that refresh
// goes at once as the person's, the keystroke's wait for the keyword search and the pause's wait
// for the search by meaning, and the page's own unrelated read still waits.
for (const tier of ["keyword", "meaning"] as const) {
  test(`read ownership: the ${tier} tier's wait sends its search's refresh already out as the person's when the words come back to it, while admission stays shut`, async () => {
    const user = userOnFakeClock();
    const hit = issueHit("LEGION-3");
    // Each search request, by its words, whether it asked the keyword leg alone, and the read it
    // named.
    const sent: { keywords: boolean; q: string | null; read: string | null }[] = [];
    const answer = ({ request }: { request: Request }) => {
      const url = new URL(request.url);
      sent.push({
        keywords: url.searchParams.get("keywords_only") === "true",
        q: url.searchParams.get("q"),
        read: request.headers.get("Dispatch-Web-Read"),
      });
      return Response.json(searchAnswer([hit]));
    };
    answerRequests(http.get("/api/v1/search", answer), http.get("/api/v1/search/results", answer));
    let waited = 0;
    const admit = spyOn(backgroundAdmission, "admit").mockImplementation(({ signal }) => {
      waited += 1;
      const { promise, reject } = Promise.withResolvers<Admission>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    });
    // An answer stands until something refreshes it, so the box coming back to its words reads
    // no search of its own.
    const view = renderPalette({
      queryClient: new DispatchQueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      }),
    });
    const tierSearch = () =>
      view.queryClient
        .getQueryCache()
        .findAll({ queryKey: ["search", "astrolabe"] })
        .find((query) => {
          const request = query.queryKey[2] as { keywords_only?: boolean } | undefined;
          return (request?.keywords_only === true) === (tier === "keyword");
        });

    try {
      const input = await searchFor(user, "astrolabe");
      await tick(MEANING_PAUSE_MS);
      await waitFor(() =>
        expect(sent).toEqual([
          { keywords: true, q: "astrolabe", read: "interactive" },
          { keywords: false, q: "astrolabe", read: "interactive" },
        ])
      );
      // The scope those waits opened, closed by its quiet wait.
      await tick(READ_SCOPE_QUIET_MS * 2);
      sent.length = 0;

      // A letter typed past the words, then the refresh, then the letter taken back, all inside
      // the keystroke's wait.
      await user.keyboard("x");
      const searched = tierSearch();
      if (searched === undefined) throw new Error(`no ${tier} search of the words is cached`);
      const asked = waited + 2;
      act(() => {
        void readInBackground(view.queryClient, () => {
          void view.queryClient.prefetchQuery(issueCoverageQuery("LEGION-9"));
          void view.queryClient.refetchQueries({ exact: true, queryKey: searched.queryKey });
        });
      });
      await onRealTurns(() => waited === asked, "the background reads waiting for a start");
      await user.keyboard("{Backspace}");
      expect(input.value).toBe("astrolabe");
      expect(searched.state.fetchStatus).toBe("fetching");
      expect(personWaitsOn(view.queryClient, searched)).toBe(false);

      await tick(KEYSTROKE_DEBOUNCE_MS);
      if (tier === "meaning") {
        // The keystroke's wait asks for the keyword search alone.
        expect(personWaitsOn(view.queryClient, searched)).toBe(false);
        await tick(MEANING_PAUSE_MS - KEYSTROKE_DEBOUNCE_MS);
      }
      const unpromoted = `the ${tier} tier's wait sent no refresh of its search as the person's`;
      await waitFor(() =>
        expect(sent, unpromoted).toEqual([
          { keywords: tier === "keyword", q: "astrolabe", read: "interactive" },
        ])
      );
      await waitFor(() => expect(searched.state.fetchStatus).toBe("idle"));
      expect(optionIds()).toContain(optionId(hit));
      expect(
        view.queryClient.getQueryState(issueCoverageQuery("LEGION-9").queryKey)?.fetchStatus
      ).toBe("fetching");
    } finally {
      admit.mockRestore();
      view.unmount();
      view.queryClient.clear();
    }
  });
}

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
    // The keystroke debounce, after which the search for these words goes out and answers.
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

test("Escape calls onClose", async () => {
  const user = userOnFakeClock();
  let closed = 0;
  const view = renderPalette({
    onClose: () => {
      closed += 1;
    },
  });

  try {
    // Escape is the dialog's own keymap binding, registered at the document, so the key
    // reaches it from whatever holds focus inside the open palette.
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
    // The palette takes the focus in the commit that opens it, and a press on its own text gives
    // the focus to the page; a key pressed then lands outside the palette. user-event sends its
    // key to whatever holds focus, so the focus the palette took is given up here: the press has
    // to reach the dialog from outside it, as a press after one on the palette's text does.
    (document.activeElement as HTMLElement | null)?.blur();
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

/** The four rows below drive one navigation each at an open palette and count the closes. */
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
    await user.click(screen.getByRole("button", { name: "Navigate elsewhere" }));
    await waitFor(() => expect(closed).toBe(1));
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

// A bare project path redirects to its board once its architecture sources have loaded, and a
// `replace` mints a fresh `location.key` like any other navigation. The reader opened the bar
// over that page and is still on it, so the bar stays open (dispatch://INFRA-2452).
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
    await user.click(screen.getByRole("button", { name: "Settle the route" }));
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

// A pop is the reader leaving the page the bar was opened over, as a push is, so it closes the
// bar; only a `replace` that moves the address is the page correcting itself under a reader who
// has not moved (dispatch://INFRA-2452).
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
    await user.click(screen.getByRole("button", { name: "Go back" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/projects/LEGION")
    );
    expect(closed).toBe(1);
  } finally {
    view.unmount();
    view.queryClient.clear();
  }
});

// React Router makes a `<Link>` click a `replace` whenever the link's target is the address
// already shown, and that replace moves nothing. The reader followed a link, so the bar closes -
// the Inbox drawer's owner link to the issue being read is this link (dispatch://INFRA-2452).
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
    await user.click(screen.getByRole("link", { name: "Open the issue" }));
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
    // The keystroke debounce, after which the search goes out and fails.
    await tick(150);
    expect(await screen.findByRole("alert")).toHaveTextContent("Search failed.");
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

/** The bar's two searches of one query, each answered by a script of its own, and how many
 *  requests each has sent: `words` answers the keystroke's search, which asks for the keyword leg
 *  alone, and `fused` the search the pause makes. Each script is given how many requests its
 *  search has sent, this one included, so a row can refuse a search's first requests and answer
 *  a later one. */
function scriptedTiers(
  words: (sent: number) => Promise<SearchResponse>,
  fused: (sent: number) => Promise<SearchResponse>
): {
  answer: (query: string, options?: { keywords_only?: boolean }) => Promise<SearchResponse>;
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

/** Dispatch's answer to a search whose statement ran past its bound. */
function searchTimedOut(): Promise<SearchResponse> {
  return Promise.reject(
    new ApiError(503, {
      code: "SEARCH_TIMEOUT",
      error:
        "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound",
    })
  );
}

/** Dispatch's answer to a search its database was too busy to take, asking for a second's
 *  wait. */
function searchRefusedBusy(): Promise<SearchResponse> {
  return Promise.reject(
    new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" }, 1_000)
  );
}

/** The reader comes back to the tab: hidden, then shown again, as TanStack hears the page's
 *  `visibilitychange` (`focusManager`), and the clock moves `ms` on. A row that calls this gives
 *  the focus back to the browser with `focusManager.setFocused(undefined)`. */
async function refocusAndWait(ms: number): Promise<void> {
  act(() => {
    focusManager.setFocused(false);
    focusManager.setFocused(true);
  });
  await tick(ms);
}

/** The network drops and comes back, as TanStack hears the window's `offline` and `online`
 *  (`onlineManager`), and the clock moves `ms` on. */
async function reconnectAndWait(ms: number): Promise<void> {
  act(() => {
    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
  });
  await tick(ms);
}

/** The refresh the live feed makes for an edit of a comment, which reads every search answer the
 *  cache holds again (`eventRefreshTargets`, through the scheduler every refresh of the feed goes
 *  through, `refreshQueries`), and the clock moves `ms` on. */
async function refreshForAnEditAndWait(queryClient: QueryClient, ms: number): Promise<void> {
  const edit = correction("comment", "f6a7b8c9-d0e1-4f2a-8b3c-4d5e6f7a8b9c", true);
  act(() => refreshQueries(queryClient, eventRefreshTargets(edit)));
  await tick(ms);
}

/** The bar as the shell holds it: Escape closes it, and `Open search` opens it again, as Ctrl+K
 *  does, mounted afresh with an empty box. */
function ReopenablePalette(): ReactNode {
  const [open, setOpen] = useState(true);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open search
      </button>
      <SearchPalette onClose={() => setOpen(false)} open={open} />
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

// Automatic retry behavior for a search across the palette's states, on the app's own retry
// policy. A search that ran past the server's bound (`503 SEARCH_TIMEOUT`) is never sent again on
// its own: no automatic retry, no focus of the tab, no return of the network and no refresh of the
// live feed sends it, since each would cost the database the bound again and find nothing more,
// while an explicit Retry still asks again. Any other retryable failure is retried automatically
// twice, as every read is, and the tab's focus, the network's return and a refresh of the live
// feed send it again, retries and all. Each row moves the clock 6 s past the keystroke, past the
// pause and every wait the policy takes (500 ms, or a 1 s Retry-After and up to as much again),
// so an automatic retry the policy made would have been sent.
//
// The bar shows the pause's answer only once it has one, and the keystroke's until then
// (`useTieredSearch`), so a pause's search that fails leaves the keystroke's list up: the rows
// whose pause shows "Search failed." have the keystroke's search time out as well, as both do on
// a database too busy for either.
test("a keystroke's search answered 503 SEARCH_TIMEOUT is sent once, and the bar shows Search failed. with Retry", async () => {
  const user = userOnFakeClock();
  // The pause's search stays out, so the list is the keystroke's whatever the clock does.
  const tiers = scriptedTiers(searchTimedOut, () => new Promise<SearchResponse>(() => {}));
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

    // The reader's own Retry still asks, once, for the search the list shows: the keystroke's.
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

// Each fetch the focus, the network's return and the refresh start is refused as the first was,
// so each sends its two retries too: three requests for each of the two searches each time.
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

// A search that answered and whose refetch then ran past the server's bound keeps its hits on the
// list, since TanStack keeps a query's answer through a failed refetch, so the bar draws no
// failure and offers no Retry. The reader asks for those words again by typing them again, or by
// opening the bar again and typing them: each of those sends each of the bar's two searches of
// the words once, and the tab's focus, the network's return and a refresh of the live feed send
// neither. Every request after a search's first runs past the bound, and the row counts the
// requests by the words they ask for, since a letter typed past the keystroke's wait is a search
// of other words.
test("a search whose refetch answered 503 SEARCH_TIMEOUT over its hits is sent again on neither the tab's focus, the network's return nor a refresh of the live feed, and once when its words are typed again and once when the bar is opened again and they are typed", async () => {
  const user = userOnFakeClock();
  const sent: Record<string, { fused: number; words: number }> = {};
  const answer = (
    query: string,
    options: { keywords_only?: boolean } = {}
  ): Promise<SearchResponse> => {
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

    // The reader comes back to the tab once both answers are 30 s old: stale, each is read
    // again, and each read runs past the bound.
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

    // A letter typed, and deleted once the keystroke's wait has sent its words, brings the box
    // back to the same words.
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

// Retry asks again for the search the list shows, which is the keystroke's until the pause's has
// answered: that search is sent a second time, its answer is the list, and the pause's search,
// which no Retry asked for, stays at the one request it sent.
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

// The three forms are offered whatever the query holds; which of them this query was read as
// using is the answer's own reading of it, so the bar and the search never disagree.
test("the operator forms are offered, and the answer says which the query uses", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue({
    ...searchAnswer(results),
    query: { broadened: false, operators: [SEARCH_OPERATOR_PHRASE, SEARCH_OPERATOR_EXCLUDE] },
  });
  const view = renderPalette();

  try {
    await searchFor(user, '"brass astrolabe" -steel');
    const forms = screen.getByRole("list", { name: "What the words can do" });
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

// An answer the search broadened (no item met the phrase, the -word or the OR as written, so it
// dropped those conditions) marks no form in use, since none held the hits back, and says what it
// did under the hits instead.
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
    const forms = screen.getByRole("list", { name: "What the words can do" });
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

// A search of the present that ran while a search index was still being built after a deploy
// answers from the indexes that are built, and its meaning half ran: the notice says the keyword
// half may miss or misrank a hit, not that the search ran on words alone.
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

/** Opens the one panel of the bar's control bar, which all four narrowings are added from. A
 *  narrowing already on is a chip in the bar instead, so its control is not in the panel. */
async function openFilters(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: /^Filter(?: · \d+)?$/ }));
}

/** The bar's control bar itself: a chip is drawn there and, while the Filter panel is open, again
 *  at the panel's top, which is portalled outside the bar. */
function bar(): HTMLElement {
  return controlBar("the search bar");
}

// The dialog's strip holds one control row and one search box, which is inside that row.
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
    // The query box is in that row: nothing between the dialog's top and its first hit is a
    // search box, a panel trigger or a chip of the bar's own.
    expect(boxes[0]).toBe(input);
    expect(rows[0]?.contains(input)).toBe(true);
    expect(rows[0]?.querySelector(`[data-control="${CONTROL.panelTrigger}"]`)).toBe(
      screen.getByRole("button", { name: "Filter" })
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
    // Filter counts what is on, as every control bar's trigger does (R8).
    expect(within(bar()).getByRole("button", { name: "Filter · 1" })).toBeTruthy();
    // The chip is the shared one, in the shared row: what the bar narrows by is said where
    // every other page says it.
    expect(chip.getAttribute("data-control")).toBe(CONTROL.chip);
    expect(chip.closest(`[data-control="${CONTROL.controlRow}"]`)).not.toBeNull();

    await user.click(chip);
    await waitFor(() => expect(screen.queryByText("Status In progress")).toBeNull());
    // Removing the chip brings that narrowing's own control back into the panel.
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
    // An engine reports a valid date from the year's first typed digit, as Chromium does with
    // `0002-11-22`. user-event cannot type into a date box's parts, so the value the engine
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
        { keywords_only: true, project: "INFRA" },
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

/** The text boxes in the page now: a list's own box is one that appears when the list opens. */
function textBoxes(): Element[] {
  return [
    ...document.querySelectorAll('input[type="search"], input[type="text"], input:not([type])'),
  ];
}

/** Every element whose own name or text is `name`, as a button or an option: what a reader
 *  picks from a list, however the list draws it. */
function picks(name: RegExp): HTMLElement[] {
  return [
    ...screen.queryAllByRole("button", { name }),
    ...screen.queryAllByRole("option", { name }),
  ];
}

// Every list of options a reader picks from holds a text box that narrows the options, and the
// bar's Project and Status lists are such lists. Each one, opened from the panel,
// holds a text box of its own, and a word typed into it leaves only the options that match.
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

// The Project list says whether the bar's read of the projects is still out or failed, rather
// than "No projects yet", as the Agents composer's Issue list does.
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

// Shift+Tab out of the Project list closes that list and gives the focus back to its Project
// trigger in the Filter panel. From there Escape closes the panel, with the focus on the bar's
// Filter trigger, and the next Escape closes the bar, so the bar can be closed from the keyboard.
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
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
    expect(closed).toBe(0);
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    listProjects.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

// An item's author is a person's login or a session id, and no list holds both, so the author
// is typed. Enter takes it, and a login still half-typed searches nothing.
test("an author typed in the panel is taken on Enter, narrows the search, and comes off again", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await openFilters(user);
    const author = screen.getByRole("searchbox", { name: "Author" });
    await user.click(author);
    await user.paste("ali");
    expect(search).toHaveBeenLastCalledWith("astrolabe", { keywords_only: true }, aborts);

    await user.paste("ce");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith(
        "astrolabe",
        { author: "alice", keywords_only: true },
        aborts
      )
    );

    const chip = within(bar()).getByRole("button", { name: "Remove Author alice filter" });
    expect(chip.textContent).toContain("Author alice");

    await user.click(chip);
    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith("astrolabe", { keywords_only: true }, aborts)
    );
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

// Shutting the panel is leaving the box: the press that takes the box away is the reader
// walking off it, and what they typed is taken then rather than dropped.
test("an author left in the box is taken when the panel shuts", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    const input = await searchFor(user, "astrolabe");
    await openFilters(user);
    await user.click(screen.getByRole("searchbox", { name: "Author" }));
    await user.paste("alice");

    await user.click(input);
    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith(
        "astrolabe",
        { author: "alice", keywords_only: true },
        aborts
      )
    );
    expect(
      within(bar()).getByRole("button", { name: "Remove Author alice filter" })
    ).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

// Escape is a cancel. Pressed in the Author box, it shuts the panel and drops what was typed
// there: no author narrows the search, and the box is empty when the panel opens again. Enter in
// that box still takes the author.
test("Escape in the Author box drops the typed author, and Enter takes one", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await openFilters(user);
    await user.click(screen.getByRole("searchbox", { name: "Author" }));
    await user.paste("ali");

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Remove Author ali filter" }),
      "Escape took the author"
    ).toBeNull();
    expect(search).toHaveBeenLastCalledWith("astrolabe", { keywords_only: true }, aborts);

    await openFilters(user);
    const author = screen.getByRole("searchbox", { name: "Author" });
    expect(author).toHaveValue("");

    await user.click(author);
    await user.paste("alice");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(search).toHaveBeenLastCalledWith(
        "astrolabe",
        { author: "alice", keywords_only: true },
        aborts
      )
    );
    expect(
      within(bar()).getByRole("button", { name: "Remove Author alice filter" })
    ).not.toBeNull();
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). In the Author box it drops nothing the reader
// typed, and the panel stays open. A plain Escape after it shuts the panel and drops the author.
test("an input method's Escape in the Author box keeps the typed author and the panel, and a plain Escape drops both", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    await openFilters(user);
    const author = screen.getByRole("searchbox", { name: "Author" });
    await user.click(author);
    await user.paste("ali");

    pressAsInputMethod(author, "Escape", {
      beforePlain: () => {
        expect(author, "an input method's Escape dropped the typed author").toHaveValue("ali");
        expect(
          screen.queryByRole("dialog", { name: "Filter" }),
          "an input method's Escape shut the panel"
        ).not.toBeNull();
      },
    });
    expect(
      screen.queryByRole("dialog", { name: "Filter" }),
      "a plain Escape left the panel open"
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Remove Author ali filter" }),
      "a plain Escape took the author"
    ).toBeNull();
    await openFilters(user);
    expect(
      screen.getByRole("searchbox", { name: "Author" }),
      "a plain Escape left the typed author in the box"
    ).toHaveValue("");
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

// A search made from an issue or a project page searches everything, as a search made from
// anywhere does. The page's project rides under `number_project`, which the route reads a bare
// issue number in and narrows nothing by, so the bar shows no chip claiming a narrowing.
test("the page's project is the search's context, not a chip narrowing it", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  // The bar opened over an issue reads that issue, to offer the words as a message to an agent
  // holding it (`SendToAgentOffer.tsx`). LEGION-2 is the page's issue and the document hit's
  // own, and no agent holds it, so the bar offers no such row and the chips of its control row
  // are the whole of what this row reads.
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

/** The list's own box, and the row the arrows reach below its fold: happy-dom lays nothing
 *  out, computes no overflow and scrolls nothing, so what `whatScrolls` reads to find the box
 *  and the rectangles the placement measures are stated here
 *  (`features/doc/readers-place.ts`). */
const LIST_TOP = 100;
const LIST_HEIGHT = 300;
const ROW_BELOW = 400;

test("the palette keeping its highlighted row in view is the page's own move", async () => {
  const user = userOnFakeClock();
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer(results));
  const view = renderPalette();

  try {
    await searchFor(user, "astrolabe");
    const list = screen.getByRole("listbox");
    let scrolled = 0;
    list.style.overflowY = "auto";
    Object.defineProperty(list, "clientHeight", { configurable: true, get: () => LIST_HEIGHT });
    Object.defineProperty(list, "scrollHeight", { configurable: true, get: () => 2_000 });
    Object.defineProperty(list, "scrollTop", {
      configurable: true,
      get: () => scrolled,
      set: (next: number) => {
        scrolled = next;
      },
    });
    list.getBoundingClientRect = () =>
      ({ bottom: LIST_TOP + LIST_HEIGHT, height: LIST_HEIGHT, top: LIST_TOP }) as DOMRect;
    const [, second] = screen.getAllByRole("option");
    if (second === undefined) throw new Error("the palette listed fewer than two options");
    second.getBoundingClientRect = () =>
      ({
        bottom: LIST_TOP + ROW_BELOW + 40 - scrolled,
        height: 40,
        top: LIST_TOP + ROW_BELOW - scrolled,
      }) as DOMRect;

    // The arrows move the highlight while the focus stays in the input, so the list scrolls the
    // highlighted row into its own view. That is the page moving what it draws, written through
    // the one call that records it (`placeInView`, `features/doc/readers-place.ts`), which
    // measures what the browser's own `scrollIntoView({ block: "nearest" })` would do: the row
    // is below the fold, so its bottom edge comes to the list's bottom edge and no further.
    await user.keyboard("{ArrowDown}");

    expect(list.scrollTop).toBe(ROW_BELOW + 40 - LIST_HEIGHT);
    expect(thePageLeftItThere(list)).toBe(true);

    // A scrollbar drag of the reader's own leaves the list standing where the page did not.
    list.scrollTop = 20;
    expect(thePageLeftItThere(list)).toBe(false);
  } finally {
    search.mockRestore();
    view.unmount();
    view.queryClient.clear();
  }
});

// The bar reports each hit a person opens from it, so the record of the search names the hit the
// person went on to read: the record id of the answer the list shows, the hit, and its rank in
// that answer - its 1-based place in the answer's results plus the answer's offset, never its
// place on screen, which the groups by owner reorder.
// Each answer below is read at offset 3, so a hit's rank is its place in the answer plus 3.

/** The three hits of `results` as the answer lists them: the document, the issue and then the
 *  comment, which its owner's group lists second on screen, under that issue's document. */
const [specHit, researchHit, discussionHit] = results;

/** The bar's two searches of one query, as `bothTiers` answers them, each answer read at offset 3
 *  and carrying a record id of its own: `keystroke-search` for the keystroke's, `full-search` for
 *  the pause's. */
function recordedTiers(
  words: SearchResult[],
  fused: SearchResult[]
): (query: string, options?: { keywords_only?: boolean }) => Promise<SearchResponse> {
  return (_query, options = {}) => {
    const keystroke = options.keywords_only === true;
    return Promise.resolve({
      ...searchAnswer(keystroke ? words : fused),
      offset: 3,
      search_id: keystroke ? "keystroke-search" : "full-search",
    });
  };
}

/** Dispatch's answer to an opened hit it stored: the hit, under the record id it was sent for. */
function storedHit(searchId: string, input: SearchOpenedHitInput): Promise<SearchOpenedHit> {
  return Promise.resolve({ ...input, opened_at: "2026-11-30T12:00:00Z", search_id: searchId });
}

/** A client signed in as alice, as the shell's whoami read leaves it, so the bar's report carries
 *  her login (`Dispatch-Login`) as every write of the page does. That read is held fresh, so the
 *  palette's own read of it sends nothing. */
function signedInClient(): QueryClient {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  return queryClient;
}

/** The option the bar lists under `id`, which a row clicks to open it. */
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
    // Only the keystroke's tier has answered: the pause is left standing.
    await searchFor(user, "astrolabe");
    expect(search.mock.calls).toHaveLength(1);
    expect(optionIds()).toEqual([
      optionId(specHit),
      optionId(discussionHit),
      optionId(researchHit),
    ]);

    // The comment is second on screen and third in the answer.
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
    // The pause searches by meaning too, and its answer replaces the list. The wait's 3 s is of
    // the held clock, as in the pause's rows above.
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

    // The document is third on screen, under the comment of its own issue, and fourth in the
    // answer.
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

    // Past the retry's wait, in case a report had gone out and been refused.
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
  // The first report's answer is held until the press is out, and given inside `act` (the act
  // rule's held clock): the refusal of a search whose record is not stored yet. Every report
  // after it is refused the same way.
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

    // Opening the hit closed the bar, and the report went as it did.
    expect(screen.getByTestId("current-route").textContent).toBe(specHit.href);
    expect(screen.queryByRole("dialog", { name: "Search" })).not.toBeInTheDocument();
    expect(opened).toHaveBeenCalledTimes(1);
    await act(async () => {
      refused.reject(unknownSearch);
      await settle();
    });

    // A second after the refusal, and not before, the same report goes once more under a key of
    // its own.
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

    // Refused again, it is dropped: no third report follows.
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
  // An answer of a build before the record, which names no record id.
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

/** A document hit on issue `LEGION-<issue>` whose snippet tree is `tree`, naming `eligible` as
 *  its task form's comments where the test gives them. */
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

/** A cut holding two `<!-- -->` nodes: a paragraph holding one alone, with no task around it,
 *  then the task form's task, whose comment is the second. */
function plainCommentThenForm(): DisplayTree {
  const [paragraph] = formTree("inline-drawing-plain-paragraph").content as DisplayTree[];
  const form = formTree("task-form-checked-heading");
  return { ...form, content: [paragraph, ...(form.content as DisplayTree[])] };
}

// A hit's snippet tree is a cut of its text, which can drop the task around a `<!-- -->` or the
// words after it, so the palette draws it with a cut's scope: it hides exactly the comments the
// server judged on the whole text to be the task form's (`snippet_tree_task_comments`), each
// drawing as the same tree with only those comments taken out, and a hit that names none draws
// every comment as written, from a tree it leaves as it was.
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
