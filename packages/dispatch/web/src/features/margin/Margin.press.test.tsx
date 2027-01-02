import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Ask, Comment, DecisionEntry } from "@legion/contracts";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { marginClient } from "../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { savePriority } from "../../__tests__/save-priority";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Margin } from "./Margin";
import { MarginProvider, useMargin } from "./margin-context";
import {
  anchoredAsk,
  comment,
  DESKTOP_WIDTH,
  issue,
  specArtifact,
  stubDocumentBridge,
  stubViewport,
} from "./margin-fixture";
import { issueMarginCommentsKey } from "./useMarginItems";

const CARD_HEIGHT = 80;
const CARD_GAP = 8;

function commentOn(mark: string, day: number): Comment {
  if (comment.anchor === null) throw new Error("the fixture's comment has no anchor");
  return {
    ...comment,
    anchor: { ...comment.anchor, mark_id: mark },
    body: `About ${mark}`,
    created_at: `2026-09-${10 + day}T00:00:00Z`,
    id: mark,
  };
}

const first = commentOn("first", 1);
const second = commentOn("second", 2);
const decisionWords = ":::decision{#d-1}\nStore notices in a table.\n:::\n";
const decision: DecisionEntry = {
  answer: null,
  answer_state: null,
  answered_at: null,
  answered_by: null,
  changed_at: "2026-10-02T00:00:00Z",
  changed_version: 2,
  decided_by: { id: "session-1", kind: "session" },
  declined: false,
  declined_note: null,
  document: null,
  from_ask: [],
  kept: null,
  kept_by: null,
  kept_text_sum: null,
  kind: "agent",
  multiple: null,
  node: { id: "CORE-1/choices-md#d-1", kind: "block" },
  options: null,
  question: null,
  readings: [],
  ref: "dispatch://CORE-1/artifact/choices-md#b-d-1",
  replaced: false,
  resolution: null,
  selected: null,
  shaped: ["p-1", "p-2"].map((block) => ({
    changed_since_tie: false,
    created_at: "2026-10-01T00:00:00Z",
    created_version: 1,
    from_block: "d-1",
    stale: false,
    to: graphNode({ block_id: block, id: `CORE-1/spec#${block}`, kind: "block" }),
  })),
  text: decisionWords,
  text_sha256: "sum-d-1",
  text_tree: displayTree(decisionWords),
  uncertainty: null,
  uncertainty_reason: null,
  urgency: null,
  waiting_review: true,
};
const heights = new Map<Element, number>();
type Tops = Readonly<Record<string, number>>;
const report: { current: (marks: Tops, blocks?: Tops) => void } = { current: () => {} };
const placed = (tops: Tops) =>
  new Map(Object.entries(tops).map(([id, top]) => [id, { pos: top, top }]));
let sizes: ResizeControl;
let restore: () => void;
let readDecisions: ReturnType<typeof spyDecisions>;
const readSpies: { mockRestore: () => void }[] = [];

const spyDecisions = () =>
  spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  sizes = installResizeObserver();
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const holdsCard = this.firstElementChild?.hasAttribute("data-margin-item") === true;
    return new DOMRect(0, 0, 384, heights.get(this) ?? (holdsCard ? CARD_HEIGHT : 0));
  });
  readDecisions = spyDecisions();
  const readAsk = spyOn(api, "getAsk").mockResolvedValue({
    answers: [],
    ask: anchoredAsk,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  });
  restore = () => {
    for (const read of readSpies.splice(0)) read.mockRestore();
    readAsk.mockRestore();
    readDecisions.mockRestore();
    boxes.mockRestore();
    restoreViewport();
    sizes.restore();
    heights.clear();
  };
});

afterEach(() => restore());

