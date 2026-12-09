import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { Actor, Comment, IssueAskRow, IssueDetails, MessageRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  answerBoxReads,
  askNode,
  askRecord,
  drawBoxPage,
  KEY,
  node,
  READER,
  replyingTo,
  rowOf,
  targetWords,
  writeField,
} from "./composer-fixture";
import { FOOT_BOX_ATTRIBUTE, FOOT_BOX_TEST_ID } from "./identity-block";
import {
  type Landing,
  newOwnNode,
  type OutlineWriter,
  OutlineWriterProvider,
  useOutlineWriter,
} from "./outline-writer";
import { type AskState, NODE_STATE_WORDS } from "./page-words";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A row that pins the clock (`setSystemTime`) and is ended by the command's guard never reaches
// its own `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  setSystemTime();
});

// R7: the writer adds no request. It reads the issue's asks, comments and messages under the keys
// the tree reads them by (`useIssueTree.ts`), and keeps them fresh as the tree does, by events
// and never by their age (decision 180). Staleness is per observer, so under the app's 30 s
// `staleTime` and its window-focus refetch (`main.tsx`) a reader who comes back to the window
// more than 30 s after the load would read all three again for the writer alone.
test("a window focus more than 30 s after the load reads the writer's asks, comments and messages no more", async () => {
  const reads = [
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
  ];
  // The app's client's defaults (`main.tsx`), which a read that sets none of its own takes.
  const client = new QueryClient({
    defaultOptions: { queries: { refetchOnWindowFocus: true, retry: false, staleTime: 30_000 } },
  });
  try {
    const view = render(
      <QueryClientProvider client={client}>
        <OutlineWriterProvider issueKey="CORE-1" openAsks={[]}>
          {null}
        </OutlineWriterProvider>
      </QueryClientProvider>
    );
    try {
      await waitFor(() => expect(reads.map((read) => read.mock.calls.length)).toEqual([1, 1, 1]));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      // The reader leaves the window and comes back to it more than 30 s after the load.
      setSystemTime(Date.now() + 31_000);
      await act(async () => {
        focusManager.setFocused(false);
        focusManager.setFocused(true);
        // The client hears a focus a few microtasks after it: it awaits `resumePausedMutations`
        // before `QueryCache.onFocus` (`QueryClient.mount`), and a turn of the event loop runs
        // them.
        await turn();
      });
      // By then a read the focus started has been called: TanStack calls a refetch's read as it
      // starts it (`Query.fetch`), so the state and the counts read here are the ones such a read
      // would have changed.
      expect(client.isFetching(), "the window's focus started a read").toBe(0);
      expect(
        reads.map((read) => read.mock.calls.length),
        "the window's focus read the asks, the comments or the messages again"
      ).toEqual([1, 1, 1]);
    } finally {
      view.unmount();
    }
  } finally {
    focusManager.setFocused(undefined);
    setSystemTime();
    for (const read of reads) read.mockRestore();
    client.clear();
  }
});

/** What `drawWriter` reads beside the comments and messages: `openAsks`, the asks the issue holds
 *  open, none unless given, and `asks`, the answer of the asks read, none unless given; `asks`
 *  given as `undefined` seeds no answer, so the writer sends the read itself. */
interface WriterReads {
  readonly asks?: readonly IssueAskRow[] | undefined;
  readonly openAsks?: IssueDetails["open_asks"];
}

/** The writer of issue CORE-1 over `comments` and `messages` and the asks `reads` says, held
 *  under the keys the tree reads them by, with the query client that holds them. */
