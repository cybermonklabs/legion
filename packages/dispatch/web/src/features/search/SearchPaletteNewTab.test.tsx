import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { IssueReferenceSummary, SearchResult } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, MOD_KEY_LABEL } from "../shell/keymap";
import { OPEN_NEW_TAB_ACTION } from "../shell/new-tab";
import { recordRecent } from "./recents";
import { SearchPalette } from "./SearchPalette";
import { searchAnswer } from "./search-fixture";
import { optionId } from "./search-model";

const ISSUE: SearchResult = {
  href: "/issues/LEGION-3",
  id: "LEGION-3",
  kind: "issue",
  owner: { key: "LEGION-3", kind: "issue", status: "todo", title: "Instrument research" },
  rank: 2,
  snippet: "Research <mark>astrolabe</mark> history.",
};

const DOCUMENT: SearchResult = {
  artifact: { name: "spec.md", slug: "spec" },
  href: "/issues/LEGION-2/spec?q=astrolabe",
  id: "document-2",
  kind: "document",
  owner: { key: "LEGION-2", kind: "issue", status: "todo", title: "Navigation instruments" },
  rank: 3,
  snippet: "The <mark>astrolabe</mark> measures altitude.",
};

const RECENT = { label: "LEGION-7 Lens grinding", path: "/issues/LEGION-7" };

const CLOSE_ROW = "search-option-action-global-close";

let open: Mock<typeof window.open>;
let search: Mock<typeof api.search>;
let listProjects: Mock<typeof api.listProjects>;
let getIssueSummary: Mock<typeof api.getIssueSummary>;
let getApprovalMode: Mock<typeof api.getApprovalMode>;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
  open = spyOn(window, "open").mockImplementation(() => null);
  search = spyOn(api, "search").mockResolvedValue(searchAnswer([DOCUMENT, ISSUE]));
  listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key: "INFRA",
      name: "Infra",
      open_asks: 0,
      proven_sessions: false,
    },
  ]);
  getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation((key) =>
    Promise.resolve({
      documents: [],
      key,
      project: key.split("-")[0] ?? "",
      status: "todo",
      title: `Instrument ${key}`,
    } satisfies IssueReferenceSummary)
  );
  getApprovalMode = spyOn(api, "getApprovalMode").mockResolvedValue({ mode: "ask" });
  recordRecent("alice", RECENT);
});

afterEach(() => {
  getApprovalMode.mockRestore();
  open.mockRestore();
  search.mockRestore();
  listProjects.mockRestore();
  getIssueSummary.mockRestore();
  window.localStorage.clear();
  realClock();
});

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return <output data-testid="current-route">{`${location.pathname}${location.search}`}</output>;
}

interface Palette {
  readonly closes: string[];
  readonly unmount: () => void;
  readonly user: UserEvent;
}

function renderPalette(): Palette {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const closes: string[] = [];
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <SearchPalette onClose={() => closes.push("close")} open />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    closes,
    unmount: () => {
      view.unmount();
      queryClient.clear();
    },
    user: userOnFakeClock(),
  };
}

function box(): HTMLElement {
  return screen.getByRole("combobox", { name: "Search" });
}

async function typeWords(user: UserEvent, words: string): Promise<void> {
  await user.click(box());
  await user.paste(words);
  await tick(150);
  await waitFor(() => expect(screen.getAllByRole("option").length).toBeGreaterThan(0));
}

async function highlight(user: UserEvent, id: string): Promise<HTMLElement> {
  await waitFor(() => expect(document.getElementById(id)).not.toBeNull());
  for (let step = 0; step < 12 && box().getAttribute("aria-activedescendant") !== id; step += 1) {
    await user.keyboard("{ArrowDown}");
  }
  expect(box().getAttribute("aria-activedescendant")).toBe(id);
  const option = document.getElementById(id);
  if (option === null) throw new Error(`the bar lists no option ${id}`);
  return option;
}

async function withHeld(user: UserEvent, key: string, run: () => Promise<void>): Promise<void> {
  await user.keyboard(`{${key}>}`);
  await run();
  await user.keyboard(`{/${key}}`);
}

interface Kind {
  readonly name: string;
  readonly path: string;
  readonly row: string;
  readonly words: string;
}

const KINDS: readonly Kind[] = [
  { name: "an issue's hit", path: ISSUE.href, row: optionId(ISSUE), words: "astrolabe" },
  { name: "a document's hit", path: DOCUMENT.href, row: optionId(DOCUMENT), words: "astrolabe" },
  {
    name: "a project",
    path: "/projects/INFRA",
    row: "search-option-project-INFRA",
    words: "infra",
  },
  {
    name: "a recent page",
    path: RECENT.path,
    row: `search-option-recent-${RECENT.path}`,
    words: "",
  },
];

