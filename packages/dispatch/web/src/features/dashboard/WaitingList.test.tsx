import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { IssueAskRow, IssueDetails } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import { decision } from "../decision-card/decision-fixture";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { entryOf } from "../issue-page/decisions-filter/decisions-fixtures";
import { FocusedNodeProvider, useFocusedNode } from "../issue-page/focused-node";
import { DETAILS_ATTRIBUTE } from "../issue-page/margin-slot";
import { NoTooltips } from "../issue-page/NoTooltips";
import {
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  NODE_STATE_WORDS,
  PRESET_NAMES,
} from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { replyRow } from "../threads/replies-fixture";
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import type { DashboardNames } from "./useDashboardNames";
import type { WaitingItem } from "./useWaitingItems";
import { type DashboardPage, WAITING_STEP, WaitingList } from "./WaitingList";

const ISSUE: IssueDetails = issueBody as unknown as IssueDetails;

const spies: { mockRestore: () => void }[] = [];
let getAsk: Mock<typeof api.getAsk>;
beforeEach(() => {
  getAsk = spyOn(api, "getAsk").mockImplementation(() => new Promise(() => {}));
  spies.push(getAsk);
});
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function FocusedProbe(): ReactNode {
  const focused = useFocusedNode();
  return (
    <output data-testid="focused-probe">
      {focused === undefined ? "" : JSON.stringify(focused)}
    </output>
  );
}

const NAMES: DashboardNames = { excerptOf: () => "", published: NOTHING_PUBLISHED };

function PagedList({
  items,
  names,
  page,
}: {
  items: readonly WaitingItem[];
  names: DashboardNames;
  page: DashboardPage;
}): ReactNode {
  const [drawn, setDrawn] = useState(WAITING_STEP);
  return (
    <WaitingList
      drawn={drawn}
      issue={ISSUE}
      items={items}
      names={names}
      onMore={() => setDrawn((count) => count + WAITING_STEP)}
      page={page}
      viewer="alice"
    />
  );
}

function drawList(items: readonly WaitingItem[], page: DashboardPage) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const list = (shown: readonly WaitingItem[], names: DashboardNames) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <FocusedNodeProvider>
          <NoTooltips>
            <main>
              <PagedList items={shown} names={names} page={page} />
            </main>
          </NoTooltips>
          <FocusedProbe />
          <button type="button">a control elsewhere</button>
          <button {...{ [DETAILS_ATTRIBUTE]: "" }} type="button">
            the Details control
          </button>
        </FocusedNodeProvider>
      </AppProviders>
    </MemoryRouter>
  );
  const view = render(list(items, NAMES));
  return {
    ...view,
    client,
    redraw: (next: readonly WaitingItem[], names = NAMES) => view.rerender(list(next, names)),
  };
}

test("a stale approval draws the chip with the version approved and the newer one", () => {
  const base = (ISSUE.artifacts ?? []).find(
    (artifact) => artifact.id === ISSUE.verification_artifact_id
  );
  if (base === undefined) throw new Error("the issue fixture holds no Verification document");
  const document = {
    ...base,
    approval: {
      at: "2026-11-25T10:00:00Z",
      by: { id: "alice", kind: "user" },
      carries_version: null,
      latest_version: 3,
      state: "stale",
      version: 2,
    },
  } as typeof base;
  const item: WaitingItem = {
    at: "2026-11-25T10:00:00Z",
    document,
    id: document.id,
    kind: "stale",
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <WaitingList
            drawn={5}
            issue={ISSUE}
            items={[item]}
            names={{ excerptOf: () => "", published: NOTHING_PUBLISHED }}
            onMore={() => {}}
            page="today"
            viewer="alice"
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const drawn = screen.getByTestId(`dashboard-item-stale-${document.id}`);
    expect(drawn.textContent).toContain(PRESET_NAMES.verification);
    expect(
      within(drawn).getByRole("button", {
        name: `Approved v2 · ${CONTROL_LABELS.approval_latest} v3`,
      })
    ).toBeTruthy();
    expect(within(drawn).getByRole("button", { name: "Approve v3" })).toBeTruthy();
    expect(within(drawn).getByRole("button", { name: "Request changes" })).toBeTruthy();
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("1");
  } finally {
    view.unmount();
  }
});

