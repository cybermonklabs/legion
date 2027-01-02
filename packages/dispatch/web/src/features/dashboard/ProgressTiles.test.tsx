import { expect, spyOn, test } from "bun:test";
import type { IssueAskRow, IssueDetails } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { AUTHOR_TEXT_ATTRIBUTE } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, NODE_TYPE_NAMES } from "../issue-page/page-words";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { buildDispatchReference } from "../refs/routes";
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import { Tiles } from "./ProgressTiles";

const ISSUE: IssueDetails = issueBody as unknown as IssueDetails;
const ASKS: readonly IssueAskRow[] = asksOpenBody as unknown as IssueAskRow[];
const READER = "alice";
const NONE_LOST = { asks: false, coverage: false, results: false };

const COUNTED = ASKS.filter(
  (ask) => ask.waiting_on !== "human" || ask.waiting_on_person !== READER
);

async function questionsList(
  words: (ask: IssueAskRow) => string,
  ready: (drawn: readonly (string | null)[]) => void
): Promise<void> {
  const author = { id: "dashboard-planner", kind: "session" } as const;
  const reference = (ask: IssueAskRow) =>
    buildDispatchReference({ id: ask.id, key: ISSUE.key, kind: "ask" });
  const published = publishedNames(new Map(COUNTED.map((ask) => [reference(ask), words(ask)])), {
    cited: new Map(COUNTED.map((ask) => [reference(ask), { author }])),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Publisher published={published} />
        <Tiles
          asks={ASKS}
          coverage={undefined}
          issue={ISSUE}
          lost={NONE_LOST}
          results={undefined}
          viewer={READER}
        />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const name = DASHBOARD_WORDS.tiles.questions;
    await userEvent
      .setup()
      .click(screen.getByRole("button", { name: new RegExp(`^${name}`, "u") }));
    const list = screen.getByRole("list", { name });
    await waitFor(() =>
      ready(
        within(list)
          .getAllByRole("link")
          .map((link) => link.textContent)
      )
    );
  } finally {
    view.unmount();
  }
}

test("the open questions' list names each ask by its question, never by its citation", async () => {
  expect(COUNTED.length).toBeGreaterThan(1);
  await questionsList(
    (ask) => ask.question,
    (drawn) => expect(drawn).toEqual(COUNTED.map((ask) => ask.question))
  );
});

test("an open question whose words have not projected reads the word for an ask, not its citation", async () => {
  const [first] = COUNTED;
  if (first === undefined) throw new Error("the fixture counts no open question");
  await questionsList(
    (ask) => (ask === first ? ask.question : ""),
    (drawn) =>
      expect(drawn).toEqual(
        COUNTED.map((ask) => (ask === first ? ask.question : NODE_TYPE_NAMES.ask))
      )
  );
});

test("an Enter held down on a tile opens its list once", async () => {
  const view = render(
    <MemoryRouter>
      <AppProviders client={new QueryClient()}>
        <Tiles
          asks={ASKS}
          coverage={undefined}
          issue={ISSUE}
          lost={NONE_LOST}
          results={undefined}
          viewer={READER}
        />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const name = new RegExp(`^${DASHBOARD_WORDS.tiles.questions}`, "u");
    const tile = screen.getByRole("button", { name });
    act(() => tile.focus());
    await userEvent.keyboard("{Enter>2/}");
    expect(tile).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
  }
});

function childrenDrawn(client: QueryClient, count: number, from = 0): ReactNode {
  const [child] = ISSUE.children ?? [];
  if (child === undefined) throw new Error("the fixture has no child");
  const children = Array.from({ length: count }, (_, index) => ({
    ...child,
    key: `ACME-${index + 100}`,
    status: "done" as const,
  }));
  return (
    <MemoryRouter>
      <AppProviders client={client}>
        <main>
          <Tiles
            asks={[]}
            coverage={undefined}
            issue={{ ...ISSUE, children: children.slice(from) }}
            lost={NONE_LOST}
            results={undefined}
            viewer={READER}
          />
        </main>
      </AppProviders>
    </MemoryRouter>
  );
}

function drawChildren(count: number, from = 0) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(childrenDrawn(client, count, from));
  return { ...view, redraw: (left: number) => view.rerender(childrenDrawn(client, left)) };
}