function drawWriter(
  comments: readonly Comment[],
  messages: readonly MessageRead[],
  reads: WriterReads = {}
): {
  readonly client: QueryClient;
  readonly unmount: () => void;
  readonly writer: () => OutlineWriter | undefined;
} {
  const { openAsks = [] } = reads;
  const asks = "asks" in reads ? reads.asks : [];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (asks !== undefined) client.setQueryData(["asks", "CORE-1"], [...asks]);
  client.setQueryData(["comments", "CORE-1"], [...comments]);
  client.setQueryData(["issue-messages", "CORE-1"], [...messages]);
  const held: { writer?: OutlineWriter } = {};
  function Capture(): null {
    held.writer = useOutlineWriter();
    return null;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <OutlineWriterProvider issueKey="CORE-1" openAsks={openAsks}>
        <Capture />
      </OutlineWriterProvider>
    </QueryClientProvider>
  );
  return {
    client,
    unmount: () => {
      view.unmount();
      client.clear();
    },
    writer: () => held.writer,
  };
}

// When the writer unmounts while its `focus()` is waiting on an animation frame for a field to
// draw, that frame is cancelled: a box mounted afterwards does not lose the reader's focus to
// the unmounted writer.
test("unmounting the writer cancels a pending focus frame so a later box does not take the focus", async () => {
  const page = drawWriter([], []);
  let second: RenderResult | undefined;
  try {
    if (page.writer() === undefined) throw new Error("the provider drew no writer");
    // Queue a focus frame while no composer field is in the document, then unmount the writer.
    act(() => page.writer()?.focus());
    page.unmount();

    // Mount a fresh box with a field of its own, and let more frames run than the writer waits.
    second = render(
      <section {...{ [FOOT_BOX_ATTRIBUTE]: "" }} data-testid={FOOT_BOX_TEST_ID}>
        <textarea aria-label="Comment" />
      </section>
    );
    const field = second.getByLabelText("Comment");
    for (let frame = 0; frame < 12; frame += 1) {
      await act(() => nextFrame());
    }
    expect(field).not.toHaveFocus();
  } finally {
    second?.unmount();
    page.unmount();
  }
});

// Decision 573: a person's reply to a turn of an agents' comment thread tied to no text, a thread
// the history holds, takes that thread out of the history (`agents-only.ts`), and the outline then
// draws the thread whole, the reply under the comment it answers: the reply lands in the outline,
// whichever turn of the thread it answers. The writer decided from the reads before the reply,
// which still held the thread in the history, and sent the landing there: the history waited for
// a turn it never drew, the outline left the landing alone, and the focus fell to the page's body.
test("a reply to a turn of an agents' comment thread tied to no text lands in the outline, which draws the thread once a person wrote in it", () => {
  const planner = { id: "planner", kind: "session" };
  const head = { anchor: null, ask_id: null, author: planner, id: "c-agent", reply_to: null };
  const reviewer = { id: "reviewer", kind: "session" };
  const reply = { ...head, author: reviewer, id: "c-agent-reply", reply_to: head.id };
  const page = drawWriter([head, reply] as Comment[], []);
  try {
    for (const turn of [head, reply]) {
      act(() => page.writer()?.land({ to: "newest", under: { id: turn.id, kind: "comment" } }));
      expect(
        page.writer()?.landing,
        `the reply to ${turn.id}, a turn of an agents' comment thread, did not land in the outline`
      ).toMatchObject({ in: "outline", under: { id: turn.id } });
    }
  } finally {
    page.unmount();
  }
});

// The outline ends at once a landing under a node it draws no row of (`IssueTree.tsx`), but for a
// reply that takes an agents' comment thread out of the history (decision 573): the outline draws
// the comment only from the read that brings the reply, so it waits for that row. The writer,
// which holds the reads, says which landing that is (`HeldLanding.leavesHistory`): the reply to
// the agents' comment, which the reads before it put in the history, and not a reply to a person's
// comment, which the outline draws already.
test("a reply that takes an agents' comment thread out of the history is marked so, and a reply to a row of the outline is not", () => {
  const agent = {
    anchor: null,
    ask_id: null,
    author: { id: "planner", kind: "session" },
    id: "c-agent",
    reply_to: null,
  };
  const person = { ...agent, author: { id: "bob", kind: "user" }, id: "c-person" };
  const page = drawWriter([agent, person] as Comment[], []);
  try {
    act(() => page.writer()?.land({ to: "newest", under: { id: agent.id, kind: "comment" } }));
    expect(
      page.writer()?.landing,
      "the reply that takes the agents' comment thread out of the history is not marked so"
    ).toMatchObject({ in: "outline", leavesHistory: true, under: { id: agent.id } });
    act(() => page.writer()?.land({ to: "newest", under: { id: person.id, kind: "comment" } }));
    expect(
      page.writer()?.landing,
      "the reply to a person's comment, a row of the outline, is marked as leaving the history"
    ).toMatchObject({ in: "outline", leavesHistory: false, under: { id: person.id } });
  } finally {
    page.unmount();
  }
});

