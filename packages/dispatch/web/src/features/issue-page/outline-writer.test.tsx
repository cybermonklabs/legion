import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";

import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { Actor, Comment, IssueAskRow, IssueDetails, MessageRead } from "../../api/types";
import { comment as storedComment } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { FOOT_BOX_ATTRIBUTE, FOOT_BOX_TEST_ID } from "./identity-block";
import { framesByHand } from "./outline-fixtures";
import {
  type Landing,
  newOwnNode,
  type OutlineWriter,
  OutlineWriterProvider,
  useOutlineWriter,
} from "./outline-writer";
import type { Preset } from "./page-words";
import { messageThreadQuery } from "./threads/thread-lookup";
import { issueMessagesOutlineQuery } from "./useIssueTree";
import { sentTreeReads, spyTreeReads, viewOf } from "./view-reads-fixtures";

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
        <OutlineWriterProvider
          issueKey="CORE-1"
          openAsks={[]}
          view={viewOf("CORE-1", "conversation")}
        >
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

// The writer observes the reads of the view the address opens, under the
// keys its tree reads them by, and sends only what that view reads whole. Spec reads the asks
// whole and neither the comments nor any messages, so the writer sends the asks alone there; on
// Conversation it sends the comments and the messages its outline draws
// (`messages?outline=true`), and never the whole messages list, which only Details' opening reads.
test("on Spec the writer sends no comments or messages read, and on Conversation no messages read but the outline's", async () => {
  for (const [preset, sent] of [
    ["spec", ["asks"]],
    ["conversation", ["asks", "comments", "messages?outline=true"]],
  ] as const) {
    const reads = spyTreeReads();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <OutlineWriterProvider issueKey="CORE-1" openAsks={[]} view={viewOf("CORE-1", preset)}>
          {null}
        </OutlineWriterProvider>
      </QueryClientProvider>
    );
    try {
      await waitFor(() => expect(sentTreeReads(reads)).toEqual([...sent]));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(sentTreeReads(reads), `the writer on ${preset} sent another read`).toEqual([...sent]);
    } finally {
      view.unmount();
      reads.restore();
      client.clear();
    }
  }
});

/** What `drawWriter` reads beside the comments and messages: `openAsks`, the asks the issue holds
 *  open, none unless given, and `asks`, the answer of the asks read, none unless given; `asks`
 *  given as `undefined` seeds no answer, so the writer sends the read itself on a view that
 *  reads it. `outline` is the outline messages answer, none unless given, and `preset` is the
 *  view the writer is drawn under, Conversation unless given. */
interface WriterReads {
  readonly asks?: readonly IssueAskRow[] | undefined;
  readonly openAsks?: IssueDetails["open_asks"];
  readonly outline?: readonly MessageRead[] | undefined;
  readonly preset?: Preset;
}

/** The writer of issue CORE-1 over `comments`, `messages` - the whole list, as Details' opening
 *  reads it - and the asks `reads` says, held under the keys the tree and the history read them
 *  by, with the query client that holds them. */