test("on the new page an ask item that takes the focus sets the page's focused node to its ask", () => {
  const ask = {
    ...(asksOpenBody[0] as unknown as IssueAskRow),
    issue_key: ISSUE.key,
  } satisfies IssueAskRow;
  const item: WaitingItem = { ask, at: ask.created_at, id: ask.id, kind: "question" };
  const view = drawList([item], "new");
  try {
    const probe = screen.getByTestId("focused-probe");
    expect(probe.textContent, "the focused node was set before the focus moved").toBe("");
    const drawn = screen.getByTestId(`dashboard-item-question-${ask.id}`);
    const answer = drawn.querySelector<HTMLElement>("[data-ask-answer]");
    if (answer === null) throw new Error("the question's item draws no answer box");
    act(() => answer.focus());
    expect(JSON.parse(probe.textContent ?? "")).toEqual({
      author: ask.author,
      id: ask.id,
      item: { id: ask.id, kind: "ask" },
      reference: buildDispatchReference({ id: ask.id, key: ISSUE.key, kind: "ask" }),
      source: { id: ask.id, issue: ISSUE.key, kind: "ask" },
      state: NODE_STATE_WORDS.ask.open,
      text: ask.question,
      tree: ask.question_tree,
      type: "ask",
    });

    act(() => screen.getByRole("button", { name: "the Details control" }).focus());
    expect(probe.textContent, "the focus going to Details let go of the ask").not.toBe("");
    act(() => answer.focus());
    act(() => screen.getByRole("button", { name: "a control elsewhere" }).focus());
    expect(probe.textContent, "the focus leaving the item kept the ask").toBe("");
  } finally {
    view.unmount();
  }
});

test("on today's page an ask item that takes the focus sets no focused node", () => {
  const ask = {
    ...(asksOpenBody[0] as unknown as IssueAskRow),
    issue_key: ISSUE.key,
  } satisfies IssueAskRow;
  const item: WaitingItem = { ask, at: ask.created_at, id: ask.id, kind: "question" };
  const view = drawList([item], "today");
  try {
    const answer = screen
      .getByTestId(`dashboard-item-question-${ask.id}`)
      .querySelector<HTMLElement>("[data-ask-answer]");
    if (answer === null) throw new Error("the question's item draws no answer box");
    act(() => answer.focus());
    expect(screen.getByTestId("focused-probe").textContent).toBe("");
  } finally {
    view.unmount();
  }
});

