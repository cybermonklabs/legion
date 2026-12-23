import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import type { NavigateFunction } from "react-router-dom";

import { api } from "../../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  myRepliesOwnerQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import type { ArtifactBlock, Comment, IssueAskRow, IssueDecisions } from "../../../api/types";
import { type EventFreshness, useIsHuman } from "../../../hooks/useIsHuman";
import { decision, KEY } from "../../decision-card/decision-fixture";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { answeredAsk } from "../../inbox/ask-card-fixture";
import { EVENT_FRESH } from "../../refs/reference-target";
import { buildDispatchReference } from "../../refs/routes";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { presetPath } from "../issue-address";
import { framesByHand, TWO_THREADS } from "../outline-fixtures";
import { type ThreadMark, ThreadReadMark } from "../outline-thread-read";
import { EMPTY_STATE_LINES, STATE_LINES } from "../page-words";
import {
  commentGone,
  drawAtBrowserEntry,
  drawnSlot,
  drawStage,
  focusedRow,
  GONE_COMMENT,
  goneLineTakesFocus,
  REFUSED,
  retryTakesFocus,
  rowTakesFocus,
  stubReads,
} from "../slots/stage-fixtures";
import { blockNodeId } from "../statement-rules";
import { FAILED_READ_RETRY } from "../tree-focus";
import {
  decisionNode,
  decisionsRead,
  entryOf,
  issueDetails,
  personDecision,
  READER,
  SPEC_DOCUMENT,
} from "./decisions-fixtures";

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = stubReads();
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

async function emptyLineOf(view: RenderResult): Promise<string | null | undefined> {
  await waitFor(() =>
    expect(view.container.querySelector("[data-decisions-body] p")).not.toBeNull()
  );
  return view.container.querySelector("[data-decisions-body] p")?.textContent;
}

test("no words draw the empty issue's line, and words that match nothing the no-match line", async () => {
  expect(await emptyLineOf(drawStage(""))).toBe(EMPTY_STATE_LINES.decisions);
  cleanup();
  expect(await emptyLineOf(drawStage("?q=zzz"))).toBe(EMPTY_STATE_LINES.no_match);
});

test("words of spaces alone draw the empty issue's line, as no words do", async () => {
  expect(await emptyLineOf(drawStage("?q=%20%20"))).toBe(EMPTY_STATE_LINES.decisions);
});

test("a comment the issue holds none of, named beside the Decisions view, draws the outline's line that says so, with the focus on it", async () => {
  const read = commentGone();
  try {
    const view = drawStage(`?comment=${GONE_COMMENT}`);
    await goneLineTakesFocus(view, "the address of a comment the issue holds none of");
    expect(read).toHaveBeenCalledWith(GONE_COMMENT);
    expect(
      view.container.querySelector("[data-decisions-body]"),
      "the view was drawn beside the line"
    ).toBeNull();
  } finally {
    read.mockRestore();
  }
});

test("a block no node carries, named on the Decisions view's address, draws the outline's line that says so, with the focus on it", async () => {
  const view = drawStage("#b-no-such-block");
  const heading = await waitFor(
    () => view.getByRole("heading", { name: "No row for this block" }),
    {
      onTimeout: () =>
        new Error(
          `the address of a block no node carries drew no line saying so; the stage drew ${drawnSlot(view)}, with the focus on ${document.activeElement?.tagName}`
        ),
    }
  );
  await waitFor(() =>
    expect(document.activeElement, "the line that names no block does not hold the focus").toBe(
      heading
    )
  );
  expect(heading.parentElement?.textContent).toContain(
    `That link names no row of ${KEY}'s outline.`
  );
  expect(
    view.container.querySelector("[data-decisions-body]"),
    "the view was drawn beside the line"
  ).toBeNull();
});

