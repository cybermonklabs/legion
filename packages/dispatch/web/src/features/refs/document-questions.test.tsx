import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import type { AskRead, ReferenceQuestions } from "../../api/types";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { ReadTogether } from "./reference-reads-together";
import type { TextSource } from "./text-references";

/**
 * A `#id` resolves against the question map of the document the server says the text belongs
 * to (`refs.ScopeOf`; `refs.QuestionMap` for the questions that document's latest version
 * declares), which is the map the reference graph stores its edges from. The read that answered
 * the text names that document for its reader (`question_document`, `TextSource.document`), in
 * one of three states: a document, whose map alone is read; none, for which nothing is read;
 * or not named - a text held only from a live frame, or an older Dispatch's answer - for which
 * the source's own binding (`GET /api/v1/references/questions?kind=&id=`) is read first and the
 * document it names after it.
 *
 * The first rows are the ways the dashboard's own map used to read `#id` differently from the
 * server's - a copied block, a block the latest version no longer declares, and a comment
 * anchored to a document that is not its issue's spec - and the rows after them are what each
 * state reads.
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};
let restoreAskReads = () => {};

afterEach(() => {
  restore();
  restoreAskReads();
});

/** The ask a resolved `#id` names, which the reference reads to draw its title. */
function askRead(id: string): AskRead {
  return {
    answers: [],
    ask: {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "planner", kind: "session" },
      block_id: null,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
      id,
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question: "Which way round?",
      state: "open",
      urgency: "med",
    },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

beforeEach(() => {
  const getAsk = spyOn(api, "getAsk").mockImplementation((id) => Promise.resolve(askRead(id)));
  restoreAskReads = () => getAsk.mockRestore();
});

/** The spied route, answering `questions` for every source, as the server answers it. */
function spyQuestions(questions: ReferenceQuestions): Mock<typeof api.getReferenceQuestions> {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue(questions);
  restore = () => getReferenceQuestions.mockRestore();
  return getReferenceQuestions;
}

/** The spec of CORE-1 and a second document of it, each declaring its own `q2`, and the source
 *  the server binds to the second: a read of the wrong document's map draws the spec's ask. */
const SPEC_MAP: ReferenceQuestions = {
  document: "spec-1",
  questions: [{ ask: "ask-spec", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-spec" }],
};
const DESIGN_MAP: ReferenceQuestions = {
  document: "design-1",
  questions: [{ ask: "ask-design", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-design" }],
};

/** The spied route answering each document's own map, and for a source the map of the document
 *  `bound` says its text belongs to, as the server answers both. */
function spyDocuments(bound: Readonly<Record<string, string>>) {
  const maps: Record<string, ReferenceQuestions> = { "design-1": DESIGN_MAP, "spec-1": SPEC_MAP };
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockImplementation(
    async (kind, id) => {
      const map = maps[kind === "artifact" ? id : (bound[id] ?? "")];
      if (map === undefined) throw new Error(`no map for ${kind} ${id}`);
      return structuredClone(map);
    }
  );
  restore = () => getReferenceQuestions.mockRestore();
  return getReferenceQuestions;
}

function withQueries(
  children: ReactNode,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
): ReactNode {
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

/** The `dispatch://` targets a rendered body links, in the order it draws them. */
function linked(container: HTMLElement): string[] {
  return [...container.querySelectorAll("a[data-dispatch-ref]")].map(
    (anchor) => anchor.getAttribute("data-dispatch-ref") ?? ""
  );
}

const documentText: TextSource = {
  document: "doc-1",
  id: "doc-1",
  issue: "CORE-1",
  kind: "artifact",
};

test("a `#id` naming a copied question block names the ask it was copied from", async () => {
  // The server's map: `q2` is declared by this document as a copy, and the ask it carries is
  // the one it was copied from, which lives on another issue. The dashboard's own map had no
  // `copied_from` case, so it left this `#id` as plain text.
  const getReferenceQuestions = spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-9", block_id: "q2", reference: "dispatch://CORE-7/ask/ask-9" }],
  });
  const view = render(
    withQueries(<MarkdownBody markdown="See #q2 for the rollout." source={documentText} />)
  );

  try {
    await waitFor(() => expect(linked(view.container)).toEqual(["dispatch://CORE-7/ask/ask-9"]));
    // A document's own text names itself: its map is read once, and nothing else.
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "doc-1"]]);
  } finally {
    view.unmount();
  }
});

test("a `#id` whose block the document's latest version no longer declares stays plain text", async () => {
  // The ask still carries `block_id: q2`, so the dashboard's own map linked it; the server
  // reads the blocks the latest version declares, which no longer holds q2, so it answers the
  // one block that is still declared and the `#id` names nothing.
  spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-3", block_id: "q5", reference: "dispatch://CORE-1/ask/ask-3" }],
  });
  const view = render(
    withQueries(<MarkdownBody markdown="See #q2 for the rollout." source={documentText} />)
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("See #q2 for the rollout."));
    expect(linked(view.container)).toEqual([]);
  } finally {
    view.unmount();
  }
});