function Placements(): ReactNode {
  const { registerDocument, setBlockPlacements, setMarkPlacements } = useMargin();
  useEffect(() => {
    registerDocument(stubDocumentBridge(specArtifact.id));
    report.current = (marks, blocks = {}) => {
      setMarkPlacements(placed(marks));
      setBlockPlacements(placed(blocks));
    };
    return () => registerDocument(undefined);
  }, [registerDocument, setBlockPlacements, setMarkPlacements]);
  return null;
}

function drawMargin(comments: readonly Comment[]) {
  const client = marginClient(comments);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Placements />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, user: userEvent.setup(), view };
}

const cardOf = ({ id }: Comment) => screen.getByTestId(`margin-comment-${id}`);
const openerOf = (each: Comment) => within(cardOf(each)).getByRole("button", { expanded: false });
const placeOf = (each: Comment): HTMLElement => {
  const place = cardOf(each).parentElement;
  if (place === null) throw new Error(`the card of ${each.id} stands nowhere`);
  return place;
};
const drawn = () =>
  within(screen.getByRole("region", { name: "Anchored comments" }))
    .getAllByTestId(/^margin-comment-/)
    .map((card) => [card.dataset.marginItem, card.parentElement?.style.top]);

test("a pressed card keeps its place and its turn while the document arrives, and opens before the cards take the document's order", async () => {
  const { user, view } = drawMargin([first, second]);
  try {
    const listed = [
      ["second", "0px"],
      ["first", `${CARD_HEIGHT + CARD_GAP}px`],
    ];
    expect(drawn()).toEqual(listed);
    const opener = openerOf(second);
    await user.pointer({ keys: "[MouseLeft>]", target: opener });
    act(() => report.current({ first: 100, second: 400 }));
    expect(drawn()).toEqual(listed);
    await user.pointer({ keys: "[/MouseLeft]", target: opener });
    expect(cardOf(second)).toHaveAttribute("aria-expanded", "true");
    await waitFor(() =>
      expect(drawn()).toEqual([
        ["first", "100px"],
        ["second", "400px"],
      ])
    );
  } finally {
    view.unmount();
  }
});

test("a card that grows under a press moves the next one down at once", async () => {
  const { user, view } = drawMargin([first, second]);
  try {
    await user.pointer({ keys: "[MouseLeft>]", target: openerOf(second) });
    heights.set(placeOf(second), 3 * CARD_HEIGHT);
    sizes.resize(placeOf(second));
    expect(placeOf(first).style.top).toBe(`${3 * CARD_HEIGHT + CARD_GAP}px`);
  } finally {
    view.unmount();
  }
});

test("comments and asks that arrive during a press are drawn once it has ended", async () => {
  const settled = (each: Comment): Comment => ({
    ...each,
    resolved: true,
    resolved_at: "2026-09-20T00:00:00Z",
    resolved_by: { id: "alice", kind: "user" },
  });
  const oldest = settled(commentOn("oldest", 0));
  const { client, user, view } = drawMargin([oldest, first]);
  try {
    await user.click(screen.getByRole("button", { name: "Resolved (1)" }));
    const items = () =>
      [
        ...screen
          .getByRole("region", { name: "Margin review items" })
          .querySelectorAll<HTMLElement>("[data-margin-item]"),
      ].map((card) => card.dataset.marginItem);
    expect(items()).toEqual(["first", "oldest"]);
    const opener = openerOf(first);
    await user.pointer({ keys: "[MouseLeft>]", target: opener });
    const answered: Ask = { ...anchoredAsk, id: "ask-2", state: "answered" };
    await act(async () => {
      client.setQueryData(issueMarginCommentsKey(issue.key, specArtifact.id), [
        oldest,
        first,
        second,
        settled(commentOn("newest", 3)),
      ]);
      client.setQueryData(["asks", issue.key], [anchoredAsk, answered]);
      client.setQueryData(["asks", issue.key, "open"], [anchoredAsk]);
      client.setQueryData(
        ["asks", issue.key, "document", specArtifact.id, "include-open"],
        [anchoredAsk, answered]
      );
    });
    expect(items()).toEqual(["first", "oldest"]);
    await user.pointer({ keys: "[/MouseLeft]", target: opener });
    await waitFor(() =>
      expect(items()).toEqual(["ask-1", "ask-2", "second", "first", "newest", "oldest"])
    );
  } finally {
    view.unmount();
  }
});