function drawWriter(
  comments: readonly Comment[] | undefined,
  messages: readonly MessageRead[] | undefined,
  reads: WriterReads = {}
): {
  readonly client: QueryClient;
  readonly unmount: () => void;
  readonly writer: () => OutlineWriter | undefined;
} {
  const { openAsks = [], preset = "conversation" } = reads;
  const asks = "asks" in reads ? reads.asks : [];
  const outline = "outline" in reads ? reads.outline : [];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (asks !== undefined) client.setQueryData(["asks", "CORE-1"], [...asks]);
  if (comments !== undefined) client.setQueryData(["comments", "CORE-1"], [...comments]);
  if (messages !== undefined) client.setQueryData(["issue-messages", "CORE-1"], [...messages]);
  if (outline !== undefined)
    client.setQueryData(issueMessagesOutlineQuery("CORE-1").queryKey, [...outline]);
  const held: { writer?: OutlineWriter } = {};
  function Capture(): null {
    held.writer = useOutlineWriter();
    return null;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <OutlineWriterProvider issueKey="CORE-1" openAsks={openAsks} view={viewOf("CORE-1", preset)}>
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

// The page offers Reply only on a post its view or an earlier act read, so
// Reply takes the held post and sends no read. A thread the history draws, the Legion daemon's
// aimed at a session, is in no list the outline reads (`messages?outline=true`), and in the whole
// messages list Details' opening read: a Reply to its reply in the history keeps the root's target
// and the mode of the thread's last attempt, on Spec as on Conversation.
test("a Reply from the history keeps its thread's target and delivery mode from the whole messages Details read, and sends no read", async () => {
  const root = {
    author: { id: "legion-daemon:CORE", kind: "session" },
    deliveries: [{ created_at: "2026-01-01T00:00:00Z", delivery: "steer" }],
    id: "m-daemon",
    target: "session:planner",
  };
  const answer = {
    author: { id: "alice", kind: "user" },
    deliveries: [{ created_at: "2026-01-02T00:00:00Z", delivery: "aside" }],
    id: "m-alice",
  };
  const thread = {
    message: root as unknown as MessageRead["message"],
    replies: [answer as unknown as MessageRead["message"]],
  };
  for (const preset of ["conversation", "spec"] as const) {
    const reads = spyTreeReads();
    const page = drawWriter([], [thread], { preset });
    try {
      act(() =>
        page.writer()?.replyTo({
          author: answer.author as Actor,
          id: answer.id,
          kind: "message",
          text: "My answer.",
        })
      );
      expect(
        page.writer()?.reply,
        `the Reply on ${preset} lost its thread's delivery`
      ).toMatchObject({
        id: answer.id,
        parentKind: "message",
        thread: { delivery: "aside", target: root.target },
      });
      await act(() => Bun.sleep(10));
      expect(sentTreeReads(reads), `the Reply on ${preset} sent a read`).toEqual([]);
    } finally {
      page.unmount();
      reads.restore();
    }
  }
});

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

test("Reply uses an already-held addressed comment's recipients and an addressed message thread's root delivery without any list read", async () => {
  const reads = spyTreeReads();
  const page = drawWriter(undefined, undefined, {
    asks: undefined,
    outline: undefined,
    preset: "plan",
  });
  const addressed: Comment = {
    ...storedComment,
    id: "addressed-comment",
    issue_key: "CORE-1",
    author: { id: "bob", kind: "user" },
    mentions: [{ target: "role:reviewer" }] as Comment["mentions"],
  };
  const root = {
    id: "root-message",
    issue_key: "CORE-1",
    target: "session:planner",
    deliveries: [],
  };
  const reply = {
    id: "reply-message",
    issue_key: "CORE-1",
    author: { id: "bob", kind: "user" },
    deliveries: [{ created_at: "2026-11-06T00:00:00Z", delivery: "aside" }],
  };
  try {
    await act(async () => {
      page.client.setQueryData(commentQuery(addressed.id).queryKey, {
        comment: addressed,
        replies: [],
      } as never);
      page.client.setQueryData(messageThreadQuery("CORE-1", root.id).queryKey, {
        message: root,
        replies: [reply],
      } as never);
    });
    act(() =>
      page.writer()?.replyTo({
        author: addressed.author,
        id: addressed.id,
        kind: "comment",
        text: addressed.body,
      })
    );
    expect(page.writer()?.reply).toMatchObject({
      parentKind: "comment",
      mentions: [{ target: "role:reviewer", title: "reviewer" }],
    });
    act(() =>
      page
        .writer()
        ?.replyTo({ author: reply.author as Actor, id: reply.id, kind: "message", text: "Ready." })
    );
    expect(page.writer()?.reply).toMatchObject({
      id: reply.id,
      parentKind: "message",
      thread: { target: root.target, delivery: "aside" },
    });
    expect(sentTreeReads(reads)).toEqual([]);
  } finally {
    page.unmount();
    reads.restore();
  }
});

test("held addressed posts enforce issue ownership and an older detail does not override a refreshed whole-list comment", async () => {
  const own = {
    ...storedComment,
    id: "same-comment",
    issue_key: "CORE-1",
    author: { id: "bob", kind: "user" },
    mentions: [{ target: "role:current" }],
  } as Comment;
  const reads = spyTreeReads();
  const page = drawWriter(undefined, undefined, {
    asks: undefined,
    outline: undefined,
    preset: "plan",
  });
  try {
    await act(async () => {
      page.client.setQueryData(["comments", "CORE-1"], [own]);
      page.client.setQueryData(
        commentQuery(own.id).queryKey,
        {
          comment: { ...own, mentions: [{ target: "role:old" }] },
          replies: [],
        } as never,
        { updatedAt: 1 }
      );
      page.client.setQueryData(commentQuery("other-comment").queryKey, {
        comment: {
          ...own,
          id: "other-comment",
          issue_key: "CORE-2",
          mentions: [{ target: "role:foreign" }],
        },
        replies: [],
      } as never);
      page.client.setQueryData(messageThreadQuery("CORE-1", "other-message").queryKey, {
        message: { id: "other-message", issue_key: "CORE-2", target: "session:foreign" },
        replies: [],
      } as never);
    });
    act(() =>
      page.writer()?.replyTo({ author: own.author, id: own.id, kind: "comment", text: own.body })
    );
    expect(page.writer()?.reply).toMatchObject({ mentions: [{ target: "role:current" }] });
    act(() =>
      page
        .writer()
        ?.replyTo({ author: own.author, id: "other-comment", kind: "comment", text: own.body })
    );
    expect(page.writer()?.reply).toMatchObject({ mentions: [] });
    act(() =>
      page
        .writer()
        ?.replyTo({ author: own.author, id: "other-message", kind: "message", text: "Foreign." })
    );
    expect(page.writer()?.reply?.thread).toBeUndefined();
    expect(sentTreeReads(reads)).toEqual([]);
  } finally {
    page.unmount();
    reads.restore();
  }
});

test.each(["reader act", "unrelated focus loss"] as const)(
  "a writer focus retry yields after a %s",
  async (after) => {
    const page = drawWriter([], []);
    const frames = framesByHand();
    const controls = render(
      <div>
        <button type="button">Reply source</button>
        <button type="button">Elsewhere</button>
      </div>
    );
    let fieldView: RenderResult | undefined;
    try {
      const writer = page.writer();
      if (writer === undefined) throw new Error("the provider drew no writer");
      const source = controls.getByRole("button", { name: "Reply source" });
      act(() => {
        source.focus();
        writer.focus();
      });
      expect(frames.asked()).toHaveLength(1);
      await frames.run();
      expect(frames.asked()).toHaveLength(1);
      if (after === "reader act") {
        act(() => window.dispatchEvent(new WheelEvent("wheel")));
      } else {
        const elsewhere = controls.getByRole("button", { name: "Elsewhere" });
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        elsewhere.remove();
        expect(document.body).toHaveFocus();
      }
      fieldView = render(
        <section {...{ [FOOT_BOX_ATTRIBUTE]: "" }}>
          <textarea aria-label="Comment" />
        </section>
      );
      for (let frame = 0; frame < 12; frame += 1) await frames.run();
      expect(document.activeElement, "the expired writer focus retry took the focus").toBe(
        after === "reader act" ? source : document.body
      );
    } finally {
      fieldView?.unmount();
      controls.unmount();
      page.unmount();
      frames.restore();
    }
  }
);

test.each(["focus", "reply", "statement", "edit", "write on issue"] as const)(
  "the writer's %s keeps its own-act caret landing while the reader stays",
  async (action) => {
    const page = drawWriter([], []);
    const frames = framesByHand();
    let fieldView: RenderResult | undefined;
    try {
      const writer = page.writer();
      if (writer === undefined) throw new Error("the provider drew no writer");
      act(() => {
        if (action === "focus") writer.focus();
        else if (action === "edit") writer.edit("comment-1", "My earlier words.");
        else if (action === "write on issue") writer.writeOnIssue();
        else if (action === "statement")
          writer.replyTo({
            artifact: "spec",
            id: "spec#b-r1",
            kind: "statement",
            text: "One rule.",
          });
        else
          writer.replyTo({
            author: { id: "alice", kind: "user" },
            id: "comment-1",
            kind: "comment",
            text: "My earlier words.",
          });
      });
      await frames.run();
      expect(frames.asked()).toHaveLength(1);
      fieldView = render(
        <section {...{ [FOOT_BOX_ATTRIBUTE]: "" }}>
          <textarea aria-label="Comment" />
        </section>
      );
      await frames.run();
      expect(fieldView.getByRole("textbox", { name: "Comment" })).toHaveFocus();
    } finally {
      fieldView?.unmount();
      page.unmount();
      frames.restore();
    }
  }
);