interface Gesture {
  readonly name: string;
  readonly press: (user: UserEvent, option: HTMLElement) => Promise<void>;
}

const GESTURES: readonly Gesture[] = [
  { name: "Ctrl+Enter", press: (user) => user.keyboard("{Control>}{Enter}{/Control}") },
  { name: "Cmd+Enter", press: (user) => user.keyboard("{Meta>}{Enter}{/Meta}") },
  {
    name: "a Ctrl+click",
    press: (user, option) => withHeld(user, "Control", () => user.click(option)),
  },
  {
    name: "a Cmd+click",
    press: (user, option) => withHeld(user, "Meta", () => user.click(option)),
  },
];

async function shownRow(user: UserEvent, kind: Kind): Promise<HTMLElement> {
  if (kind.words === "") {
    await waitFor(() => expect(document.getElementById(kind.row)).not.toBeNull());
    await user.click(box());
  } else {
    await typeWords(user, kind.words);
  }
  return highlight(user, kind.row);
}

for (const kind of KINDS) {
  for (const gesture of GESTURES) {
    test(`${gesture.name} on ${kind.name} opens it in one new tab, and the page and the bar stay as they were`, async () => {
      const palette = renderPalette();
      try {
        const option = await shownRow(palette.user, kind);
        await gesture.press(palette.user, option);
        await tick(50);
        expect(open.mock.calls).toEqual([[kind.path, "_blank", "noopener"]]);
        expect(screen.getByTestId("current-route").textContent).toBe("/");
        expect(palette.closes).toEqual([]);
        expect(screen.getByRole("dialog", { name: "Search" })).toBeDefined();
        expect(box()).toHaveValue(kind.words);
        expect(box().getAttribute("aria-activedescendant")).toBe(kind.row);
        expect(document.activeElement).toBe(box());
      } finally {
        palette.unmount();
      }
    });
  }
}

test("Shift or Alt beside Ctrl or Cmd opens nothing and runs nothing, on a hit and on a command", async () => {
  const unregister = appKeymap.register("global", [
    { effect: "moves nothing", id: "close", keys: [], label: "Close issue", run: () => undefined },
  ]);
  const palette = renderPalette();
  try {
    const hit = await shownRow(palette.user, KINDS[0] as Kind);
    for (const keys of [
      "{Control>}{Shift>}{Enter}{/Shift}{/Control}",
      "{Control>}{Alt>}{Enter}{/Alt}{/Control}",
      "{Meta>}{Shift>}{Enter}{/Shift}{/Meta}",
      "{Meta>}{Alt>}{Enter}{/Alt}{/Meta}",
    ]) {
      await palette.user.keyboard(keys);
    }
    await withHeld(palette.user, "Control", () =>
      withHeld(palette.user, "Shift", () => palette.user.click(hit))
    );
    await withHeld(palette.user, "Meta", () =>
      withHeld(palette.user, "Alt", () => palette.user.click(hit))
    );
    await palette.user.clear(box());
    await palette.user.paste("clo");
    await tick(150);
    await highlight(palette.user, CLOSE_ROW);
    await palette.user.keyboard("{Control>}{Alt>}{Enter}{/Alt}{/Control}");
    await palette.user.keyboard("{Meta>}{Shift>}{Enter}{/Shift}{/Meta}");
    await tick(50);
    expect(open.mock.calls).toEqual([]);
    expect(screen.getByTestId("current-route").textContent).toBe("/");
    expect(palette.closes).toEqual([]);
    expect(box()).toHaveValue("clo");
  } finally {
    unregister();
    palette.unmount();
  }
});

test("Ctrl+Enter and Cmd+Enter on a command run it as Enter does, and open no tab", async () => {
  const ran: string[] = [];
  const unregister = appKeymap.register("global", [
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => ran.push("close"),
    },
  ]);
  try {
    for (const keys of ["{Control>}{Enter}{/Control}", "{Meta>}{Enter}{/Meta}"]) {
      const palette = renderPalette();
      try {
        await palette.user.click(box());
        await palette.user.paste("clo");
        await tick(150);
        await highlight(palette.user, CLOSE_ROW);
        await palette.user.keyboard(keys);
        await tick(50);
        expect(palette.closes).toEqual(["close"]);
      } finally {
        palette.unmount();
      }
    }
    expect(open.mock.calls).toEqual([]);
  } finally {
    unregister();
  }
});