test("a pressed decision card keeps its place and its turn while the comments above it and the document move", async () => {
  readDecisions.mockResolvedValue({
    decisions: [],
    document: null,
    entries: [decision],
    open_questions: [],
  });
  const { user, view } = drawMargin([first]);
  try {
    act(() => report.current({ first: 0 }, { "p-1": 10, "p-2": 20 }));
    const list = await screen.findByRole("region", { name: "Decisions" });
    const turns = () =>
      [...list.querySelectorAll<HTMLElement>("[data-margin-item]")].map(
        (card) => card.dataset.marginItem
      );
    const above = () => screen.getByRole("region", { name: "Anchored comments" }).style.minHeight;
    const before = { above: above(), turns: turns() };
    expect(before.turns).toHaveLength(2);
    await user.pointer({ keys: "[MouseLeft>]", target: list });
    act(() => report.current({ first: 300 }, { "p-1": 40, "p-2": 20 }));
    expect({ above: above(), turns: turns() }).toEqual(before);
    await user.pointer({ keys: "[/MouseLeft]", target: list });
    await waitFor(() => expect(turns()).toEqual([...before.turns].reverse()));
    expect(above()).not.toBe(before.above);
  } finally {
    view.unmount();
  }
});

const DECISIONS = ["p-1", "p-2"].map(
  (block) => `decision:${decision.node.id}:${specArtifact.ref_key}#${block}`
);
const EVERY_ITEM = [anchoredAsk.id, first.id, ...DECISIONS];
const drawnItems = () =>
  [
    ...screen
      .getByRole("region", { name: "Margin review items" })
      .querySelectorAll<HTMLElement>("[data-margin-item]"),
  ].map((card) => card.dataset.marginItem);

function listAsks(client: QueryClient, asks: readonly Ask[]): void {
  client.setQueryData(["asks", issue.key], asks);
  client.setQueryData(["asks", issue.key, "document", specArtifact.id, "include-open"], asks);
}

async function drawEveryList(client: QueryClient): Promise<void> {
  readDecisions.mockResolvedValue({
    decisions: [],
    document: null,
    entries: [decision],
    open_questions: [],
  });
  await act(async () => {
    listAsks(client, [anchoredAsk]);
    report.current({ first: 0 }, { "p-1": 10, "p-2": 20 });
  });
  await waitFor(() => expect(drawnItems()).toEqual(EVERY_ITEM));
}

const FAILS = {
  asks: (error: ApiError) => spyOn(api, "listIssueAsks").mockRejectedValue(error),
  comments: (error: ApiError) => spyOn(api, "listCommentThreads").mockRejectedValue(error),
  decisions: (error: ApiError) => readDecisions.mockRejectedValue(error),
  issue: (error: ApiError) => spyOn(api, "getIssue").mockRejectedValue(error),
};

async function failReads(
  client: QueryClient,
  error: ApiError,
  kinds: readonly (keyof typeof FAILS)[]
): Promise<void> {
  for (const kind of kinds) readSpies.push(FAILS[kind](error));
  await act(async () => {
    await Promise.all(kinds.map((kind) => client.invalidateQueries({ queryKey: [kind] })));
  });
  await afterFrameAndTasks();
}

const PRESSED_LISTS = {
  asks: {
    control: () =>
      within(screen.getByTestId(`ask-${anchoredAsk.id}`)).findByRole("radio", { name: /^Ship/ }),
    drawn: EVERY_ITEM,
    error: undefined,
  },
  comments: {
    control: async () => openerOf(first),
    drawn: [anchoredAsk.id],
    error: "Could not load this document's comments.",
  },
  decisions: {
    control: async () =>
      within(screen.getByRole("region", { name: "Decisions" })).getAllByRole("link")[0],
    drawn: EVERY_ITEM,
    error: undefined,
  },
};