test("a tile with more than 20 entries says how many are left, as a value in the page's own button, and a press shows them", async () => {
  const view = drawChildren(23);
  try {
    const user = userEvent.setup();
    const name = DASHBOARD_WORDS.tiles.children;
    await user.click(screen.getByRole("button", { name: new RegExp(`^${name}`, "u") }));
    const entries = () => within(screen.getByRole("list", { name })).getAllByRole("listitem");
    expect(entries()).toHaveLength(20);
    const more = screen.getByRole("button", {
      name: `${DASHBOARD_WORDS.next_twenty} · 3 ${DASHBOARD_WORDS.left}`,
    });
    const values = [...more.querySelectorAll(`[${AUTHOR_TEXT_ATTRIBUTE}]`)];
    expect(values.map((value) => value.textContent)).toEqual(["3"]);
    expect(more.getAttribute("data-palette")).toBe("page");
    await user.click(more);
    expect(entries()).toHaveLength(23);
    expect(more.isConnected).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a tile's button pressed by key for the last entries gives its focus to the first of them", async () => {
  const view = drawChildren(23);
  try {
    const user = userEvent.setup();
    const name = DASHBOARD_WORDS.tiles.children;
    await user.click(screen.getByRole("button", { name: new RegExp(`^${name}`, "u") }));
    const more = screen.getByRole("button", {
      name: `${DASHBOARD_WORDS.next_twenty} · 3 ${DASHBOARD_WORDS.left}`,
    });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    const entries = within(screen.getByRole("list", { name })).getAllByRole("listitem");
    expect(entries).toHaveLength(23);
    expect(within(entries[20] as HTMLElement).getByRole("link")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a tile's button gives its focus to the first entry that was not drawn at the press, also where it was drawn before", async () => {
  const view = drawChildren(23, 1);
  try {
    const user = userEvent.setup();
    const name = DASHBOARD_WORDS.tiles.children;
    await user.click(screen.getByRole("button", { name: new RegExp(`^${name}`, "u") }));
    const pushedOut = screen.getByRole("link", { name: /^ACME-120\b/ });
    view.redraw(23);
    expect(pushedOut.isConnected).toBe(false);
    const more = screen.getByRole("button", {
      name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`),
    });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    expect(screen.getByRole("link", { name: /^ACME-120\b/ })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a tile whose entries left go away gives the focus of its button for more to the tile's own button", async () => {
  const view = drawChildren(21);
  try {
    const tile = screen.getByRole("button", {
      name: new RegExp(`^${DASHBOARD_WORDS.tiles.children}`, "u"),
    });
    await userEvent.setup().click(tile);
    const more = screen.getByRole("button", {
      name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`),
    });
    act(() => more.focus());
    view.redraw(20);
    expect(more.isConnected).toBe(false);
    expect(tile).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a tile's button for more gives its focus to the tile's own button, and leaves the page of a reader who scrolled away from it", async () => {
  const sight = installIntersectionObserver();
  const scrollBy = spyOn(window, "scrollBy");
  const view = drawChildren(41);
  try {
    const user = userEvent.setup();
    const tile = screen.getByRole("button", {
      name: new RegExp(`^${DASHBOARD_WORDS.tiles.children}`, "u"),
    });
    await user.click(tile);
    const more = screen.getByRole("button", {
      name: new RegExp(`^${DASHBOARD_WORDS.next_twenty}`),
    });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more).toHaveFocus();
    spyOn(tile, "getBoundingClientRect").mockReturnValue(new DOMRect(0, -5000, 300, 90));
    sight.hide(more);
    view.redraw(40);
    expect(more.isConnected).toBe(false);
    expect(tile).toHaveFocus();
    expect(scrollBy).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    scrollBy.mockRestore();
    sight.restore();
  }
});
