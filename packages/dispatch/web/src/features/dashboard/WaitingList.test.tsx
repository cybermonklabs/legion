import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import type { IssueAskRow, IssueDetails } from "../../api/types";
import { decision } from "../decision-card/decision-fixture";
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
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import type { DashboardNames } from "./useDashboardNames";
import type { WaitingItem } from "./useWaitingItems";
import { type DashboardPage, WAITING_STEP, WaitingList } from "./WaitingList";

// A stale approval of what waits (dispatch://INFRA-5702/spec#b-r-in-place, R5): the one approval
// control, inside `NoTooltips`, in the page's words for the latest version. And an ask item on
// the new page, which sets the page's focused node to its ask when the focus goes inside it
// (dispatch://INFRA-5702/spec#b-r-reads, c-dashboard-new (4)).

const ISSUE: IssueDetails = issueBody as unknown as IssueDetails;

/** What the page's focused node is, drawn where a case can read it. */
function FocusedProbe(): ReactNode {
  const focused = useFocusedNode();
  return (
    <output data-testid="focused-probe">
      {focused === undefined ? "" : JSON.stringify(focused)}
    </output>
  );
}

/** The names the page publishes for what the list cites, none of them read: one object, as
 *  `useDashboardNames` keeps one while the reads it is made from answer the same. */
const NAMES: DashboardNames = { excerptOf: () => "", published: NOTHING_PUBLISHED };

/** `items` on `page`, as Dashboard draws them with `names`: five at first, and five more at each
 *  press of the list's control (`onMore`). */
function PagedList({
  issue,
  items,
  names,
  page,
}: {
  issue: IssueDetails;
  items: readonly WaitingItem[];
  names: DashboardNames;
  page: DashboardPage;
}): ReactNode {
  const [drawn, setDrawn] = useState(WAITING_STEP);
  return (
    <WaitingList
      drawn={drawn}
      issue={issue}
      items={items}
      names={names}
      onMore={() => setDrawn((count) => count + WAITING_STEP)}
      page={page}
      viewer="alice"
    />
  );
}

/** The list of `items` on `page`, under the page's providers and its focused node, beside a
 *  control of the page and the control that opens Details (`DETAILS_ATTRIBUTE`). `redraw` draws
 *  the list again with other items, and with `names` where it is given, under the same
 *  providers. */
function drawList(
  items: readonly WaitingItem[],
  page: DashboardPage,
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  issue = ISSUE
) {
  const list = (shown: readonly WaitingItem[], names: DashboardNames) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <FocusedNodeProvider>
          <NoTooltips>
            <PagedList issue={issue} items={shown} names={names} page={page} />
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

// On the new page an ask item that takes the focus - the focus goes inside it, as to its answer
// box - sets the page's focused node to that ask, as `FocusedNode` reads a node: by the ask's own
// id, as the ask it is, by its address, its words, who asked it and how it stands. Details draws
// that node's facts (part M, dispatch://INFRA-3948), which this case leaves to part M.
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

    // The focus going to Details keeps the ask; going anywhere else hands the page back to the
    // issue itself, as the outline does.
    act(() => screen.getByRole("button", { name: "the Details control" }).focus());
    expect(probe.textContent, "the focus going to Details let go of the ask").not.toBe("");
    act(() => answer.focus());
    act(() => screen.getByRole("button", { name: "a control elsewhere" }).focus());
    expect(probe.textContent, "the focus leaving the item kept the ask").toBe("");
  } finally {
    view.unmount();
  }
});

// Today's page draws no Details panel, so its ask item sets no focused node.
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