test("on today's page an ask withdrawn elsewhere while its answer box holds the focus leaves the focus on the body, not on main", () => {
  const ask = {
    ...(asksOpenBody[0] as unknown as IssueAskRow),
    issue_key: ISSUE.key,
  } satisfies IssueAskRow;
  const item: WaitingItem = { ask, at: ask.created_at, id: ask.id, kind: "question" };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = (items: readonly WaitingItem[]) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <main id="main-content" tabIndex={-1}>
            <WaitingList
              drawn={5}
              issue={ISSUE}
              items={items}
              names={{ excerptOf: () => "", published: NOTHING_PUBLISHED }}
              onMore={() => {}}
              page="today"
              viewer="alice"
            />
          </main>
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  const view = render(page([item]));
  try {
    const answer = screen
      .getByTestId(`dashboard-item-question-${ask.id}`)
      .querySelector<HTMLElement>("[data-ask-answer]");
    if (answer === null) throw new Error("the question's item draws no answer box");
    act(() => answer.focus());
    expect(answer).toHaveFocus();
    view.rerender(page([]));
    expect(answer.isConnected).toBe(false);
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("a converted decision waiting on the reader is named by its first paragraph, which its body does not repeat", async () => {
  const entry = entryOf(
    decision("d-1", {
      heading: "Files stay out of the corpus",
      text: ":::decision{#d-1}\nFiles stay out of the corpus\n\nWe write no file beside the database.\n:::\n",
    })
  );
  const item: WaitingItem = {
    at: entry.changed_at ?? "",
    decision: entry,
    id: "d-1",
    kind: "decision",
  };
  const view = drawList([item], "today");
  try {
    const drawn = screen.getByTestId("dashboard-item-decision-d-1");
    expect(await within(drawn).findByText("We write no file beside the database.")).toBeDefined();
    expect(within(drawn).getAllByText("Files stay out of the corpus")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

function readDecision(block: string, name: string, words: string): WaitingItem {
  const text = `:::decision{#${block}}\n${name}\n\n${words}\n:::\n`;
  const entry = entryOf(decision(block, { heading: name, text, text_tree: displayTree(text) }));
  if (entry.text_tree === undefined) throw new Error(`the engine read no tree of ${block}'s text`);
  return { at: entry.changed_at ?? "", decision: entry, id: block, kind: "decision" };
}

test("a decision drawn again from the same entry keeps its heading's and body's nodes, with the same names or new ones, and one whose text changed draws the new text", async () => {
  await warmMarkdownRenderer();
  const items = Array.from({ length: WAITING_STEP + 1 }, (_, index) =>
    readDecision(
      `d-${index + 1}`,
      `Decision ${index + 1} is named here`,
      `Decision ${index + 1} says why.`
    )
  );
  const view = drawList(items, "today");
  try {
    const first = screen.getByTestId("dashboard-item-decision-d-1");
    const body = await within(first).findByText("Decision 1 says why.");
    expect(
      within(first).getAllByText("Decision 1 is named here"),
      "the body repeats the name the heading draws"
    ).toHaveLength(1);
    const heading = within(first).getByText("Decision 1 is named here");

    const more = screen.getByRole("button", {
      name: (name) => name.startsWith(DASHBOARD_WORDS.next_five),
    });
    act(() => more.click());
    const sixth = await screen.findByTestId("dashboard-item-decision-d-6");
    expect(await within(sixth).findByText("Decision 6 says why.")).toBeDefined();
    expect(
      within(first).getByText("Decision 1 says why."),
      "drawing the list again replaced the nodes of an unchanged decision's body"
    ).toBe(body);
    expect(
      within(first).getByText("Decision 1 is named here"),
      "drawing the list again replaced the nodes of an unchanged decision's heading"
    ).toBe(heading);

    const refreshed = [
      ...items.slice(0, 1),
      readDecision("d-2", "Decision 2 is named here", "Decision 2 now says more."),
      ...items.slice(2),
    ];
    view.redraw(refreshed, { excerptOf: () => "", published: NOTHING_PUBLISHED });
    const second = screen.getByTestId("dashboard-item-decision-d-2");
    expect(await within(second).findByText("Decision 2 now says more.")).toBeDefined();
    expect(
      within(first).getByText("Decision 1 says why."),
      "a new names object replaced the nodes of an unchanged decision's body"
    ).toBe(body);
    expect(
      within(first).getByText("Decision 1 is named here"),
      "a new names object replaced the nodes of an unchanged decision's heading"
    ).toBe(heading);

    view.redraw([
      readDecision("d-1", "Decision 1 is named here", "Decision 1 now says more."),
      ...refreshed.slice(1),
    ]);
    expect(await within(first).findByText("Decision 1 now says more.")).toBeDefined();
    expect(within(first).queryByText("Decision 1 says why.")).toBeNull();
  } finally {
    view.unmount();
  }
});

function questions(count: number): readonly WaitingItem[] {
  return Array.from({ length: count }, (_, index): WaitingItem => {
    const ask = {
      ...(asksOpenBody[0] as unknown as IssueAskRow),
      id: `ask-${index}`,
      issue_key: ISSUE.key,
    } satisfies IssueAskRow;
    return { ask, at: ask.created_at, id: ask.id, kind: "question" };
  });
}

test("Show the next five keeps the focus while items are left, and gives it to the first new item when none is", async () => {
  const items = questions(WAITING_STEP * 2 + 1);
  const view = drawList(items, "new");
  try {
    const user = userEvent.setup();
    const more = screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_five}`) });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more).toHaveFocus();
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    expect(screen.getByTestId(`dashboard-item-question-ask-${WAITING_STEP * 2}`)).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Show the next five gives its focus to the first item that was not drawn at the press, also where it was drawn before", async () => {
  const items = questions(WAITING_STEP + 3);
  const view = drawList(items.slice(1), "new");
  try {
    const pushedOut = screen.getByTestId(`dashboard-item-question-ask-${WAITING_STEP}`);
    view.redraw(items);
    expect(pushedOut.isConnected).toBe(false);
    const more = screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_five}`) });
    act(() => more.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    expect(screen.getByTestId(`dashboard-item-question-ask-${WAITING_STEP}`)).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Show the next five gives its focus to the last item itself when the items left go away and none comes", () => {
  const items = questions(WAITING_STEP + 1);
  const view = drawList(items, "new");
  try {
    const more = screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_five}`) });
    act(() => more.focus());
    view.redraw(items.slice(0, WAITING_STEP));
    expect(more.isConnected).toBe(false);
    expect(screen.getByTestId(`dashboard-item-question-ask-${WAITING_STEP - 1}`)).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Show the next five gives its focus to the last item, and leaves the page of a reader who scrolled away from it", async () => {
  const items = questions(WAITING_STEP * 2 + 1);
  const sight = installIntersectionObserver();
  const scrollBy = spyOn(window, "scrollBy");
  const view = drawList(items, "new");
  try {
    const more = screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_five}`) });
    act(() => more.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more).toHaveFocus();
    const last = screen.getByTestId(`dashboard-item-question-ask-${WAITING_STEP * 2 - 1}`);
    spyOn(last, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 5000, 600, 120));
    sight.hide(more);
    view.redraw(items.slice(0, WAITING_STEP * 2));
    expect(more.isConnected).toBe(false);
    expect(last).toHaveFocus();
    expect(scrollBy).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    scrollBy.mockRestore();
    sight.restore();
  }
});