test("Ctrl+Enter opens no hit of words that are no longer in the box, and nothing from a refused search", async () => {
  search.mockImplementation((words) =>
    words === "astrolabe"
      ? Promise.resolve(searchAnswer([DOCUMENT, ISSUE]))
      : Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not yours to read" }))
  );
  const palette = renderPalette();
  try {
    await shownRow(palette.user, KINDS[0] as Kind);
    await palette.user.paste(" sextant");
    await palette.user.keyboard("{Control>}{Enter}{/Control}");
    expect(open.mock.calls).toEqual([]);
    await tick(150);
    await waitFor(() => expect(screen.getByText("Search failed.")).toBeDefined());
    expect(document.getElementById(optionId(ISSUE))).toBeNull();
    expect(screen.getByRole("dialog", { name: "Search" }).textContent).not.toContain(
      "Instrument research"
    );
    await palette.user.keyboard("{Control>}{Enter}{/Control}");
    await palette.user.keyboard("{Meta>}{Enter}{/Meta}");
    await tick(50);
    expect(open.mock.calls).toEqual([]);
    expect(screen.getByTestId("current-route").textContent).toBe("/");
    expect(palette.closes).toEqual([]);
  } finally {
    palette.unmount();
  }
});

test("the hint row names the command key with Enter for a new tab while a hit is highlighted, and not on a command", async () => {
  const unregister = appKeymap.register("global", [
    { effect: "moves nothing", id: "close", keys: [], label: "Close issue", run: () => undefined },
  ]);
  const palette = renderPalette();
  try {
    await shownRow(palette.user, KINDS[0] as Kind);
    const hints = screen.getByTestId("search-keyboard-hints");
    expect(hints.textContent).toContain(`${MOD_KEY_LABEL}Enterto open in a new tab`);
    await palette.user.clear(box());
    await palette.user.paste("clo");
    await tick(150);
    await highlight(palette.user, CLOSE_ROW);
    expect(screen.getByTestId("search-keyboard-hints").textContent).not.toContain("new tab");
  } finally {
    unregister();
    palette.unmount();
  }
});

test("the new-tab gesture is the action search.open-new-tab", () => {
  expect(OPEN_NEW_TAB_ACTION).toBe("search.open-new-tab");
});

async function holdEnter(modifier: "ctrlKey" | "metaKey"): Promise<void> {
  for (const repeat of [false, true, true, true]) {
    await act(async () => {
      box().dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          key: "Enter",
          [modifier]: true,
          repeat,
        })
      );
    });
  }
  await tick(50);
}

test("a held Ctrl+Enter or Cmd+Enter on a hit opens one new tab", async () => {
  const palette = renderPalette();
  try {
    await shownRow(palette.user, KINDS[0] as Kind);
    await holdEnter("ctrlKey");
    expect(open.mock.calls).toEqual([[ISSUE.href, "_blank", "noopener"]]);
    await holdEnter("metaKey");
    expect(open.mock.calls).toEqual([
      [ISSUE.href, "_blank", "noopener"],
      [ISSUE.href, "_blank", "noopener"],
    ]);
  } finally {
    palette.unmount();
  }
});

test("a hit opened in a new tab is reported as opened, as Enter on it reports it", async () => {
  search.mockResolvedValue({ ...searchAnswer([DOCUMENT, ISSUE]), search_id: "keystroke-search" });
  const opened = spyOn(api, "reportOpenedHit").mockImplementation((searchId, input) =>
    Promise.resolve({ ...input, opened_at: "2026-12-30T12:00:00Z", search_id: searchId })
  );
  const palette = renderPalette();
  try {
    await shownRow(palette.user, KINDS[0] as Kind);
    await palette.user.keyboard("{Control>}{Enter}{/Control}");
    await tick(50);
    expect(open.mock.calls).toHaveLength(1);
    await palette.user.keyboard("{Enter}");
    await tick(50);
    expect(screen.getByTestId("current-route").textContent).toBe(ISSUE.href);
    const told = opened.mock.calls.map(([searchId, hit, bounds]) => [searchId, hit, bounds?.login]);
    expect(told).toEqual([
      ["keystroke-search", { id: ISSUE.id, kind: "issue", rank: expect.any(Number) }, "alice"],
      ["keystroke-search", { id: ISSUE.id, kind: "issue", rank: expect.any(Number) }, "alice"],
    ]);
    expect(JSON.stringify(told[1])).toBe(JSON.stringify(told[0]));
  } finally {
    opened.mockRestore();
    palette.unmount();
  }
});