// Decision 127, which decision 573 leaves standing: a thread the Legion daemon began stays in the
// history whoever writes in it, so a reply to any turn of it lands there.
test("a reply to a turn of the Legion daemon's message thread lands in the history, which holds that thread whoever writes in it", () => {
  const root = { author: { id: "legion-daemon:CORE", kind: "session" }, id: "m-daemon" };
  const answer = { author: { id: "alice", kind: "user" }, id: "m-alice" };
  const thread = {
    message: root as MessageRead["message"],
    replies: [answer as MessageRead["message"]],
  };
  const page = drawWriter([], [thread]);
  try {
    for (const turn of [root, answer]) {
      act(() => page.writer()?.land({ to: "newest", under: { id: turn.id, kind: "message" } }));
      expect(
        page.writer()?.landing,
        `the reply to ${turn.id}, a turn of the daemon's thread, did not land in the history`
      ).toMatchObject({ in: "history", under: { id: turn.id } });
    }
  } finally {
    page.unmount();
  }
});

// Decision 127: the writer reads the rule (`agents-only.ts`) over the asks the outline and the
// history read it over: the asks the issue holds open, then the asks read (`issueAsks`). An
// agent's comment under an open approval request is a turn of a thread the history holds, which
// the outline draws no row of. The writer read the rule over the asks read alone, and while that
// read was out took every ask for a question: a landing back on that comment, once the line's
// target is ended, went to the outline, which draws no row for it and drops it, and which the
// history leaves alone, so the focus went nowhere. A reply to that comment is a person's turn in
// the thread, which takes the thread out of the history (decision 573): the outline then draws the
// comment under the issue, since it draws no approval request, with the reply under it.
test("with the asks read out, a reply to an agent's comment under an open approval request lands in the outline, and the line's target ended on it lands in the history", async () => {
  const approval = { id: "ask-approval", kind: "approval" };
  const comment = {
    anchor: null,
    ask_id: approval.id,
    author: { id: "planner", kind: "session" },
    id: "comment-agent",
    reply_to: null,
  } as Comment;
  // The asks read is out, and stays out for the case.
  const asksRead = spyOn(api, "listIssueAsks").mockImplementation(() => new Promise(() => {}));
  const page = drawWriter([comment], [], {
    asks: undefined,
    openAsks: [approval] as unknown as IssueDetails["open_asks"],
  });
  try {
    await waitFor(() => expect(asksRead, "the writer did not read the asks").toHaveBeenCalled());
    expect(page.client.getQueryData(["asks", "CORE-1"]), "the asks read answered").toBeUndefined();
    act(() => page.writer()?.land({ to: "newest", under: { id: comment.id, kind: "comment" } }));
    expect(
      page.writer()?.landing,
      "a person's reply to an agent's comment under an approval request did not land in the outline"
    ).toMatchObject({ in: "outline", under: { id: comment.id } });
    act(() => page.writer()?.land({ to: "self", under: { id: comment.id, kind: "comment" } }));
    expect(
      page.writer()?.landing,
      "the line's target ended on a turn of the history did not land in the history"
    ).toMatchObject({ in: "history", under: { id: comment.id } });
  } finally {
    page.unmount();
    asksRead.mockRestore();
  }
});