test("Show the next five gives its focus to the heading when no item is left at all", () => {
  const view = drawList(questions(WAITING_STEP + 1), "new");
  try {
    const more = screen.getByRole("button", { name: new RegExp(`^${DASHBOARD_WORDS.next_five}`) });
    act(() => more.focus());
    view.redraw([]);
    expect(more.isConnected).toBe(false);
    expect(screen.getByRole("heading", { name: DASHBOARD_WORDS.parts.waiting })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a reply thread whose question opens again leaves the list and hands the focus it held to that question's first option, and leaves a focus held elsewhere where it is", async () => {
  const id = "ask-reopened";
  const options = [{ label: "Ship" }, { label: "Hold" }];
  const answered = answeredAsk({ id, issue_key: ISSUE.key, options });
  const reopened = { ...answered, answer: null, state: "open" as const };
  getAsk.mockImplementation(async () => thread(answered));
  spies.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const threadItem: WaitingItem = {
    at: "2026-11-25T11:00:00Z",
    id,
    kind: "thread",
    row: replyRow(id, {
      issue: { key: ISSUE.key, title: ISSUE.title },
      kind: "ask",
      ref: `dispatch://${ISSUE.key}/ask/${id}`,
    }),
  };
  const questionItem: WaitingItem = {
    ask: {
      ...(asksOpenBody[0] as unknown as IssueAskRow),
      id,
      issue_key: ISSUE.key,
      multiple: false,
      options,
    },
    at: "2026-11-25T11:00:00Z",
    id,
    kind: "question",
  };
  for (const heldIn of ["the thread", "a control elsewhere"] as const) {
    const view = drawList([threadItem], "today");
    try {
      const body = await waitFor(() => {
        const found = screen
          .getByTestId(`dashboard-item-thread-${id}`)
          .querySelector<HTMLElement>("[data-ask-body]");
        if (found === null) throw new Error("the reply thread draws no ask body yet");
        return found;
      });
      const elsewhere = screen.getByRole("button", { name: "a control elsewhere" });
      act(() => (heldIn === "the thread" ? body : elsewhere).focus());
      act(() => {
        view.client.setQueryData(askThreadQuery(id).queryKey, thread(reopened));
      });
      view.redraw([questionItem]);
      const first = await waitFor(() => {
        const found = screen
          .getByTestId(`dashboard-item-question-${id}`)
          .querySelector<HTMLElement>("fieldset input");
        if (found === null) throw new Error("the reopened question draws no option yet");
        return found;
      });
      await afterFrameAndTasks();
      if (heldIn === "the thread") expect(first, heldIn).toHaveFocus();
      else expect(elsewhere, heldIn).toHaveFocus();
    } finally {
      view.unmount();
    }
  }
});