test.each(Object.keys(PRESSED_LISTS) as (keyof typeof PRESSED_LISTS)[])(
  "refused %s after a save, while the reader still presses one of them, take away only the margin's comments, whose error's place takes the focus",
  async (list) => {
    const { control, drawn, error } = PRESSED_LISTS[list];
    const { client, user, view } = drawMargin([first]);
    try {
      await drawEveryList(client);
      readSpies.push(
        spyOn(api, "getIssue").mockResolvedValue(issue),
        spyOn(api, "getMyState").mockResolvedValue({}),
        spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([first])),
        spyOn(api, "listIssueAsks").mockResolvedValue([{ ...anchoredAsk, last_reply: null }])
      );
      await savePriority(client);
      await afterFrameAndTasks();
      expect(drawnItems()).toEqual(EVERY_ITEM);
      const pressed = await control();
      await user.pointer({ keys: "[MouseLeft>]", target: pressed });
      expect(pressed).toHaveFocus();
      await failReads(client, refusal(), [list]);
      expect(drawnItems()).toEqual(drawn);
      if (error === undefined) expect(pressed).toHaveFocus();
      else expectReplaced(error);
    } finally {
      view.unmount();
    }
  }
);

test("the margin's questions, comments and decisions go at once when Dispatch refuses their issue while the reader still presses a card", async () => {
  const { client, user, view } = drawMargin([first]);
  try {
    await drawEveryList(client);
    await user.pointer({ keys: "[MouseLeft>]", target: openerOf(first) });
    await failReads(client, refusal(), ["issue"]);
    expect(drawnItems()).toEqual([]);
  } finally {
    view.unmount();
  }
});

test.each([
  ["get no answer", noAnswer(), ["asks", "decisions", "issue"]],
  ["are refused", refusal(), ["asks", "decisions"]],
] as const)(
  "a pressed card keeps its turn while the reads of its questions and decisions %s, and its click opens it",
  async (_ending, error, lists) => {
    const { client, user, view } = drawMargin([first]);
    try {
      await drawEveryList(client);
      const opener = openerOf(first);
      await user.pointer({ keys: "[MouseLeft>]", target: opener });
      const answered: Ask = { ...anchoredAsk, id: "ask-2", state: "answered" };
      await act(async () => listAsks(client, [anchoredAsk, answered]));
      await failReads(client, error, lists);
      expect(screen.queryByText("Could not load this document's asks.")).toBeNull();
      expect(drawnItems()).toEqual(EVERY_ITEM);
      await user.pointer({ keys: "[/MouseLeft]", target: opener });
      expect(cardOf(first)).toHaveAttribute("aria-expanded", "true");
      await waitFor(() =>
        expect(drawnItems()).toEqual([anchoredAsk.id, answered.id, first.id, ...DECISIONS])
      );
      expect(screen.getByText("Could not load this document's asks.")).toBeVisible();
    } finally {
      view.unmount();
    }
  }
);

for (const failed of [
  {
    key: ["asks", issue.key],
    read: "listIssueAsks",
    words: "Could not load this document's asks.",
  },
  {
    key: issueMarginCommentsKey(issue.key, specArtifact.id),
    read: "listCommentThreads",
    words: "Could not load this document's comments.",
  },
] as const) {
  test(`a failed read whose error says "${failed.words}" during a press is drawn once the press has ended`, async () => {
    const { client, user, view } = drawMargin([first, second]);
    const read = spyOn(api, failed.read).mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    try {
      const listed = drawn();
      const opener = openerOf(second);
      await user.pointer({ keys: "[MouseLeft>]", target: opener });
      await act(() => client.refetchQueries({ queryKey: [...failed.key], type: "active" }));
      expect(read).toHaveBeenCalled();
      expect(screen.queryByText(failed.words)).toBeNull();
      expect(drawn()).toEqual(listed);
      await user.pointer({ keys: "[/MouseLeft]", target: opener });
      expect(await screen.findByText(failed.words)).toBeVisible();
    } finally {
      read.mockRestore();
      view.unmount();
    }
  });
}

