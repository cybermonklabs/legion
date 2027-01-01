import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactElement, ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { treeRowPath } from "../refs/page-routes";
import { drawnIssuePage, useIssuePageChoice } from "./choice";

const ALICE_KEY = userPreferenceStorageKey("alice", "issue.page");

function ChoiceProbe({ name }: { name: string }): ReactNode {
  const [choice, choose] = useIssuePageChoice();
  return (
    <button
      aria-label={name}
      onClick={() => choose(choice === "outline" ? "tabs" : "outline")}
      type="button"
    >
      {choice}
    </button>
  );
}

function newClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function aliceSignedIn(): QueryClient {
  const client = newClient();
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function shown(name: string): string | null {
  return screen.getByRole("button", { name }).textContent;
}

function drawAt(ui: ReactElement, path = "/"): RenderResult {
  return render(<MemoryRouter initialEntries={[path]}>{ui}</MemoryRouter>);
}

function storedEntries(): Record<string, string | null> {
  const entries: Record<string, string | null> = {};
  for (let index = 0; index < window.localStorage.length; index += 1) {
    const key = window.localStorage.key(index);
    if (key !== null) entries[key] = window.localStorage.getItem(key);
  }
  return entries;
}

const STORED = [
  ["a reader who stored nothing has today's page", null, "tabs"],
  ["a reader whose stored word is neither page's has today's page", "Outline", "tabs"],
  ["a reader who stored `outline` has the new page", "outline", "outline"],
] as const;

for (const [title, stored, choice] of STORED) {
  test(title, () => {
    if (stored === null) window.localStorage.removeItem(ALICE_KEY);
    else window.localStorage.setItem(ALICE_KEY, stored);
    const view = drawAt(
      <QueryClientProvider client={aliceSignedIn()}>
        <ChoiceProbe name="Issue page" />
      </QueryClientProvider>
    );
    try {
      expect(shown("Issue page")).toBe(choice);
    } finally {
      view.unmount();
      window.localStorage.removeItem(ALICE_KEY);
    }
  });
}

test("with nobody signed in the choice is today's page, and turning it stores nothing", async () => {
  const user = userEvent.setup();
  const client = newClient();
  await client.prefetchQuery(whoAmIQuery());
  const before = storedEntries();
  const view = drawAt(
    <QueryClientProvider client={client}>
      <ChoiceProbe name="Issue page" />
    </QueryClientProvider>
  );
  try {
    expect(shown("Issue page")).toBe("tabs");
    await user.click(screen.getByRole("button", { name: "Issue page" }));
    expect(shown("Issue page")).toBe("tabs");
    expect(storedEntries()).toEqual(before);
  } finally {
    view.unmount();
  }
});

test("a choice made through one reader is at once the choice of another reader in the same tree", async () => {
  const user = userEvent.setup();
  window.localStorage.removeItem(ALICE_KEY);
  const view = drawAt(
    <QueryClientProvider client={aliceSignedIn()}>
      <ChoiceProbe name="Settings" />
      <ChoiceProbe name="Issue page" />
    </QueryClientProvider>
  );
  try {
    expect(shown("Issue page")).toBe("tabs");
    await user.click(screen.getByRole("button", { name: "Settings" }));
    expect(shown("Issue page")).toBe("outline");
    expect(window.localStorage.getItem(ALICE_KEY)).toBe("outline");

    await user.click(screen.getByRole("button", { name: "Settings" }));
    expect(shown("Issue page")).toBe("tabs");
    expect(window.localStorage.getItem(ALICE_KEY)).toBe("tabs");
  } finally {
    view.unmount();
    window.localStorage.removeItem(ALICE_KEY);
  }
});

test("a choice another tab stores reaches this tab's readers by the window's storage event", () => {
  window.localStorage.removeItem(ALICE_KEY);
  const view = drawAt(
    <QueryClientProvider client={aliceSignedIn()}>
      <ChoiceProbe name="Issue page" />
    </QueryClientProvider>
  );
  try {
    expect(shown("Issue page")).toBe("tabs");
    window.localStorage.setItem(ALICE_KEY, "outline");
    act(() => {
      window.dispatchEvent(
        new StorageEvent("storage", {
          key: ALICE_KEY,
          newValue: "outline",
          oldValue: null,
          storageArea: window.localStorage,
        })
      );
    });
    expect(shown("Issue page")).toBe("outline");
  } finally {
    view.unmount();
    window.localStorage.removeItem(ALICE_KEY);
  }
});

const SETTING_OFF = [
  ["nothing stored", null],
  ["`tabs` stored", "tabs"],
] as const;

const ADDRESSED = [
  [
    "an issue's address with ?issue_page=new has the new page",
    "/issues/CORE-1?issue_page=new",
    "outline",
  ],
  ["an issue's address with no parameter has today's page", "/issues/CORE-1", "tabs"],
  [
    "an issue's address with ?issue_page=old has today's page",
    "/issues/CORE-1?issue_page=old",
    "tabs",
  ],
  [
    "an issue's address with an empty ?issue_page= has today's page",
    "/issues/CORE-1?issue_page=",
    "tabs",
  ],
  [
    "an issue's address with ?issue_page=new2 has today's page",
    "/issues/CORE-1?issue_page=new2",
    "tabs",
  ],
  [
    "a page that is no issue's, with ?issue_page=new, has today's page",
    "/inbox?issue_page=new",
    "tabs",
  ],
] as const;

for (const [setting, stored] of SETTING_OFF) {
  for (const [title, path, choice] of ADDRESSED) {
    test(`with ${setting}, ${title}, and reading it stores nothing`, () => {
      if (stored === null) window.localStorage.removeItem(ALICE_KEY);
      else window.localStorage.setItem(ALICE_KEY, stored);
      const before = storedEntries();
      const view = drawAt(
        <QueryClientProvider client={aliceSignedIn()}>
          <ChoiceProbe name="Issue page" />
        </QueryClientProvider>,
        path
      );
      try {
        expect(shown("Issue page")).toBe(choice);
        expect(storedEntries()).toEqual(before);
      } finally {
        view.unmount();
        window.localStorage.removeItem(ALICE_KEY);
      }
    });
  }
}

test("with the setting on, an issue's address with ?issue_page=old still has the new page", () => {
  window.localStorage.setItem(ALICE_KEY, "outline");
  const view = drawAt(
    <QueryClientProvider client={aliceSignedIn()}>
      <ChoiceProbe name="Issue page" />
    </QueryClientProvider>,
    "/issues/CORE-1?issue_page=old"
  );
  try {
    expect(shown("Issue page")).toBe("outline");
  } finally {
    view.unmount();
    window.localStorage.removeItem(ALICE_KEY);
  }
});

test("with nobody signed in, an issue's address with ?issue_page=new has today's page", async () => {
  const client = newClient();
  await client.prefetchQuery(whoAmIQuery());
  const view = drawAt(
    <QueryClientProvider client={client}>
      <ChoiceProbe name="Issue page" />
    </QueryClientProvider>,
    "/issues/CORE-1?issue_page=new"
  );
  try {
    expect(shown("Issue page")).toBe("tabs");
  } finally {
    view.unmount();
  }
});

test("a choice made in Settings stores and reaches every reader as before, and the parameter is never what is stored", async () => {
  const user = userEvent.setup();
  window.localStorage.removeItem(ALICE_KEY);
  const client = aliceSignedIn();
  const before = storedEntries();
  const settings = drawAt(
    <QueryClientProvider client={client}>
      <ChoiceProbe name="Settings" />
    </QueryClientProvider>,
    "/settings"
  );
  const issue = drawAt(
    <QueryClientProvider client={client}>
      <ChoiceProbe name="Issue page" />
    </QueryClientProvider>,
    "/issues/CORE-1?issue_page=new"
  );
  try {
    expect(shown("Issue page")).toBe("outline");
    expect(shown("Settings")).toBe("tabs");
    expect(storedEntries()).toEqual(before);

    await user.click(screen.getByRole("button", { name: "Settings" }));
    expect(window.localStorage.getItem(ALICE_KEY)).toBe("outline");
    expect(shown("Settings")).toBe("outline");
    expect(shown("Issue page")).toBe("outline");

    await user.click(screen.getByRole("button", { name: "Settings" }));
    expect(window.localStorage.getItem(ALICE_KEY)).toBe("tabs");
    expect(shown("Settings")).toBe("tabs");
    expect(shown("Issue page")).toBe("outline");
  } finally {
    issue.unmount();
    settings.unmount();
    window.localStorage.removeItem(ALICE_KEY);
  }
});

test("?conversation=tree draws today's page whatever the reader chose, and with no such parameter the choice stands", () => {
  expect([
    drawnIssuePage("outline", ""),
    drawnIssuePage("outline", "?conversation=tree"),
    drawnIssuePage("outline", "?row=r1&conversation=tree"),
    drawnIssuePage("outline", "?conversation="),
    drawnIssuePage("outline", "?conversation=Tree"),
    drawnIssuePage("tabs", ""),
    drawnIssuePage("tabs", "?conversation=tree"),
  ]).toEqual(["outline", "tabs", "tabs", "outline", "outline", "tabs", "tabs"]);
});

const TREE_ADDRESSED = [
  ["`outline` stored, an issue's address", "outline", "/issues/CORE-1/conversation", "outline"],
  [
    "`outline` stored, the tree's address",
    "outline",
    "/issues/CORE-1/conversation?conversation=tree",
    "tabs",
  ],
  ["`outline` stored, a link to a row", "outline", treeRowPath("CORE-1", "r1"), "tabs"],
  [
    "`outline` stored, another tab with the tree's parameter",
    "outline",
    "/issues/CORE-1/children?conversation=tree",
    "tabs",
  ],
  [
    "?issue_page=new beside the tree's parameter",
    "tabs",
    "/issues/CORE-1/conversation?issue_page=new&conversation=tree",
    "tabs",
  ],
  ["nothing stored, an issue's address", null, "/issues/CORE-1/conversation", "tabs"],
  [
    "nothing stored, the tree's address",
    null,
    "/issues/CORE-1/conversation?conversation=tree",
    "tabs",
  ],
] as const;

for (const [title, stored, path, page] of TREE_ADDRESSED) {
  test(`with ${title}, the reader's issue page is ${page === "outline" ? "the new page" : "today's page"}, and reading it stores nothing`, () => {
    if (stored === null) window.localStorage.removeItem(ALICE_KEY);
    else window.localStorage.setItem(ALICE_KEY, stored);
    const before = storedEntries();
    const view = drawAt(
      <QueryClientProvider client={aliceSignedIn()}>
        <ChoiceProbe name="Issue page" />
      </QueryClientProvider>,
      path
    );
    try {
      expect(shown("Issue page")).toBe(page);
      expect(storedEntries()).toEqual(before);
    } finally {
      view.unmount();
      window.localStorage.removeItem(ALICE_KEY);
    }
  });
}