// The comment is anchored to `design.md`, the issue's second document, so `refs.ScopeOf` scopes
// its text to that document, and the read that answered the comment names it: `#q2` names the
// ask of that document's question block. The dashboard's own map chose the issue's spec
// (`block_artifact.primary`) and named the spec's ask instead, and so would a read of the spec's
// map: the named document's map is the one read, and the comment's own binding is not read.
test("a comment's `#id` resolves against the document its read names, not its issue's spec", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-1": "design-1" });
  const source: TextSource = {
    document: "design-1",
    id: "comment-1",
    issue: "CORE-1",
    kind: "comment",
  };
  const view = render(
    withQueries(<MarkdownBody markdown="Holding on #q2 for now." source={source} />)
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual(["dispatch://CORE-1/ask/ask-design"])
    );
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "design-1"]]);
  } finally {
    view.unmount();
  }
});

// Texts of different records the reads bind to one document - a comment and an issue message
// on the spec - draw their `#id`s from that document's one read.
test("two texts whose reads name one document read its map once", async () => {
  const getReferenceQuestions = spyDocuments({});
  const comment: TextSource = {
    document: "spec-1",
    id: "comment-1",
    issue: "CORE-1",
    kind: "comment",
  };
  const message: TextSource = {
    document: "spec-1",
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  };
  const view = render(
    withQueries(
      <>
        <MarkdownBody markdown="See #q2 for the rollout." source={comment} />
        <MarkdownBody markdown="And #q2 again." source={message} />
      </>
    )
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-spec",
        "dispatch://CORE-1/ask/ask-spec",
      ])
    );
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "spec-1"]]);
  } finally {
    view.unmount();
  }
});

// The read answered that the text belongs to no document for this reader - a document reserved
// to its author, read by another reader, or a direct message - so nothing is read for it and
// its `#id` stays the words written, as the stored record's graph holds no edge for it.
test("a text whose read names no document reads no question map and links no `#id`", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-1": "design-1" });
  const source: TextSource = { document: null, id: "comment-1", issue: "CORE-1", kind: "comment" };
  const view = render(
    withQueries(<MarkdownBody markdown="Holding on #q2 for now." source={source} />)
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("Holding on #q2 for now."));
    expect(linked(view.container)).toEqual([]);
    expect(getReferenceQuestions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

// A text whose document no read named - held only from a live frame, which leaves it out, or
// answered by a Dispatch older than the field - reads its source's binding, which names its
// document, and then that document's map, which every text bound to it draws from. The link is
// the one a named read draws.
test("a text no read named reads its source's binding, then the document it names", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-1": "design-1" });
  const source: TextSource = {
    document: undefined,
    id: "comment-1",
    issue: "CORE-1",
    kind: "comment",
  };
  const view = render(
    withQueries(<MarkdownBody markdown="Holding on #q2 for now." source={source} />)
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual(["dispatch://CORE-1/ask/ask-design"])
    );
    expect(getReferenceQuestions.mock.calls).toEqual([
      ["comment", "comment-1"],
      ["artifact", "design-1"],
    ]);
  } finally {
    view.unmount();
  }
});

// A text held only from a live frame is drawn wherever the page shows it - twice here - and
// drawn again as the page renders: its source's binding is keyed by the source, so it is read
// once however often the text is drawn, and so is the document's map.
test("a live-only text drawn twice and drawn again reads its source's binding once", async () => {
  const getReferenceQuestions = spyDocuments({ "message-1": "spec-1" });
  const source: TextSource = {
    document: undefined,
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  };
  const page = (words: string) => (
    <>
      <MarkdownBody markdown={words} source={source} />
      <MarkdownBody markdown={words} source={source} />
    </>
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(withQueries(page("See #q2 for the rollout."), queryClient));

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-spec",
        "dispatch://CORE-1/ask/ask-spec",
      ])
    );
    view.rerender(withQueries(page("See #q2 for the rollout, again."), queryClient));
    await waitFor(() => expect(view.container).toHaveTextContent("for the rollout, again."));
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-spec",
        "dispatch://CORE-1/ask/ask-spec",
      ])
    );
    expect(getReferenceQuestions.mock.calls).toEqual([
      ["message", "message-1"],
      ["artifact", "spec-1"],
    ]);
  } finally {
    view.unmount();
  }
});