// Review 6090963101's finding 2: the outline and the history found the reader's new node for a
// `newest` landing by two copies of one rule, which had drifted apart: the outline noted only the
// reader's own nodes under what the write answered, the history every node there. One rule serves
// both (`newOwnNode`). Its first look for a landing notes every node there, whoever wrote it, so a
// reader whose login is read after that look takes none of their earlier nodes for new; each look
// after it takes the first node the reader wrote that the first look did not note, none until a
// read draws one, and never a new node another author wrote or a node that names no author.
test("a landing's first look notes every node under it, and each later look takes the reader's first node it did not note, never another author's", () => {
  const alice: Actor = { id: "alice", kind: "user" };
  const landing: Landing = { to: "newest", under: { id: "m-root", kind: "message" } };
  const earlier = { author: alice, id: "m-earlier" };
  const agents = { author: { id: "planner", kind: "session" } as Actor, id: "m-agent" };
  const first = newOwnNode(landing, undefined, [earlier, agents], "alice");
  if (!("sight" in first)) throw new Error("the first look took a node rather than noting them");
  expect(
    [...first.sight.before],
    "the first look did not note every node there, whoever wrote it"
  ).toEqual([earlier.id, agents.id]);
  expect(first.sight.landing, "the first look noted another landing").toBe(landing);

  expect(
    newOwnNode(landing, first.sight, [earlier, agents], "alice"),
    "the reader's node noted before the read took it for the new one"
  ).toEqual({ made: undefined });
  const bobs = { author: { id: "bob", kind: "user" } as Actor, id: "m-bob" };
  const unnamed = { id: "m-unnamed" };
  expect(
    newOwnNode(landing, first.sight, [earlier, agents, bobs, unnamed], "alice"),
    "a new node another author wrote, or one that names no author, was taken"
  ).toEqual({ made: undefined });
  // The server matches a login in any casing (`isViewer`), and the first new node of the
  // reader's is taken before a later one.
  const mine = { author: { id: "Alice", kind: "user" } as Actor, id: "m-mine" };
  const later = { author: alice, id: "m-later" };
  expect(
    newOwnNode(landing, first.sight, [earlier, agents, bobs, unnamed, mine, later], "alice"),
    "the reader's first new node was not taken"
  ).toEqual({ made: mine });

  // A first look made before the reader's login is read still notes their earlier node.
  const unsigned = newOwnNode(landing, undefined, [earlier], undefined);
  if (!("sight" in unsigned)) throw new Error("the first look took a node rather than noting them");
  expect(
    newOwnNode(landing, unsigned.sight, [earlier], "alice"),
    "the reader's node from before the first look was taken once their login was read"
  ).toEqual({ made: undefined });

  // Another landing looks afresh, whatever the last one noted.
  const next: Landing = { ...landing };
  expect(
    "sight" in newOwnNode(next, first.sight, [earlier, mine], "alice"),
    "a later landing went on from the last one's look"
  ).toBe(true);
});

/** The widths INV-9 reads a Reply under a question at: R25's two ends, each pair of widths on
 *  either side of a media query the reply's path reads, and the widths `c-phone-reply` reads. */
const REPLY_WIDTHS = [
  // R25's two ends.
  320, 1920,
  // `HEADER_SCROLLS_QUERY` (`identity-block.ts`), which the box at the foot reads
  // (`IssueComposer.tsx`): 760 px matches it, 761 px does not.
  760, 761,
  // `PHONE_VIEWPORT_QUERY` (`shell/useDialog.ts`), which the history's Reply reads
  // (`history-entries.tsx`): 767 px matches it, 768 px does not.
  767, 768,
  // `CONTENTS_PANE_QUERY` (`contents-frame.tsx`): 1023 px does not match it, 1024 px does.
  1023, 1024,
  // The view row's `ONE_CONTROL_QUERY` (`IssuePresets.tsx`): 1279 px matches it, 1280 px does
  // not.
  1279, 1280,
  // The widths `c-phone-reply` reads: a phone's, and the desktop's.
  390, 1440,
] as const;