test("a waiting ask draws its issue and priority in one card head on both pages", () => {
  const ask = { ...(asksOpenBody[0] as unknown as IssueAskRow), issue_key: ISSUE.key };
  const item: WaitingItem = { ask, at: ask.created_at, id: ask.id, kind: "question" };
  for (const page of ["today", "new"] as const) {
    const view = drawList([item], page);
    try {
      const row = screen.getByTestId(`dashboard-item-question-${ask.id}`);
      const heads = row.querySelectorAll("[data-ask-card-head]");
      expect(heads).toHaveLength(1);
      expect(heads[0]?.textContent).toContain("ACME-1");
      expect(heads[0]?.textContent).toContain("Dashboard on today's issue page");
      expect(heads[0]?.querySelector("[data-ask-head-priority]")).not.toBeNull();
      expect(row.querySelector("[data-ask-answer]")).not.toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("an approval on either Dashboard uses the issue's document without seeding its detail query", async () => {
  const ask = asksOpenBody.find((row) => row.kind === "approval") as unknown as IssueAskRow;
  if (ask.approval === undefined) throw new Error("the fixture has no approval request");
  const artifact = ISSUE.artifacts?.find((document) => document.id === ask.approval?.artifact_id);
  if (artifact === undefined) throw new Error("the fixture has no requested document");
  const item: WaitingItem = {
    ask,
    at: ask.created_at,
    documents: ask.approval.documents ?? [],
    id: ask.id,
    kind: "approval",
  };
  for (const page of ["today", "new"] as const) {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    });
    const view = drawList([item], page, client);
    try {
      const row = screen.getByTestId(`dashboard-item-approval-${ask.id}`);
      const state = row.querySelector("[data-approval-state]");
      expect(state).not.toBeNull();
      expect(state?.textContent).toContain("spec.md");
      expect(state?.textContent).toContain("v2");
      expect(await within(row).findByRole("radio", { name: /^Approve/ })).toBeInTheDocument();
      expect(
        await within(row).findByRole("radio", { name: /^Request changes/ })
      ).toBeInTheDocument();
      expect(within(row).getByRole("button", { name: "Show diff" })).toBeInTheDocument();
      expect(client.getQueryData(["artifact", artifact.id])).toBeUndefined();
    } finally {
      view.unmount();
      client.clear();
    }
  }
});

test("a retired document with an open approval keeps its Dashboard card and actions without a stale chip", async () => {
  const ask = asksOpenBody.find((row) => row.kind === "approval") as unknown as IssueAskRow;
  const approval = ask.approval;
  if (approval === undefined) throw new Error("the fixture has no approval request");
  const documents = ISSUE.artifacts ?? [];
  const cached = documents.find((document) => document.id === approval.artifact_id);
  if (cached === undefined) throw new Error("the fixture has no matching live document");
  // The issue read stops listing a retired document without closing its request.
  const issue = {
    ...ISSUE,
    artifacts: documents.filter((document) => document.id !== approval.artifact_id),
  };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  const view = drawList(
    [
      {
        ask,
        at: ask.created_at,
        documents: approval.documents ?? [],
        id: ask.id,
        kind: "approval",
      },
    ],
    "new",
    client,
    issue
  );
  try {
    const card = within(screen.getByTestId(`dashboard-item-approval-${ask.id}`));
    expect(await card.findByText(ask.question, { exact: true })).toBeInTheDocument();
    expect(card.getByRole("link", { name: /spec\.md/ })).toBeVisible();
    expect(card.getByRole("button", { name: "Show diff" })).toBeVisible();
    expect(card.getByRole("radio", { name: /^Approve/ })).toBeVisible();
    expect(card.getByRole("radio", { name: /^Request changes/ })).toBeVisible();
    const row = screen.getByTestId(`dashboard-item-approval-${ask.id}`);
    expect(row.querySelector("[data-request-state]")).toBeEmptyDOMElement();
    expect(client.getQueryData(["artifact", approval.artifact_id])).toBeUndefined();
    // Even a detail read cached before retirement must not put the stale chip back.
    await act(async () => client.setQueryData(["artifact", cached.id], cached));
    expect(row.querySelector("[data-request-state]")).toBeEmptyDOMElement();
  } finally {
    view.unmount();
    client.clear();
  }
});

// Another session withdraws the question the reader is answering on today's Dashboard: its item
// leaves the list, and its answer form with it. The form's nearest focusable ancestor is the
// shell's main content (`<main tabIndex={-1}>`, as `app.tsx` draws it), which holds more than the
// ask's own item, so the focus stays on the page's body (`handOffPlace`); the module doc of
// `components/focus-place.ts` states the rule.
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

// The conversion of a decisions document writes a section's heading as the first paragraph of the
// decision it becomes, and the server names the decision by that paragraph. The card's heading
// shows all of it, so the body below the heading starts with the section's own words, as the
// Decisions tab draws it.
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

/** An agent's decision `block` waiting on the reader, written as a converted section is - its
 *  name as its first paragraph, then `words` - with the reading the server sends of that text, so
 *  the card draws its body from a stored tree. `warmMarkdownRenderer` must have resolved first
 *  (`displayTree`). */
function readDecision(block: string, name: string, words: string): WaitingItem {
  const text = `:::decision{#${block}}\n${name}\n\n${words}\n:::\n`;
  const entry = entryOf(decision(block, { heading: name, text, text_tree: displayTree(text) }));
  if (entry.text_tree === undefined) throw new Error(`the engine read no tree of ${block}'s text`);
  return { at: entry.changed_at ?? "", decision: entry, id: block, kind: "decision" };
}

// A decision's body is drawn from the server's reading of its text, below the card's heading.
// The list draws its items again whenever Dashboard draws it. A decision drawn again from the
// entry it was drawn from keeps the nodes its heading and body painted, with the same names or
// with a new names object, so a reader keeps a table's sideways scroll, a selection or a link's
// focus in it. A decision whose text changed draws its new text.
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

    // The press draws the first five again from the same entries and names, and draws the sixth
    // in the same commit. Both bodies are painted in that commit's layout effects, so once the
    // sixth's body is on the page, a new paint of the first body would have replaced its nodes.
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

    // Dashboard's names read answers again, so `useDashboardNames` gives the list a new names
    // object, and the decisions read answers new text for the second decision; both reach the
    // list in one commit. The first decision is drawn from the entry it held, so once the
    // second's new text is on the page, a new paint of the first decision's body or heading
    // would have replaced its nodes.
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

    // The decisions read answers new text for the first decision and keeps every other entry it
    // held: the first decision's body draws the new text.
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