test("a comment the tree holds, named beside the Decisions view, keeps the view, with the focus on the comment's row", async () => {
  const comments = spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS]);
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  try {
    const view = drawStage("?comment=reply-b");
    await waitFor(() =>
      expect(focusedRow(), `the stage drew ${drawnSlot(view)}, with the focus on no row`).toBe(
        "reply-b"
      )
    );
    await act(async () => messagesOut.resolve([]));
    expect(drawnSlot(view), "the stage drew the outline in place of the view").toBe("the view");
    expect(focusedRow(), "the focus left the comment's row").toBe("reply-b");
  } finally {
    comments.mockRestore();
  }
});

const ASKED: readonly IssueAskRow[] = [
  answeredAsk({ id: "ask-open", answer: null, question: "Which flag?", state: "open" }),
  answeredAsk({ id: "ask-answered" }),
].map((asked) => ({ ...asked, last_reply: null }));

const WRITE_UP_BLOCK: ArtifactBlock = {
  attributes: [],
  from: 0,
  id: "writeup",
  references: { asks: 0, comments: 0 },
  to: 40,
  token: "writeup",
  type: "reading",
};

const WRITE_UP: IssueDecisions = {
  ...decisionsRead([]),
  entries: [
    {
      ...entryOf(personDecision("ask-answered")),
      readings: [
        {
          artifact_id: SPEC_DOCUMENT.id,
          authored_by: { id: READER, kind: "person" },
          block_id: WRITE_UP_BLOCK.id,
          node: { id: `${SPEC_DOCUMENT.ref_key}#${WRITE_UP_BLOCK.id}`, kind: "block" },
          text: "The reader keeps it as it is.",
        },
      ],
    },
  ],
};

const WRITE_UP_NODE = blockNodeId(SPEC_DOCUMENT.slug, WRITE_UP_BLOCK.id);

function specHoldsWriteUp(): { mockRestore(): void } {
  return spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) =>
    id === SPEC_DOCUMENT.id ? [WRITE_UP_BLOCK] : []
  );
}

test("a person's write-up of an answered question, named on the Decisions view's address, keeps the view, with the focus on the question's row", async () => {
  specHoldsWriteUp();
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(WRITE_UP);
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  try {
    const view = drawStage("#b-writeup");
    await waitFor(() =>
      expect(
        focusedRow(),
        `the write-up's address left the focus elsewhere; the stage drew ${drawnSlot(view)}`
      ).toBe("ask-answered")
    );
    await act(async () => messagesOut.resolve([]));
    expect(drawnSlot(view), "the stage drew the outline in place of the view").toBe("the view");
    expect(focusedRow(), "the focus left the question's row").toBe("ask-answered");
    expect(
      view.container.querySelector(`[data-node-id="${WRITE_UP_NODE}"]`),
      "the view drew the write-up as a row"
    ).toBeNull();
  } finally {
    asks.mockRestore();
    decisions.mockRestore();
  }
});

test("a write-up's address waits for the asks read, which answers after the decisions read, and lands on the question's row", async () => {
  specHoldsWriteUp();
  const asksOut = Promise.withResolvers<IssueAskRow[]>();
  const asks = spyOn(api, "listIssueAsks").mockReturnValue(asksOut.promise);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(WRITE_UP);
  try {
    const view = drawStage("#b-writeup");
    await waitFor(() =>
      expect(
        view.container.querySelector(`[data-node-id="${WRITE_UP_NODE}"]`),
        "the write-up was not drawn while the asks read is out"
      ).not.toBeNull()
    );
    await act(async () => asksOut.resolve([...ASKED]));
    await waitFor(() =>
      expect(
        focusedRow(),
        `the write-up's address left the focus elsewhere once the asks answered; the stage drew ${drawnSlot(view)}`
      ).toBe("ask-answered")
    );
  } finally {
    asks.mockRestore();
    decisions.mockRestore();
  }
});