test("named and unnamed text sources share batched maps and the ask those maps name", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-legacy": "design-1" });
  const getReferenceReads = spyOn(api, "getReferenceReads").mockImplementation(async (reads) => ({
    items: reads.map((read) => {
      const path = new URL(read, "https://dispatch.example");
      if (path.pathname === "/api/v1/asks/ask-design") {
        return { body: askRead("ask-design"), read, status: 200 };
      }
      if (
        path.pathname === "/api/v1/references/questions" &&
        ((path.searchParams.get("kind") === "artifact" &&
          path.searchParams.get("id") === "design-1") ||
          (path.searchParams.get("kind") === "comment" &&
            path.searchParams.get("id") === "comment-legacy"))
      ) {
        return { body: structuredClone(DESIGN_MAP), read, status: 200 };
      }
      throw new Error(`no answer for ${read}`);
    }),
    limit: reads.length,
    offset: 0,
    total: reads.length,
  }));
  restore = () => {
    getReferenceQuestions.mockRestore();
    getReferenceReads.mockRestore();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const sources: TextSource[] = [
    { document: "design-1", id: "comment-named", issue: "CORE-1", kind: "comment" },
    { document: undefined, id: "comment-legacy", issue: "CORE-1", kind: "comment" },
    { document: null, id: "comment-unbound", issue: "CORE-1", kind: "comment" },
  ];
  const view = render(
    withQueries(
      <ReadTogether waiting={false}>
        {sources.map((source) => (
          <MarkdownBody key={source.id} markdown={`${source.id}: #q2.`} source={source} />
        ))}
      </ReadTogether>,
      client
    )
  );
  try {
    await waitFor(() =>
      expect(client.getQueryData<AskRead>(["ask", "ask-design"])).toEqual(askRead("ask-design"))
    );
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-design",
        "dispatch://CORE-1/ask/ask-design",
      ])
    );
    expect(
      [...view.container.querySelectorAll("a[data-dispatch-ref]")].map((link) =>
        link.getAttribute("href")
      )
    ).toEqual(["/issues/CORE-1/asks/ask-design", "/issues/CORE-1/asks/ask-design"]);
    expect(view.container).toHaveTextContent("comment-unbound: #q2.");
    expect(getReferenceReads.mock.calls.map(([reads]) => [...reads].sort())).toEqual([
      [
        "/api/v1/references/questions?id=comment-legacy&kind=comment",
        "/api/v1/references/questions?id=design-1&kind=artifact",
      ],
      ["/api/v1/asks/ask-design"],
    ]);
    expect(getReferenceQuestions).not.toHaveBeenCalled();
    expect(api.getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
  }
});

// An ask block's ask names the document its block stands on (`block_artifact`), the first
// document the server scopes an ask's text to (`refs.ScopeOf`), so a `#id` in its text reads that
// document's map, under the key every text of the document reads it by, and never the ask's own:
// a document whose ask blocks write `#id`s costs that document's one read, not one each.
test("a `#id` in the text of an ask whose document the page holds reads that document's map alone", async () => {
  const getReferenceQuestions = spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
  });
  const blocks: TextSource[] = ["ask-1", "ask-3"].map((id) => ({
    document: "doc-1",
    id,
    issue: "CORE-1",
    kind: "ask",
  }));
  const view = render(
    withQueries(
      blocks.map((source) => (
        <MarkdownBody key={source.id} markdown="Or as #q2 says." source={source} />
      ))
    )
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-2",
        "dispatch://CORE-1/ask/ask-2",
      ])
    );
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "doc-1"]]);
  } finally {
    view.unmount();
  }
});

test("a body that writes no `#id` reads no question map", async () => {
  const getReferenceQuestions = spyQuestions({ document: "doc-1", questions: [] });
  const view = render(
    withQueries(<MarkdownBody markdown="The rollout starts on Monday." source={documentText} />)
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("The rollout starts"));
    expect(getReferenceQuestions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

// An older answer leaves the document unnamed, and the source's binding then answers that the
// text belongs to no document: its `#id` stays plain text, the read is not retried, and no
// document's map is read for it.
test("a source whose text belongs to no document leaves its `#id` as plain text", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "the text of message m belongs to no document" })
  );
  restore = () => getReferenceQuestions.mockRestore();
  const source: TextSource = {
    document: undefined,
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    withQueries(<MarkdownBody markdown="See #q2 for the rollout." source={source} />, queryClient)
  );

  try {
    await waitFor(() => expect(getReferenceQuestions).toHaveBeenCalledWith("message", "message-1"));
    await waitFor(() =>
      expect(
        queryClient.getQueryState(["references", "questions", "message", "message-1"])?.status
      ).toBe("error")
    );
    expect(linked(view.container)).toEqual([]);
    // A text that belongs to no document has no document whose map it would read.
    expect(getReferenceQuestions.mock.calls.filter(([kind]) => kind === "artifact")).toEqual([]);
  } finally {
    view.unmount();
  }
});
