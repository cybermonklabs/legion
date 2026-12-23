import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { Actor, Comment, IssueAskRow, IssueDetails, MessageRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FOOT_BOX_ATTRIBUTE, FOOT_BOX_TEST_ID } from "./identity-block";
import { framesByHand } from "./outline-fixtures";
import {
  type Landing,
  newOwnNode,
  type OutlineWriter,
  OutlineWriterProvider,
  useOutlineWriter,
} from "./outline-writer";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  setSystemTime();
});

test("a window focus more than 30 s after the load reads the writer's asks, comments and messages no more", async () => {
  const reads = [
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
  ];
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
      setSystemTime(Date.now() + 31_000);
      await act(async () => {
        focusManager.setFocused(false);
        focusManager.setFocused(true);
        await turn();
      });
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

interface WriterReads {
  readonly asks?: readonly IssueAskRow[] | undefined;
  readonly openAsks?: IssueDetails["open_asks"];
}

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

function WriteOnIssue(): ReactNode {
  const writer = useOutlineWriter();
  return (
    <button onClick={() => writer?.writeOnIssue()} type="button">
      Write on the issue
    </button>
  );
}

test("a reader who moves to another field before the line's frame keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const reads = [
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
  ];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <OutlineWriterProvider issueKey="CORE-1" openAsks={[]}>
        <WriteOnIssue />
        <section {...{ [FOOT_BOX_ATTRIBUTE]: "" }} data-testid={FOOT_BOX_TEST_ID}>
          <textarea aria-label="Comment" />
        </section>
        <input aria-label="Elsewhere" />
      </OutlineWriterProvider>
    </QueryClientProvider>
  );
  const frames = framesByHand();
  try {
    await user.click(screen.getByRole("button", { name: "Write on the issue" }));
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(elsewhere);
    await user.keyboard("ab");
    await frames.run();
    expect(document.activeElement, "the line's frame took the focus from the other field").toBe(
      elsewhere
    );
    expect(elsewhere.value).toBe("ab");
  } finally {
    frames.restore();
    view.unmount();
    for (const read of reads) read.mockRestore();
    client.clear();
  }
});

test("unmounting the writer cancels a pending focus frame so a later box does not take the focus", async () => {
  const page = drawWriter([], []);
  let second: RenderResult | undefined;
  try {
    if (page.writer() === undefined) throw new Error("the provider drew no writer");
    act(() => page.writer()?.focus());
    page.unmount();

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

test("with the asks read out, a reply to an agent's comment under an open approval request lands in the outline, and the line's target ended on it lands in the history", async () => {
  const approval = { id: "ask-approval", kind: "approval" };
  const comment = {
    anchor: null,
    ask_id: approval.id,
    author: { id: "planner", kind: "session" },
    id: "comment-agent",
    reply_to: null,
  } as Comment;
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
  const mine = { author: { id: "Alice", kind: "user" } as Actor, id: "m-mine" };
  const later = { author: alice, id: "m-later" };
  expect(
    newOwnNode(landing, first.sight, [earlier, agents, bobs, unnamed, mine, later], "alice"),
    "the reader's first new node was not taken"
  ).toEqual({ made: mine });

  const unsigned = newOwnNode(landing, undefined, [earlier], undefined);
  if (!("sight" in unsigned)) throw new Error("the first look took a node rather than noting them");
  expect(
    newOwnNode(landing, unsigned.sight, [earlier], "alice"),
    "the reader's node from before the first look was taken once their login was read"
  ).toEqual({ made: undefined });

  const next: Landing = { ...landing };
  expect(
    "sight" in newOwnNode(next, first.sight, [earlier, mine], "alice"),
    "a later landing went on from the last one's look"
  ).toBe(true);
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