test("a write-up's address under words its question does not hold draws the outline, with the focus on the write-up's row", async () => {
  specHoldsWriteUp();
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(WRITE_UP);
  try {
    const view = drawStage("?q=flag#b-writeup");
    await waitFor(() =>
      expect(
        focusedRow(),
        `the write-up's address left the focus on ${document.activeElement?.tagName}; the stage drew ${drawnSlot(view)}`
      ).toBe(WRITE_UP_NODE)
    );
    expect(drawnSlot(view), "the stage drew the view, which has no row for the write-up").toBe(
      "the body"
    );
    expect(focusedRow(), "the focus left the write-up's row").toBe(WRITE_UP_NODE);
  } finally {
    asks.mockRestore();
    decisions.mockRestore();
  }
});

async function writeUpRowAfter(
  frames: { readonly run: () => Promise<void> },
  press?: () => void
): Promise<HTMLElement> {
  specHoldsWriteUp();
  const decisionsOut = Promise.withResolvers<typeof WRITE_UP>();
  spyOn(api, "getIssueDecisions").mockReturnValue(decisionsOut.promise);
  const view = drawStage("?q=flag#b-writeup");
  await waitFor(() =>
    expect(drawnSlot(view), "the stage drew no view while the decisions read is out").toBe(
      "the view"
    )
  );
  if (press !== undefined) act(press);
  await act(async () => decisionsOut.resolve(WRITE_UP));
  const row = await waitFor(() => {
    const drawn = view.container.querySelector<HTMLElement>(
      `[data-issue-body] [data-node-row][data-node-id="${WRITE_UP_NODE}"]`
    );
    expect(
      drawn,
      `the outline drew no row of the write-up; the stage drew ${drawnSlot(view)}`
    ).not.toBeNull();
    return drawn as HTMLElement;
  });
  await frames.run();
  return row;
}