/** Sets happy-dom's window `width` px wide, which its `matchMedia` answers every query from, and
 *  answers the function that puts the width back, as `SelectionBar.test.tsx`'s does. */
function windowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width });
  return () => window_.happyDOM.setViewport({ width: was });
}

// R25 and INV-9: at every width, a Reply on a question's row, whatever state the question stands
// in, aims the box at the foot at that question and sends the reply under it, with the question's
// `ask_id`. The states are every key of `NODE_STATE_WORDS.ask`, so a state added later is read
// too. The cause R25 names lies in the layout, which happy-dom does not make: a focused row taller
// than the room between the band and the box has its acts under the box, where a tap lands in the
// box's own field. The browser rows read that; this case reads the writer's part of the path at
// each width a media query on it turns at. Details' history takes no pass here: it holds no turn
// under a question (`agents-only.ts`, `history-model.ts`), so its Reply never aims at a question.
// One case for each width, so each width's draws run under a deadline of their own.
for (const width of REPLY_WIDTHS) {
  test(`Reply under a question aims the line at it and sends its ask_id in every state a question stands in, at every width: ${width} px`, async () => {
    const states = Object.keys(NODE_STATE_WORDS.ask) as AskState[];
    const id = "ask-1";
    const asked = askRecord(id);
    const user = userEvent.setup();
    // The send stays out: Dispatch never answers it, so each draw ends on the request it sent.
    const createComment = spyOn(api, "createComment").mockImplementation(
      () => new Promise<never>(() => {})
    );
    const restoreWidth = windowWidth(width);
    try {
      for (const state of states) {
        const at = `in the state ${state} at ${width} px`;
        // The question as the asks read sends it in this state: answered by bob, or closed by
        // its asker in the way the state names, which the read sends as `resolved` with that
        // resolution.
        const record: IssueAskRow =
          state === "open"
            ? asked
            : state === "answered"
              ? {
                  ...asked,
                  answer: { at: asked.created_at, selected: ["Yes"], text: "", user: "bob" },
                  state,
                }
              : {
                  ...asked,
                  resolution: {
                    actor: asked.author,
                    at: asked.created_at,
                    kind: state,
                    reason: "",
                  },
                  state: "resolved",
                };
        const reads = { asks: [record], comments: [] };
        const answered = answerBoxReads(reads);
        const client = new QueryClient({
          defaultOptions: {
            mutations: { retry: false },
            queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
          },
        });
        client.setQueryData(["whoami"], { kind: "user", login: READER });
        const question = { ...askNode(id, "open"), question: state === "open", state };
        const page = drawBoxPage(
          client,
          reads,
          {},
          node({ children: [question], id: KEY, type: "issue" })
        );
        createComment.mockClear();
        try {
          const row = rowOf(id);
          expect(row.dataset.nodeState, `the question's row is not drawn ${at}`).toBe(state);
          await act(async () => row.focus());
          const reply = row.querySelector<HTMLElement>('[data-row-act="reply"]');
          if (reply === null) throw new Error(`the question's row drew no Reply ${at}`);
          await user.click(reply);
          await waitFor(() =>
            expect(targetWords(), `the box names no question ${at}`).toBe(
              replyingTo("carol", "ask")
            )
          );
          await waitFor(() =>
            expect(writeField(), `the box's field holds no caret ${at}`).toHaveFocus()
          );
          const words = `Under it, ${width}.`;
          await user.keyboard(`${words}{Enter}`);
          await waitFor(() => expect(createComment, `nothing was sent ${at}`).toHaveBeenCalled());
          expect(
            createComment.mock.calls.map(([issue, input]) => [issue, input]),
            `the reply ${at} was not sent under the question`
          ).toEqual([[KEY, { ask_id: id, body: words }]]);
        } finally {
          page.view.unmount();
          client.clear();
          answered.restore();
        }
      }
    } finally {
      restoreWidth();
      createComment.mockRestore();
    }
  });
}