test("a failed read of the comments during a press is drawn once the press has ended, after a thread was resolved with the keyboard and the next read began", async () => {
  const { client, user, view } = drawMargin([first, second]);
  const write = spyOn(api, "resolveComment").mockReturnValue(new Promise(() => {}));
  const read = spyOn(api, "listCommentThreads").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const words = "Could not load this document's comments.";
  try {
    await user.click(openerOf(first));
    const resolve = within(cardOf(first)).getByRole("button", { name: "Resolve" });
    const opener = openerOf(second);
    await user.pointer({ keys: "[MouseLeft>]", target: opener });
    await act(() =>
      client.refetchQueries({
        queryKey: issueMarginCommentsKey(issue.key, specArtifact.id),
        type: "active",
      })
    );
    expect(read).toHaveBeenCalled();
    resolve.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(write).toHaveBeenCalled());
    read.mockReturnValue(new Promise<never>(() => {}));
    await act(async () => {
      void client.refetchQueries({
        queryKey: issueMarginCommentsKey(issue.key, specArtifact.id),
        type: "active",
      });
    });
    expect(
      client.getQueryState(issueMarginCommentsKey(issue.key, specArtifact.id))?.fetchStatus
    ).toBe("fetching");
    expect(screen.queryByText(words)).toBeNull();
    await user.pointer({ keys: "[/MouseLeft]", target: opener });
    expect(await screen.findByText(words)).toBeVisible();
  } finally {
    read.mockRestore();
    write.mockRestore();
    view.unmount();
  }
});

test("a failed read of the asks during a press is drawn once the press has ended, after a write to the asks", async () => {
  const { client, user, view } = drawMargin([first, second]);
  const read = spyOn(api, "listIssueAsks").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const words = "Could not load this document's asks.";
  try {
    const opener = openerOf(second);
    await user.pointer({ keys: "[MouseLeft>]", target: opener });
    await act(() => client.refetchQueries({ queryKey: ["asks", issue.key], type: "active" }));
    expect(read).toHaveBeenCalled();
    await act(async () => {
      for (const query of client.getQueryCache().findAll({ queryKey: ["asks", issue.key] })) {
        client.setQueryData(query.queryKey, query.state.data);
      }
    });
    expect(screen.queryByText(words)).toBeNull();
    await user.pointer({ keys: "[/MouseLeft]", target: opener });
    expect(await screen.findByText(words)).toBeVisible();
  } finally {
    read.mockRestore();
    view.unmount();
  }
});

test("a question withdrawn during a press adds Resolved under the cards once the press has ended", async () => {
  const { client, user, view } = drawMargin([first]);
  try {
    const resolved = () => screen.queryByRole("button", { name: /^Resolved/ });
    expect(resolved()).toBeNull();
    const opener = openerOf(first);
    await user.pointer({ keys: "[MouseLeft>]", target: opener });
    const withdrawn: Ask = {
      ...anchoredAsk,
      id: "ask-2",
      resolution: {
        actor: { id: "alice", kind: "user" },
        at: "2026-10-25T00:00:00Z",
        kind: "withdrawn",
        reason: "Withdrawn by the close of CORE-1.",
      },
      state: "resolved",
    };
    await act(async () => {
      client.setQueryData(["asks", issue.key], [withdrawn]);
      client.setQueryData(
        ["asks", issue.key, "document", specArtifact.id, "include-open"],
        [withdrawn]
      );
    });
    expect(resolved()).toBeNull();
    await user.pointer({ keys: "[/MouseLeft]", target: opener });
    expect(await screen.findByRole("button", { name: "Resolved (1)" })).toBeVisible();
  } finally {
    view.unmount();
  }
});