test("a press while the view is drawn keeps the focus on the control pressed, where the outline drawn in the view's place lands on its row with no act", async () => {
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const frames = framesByHand();
  try {
    const landed = await writeUpRowAfter(frames);
    expect(landed, `with no act the outline left the focus on ${focusedRow()}`).toHaveFocus();
    cleanup();
    const control = render(<button type="button">A control outside the stage</button>).getByRole(
      "button"
    );
    await writeUpRowAfter(frames, () => {
      control.dispatchEvent(new window.PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    expect(
      control,
      `a press while the view was drawn lost the focus to ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    frames.restore();
  }
});

function askRow(id: string): string {
  return `[data-decisions-body] [data-node-row][data-node-id="${id}"]`;
}

test("`j` on a row of the Decisions view ends the landing before the outline's missing-comment line replaces it", async () => {
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const commentsOut = Promise.withResolvers<Comment[]>();
  spyOn(api, "listComments").mockReturnValue(commentsOut.promise);
  const read = commentGone();
  try {
    const view = drawStage(`?comment=${GONE_COMMENT}`);
    await rowTakesFocus(view, askRow("ask-open"), "the Decisions view with the comments out");
    act(() => {
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "j" })
      );
    });
    expect(
      view.container.querySelector(askRow("ask-open")),
      `the focus left the first question's row at \`j\` for ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
    await act(async () => commentsOut.resolve([]));
    await waitFor(() =>
      expect(view.getByRole("heading", { name: "Comment not found" })).toBeDefined()
    );
    expect(document.activeElement).toBe(document.body);
  } finally {
    read.mockRestore();
  }
});

test("Enter on the Decisions view's Retry does not restart the address landing on the outline's missing-comment line", async () => {
  const decisionsOut = Promise.withResolvers<IssueDecisions>();
  spyOn(api, "getIssueDecisions")
    .mockRejectedValueOnce(REFUSED)
    .mockReturnValueOnce(decisionsOut.promise);
  const read = commentGone();
  try {
    const view = drawStage(`?comment=${GONE_COMMENT}`);
    const retry = await rowTakesFocus(
      view,
      `[data-decisions-body] ${FAILED_READ_RETRY}`,
      "the view's refused decisions read"
    );
    act(() => {
      retry.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
      retry.click();
    });
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    await act(async () => decisionsOut.resolve(decisionsRead([decision("d1")])));
    await waitFor(() =>
      expect(view.getByRole("heading", { name: "Comment not found" })).toBeDefined()
    );
    expect(document.activeElement).toBe(document.body);
  } finally {
    read.mockRestore();
  }
});

const NOTHING_UNREAD = { as_of: "2026-11-05T02:00:00Z", limit: 200, offset: 0, rows: [], total: 0 };

test("coming back to the outline from Decisions after the app's staleTime asks who is reading no second time", async () => {
  const who = spyOn(api, "whoAmI");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const issue = issueDetails();
  const answered = { updatedAt: Date.now() - 31_000 };
  client.setQueryData(
    whoAmIQuery().queryKey,
    { event_head: "0", kind: "user", login: READER },
    answered
  );
  client.setQueryData(
    issueCoverageQuery(KEY).queryKey,
    { gaps: [], has_plan: false, issue: KEY, requirements: [], spec_artifact_id: "" },
    answered
  );
  client.setQueryData(
    issueResultsQuery(KEY).queryKey,
    { checks: [], issue: KEY, verification_artifact_id: "" },
    answered
  );
  client.setQueryData(issueDecisionsQuery(KEY, true).queryKey, decisionsRead([]), answered);
  client.setQueryData(issueAsksQuery(KEY).queryKey, [], answered);
  client.setQueryData(["comments", KEY], [...TWO_THREADS], answered);
  client.setQueryData(["issue-messages", KEY], [], answered);
  client.setQueryData(myRepliesOwnerQuery({ issue: KEY }).queryKey, NOTHING_UNREAD, answered);
  for (const { id } of issue.artifacts ?? []) {
    client.setQueryData(artifactBlocksQuery(id).queryKey, [], answered);
  }
  const named = [
    buildDispatchReference({ key: KEY, kind: "issue" }),
    ...TWO_THREADS.map(({ id }) => buildDispatchReference({ id, key: KEY, kind: "comment" })),
  ];
  client.setQueryData(referenceTargetsQuery(named).queryKey, { targets: [] }, answered);
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage("", { client, held, issue });
  expect(await emptyLineOf(view)).toBe(EMPTY_STATE_LINES.decisions);
  expect(who, "the Decisions view asked who is reading").not.toHaveBeenCalled();
  await act(async () => held.navigate?.(`${presetPath(KEY, "conversation")}?comment=reply-b`));
  await waitFor(() =>
    expect(
      view.container.querySelector('[data-issue-body] [data-thread-read="head-b"]'),
      `the stage drew ${drawnSlot(view)}, with no read mark of the second thread`
    ).not.toBeNull()
  );
  await act(async () => {});
  expect(who, "the outline drawn again asked who is reading").not.toHaveBeenCalled();
});

async function requestsOf(
  read: { readonly mock: { readonly calls: readonly unknown[] }; mockClear(): unknown },
  node: ReactNode
): Promise<number> {
  read.mockClear();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const answered = { updatedAt: Date.now() - 31_000 };
  client.setQueryData(
    whoAmIQuery().queryKey,
    { event_head: "0", kind: "user", login: READER },
    answered
  );
  client.setQueryData(myRepliesOwnerQuery({ issue: KEY }).queryKey, NOTHING_UNREAD, answered);
  const view = render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
  await act(async () => {});
  view.unmount();
  return read.mock.calls.length;
}

function ReadsWhoIsReading({ options }: { options?: EventFreshness }): ReactNode {
  useIsHuman({ freshness: options });
  return null;
}

test("who is reading, read with no options, is asked again after the app's staleTime, and read with the tree's freshness is not", async () => {
  const who = spyOn(api, "whoAmI").mockReturnValue(Promise.withResolvers<never>().promise);
  expect(await requestsOf(who, <ReadsWhoIsReading />), "a surface that gives no options").toBe(1);
  expect(
    await requestsOf(who, <ReadsWhoIsReading options={EVENT_FRESH} />),
    "a surface that gives the tree's freshness"
  ).toBe(0);
});

function MarkGivingNoFreshness({ mark }: { mark: ThreadMark }): ReactNode {
  useMarkThreadRead({
    enabled: true,
    newestShownAt: mark.at,
    owner: { issue: mark.issueKey },
    threadId: mark.threadId,
  });
  return null;
}

test("a thread's read mark drawn after the app's staleTime asks the unread set no second time, where a surface that gives no freshness asks it again", async () => {
  spyOn(api, "whoAmI").mockReturnValue(Promise.withResolvers<never>().promise);
  const replies = spyOn(api, "listMyReplies").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const mark: ThreadMark = { at: "2026-11-05T01:04:00Z", issueKey: KEY, threadId: "head-b" };
  try {
    expect(
      await requestsOf(replies, <ThreadReadMark mark={mark} />),
      "the thread's read mark"
    ).toBe(0);
    expect(
      await requestsOf(replies, <MarkGivingNoFreshness mark={mark} />),
      "a surface that gives no freshness"
    ).toBe(1);
  } finally {
    replies.mockRestore();
  }
});

test("under the Decisions view and words, a fragment the browser changes under one key from a decision to a write-up the list draws no row for draws the outline, with the focus on the write-up's row", async () => {
  specHoldsWriteUp();
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  spyOn(api, "getIssueDecisions").mockResolvedValue({
    ...WRITE_UP,
    entries: [entryOf(decision("d1")), ...(WRITE_UP.entries ?? [])],
  });
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  const decisions = `${presetPath(KEY, "decisions")}?q=flag`;
  const view = drawAtBrowserEntry(`${decisions}#b-d1`, issueDetails());
  await rowTakesFocus(
    view,
    `[data-decisions-body] [data-node-row][data-node-id="${decisionNode("d1").id}"]`,
    "the decision's fragment"
  );
  await act(async () => messagesOut.resolve([]));
  expect(drawnSlot(view), "the decision's fragment drew the outline in place of the view").toBe(
    "the view"
  );
  view.follow(`${decisions}#b-writeup`);
  await rowTakesFocus(
    view,
    `[data-issue-body] [data-node-row][data-node-id="${WRITE_UP_NODE}"]`,
    "the write-up's fragment under the same key and words"
  );
  expect(
    view.container.querySelector("[data-decisions-body]"),
    "the write-up's fragment drew the Decisions view beside the outline"
  ).toBeNull();
});

test("the comments read refused, a comment named beside the Decisions view draws the outline in its place, with the comments' line and the focus on its Retry", async () => {
  spyOn(api, "listComments").mockRejectedValue(REFUSED);
  const view = drawStage("?comment=reply-b");
  await retryTakesFocus(view, STATE_LINES.comments_unreadable, "the comment's address");
  expect(
    view.container.querySelector("[data-decisions-body]"),
    "the Decisions view was drawn beside the outline"
  ).toBeNull();
});

test("under the Decisions view, a failed names read draws the outline's names line over the list, and its Retry reads the names again", async () => {
  spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([decision("d1")]));
  const names = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(REFUSED);
  const view = drawStage("");
  const namesLine = () =>
    view.queryByText(STATE_LINES.names_unreadable)?.closest<HTMLElement>("[data-failed-read]") ??
    null;
  const line = await waitFor(() => {
    const drawn = namesLine();
    expect(drawn, "the Decisions view drew no line for the names read").not.toBeNull();
    return drawn as HTMLElement;
  });
  const list = view.container.querySelector("[data-decisions-body]");
  const tree = list?.querySelector('[role="tree"]');
  if (list == null || tree == null) throw new Error(`the stage drew ${drawnSlot(view)}`);
  expect(
    {
      inList: list.contains(line),
      inTree: tree.contains(line),
      overTree: (line.compareDocumentPosition(tree) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
    },
    "the names line is not drawn in the list, over its tree"
  ).toEqual({ inList: true, inTree: false, overTree: true });
  const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
  if (retry === null) throw new Error("the Decisions view's names line drew no Retry");
  await act(async () => retry.click());
  await waitFor(() =>
    expect(namesLine(), "the Decisions view's names line stayed once the names answered").toBeNull()
  );
  expect(names.mock.calls.length, "the Retry did not ask the names again").toBe(2);
});
