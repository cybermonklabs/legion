import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import type { NavigateFunction } from "react-router-dom";

import { api } from "../../../api/client";
import {
  issueAskThreadsQuery,
  issueCoverageQuery,
  issueResultsQuery,
  myRepliesOwnerQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import type {
  Comment,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  MessageRead,
} from "../../../api/types";
import { type EventFreshness, useIsHuman } from "../../../hooks/useIsHuman";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { answeredAsk } from "../../inbox/ask-card-fixture";
import { EVENT_FRESH } from "../../refs/reference-target";
import { buildDispatchReference } from "../../refs/routes";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { presetPath } from "../issue-address";
import { framesByHand, readComment, TWO_THREADS, waitInAct } from "../outline-fixtures";
import { type ThreadMark, ThreadReadMark } from "../outline-thread-read";
import { EMPTY_STATE_LINES, STATE_LINES } from "../page-words";
import { FAILED_READ_RETRY } from "../slots/failed-read-line";
import {
  answerTree,
  commentGone,
  commentNodes,
  drawAtBrowserEntry,
  drawnSlot,
  drawStage,
  focusedRow,
  GONE_COMMENT,
  goneLineTakesFocus,
  inDocument,
  REFUSED,
  rowTakesFocus,
  stubReads,
  treeOf,
} from "../slots/stage-fixtures";
import { blockNodeId } from "../tree-drafts";
import { commentNode, treeAnswer, treeNode } from "../tree-read/tree-fixtures";
import { outlineQuery, type TreeAnswer, type TreeAnswerNode } from "../tree-read/tree-read";
import {
  decision,
  decisionNode,
  decisionsRead,
  entryOf,
  issueDetails,
  KEY,
  personDecision,
  READER,
  SPEC_DOCUMENT,
  shaped,
  specRef,
} from "./decisions-fixtures";

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = stubReads();
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

/** The line the body draws once the reads that say which entries there are have answered. */
async function emptyLineOf(view: RenderResult): Promise<string | null | undefined> {
  await waitFor(() =>
    expect(view.container.querySelector("[data-decisions-body] p")).not.toBeNull()
  );
  return view.container.querySelector("[data-decisions-body] p")?.textContent;
}

// The line the Decisions view's slot hands its body for an issue that holds no question and no
// decision it draws: the empty issue's own line where no words are typed, and the line that says
// nothing matched where they are. Words of spaces alone filter nothing (the view trims them), so
// they draw the empty issue's line too.
test("no words draw the empty issue's line, and words that match nothing the no-match line", async () => {
  expect(await emptyLineOf(drawStage(""))).toBe(EMPTY_STATE_LINES.decisions);
  cleanup();
  expect(await emptyLineOf(drawStage("?q=zzz"))).toBe(EMPTY_STATE_LINES.no_match);
});

test("words of spaces alone draw the empty issue's line, as no words do", async () => {
  expect(await emptyLineOf(drawStage("?q=%20%20"))).toBe(EMPTY_STATE_LINES.decisions);
});

// An address beside the Decisions view names a node of the outline. Where the view's tree holds
// none, the view lands on nothing, and the stage draws the outline's fallback in its place, as it
// did before the view was filled: for an id no comment holds, the comment's own read finds none,
// and the page says so where the outline would be, with the focus on that line.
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

// A block the tree holds no node of, named by a `#b-` fragment on the Decisions view's address:
// the stage draws the outline's line that the outline has no row for it, with the focus on it.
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

// A comment the tree holds, named beside the Decisions view, is the view's to land on: it draws the
// comment as a row before its parts, with the focus on it, and the stage keeps the view once every
// read is held.
test("a comment the tree holds, named beside the Decisions view, keeps the view, with the focus on the comment's row", async () => {
  const comments = spyOn(api, "listComments");
  answerTree(commentNodes(TWO_THREADS));
  try {
    const view = drawStage("?comment=reply-b");
    await waitFor(() =>
      expect(focusedRow(), `the stage drew ${drawnSlot(view)}, with the focus on no row`).toBe(
        "reply-b"
      )
    );
    // Every read has answered, and the view has said whether its tree draws the comment.
    await waitInAct(20);
    expect(drawnSlot(view), "the stage drew the outline in place of the view").toBe("the view");
    expect(comments, "the page read the issue's comments").not.toHaveBeenCalled();
    expect(focusedRow(), "the focus left the comment's row").toBe("reply-b");
  } finally {
    comments.mockRestore();
  }
});

/** The issue's asks as the asks read answers them, with no reply under either: a question still
 *  open, and one the reader answered. */
const ASKED: readonly IssueAskRow[] = [
  answeredAsk({ id: "ask-open", answer: null, question: "Which flag?", state: "open" }),
  answeredAsk({ id: "ask-answered" }),
].map((asked) => ({ ...asked, last_reply: null }));

/** The block of the spec that holds the reader's write-up of their answer to `ask-answered`: a
 *  `reading` block. */
const WRITE_UP_BLOCK = "writeup";

/** The decisions read: the reader's answer to `ask-answered`, which is their decision, with the
 *  reading of it the spec holds (`DecisionEntry.readings`), which the tree read places under that
 *  ask (`answerWriteUpTree`). */
const WRITE_UP: IssueDecisions = {
  ...decisionsRead([]),
  entries: [
    {
      ...entryOf(personDecision("ask-answered")),
      readings: [
        {
          artifact_id: SPEC_DOCUMENT.id,
          authored_by: { id: READER, kind: "person" },
          block_id: WRITE_UP_BLOCK,
          node: { id: `${SPEC_DOCUMENT.ref_key}#${WRITE_UP_BLOCK}`, kind: "block" },
          text: "The reader keeps it as it is.",
        },
      ],
    },
  ],
};

/** The write-up's node, which the view draws no row for once the asks read tells it. */
const WRITE_UP_NODE = blockNodeId(SPEC_DOCUMENT.slug, WRITE_UP_BLOCK);

/** The tree read for the write-up cases: each asked question under the issue, `before` ahead of
 *  them, and the write-up, a `reading` block of the spec, under the question the reader
 *  answered. */
function answerWriteUpTree(before: readonly TreeAnswerNode[] = []): void {
  answerTree([
    ...before,
    ...ASKED.map((asked) =>
      treeNode(asked.id, "ask", KEY, { made_at: asked.created_at, text: asked.question })
    ),
    treeNode(WRITE_UP_BLOCK, "reading", "ask-answered", {
      ...inDocument(SPEC_DOCUMENT, 1),
      text: "The reader keeps it as it is.",
    }),
  ]);
}

// A reading of a question of this issue the reader answered is a write-up of that answer, which
// the view draws no row for: the question's own row is the decision. An address naming the
// write-up keeps the view and lands on the row of the question it answers, though a question
// still open stands first in the list and the stage would give its row the focus.
test("a person's write-up of an answered question, named on the Decisions view's address, keeps the view, with the focus on the question's row", async () => {
  const asks = spyOn(api, "listIssueAskThreads").mockResolvedValue([...ASKED] as never);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(WRITE_UP);
  answerWriteUpTree();
  // The messages read, which answers last: with it every read is held, and the view has told the
  // stage whether its tree draws the write-up.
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

// Until the asks read answers, the tree holds no answer on the ask the write-up stands under. The
// view draws no entry until the asks read has answered too (decision 585), so the write-up is
// never drawn as the node the address names, and the address lands on the question's row once
// the asks answer.
test("a write-up's address waits for the asks read, which answers after the decisions read, and lands on the question's row", async () => {
  const asksOut = Promise.withResolvers<IssueAskRow[]>();
  const asks = spyOn(api, "listIssueAskThreads").mockReturnValue(asksOut.promise as never);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(WRITE_UP);
  answerWriteUpTree();
  try {
    const view = drawStage("#b-writeup");
    await waitFor(() => expect(decisions).toHaveBeenCalled());
    await waitInAct(50);
    expect(
      view.container.querySelector("[data-decisions-body] [data-node-row]"),
      "a row was drawn while the asks read is out"
    ).toBeNull();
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

// Under words the answered question does not hold, the list draws neither the write-up, which is
// no row here, nor the question it answers, only the open question the words match, so the
// write-up's address has no row of the view to land on. The stage draws the outline in the view's
// place, which draws the write-up as a row under the question it answers and lands on it.
test("a write-up's address under words its question does not hold draws the outline, with the focus on the write-up's row", async () => {
  const asks = spyOn(api, "listIssueAskThreads").mockResolvedValue([...ASKED] as never);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(WRITE_UP);
  answerWriteUpTree();
  try {
    const view = drawStage("?q=flag#b-writeup");
    await waitFor(() =>
      expect(
        focusedRow(),
        `the write-up's address left the focus on ${document.activeElement?.tagName}; the stage drew ${drawnSlot(view)}`
      ).toBe(WRITE_UP_NODE)
    );
    // Only the outline draws the write-up's row, once the view has said it draws none, and the
    // stage takes nothing more the view says in this following, so nothing is waited for here.
    expect(drawnSlot(view), "the stage drew the view, which has no row for the write-up").toBe(
      "the body"
    );
    expect(focusedRow(), "the focus left the write-up's row").toBe(WRITE_UP_NODE);
  } finally {
    asks.mockRestore();
    decisions.mockRestore();
  }
});

/** The outline's row of the write-up, drawn in the Decisions view's place at the write-up's
 *  address under words its question does not hold: the decisions read is held until the view is
 *  drawn, `press` is done then where it is given, and once the outline draws the row every frame
 *  asked for till then is run (`frames`). */
async function writeUpRowAfter(
  frames: { readonly run: () => Promise<void> },
  press?: () => void
): Promise<HTMLElement> {
  const decisionsOut = Promise.withResolvers<typeof WRITE_UP>();
  spyOn(api, "getIssueDecisions").mockReturnValue(decisionsOut.promise);
  answerWriteUpTree();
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

// The outline lands on the address's node until the reader's first act since they followed the
// address (`IssueTree`'s `addressActs`), which the stage watches from the following's drawing
// whichever slot it draws. With the decisions read out the view stays drawn, and a press then on
// a control outside the stage is an act of that following: once the read answers, the outline
// drawn in the view's place leaves the focus on the control. With no act, the same address lands
// on the outline's row of the write-up.
test("a press while the view is drawn keeps the focus on the control pressed, where the outline drawn in the view's place lands on its row with no act", async () => {
  spyOn(api, "listIssueAskThreads").mockResolvedValue([...ASKED] as never);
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

/** The Decisions view's row of the ask `id`. */
function askRow(id: string): string {
  return `[data-decisions-body] [data-node-row][data-node-id="${id}"]`;
}

// A key pressed on a row of the view is an act of the following too, but the row that holds the
// focus leaves the page with the view where the view then draws no node the address names. The
// outline drawn in the view's place lands as it does where the reader pressed nothing: with the
// messages read out the view draws the questions, `j` is pressed on the first one's row, and once
// the messages answer, the outline's line that the issue holds no such comment takes the focus.
test("`j` on a row of the Decisions view, before it draws the outline's line for a comment the issue holds none of in its place, leaves the focus on that line", async () => {
  spyOn(api, "listIssueAskThreads").mockResolvedValue([...ASKED] as never);
  answerWriteUpTree();
  const messagesOut = Promise.withResolvers<MessageRead[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  const read = commentGone();
  try {
    const view = drawStage(`?comment=${GONE_COMMENT}`);
    await rowTakesFocus(view, askRow("ask-open"), "the Decisions view with the messages out");
    act(() => {
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "j" })
      );
    });
    expect(
      view.container.querySelector(askRow("ask-open")),
      `the focus left the first question's row at \`j\` for ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
    await act(async () => messagesOut.resolve([]));
    await goneLineTakesFocus(view, "the messages answering after `j`");
  } finally {
    read.mockRestore();
  }
});

// Enter on the Retry of a read the view draws its own line for is an act of the following too,
// and it comes before that read answers. Where the view then draws no node the address names,
// the Retry left the page with its line, and the outline drawn in the view's place lands as it
// does where the reader pressed nothing: its line that the issue holds no such comment takes the
// focus.
test("Enter on the Retry of the Decisions view's refused decisions read, before it draws the outline's line for a comment the issue holds none of in its place, leaves the focus on that line", async () => {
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
    // Enter on a button: its keydown, then the press it makes.
    act(() => {
      retry.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
      retry.click();
    });
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    await act(async () => decisionsOut.resolve(decisionsRead([decision("d1")])));
    await goneLineTakesFocus(view, "the decisions read answering after Enter on its Retry");
  } finally {
    read.mockRestore();
  }
});

/** The reader's unread set on the issue as its read answers it: nothing unread. */
const NOTHING_UNREAD = { as_of: "2026-11-05T02:00:00Z", limit: 200, offset: 0, rows: [], total: 0 };

// The page's reads are refreshed by events, never by their age, and the stage draws the outline
// anew as the reader comes back to Conversation from a view. Under the app's `staleTime` a read is
// stale 30 s after it answered (`main.tsx`), each observer judging it by its own options: the
// outline's tree, its rows and the mark that reads a thread in the reader's Inbox
// (`outline-thread-read.tsx`) each read who is reading, and would ask for it again on a return more
// than 30 s after the page loaded unless they read it as the tree's own reads are kept fresh
// (`useIssueTree.ts`'s `EVENT_FRESH`). Here every read the page asks answered 31 s ago.
test("coming back to the outline from Decisions after the app's staleTime asks who is reading no second time", async () => {
  // The stub of who is reading that `stubReads` set: `spyOn` hands back that same spy, which
  // keeps its answer, and this counts its calls.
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
  client.setQueryData(issueAskThreadsQuery(KEY).queryKey, [], answered);
  client.setQueryData(["issue-messages", KEY], [], answered);
  // What the reader holds unread on the issue, which a thread's read mark reads.
  client.setQueryData(myRepliesOwnerQuery({ issue: KEY }).queryKey, NOTHING_UNREAD, answered);
  // The tree read: the issue's two threads, each comment a node of it, so the outline draws rows.
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeOf(commentNodes(TWO_THREADS)),
    answered
  );
  // The names of what the tree's rows name: the issue itself and each of its comments.
  const named = [
    buildDispatchReference({ key: KEY, kind: "issue" }),
    ...TWO_THREADS.map(({ id }) => buildDispatchReference({ id, key: KEY, kind: "comment" })),
  ];
  client.setQueryData(referenceTargetsQuery(named).queryKey, { targets: [] }, answered);
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage("", { client, held, issue });
  expect(await emptyLineOf(view)).toBe(EMPTY_STATE_LINES.decisions);
  expect(who, "the Decisions view asked who is reading").not.toHaveBeenCalled();
  // The reader leaves the view for the outline at the second thread's reply, as a link to it
  // does: the outline opens that thread, and the reply's row draws the thread's read mark.
  await act(async () => held.navigate?.(`${presetPath(KEY, "conversation")}?comment=reply-b`));
  await waitFor(() =>
    expect(
      view.container.querySelector('[data-issue-body] [data-thread-read="head-b"]'),
      `the stage drew ${drawnSlot(view)}, with no read mark of the second thread`
    ).not.toBeNull()
  );
  // Each read the outline's mount asks for is sent from its observer's effect: a flush of effects
  // and microtasks once the mark is drawn sends any not yet sent.
  await act(async () => {});
  expect(who, "the outline drawn again asked who is reading").not.toHaveBeenCalled();
});

/** How many times `read`, the stub of one read, is asked for as `node` is drawn, under the app's
 *  `staleTime` with who is reading and the reader's unread set on the issue each answered 31 s
 *  ago. */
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
  // A read the mount asks for is sent from its observer's effect, which `render` runs: a flush of
  // effects and microtasks after it sends any not yet sent.
  await act(async () => {});
  view.unmount();
  return read.mock.calls.length;
}

/** Who is reading as a surface that calls `useIsHuman` with `options` reads it: the hook alone. */
function ReadsWhoIsReading({ options }: { options?: EventFreshness }): ReactNode {
  useIsHuman(options);
  return null;
}

// A surface that calls `useIsHuman` with no options reads who is reading under the app's
// defaults, and asks for it again once it mounts past the app's `staleTime`, more than 30 s after
// the answer. A surface that gives the tree's freshness (`EVENT_FRESH`) asks it no second time.
test("who is reading, read with no options, is asked again after the app's staleTime, and read with the tree's freshness is not", async () => {
  // The stub `stubReads` set, which `spyOn` hands back: an answer that never comes, so no read
  // updates the hook after `requestsOf` has counted the requests.
  const who = spyOn(api, "whoAmI").mockReturnValue(Promise.withResolvers<never>().promise);
  expect(await requestsOf(who, <ReadsWhoIsReading />), "a surface that gives no options").toBe(1);
  expect(
    await requestsOf(who, <ReadsWhoIsReading options={EVENT_FRESH} />),
    "a surface that gives the tree's freshness"
  ).toBe(0);
});

/** A thread's read mark as a surface that gives the hook no freshness draws it: the hook alone,
 *  with no element to watch. */
function MarkGivingNoFreshness({ mark }: { mark: ThreadMark }): ReactNode {
  useMarkThreadRead({
    enabled: true,
    newestShownAt: mark.at,
    owner: { issue: mark.issueKey },
    threadId: mark.threadId,
  });
  return null;
}

// A thread's read mark reads the reader's unread set on the issue as well as who is reading
// (`useMarkThreadRead`), and the stage draws it again at each press of a view. The feed's rules
// refresh that set whenever an event changes it (`api/event-refresh.ts`), so the mark reads it as
// the tree's own reads are kept fresh, and asks it no second time past the app's `staleTime`. A
// surface that gives the hook no freshness reads it under the app's defaults, and asks it again.
test("a thread's read mark drawn after the app's staleTime asks the unread set no second time, where a surface that gives no freshness asks it again", async () => {
  // Answers that never come, so no read updates what is drawn after `requestsOf` has counted the
  // requests. Who is reading is the stub `stubReads` set, which `spyOn` hands back.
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

// Every entry the browser makes has the key "default". Under the Decisions view and words, a
// decision its fragment names keeps the view, which draws it whatever the words. A reader's
// write-up, changed to with the fragment alone under the same key and words, is no row of the
// list where the words match no question it answers: the stage draws the outline in the view's
// place, which lands on the write-up's row.
test("under the Decisions view and words, a fragment the browser changes under one key from a decision to a write-up the list draws no row for draws the outline, with the focus on the write-up's row", async () => {
  spyOn(api, "listIssueAskThreads").mockResolvedValue([...ASKED] as never);
  spyOn(api, "getIssueDecisions").mockResolvedValue({
    ...WRITE_UP,
    entries: [entryOf(decision("d1")), ...(WRITE_UP.entries ?? [])],
  });
  answerWriteUpTree([
    treeNode("d1", "decision", KEY, {
      decision: { ref: specRef("d1") },
      ...inDocument(SPEC_DOCUMENT),
      text: decision("d1").text,
    }),
  ]);
  // The decisions read the view's entries come from reads the comments, so the messages read is
  // the one held: it answers last, and with it every read the tree is built from is held.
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

// A read the view draws no line of its own for, refused, is no row of the view. A comment the
// tree read does not hold is read on its own where an address names it (`GET
// /api/v1/comments/{id}`, `useAddressFallback`): with that read refused, a comment named beside
// the Decisions view lands on nothing there, so the stage draws the outline in the view's place,
// which says the comment could not be loaded, with the focus on that line's heading.
test("the comment's own read refused, a comment named beside the Decisions view draws the outline in its place, with the comment's line and the focus on it", async () => {
  const read = spyOn(api, "getComment").mockRejectedValue(REFUSED);
  try {
    const view = drawStage("?comment=reply-b");
    await waitFor(() =>
      expect(view.getByRole("heading", { name: "Couldn't load this comment" })).toHaveFocus()
    );
    expect(read.mock.calls.map(([id]) => id)).toContain("reply-b");
    expect(
      view.container.querySelector("[data-decisions-body]"),
      "the Decisions view was drawn beside the outline"
    ).toBeNull();
  } finally {
    read.mockRestore();
  }
});

// The Decisions view drew its rows' references from the page's names and said nothing when their
// read failed: every reference in an entry's words stayed its raw address, with no word of why
// and no Retry. It draws the outline's names line over its list, after its own reads' lines, and
// its Retry reads the names again.
test("under the Decisions view, a failed names read draws the outline's names line over the list, and its Retry reads the names again", async () => {
  spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([decision("d1")]));
  // The stub `stubReads` set, which `spyOn` hands back: refused once, then its own answer.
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

/** The decisions of the older-Change cases (decision 563 (4)): each waits for review and is tied
 *  to the statement `s1`. The first last changed before the oldest comment Conversation's first
 *  page holds, so a Change of it may stand on the older page that answer names; the second
 *  changed after it, so none of its Changes can. */
const OLDER_DECISION = decision("older", {
  changed_at: "2026-11-01T00:00:00Z",
  links: [shaped(specRef("s1"))],
});
const NEWER_DECISION = decision("newer", {
  changed_at: "2026-11-06T00:00:00Z",
  links: [shaped(specRef("s1"))],
});

/** The reader's Change of the first decision, made after its words last changed and before
 *  every comment the first page holds. */
const OLDER_CHANGE: Comment = {
  ...readComment("change-older", 0),
  body: "Tie it to the plan instead.",
  created_at: "2026-11-03T00:00:00Z",
};

/** The statement `s1` the decisions of these cases are tied to, as Conversation's read answers it:
 *  a requirement of the spec, first among its blocks. */
const STATEMENT_NODE: TreeAnswerNode = treeNode("s1", "requirement", KEY, {
  ...inDocument(SPEC_DOCUMENT),
  text: "The statement.",
});

/** The decisions of the older-Change cases as Conversation's read answers them on a page: each
 *  one's own node, at its place in the spec. */
const DECISION_NODES: readonly TreeAnswerNode[] = [OLDER_DECISION, NEWER_DECISION].map((made, at) =>
  treeNode(made.block_id, "decision", KEY, {
    decision: made,
    ...inDocument(SPEC_DOCUMENT, at + 1),
    text: made.text,
  })
);

/** Conversation's first page for those cases: the statement, the two decisions and the two
 *  threads, and the position of its oldest comment, as older comments remain. */
const OLDER_FIRST: TreeAnswer = {
  ...treeOf([STATEMENT_NODE, ...DECISION_NODES, ...commentNodes(TWO_THREADS)]),
  comments_before: `${TWO_THREADS[0]?.created_at},${TWO_THREADS[0]?.id}`,
};

/** The older page: the Change, under the decision's node as the read hangs it, and no older
 *  comment left. */
const OLDER_PAGE: TreeAnswer = {
  ...treeAnswer([commentNode(OLDER_CHANGE, `${KEY}/${SPEC_DOCUMENT.slug}#older`)]),
  comments_before: null,
};

/** Answers the decisions read with the two decisions, Conversation's read with its first page
 *  and the older page with `page`, and each view never. Hands back how many older pages were
 *  asked for so far. */
function answerOlderChange(page: Promise<TreeAnswer>): () => number {
  spyOn(api, "getIssueDecisions").mockResolvedValue(
    decisionsRead([OLDER_DECISION, NEWER_DECISION])
  );
  const tree = spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    const asked = query as { readonly comments_before?: string; readonly view?: string };
    if (asked.view !== undefined) return Promise.withResolvers<never>().promise;
    return asked.comments_before === undefined ? OLDER_FIRST : page;
  });
  return () => tree.mock.calls.filter(([, query]) => query?.comments_before !== undefined).length;
}

/** The row the Decisions view draws of the decision of block `block`; throws where it draws none. */
function decisionRow(view: RenderResult, block: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(
    `[data-decisions-body] [data-node-row][data-node-id="${decisionNode(block).id}"]`
  );
  if (row === null) throw new Error(`the view drew no row for ${block}`);
  return row;
}

/** The decisions of the older-Change cases, `newer` then `older`, whose rows the Decisions view
 *  draws with the outline's mark ("+" after the state). */
function markedDecisions(view: RenderResult): string[] {
  return ["newer", "older"].filter(
    (block) => decisionRow(view, block).querySelector("[data-change-unread]")?.textContent === "+"
  );
}

// Decision 563 (4), as the architect ruled it at 11:23Z (choice (b)): a decision whose
// Change may stand on a comment page Conversation's read has not loaded stays in the review list,
// drawn with the outline's mark ("+" after its state), and the list's count leaves it out until
// that page is read. The view reads it once the stage's view has drawn (`useTellViewDrawn`), and
// the decision then carries the Change the page holds, which it waits on its agent for: it leaves
// the list then, and only then.
test("a decision whose Change stands on an older comment page stays in the review list with the outline's mark, out of its count, until that page is read, then carries its Change", async () => {
  const page = Promise.withResolvers<TreeAnswer>();
  const pagesSent = answerOlderChange(page.promise);
  const view = drawStage("");
  const review = () => view.container.querySelector<HTMLElement>('[data-decisions-part="review"]');
  const reviewRows = () =>
    [...(review()?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])].map(
      (row) => row.dataset.nodeId
    );
  const reviewCount = () => review()?.querySelector("[data-decisions-count]")?.textContent;
  await waitFor(() =>
    expect(
      decisionRow(view, "older").querySelector("[data-change-unread]")?.textContent,
      `the decision is not drawn with the outline's mark; the stage drew ${drawnSlot(view)}`
    ).toBe("+")
  );
  expect(reviewRows(), "the marked decision left the review list before its page answered").toEqual(
    [decisionNode("newer").id, decisionNode("older").id]
  );
  expect(
    reviewCount(),
    "the review list's count counts the marked decision before its older page answers"
  ).toBe("1");
  await act(async () => page.resolve(OLDER_PAGE));
  await waitFor(() =>
    expect(
      decisionRow(view, "older").dataset.nodeState,
      "the decision does not carry its Change"
    ).toBe("change_requested")
  );
  expect(decisionRow(view, "older").querySelector("[data-change-words]")?.textContent).toBe(
    OLDER_CHANGE.body
  );
  expect(
    decisionRow(view, "older").querySelector("[data-change-unread]"),
    "the mark stayed"
  ).toBeNull();
  expect(reviewRows(), "the review list once the Change is held").toEqual([
    decisionNode("newer").id,
  ]);
  expect(reviewCount()).toBe("1");
  expect(pagesSent(), "the older page was read other than once").toBe(1);
});

// Decision 563 (4) under decision 538: the older comment pages are read only once the stage's view
// has drawn (`useTellViewDrawn`), so a load reads none. With the reads that mark the decision held
// as the page mounts, no older page is asked for as it mounts, and one is in a frame after.
test("no older comment page is read before the page's first drawing, and one is read after it", async () => {
  const pagesSent = answerOlderChange(Promise.withResolvers<TreeAnswer>().promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(outlineQuery(KEY, "conversation").queryKey, OLDER_FIRST);
  client.setQueryData(
    issueDecisionsQuery(KEY, true).queryKey,
    decisionsRead([OLDER_DECISION, NEWER_DECISION])
  );
  drawStage("", { client });
  expect(pagesSent(), "an older comment page was read before the page's first drawing").toBe(0);
  await waitFor(() =>
    expect(pagesSent(), "no older comment page was read once the page had drawn").toBe(1)
  );
});

/** Answers the decisions read with the two decisions of the older-Change cases, Conversation's
 *  first page with `first`, its next page (`cursor`) with `next` and its older comment page
 *  (`comments_before`) with `older`, and each view never. Hands back the pages past the first
 *  asked for so far, in the order they were asked for, each by the place it reads from. */
function answerPages(
  first: TreeAnswer,
  next: Promise<TreeAnswer>,
  older: Promise<TreeAnswer>
): () => readonly string[] {
  spyOn(api, "getIssueDecisions").mockResolvedValue(
    decisionsRead([OLDER_DECISION, NEWER_DECISION])
  );
  const tree = spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    if (query.view !== undefined) return Promise.withResolvers<never>().promise;
    if (query.cursor !== undefined) return next;
    return query.comments_before === undefined ? first : older;
  });
  return () =>
    tree.mock.calls.flatMap(([, query]) => {
      if (query?.cursor !== undefined) return [`cursor ${query.cursor}`];
      return query?.comments_before === undefined ? [] : [`before ${query.comments_before}`];
    });
}

/** The page after Conversation's first page in the next-page cases: the Change of the first
 *  decision, under its node as the read hangs it, and no page after it. */
const NEXT_PAGE: TreeAnswer = treeAnswer([
  commentNode(OLDER_CHANGE, `${KEY}/${SPEC_DOCUMENT.slug}#older`),
]);

// Decision 574 (B): the tree read pages its walk as well as its comments, and a comment may stand
// on any page of the walk. So while Conversation's read names a next page (`cursor`), with no
// older comment page (`comments_before: null`), each decision with no Change held stays in the
// review list drawn with the outline's mark, out of its count, until that page is read. The view
// reads it once the stage's view has drawn (`useTellViewDrawn`): the decision whose Change it
// holds then carries that Change and leaves the list, and the other, whose Change no page holds,
// waits on the reader again.
test("a decision whose Change stands on the next page of Conversation's read stays in the review list with the outline's mark, out of its count, until that page is read, then carries its Change", async () => {
  const next = Promise.withResolvers<TreeAnswer>();
  const first: TreeAnswer = { ...OLDER_FIRST, comments_before: null, cursor: "page-2" };
  const pagesSent = answerPages(first, next.promise, Promise.withResolvers<never>().promise);
  const view = drawStage("");
  const review = () => view.container.querySelector<HTMLElement>('[data-decisions-part="review"]');
  const reviewRows = () =>
    [...(review()?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])].map(
      (row) => row.dataset.nodeId
    );
  const reviewCount = () => review()?.querySelector("[data-decisions-count]")?.textContent;
  await waitFor(() =>
    expect(
      markedDecisions(view),
      `the decisions are not drawn with the outline's mark; the stage drew ${drawnSlot(view)}`
    ).toEqual(["newer", "older"])
  );
  expect(
    reviewRows(),
    "a marked decision left the review list before the next page answered"
  ).toEqual([decisionNode("newer").id, decisionNode("older").id]);
  expect(
    reviewCount(),
    "the review list's count counts a marked decision before the next page answers"
  ).toBe("0");
  await waitFor(() => expect(pagesSent(), "the next page was not read").toEqual(["cursor page-2"]));
  await act(async () => next.resolve(NEXT_PAGE));
  await waitFor(() =>
    expect(
      decisionRow(view, "older").dataset.nodeState,
      "the decision does not carry its Change"
    ).toBe("change_requested")
  );
  expect(decisionRow(view, "older").querySelector("[data-change-words]")?.textContent).toBe(
    OLDER_CHANGE.body
  );
  expect(markedDecisions(view), "the mark stayed").toEqual([]);
  expect(reviewRows(), "the review list once the next page is read").toEqual([
    decisionNode("newer").id,
  ]);
  expect(reviewCount()).toBe("1");
  expect(pagesSent(), "the next page was read other than once").toEqual(["cursor page-2"]);
});

// A press of the header's count that shows only decisions that may wait, its "+" with nothing
// before it: while Conversation's read names a next page, every decision of the review list
// carries the outline's mark, so nothing waits. The reader is on the second decision, the stage
// having put them on the first. The press is taken as the view holds its entries, and takes them
// to the first marked decision of the list at once, while that page is out. Once it is taken
// nothing moves the focus: the reader goes back to the other decision, the next page answers with
// no Change for either, so each mark clears and both come to wait, and the focus stays where the
// reader put it.
test("a press of a count that only may wait goes to the first marked decision at once, and a mark that clears later moves nothing", async () => {
  const next = Promise.withResolvers<TreeAnswer>();
  const first: TreeAnswer = { ...OLDER_FIRST, comments_before: null, cursor: "page-2" };
  const pagesSent = answerPages(first, next.promise, Promise.withResolvers<never>().promise);
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage("", { held });
  await waitFor(() =>
    expect(
      markedDecisions(view),
      `the decisions are not drawn with the outline's mark; the stage drew ${drawnSlot(view)}`
    ).toEqual(["newer", "older"])
  );
  await waitFor(() => expect(focusedRow(), "the stage put the focus on no row").toBeDefined());
  await act(async () => decisionRow(view, "older").focus());
  // The count's press, as the header makes it: the view's address, with the press in its entry.
  await act(async () =>
    held.navigate?.(presetPath(KEY, "decisions"), { replace: true, state: { waitingPress: 1 } })
  );
  await waitFor(() =>
    expect(
      focusedRow(),
      "the press did not go to the first marked decision while the next page was out"
    ).toBe(decisionNode("newer").id)
  );
  expect(markedDecisions(view), "a mark cleared before the next page answered").toEqual([
    "newer",
    "older",
  ]);
  await act(async () => decisionRow(view, "older").focus());
  await waitFor(() => expect(pagesSent(), "the next page was not read").toEqual(["cursor page-2"]));
  await act(async () => next.resolve(treeAnswer([])));
  await waitFor(() =>
    expect(markedDecisions(view), "a mark stayed once the next page answered").toEqual([])
  );
  await waitInAct(20);
  expect(focusedRow(), "a mark that cleared moved the focus").toBe(decisionNode("older").id);
});

// A press of the count that lands while the reads the entries come from - the decisions, the
// asks and the coverage - are held and the tree read they are drawn from is still out, as on a
// first open of the view from the header, is not spent on a list that draws no decision yet: the
// view hands it over once the tree's reads have settled. Until then nothing takes the focus from
// the count the reader pressed, and once the tree read answers with a decision that waits, the
// press goes to it.
test("a press of the count while the tree read is out waits for that read, then goes to the decision that waits", async () => {
  const tree = Promise.withResolvers<TreeAnswer>();
  spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([NEWER_DECISION]));
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
    query.view === undefined ? tree.promise : Promise.withResolvers<never>().promise
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const held: { navigate?: NavigateFunction } = {};
  // The header's count the reader pressed, which keeps the focus while nothing takes it.
  const count = document.createElement("button");
  document.body.append(count);
  try {
    drawStage("", { client, held });
    const entryReads = [
      issueDecisionsQuery(KEY, true),
      issueAskThreadsQuery(KEY),
      issueCoverageQuery(KEY),
    ];
    await waitFor(() =>
      expect(
        entryReads.map((read) => client.getQueryData(read.queryKey) !== undefined),
        "a read the entries come from has not answered"
      ).toEqual([true, true, true])
    );
    count.focus();
    await act(async () =>
      held.navigate?.(presetPath(KEY, "decisions"), { replace: true, state: { waitingPress: 1 } })
    );
    await waitInAct(20);
    expect(document.activeElement, "the focus left the count while the tree read was out").toBe(
      count
    );
    await act(async () =>
      tree.resolve({
        ...treeOf([STATEMENT_NODE, ...DECISION_NODES.slice(1)]),
        comments_before: null,
      })
    );
    await waitFor(() =>
      expect(
        focusedRow(),
        "the press did not go to the decision that waits once the tree read answered"
      ).toBe(decisionNode("newer").id)
    );
  } finally {
    count.remove();
  }
});

// Decision 574 (B) under decision 538: the page reads the next pages first, by the path an
// address's reading takes (`readNextTreePage`), then the older comment pages, one at a time, and
// none before the page's first drawing. With Conversation's read naming both a next page and an
// older comment page, and the reads that mark the decision held as the page mounts, no page is
// asked for as it mounts; the next page is, in a frame after; and only once it has answered,
// holding no Change, the older page, which holds it.
test("the next page is read before an older comment page, one at a time, and neither before the page's first drawing", async () => {
  const next = Promise.withResolvers<TreeAnswer>();
  const first: TreeAnswer = { ...OLDER_FIRST, cursor: "page-2" };
  const pagesSent = answerPages(first, next.promise, Promise.resolve(OLDER_PAGE));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(outlineQuery(KEY, "conversation").queryKey, first);
  client.setQueryData(
    issueDecisionsQuery(KEY, true).queryKey,
    decisionsRead([OLDER_DECISION, NEWER_DECISION])
  );
  const view = drawStage("", { client });
  expect(pagesSent(), "a page was read before the page's first drawing").toEqual([]);
  await waitFor(() =>
    expect(pagesSent(), "the next page was not read first once the page had drawn").toEqual([
      "cursor page-2",
    ])
  );
  await waitInAct(20);
  expect(pagesSent(), "an older comment page was read while the next page was out").toEqual([
    "cursor page-2",
  ]);
  await act(async () => next.resolve(treeAnswer([])));
  await waitFor(() =>
    expect(pagesSent(), "the older comment page was not read after the next page").toEqual([
      "cursor page-2",
      `before ${first.comments_before}`,
    ])
  );
  await waitFor(() =>
    expect(
      view.container.querySelector<HTMLElement>(
        `[data-decisions-body] [data-node-row][data-node-id="${decisionNode("older").id}"]`
      )?.dataset.nodeState,
      "the decision does not carry the Change the older page holds"
    ).toBe("change_requested")
  );
});

/** The decisions' rows of the Decisions view: where each stands, its part or "none", in the order
 *  `newer`, `older`. */
function decisionParts(view: RenderResult): string {
  return ["newer", "older"]
    .map(
      (block) =>
        view.container
          .querySelector(
            `[data-decisions-body] [data-node-row][data-node-id="${decisionNode(block).id}"]`
          )
          ?.closest("[data-decisions-part]")
          ?.getAttribute("data-decisions-part") ?? "none"
    )
    .join(" ");
}

/** The coverage read of the cases whose statement stands on a page not read yet: the statement
 *  `s1` alone, which places the decisions tied to it before its page lands (decision 579). */
const S1_COVERAGE: IssueCoverage = {
  gaps: [],
  has_plan: false,
  issue: KEY,
  requirements: [
    {
      block_id: "s1",
      checks: 0,
      gaps: [],
      plan_tasks: 0,
      ref: specRef("s1"),
      text: "The statement.",
    },
  ],
  spec_artifact_id: SPEC_DOCUMENT.id,
};

/** What `read` reads of `view` at each change the view draws, each once until it changes
 *  (`drawn`), recorded until `disconnect`. */
function recordDrawn(
  view: RenderResult,
  read: (view: RenderResult) => string
): { readonly disconnect: () => void; readonly drawn: readonly string[] } {
  const drawn: string[] = [];
  const watch = new MutationObserver(() => {
    const now = read(view);
    if (drawn.at(-1) !== now) drawn.push(now);
  });
  watch.observe(view.container, { attributes: true, childList: true, subtree: true });
  return { disconnect: () => watch.disconnect(), drawn };
}

// Decision 579, on the placed row's seed (`e2e/issue-page-t-placed.e2e.ts`): Conversation's first
// page holds none of the statement the decisions are tied to, nor their nodes, which stand on its
// next page. The view places each decision by its own ties, read against the coverage read's
// statements as the header's count reads them, so its first drawing draws both decisions in the
// review list, with the outline's mark, before the next page is asked for; and neither moves when
// that page lands with the statement and the decisions' nodes and no Change.
test("a decision whose statement stands on a page not read yet is drawn in the review list at the first drawing, and stays there when that page lands", async () => {
  const next = Promise.withResolvers<TreeAnswer>();
  const first: TreeAnswer = {
    ...treeOf(commentNodes(TWO_THREADS)),
    comments_before: null,
    cursor: "page-2",
  };
  const pagesSent = answerPages(first, next.promise, Promise.withResolvers<never>().promise);
  spyOn(api, "getIssueCoverage").mockResolvedValue(S1_COVERAGE);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = drawStage("", { client });
  // Where the decisions stood at each change the view drew.
  const placed = recordDrawn(view, decisionParts);
  try {
    await waitFor(() =>
      expect(pagesSent(), "the next page was not read").toEqual(["cursor page-2"])
    );
    expect(
      decisionParts(view),
      `the decisions were not drawn in the review list at the first drawing; the stage drew ${drawnSlot(view)}`
    ).toBe("review review");
    // Each row draws its "informs" line from its first drawing, holding the statement's place
    // until its page lands (decision 583 (2)).
    expect(
      view.container.querySelectorAll("[data-decisions-body] [data-decision-informs]").length,
      "a placed row drew no informs line before its statement's page landed"
    ).toBe(2);
    await act(async () => next.resolve(treeAnswer([STATEMENT_NODE, ...DECISION_NODES])));
    await waitFor(() =>
      expect(
        client
          .getQueryData<TreeAnswer>(outlineQuery(KEY, "conversation").queryKey)
          ?.nodes?.some((node) => node.block_id === "s1"),
        "the next page was not merged"
      ).toBe(true)
    );
    await waitInAct(20);
    expect(decisionParts(view), "the decisions once the next page landed").toBe("review review");
    expect(
      placed.drawn.filter((now) => now !== "none none"),
      "a decision stood somewhere other than the review list once drawn"
    ).toEqual(["review review"]);
  } finally {
    placed.disconnect();
  }
});

// The same seed on an issue that has converted, as the placed row's seed is: each decision is a
// node of Conversation's read, on its next page. The outline leaves such a decision to that page,
// but the Decisions view's tree drafts it at once (`buildIssueTree`'s `draftsUnreadDecisions`),
// so its first drawing draws both decisions in the review list before that page is read, and
// neither moves when the page lands with the statement and the decisions' nodes.
test("on a converted issue, a decision whose node stands on a page not read yet is drawn in the review list at the first drawing, and stays there when that page lands", async () => {
  const next = Promise.withResolvers<TreeAnswer>();
  const first: TreeAnswer = {
    ...treeOf(commentNodes(TWO_THREADS)),
    comments_before: null,
    converted: true,
    cursor: "page-2",
  };
  const pagesSent = answerPages(first, next.promise, Promise.withResolvers<never>().promise);
  spyOn(api, "getIssueCoverage").mockResolvedValue(S1_COVERAGE);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = drawStage("", { client });
  // Where the decisions stood at each change the view drew.
  const placed = recordDrawn(view, decisionParts);
  try {
    await waitFor(() =>
      expect(pagesSent(), "the next page was not read").toEqual(["cursor page-2"])
    );
    expect(
      decisionParts(view),
      `the decisions were not drawn in the review list at the first drawing; the stage drew ${drawnSlot(view)}`
    ).toBe("review review");
    await act(async () =>
      next.resolve(treeAnswer([STATEMENT_NODE, ...DECISION_NODES], [], { converted: true }))
    );
    await waitFor(() =>
      expect(
        client
          .getQueryData<TreeAnswer>(outlineQuery(KEY, "conversation").queryKey)
          ?.nodes?.some((node) => node.block_id === "s1"),
        "the next page was not merged"
      ).toBe(true)
    );
    await waitInAct(20);
    expect(decisionParts(view), "the decisions once the next page landed").toBe("review review");
    expect(
      placed.drawn.filter((now) => now !== "none none"),
      "a decision stood somewhere other than the review list once drawn"
    ).toEqual(["review review"]);
  } finally {
    placed.disconnect();
  }
});

// Decision 578 (2): no view's first drawing waits on a page the helper reads. With Conversation's
// first page holding the statement and both decisions and naming a next page, the Decisions view
// draws its rows before that page is asked for, and keeps them drawn while it is out.
test("the Decisions view draws its rows before the next page is asked for, and keeps them while that page is out", async () => {
  const first: TreeAnswer = { ...OLDER_FIRST, comments_before: null, cursor: "page-2" };
  spyOn(api, "getIssueDecisions").mockResolvedValue(
    decisionsRead([OLDER_DECISION, NEWER_DECISION])
  );
  // Whether the view had drawn a row as each next page was asked for.
  const rowsAtAsk: boolean[] = [];
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    if (query.view !== undefined) return Promise.withResolvers<never>().promise;
    if (query.cursor === undefined) return first;
    rowsAtAsk.push(document.querySelector("[data-decisions-body] [data-node-row]") !== null);
    return Promise.withResolvers<never>().promise;
  });
  const view = drawStage("");
  await waitFor(() => expect(rowsAtAsk, "the next page was not read").toHaveLength(1));
  expect(rowsAtAsk, "the next page was asked for before the view drew a row").toEqual([true]);
  await waitInAct(20);
  expect(
    decisionParts(view),
    `the view did not draw its rows while the next page was out; the stage drew ${drawnSlot(view)}`
  ).toBe("review review");
});

/** Where the decisions stand (`decisionParts`), and whether the view draws its foot, which holds
 *  the decisions no statement rests on. */
function placement(view: RenderResult): string {
  const foot = view.container.querySelector("[data-decisions-body] [data-decisions-foot]");
  return `${decisionParts(view)}${foot === null ? "" : " foot"}`;
}

// Decision 579 and the coverage read: on the seed's shape, a decision whose statement the tree
// holds no node for yet is placed by its own ties against the coverage read's statements. Here
// that read answers after the decisions read, the asks and Conversation's first page: until it
// does, the view draws no decision, so neither decision is ever drawn in the foot, and each is
// first drawn in the review list, where it stays.
test("with the coverage read answering after the other reads, a decision whose statement stands on a page not read yet is first drawn in the review list and never in the foot", async () => {
  const first: TreeAnswer = {
    ...treeOf(commentNodes(TWO_THREADS)),
    comments_before: null,
    cursor: "page-2",
  };
  const pagesSent = answerPages(
    first,
    Promise.withResolvers<never>().promise,
    Promise.withResolvers<never>().promise
  );
  const coverage = Promise.withResolvers<IssueCoverage>();
  spyOn(api, "getIssueCoverage").mockReturnValue(coverage.promise);
  const view = drawStage("");
  // Where the decisions stood at each change the view drew.
  const placed = recordDrawn(view, placement);
  try {
    // Every read but the coverage read has answered. The view's reads have not settled, so it
    // has not drawn its first drawing, and no page past the first is read yet either.
    await waitFor(() => expect(api.getIssueDecisions).toHaveBeenCalled());
    await waitFor(() => expect(api.getIssueTree).toHaveBeenCalled());
    await waitInAct(50);
    expect(placement(view), "a decision was drawn before the coverage read answered").toBe(
      "none none"
    );
    expect(pagesSent(), "a page was read before the view's first drawing").toEqual([]);
    await act(async () => coverage.resolve(S1_COVERAGE));
    await waitFor(() =>
      expect(
        placement(view),
        `the decisions were not drawn in the review list; the stage drew ${drawnSlot(view)}`
      ).toBe("review review")
    );
    expect(
      placed.drawn.filter((now) => now !== "none none"),
      "a decision stood in the foot or elsewhere before the review list"
    ).toEqual(["review review"]);
    await waitFor(() =>
      expect(pagesSent(), "the next page was not read once the view drew").toEqual([
        "cursor page-2",
      ])
    );
  } finally {
    placed.disconnect();
  }
});

// A refused coverage read never holds the view: it stands refused by the page's one rule, and the
// view draws its decisions by the statements the tree holds.
test("with the coverage read refused, the Decisions view still draws its decisions", async () => {
  spyOn(api, "getIssueDecisions").mockResolvedValue(
    decisionsRead([OLDER_DECISION, NEWER_DECISION])
  );
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
    query.view === undefined
      ? { ...OLDER_FIRST, comments_before: null }
      : Promise.withResolvers<never>().promise
  );
  const coverage = spyOn(api, "getIssueCoverage").mockRejectedValue(REFUSED);
  const view = drawStage("");
  await waitFor(() => expect(coverage).toHaveBeenCalled());
  await waitFor(() =>
    expect(
      placement(view),
      `the view drew no decision with the coverage read refused; the stage drew ${drawnSlot(view)}`
    ).toBe("review review")
  );
});

/** A decision tied to two statements: `s1`, which Conversation's first page holds, and `s2`,
 *  which stands on its next page and which the coverage read alone names until it lands. */
const TIED_TWICE = decision("twice", {
  changed_at: "2026-11-06T00:00:00Z",
  links: [shaped(specRef("s1")), shaped(specRef("s2"))],
});

/** The lines of the "informs" part of `block`'s row: one for each statement it draws. */
function informsLines(view: RenderResult, block: string): number {
  return view.container.querySelectorAll(
    `[data-decisions-body] [data-node-row][data-node-id="${decisionNode(block).id}"] [data-decision-line]`
  ).length;
}

// Decision 583 (2), amended: a decision's row draws one line for each statement it is tied to,
// counted from the decisions read's ties at its first drawing, before any name comes - here no
// name ever comes, since the names read answers none - so its height is known then. One of the
// two statements stands on the page not read yet; the row draws its line all the same, and the
// count stays two once that page lands.
test("a decision's row draws one informs line for each statement it is tied to before any name comes, one of them on a page not read yet", async () => {
  const next = Promise.withResolvers<TreeAnswer>();
  const first: TreeAnswer = {
    ...treeOf([STATEMENT_NODE, ...commentNodes(TWO_THREADS)]),
    comments_before: null,
    cursor: "page-2",
  };
  spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([TIED_TWICE]));
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    if (query.view !== undefined) return Promise.withResolvers<never>().promise;
    return query.cursor === undefined ? first : next.promise;
  });
  spyOn(api, "getIssueCoverage").mockResolvedValue({
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: ["s1", "s2"].map((id) => ({
      block_id: id,
      checks: 0,
      gaps: [],
      plan_tasks: 0,
      ref: specRef(id),
      text: `The statement ${id}.`,
    })),
    spec_artifact_id: SPEC_DOCUMENT.id,
  });
  const view = drawStage("");
  await waitFor(() =>
    expect(
      informsLines(view, "twice"),
      `the row did not draw one informs line for each tie; the stage drew ${drawnSlot(view)}`
    ).toBe(2)
  );
  expect(
    view.container.querySelector("[data-decisions-body] [data-decision-line] a"),
    "a statement was named, though the names read answers none"
  ).toBeNull();
  await act(async () =>
    next.resolve(
      treeAnswer([
        treeNode("s2", "requirement", KEY, {
          ...inDocument(SPEC_DOCUMENT, 2),
          text: "The other statement.",
        }),
      ])
    )
  );
  await waitInAct(20);
  expect(informsLines(view, "twice"), "the row's informs lines once the page landed").toBe(2);
});

/** Each row of the Decisions view in the order it is drawn, by its part and its node. */
function drawnRows(view: RenderResult): string {
  return [...view.container.querySelectorAll<HTMLElement>("[data-decisions-body] [data-node-row]")]
    .map(
      (row) =>
        `${row.closest("[data-decisions-part]")?.getAttribute("data-decisions-part") ?? "-"}:${row.dataset.nodeId}`
    )
    .join(" ");
}

// Decision 585: the view draws no entry until the decisions read, the asks and the coverage read
// have answered, so each question and decision is first drawn in its final part. Here the asks
// read answers first, with a question still open and one the reader answered, and the decisions
// read after it, with a decision made later that waits for the reader's review: nothing is drawn
// before both answer, and once the rows are drawn their order and parts never change.
test("the Decisions view draws no entry until the asks and the decisions have answered, and no row moves when the later one does", async () => {
  const later = decision("later", {
    changed_at: "2026-11-20T00:00:00Z",
    links: [shaped(specRef("s1"))],
  });
  spyOn(api, "listIssueAskThreads").mockResolvedValue([...ASKED] as never);
  const decisionsOut = Promise.withResolvers<IssueDecisions>();
  const decisions = spyOn(api, "getIssueDecisions").mockReturnValue(decisionsOut.promise);
  answerTree([
    STATEMENT_NODE,
    treeNode(later.block_id, "decision", KEY, {
      decision: later,
      ...inDocument(SPEC_DOCUMENT, 1),
      text: later.text,
    }),
    ...ASKED.map((asked) =>
      treeNode(asked.id, "ask", KEY, { made_at: asked.created_at, text: asked.question })
    ),
  ]);
  const view = drawStage("");
  // The rows as they stood at each change the view drew.
  const drawn = recordDrawn(view, drawnRows);
  try {
    await waitFor(() => expect(api.listIssueAskThreads).toHaveBeenCalled());
    await waitFor(() => expect(decisions).toHaveBeenCalled());
    await waitInAct(50);
    expect(drawnRows(view), "a row was drawn before the decisions read answered").toBe("");
    await act(async () => decisionsOut.resolve(decisionsRead([later])));
    await waitFor(() =>
      expect(
        drawnRows(view).split(" ").length,
        `the view did not draw the question, the decision and the answered ask; the stage drew ${drawnSlot(view)}`
      ).toBe(3)
    );
    const final = drawnRows(view);
    expect(
      drawn.drawn.filter((now) => now !== ""),
      "a row moved, or was drawn in another part, after the rows were first drawn"
    ).toEqual([final]);
  } finally {
    drawn.disconnect();
  }
});
