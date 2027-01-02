import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { AskRead, ReferenceQuestions } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};
let restoreAskReads = () => {};

afterEach(() => {
  restore();
  restoreAskReads();
});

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

function spyQuestions(questions: ReferenceQuestions): Mock<typeof api.getReferenceQuestions> {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue(questions);
  restore = () => getReferenceQuestions.mockRestore();
  return getReferenceQuestions;
}

const SPEC_MAP: ReferenceQuestions = {
  document: "spec-1",
  questions: [{ ask: "ask-spec", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-spec" }],
};
const DESIGN_MAP: ReferenceQuestions = {
  document: "design-1",
  questions: [{ ask: "ask-design", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-design" }],
};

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

test("a `#id` whose block the document's latest version no longer declares stays plain text", async () => {
  spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-3", block_id: "q5", reference: "dispatch://CORE-1/ask/ask-3" }],
  });
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="See #q2 for the rollout."
        source={documentText}
      />
    )
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("See #q2 for the rollout."));
    expect(linked(view.container)).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a comment's `#id` resolves against the document its read names, not its issue's spec", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-1": "design-1" });
  const source: TextSource = {
    document: "design-1",
    id: "comment-1",
    issue: "CORE-1",
    kind: "comment",
  };
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2 for now." source={source} />
    )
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

test("two texts whose reads name one document read its map once", async () => {
  const getReferenceQuestions = spyDocuments({});
  const comment: TextSource = {
    document: "spec-1",
    id: "comment-1",
    issue: "CORE-1",
    kind: "comment",
  };
  const message: TextSource = {
    authorKind: undefined,
    document: "spec-1",
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  };
  const view = render(
    withQueries(
      <>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="See #q2 for the rollout."
          source={comment}
        />
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="And #q2 again." source={message} />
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

test("a text whose read names no document reads no question map and links no `#id`", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-1": "design-1" });
  const source: TextSource = { document: null, id: "comment-1", issue: "CORE-1", kind: "comment" };
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2 for now." source={source} />
    )
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("Holding on #q2 for now."));
    expect(linked(view.container)).toEqual([]);
    expect(getReferenceQuestions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("a text no read named reads its source's binding, then the document it names", async () => {
  const getReferenceQuestions = spyDocuments({ "comment-1": "design-1" });
  const source: TextSource = {
    document: undefined,
    id: "comment-1",
    issue: "CORE-1",
    kind: "comment",
  };
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2 for now." source={source} />
    )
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

test("a live-only text drawn twice and drawn again reads its source's binding once", async () => {
  const getReferenceQuestions = spyDocuments({ "message-1": "spec-1" });
  const source: TextSource = {
    authorKind: undefined,
    document: undefined,
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  };
  const page = (words: string) => (
    <>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={words} source={source} />
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={words} source={source} />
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
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          key={source.id}
          markdown="Or as #q2 says."
          source={source}
        />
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
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="The rollout starts on Monday."
        source={documentText}
      />
    )
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("The rollout starts"));
    expect(getReferenceQuestions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("a source whose text belongs to no document leaves its `#id` as plain text", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "the text of message m belongs to no document" })
  );
  restore = () => getReferenceQuestions.mockRestore();
  const source: TextSource = {
    authorKind: undefined,
    document: undefined,
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="See #q2 for the rollout."
        source={source}
      />,
      queryClient
    )
  );

  try {
    await waitFor(() => expect(getReferenceQuestions).toHaveBeenCalledWith("message", "message-1"));
    await waitFor(() =>
      expect(
        queryClient.getQueryState(["references", "questions", "message", "message-1"])?.status
      ).toBe("error")
    );
    expect(linked(view.container)).toEqual([]);
    expect(getReferenceQuestions.mock.calls.filter(([kind]) => kind === "artifact")).toEqual([]);
  } finally {
    view.unmount();
  }
});

for (const refresh of [
  {
    linkAfter: [],
    name: "a no-document answer removes the map it held",
    refusal: () =>
      new ApiError(404, {
        code: "NOT_FOUND",
        error: "the text of comment c belongs to no document",
      }),
    textAfter: "Holding on #q2 for now.",
  },
  {
    linkAfter: ["dispatch://CORE-1/ask/ask-design"],
    name: "an unavailable read keeps the map it held",
    refusal: () => new ApiError(503, { code: "UNAVAILABLE", error: "try again" }),
    textAfter: "Holding on Which way round? for now.",
  },
  {
    linkAfter: ["dispatch://CORE-1/ask/ask-design"],
    name: "a failed transport keeps the map it held",
    refusal: () => new TypeError("Failed to fetch"),
    textAfter: "Holding on Which way round? for now.",
  },
]) {
  test(`a source map's refreshed read: ${refresh.name}, and a later answer links again`, async () => {
    let refused = false;
    const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockImplementation(
      async (kind, id) => {
        if (kind === "artifact") return structuredClone(id === "design-1" ? DESIGN_MAP : SPEC_MAP);
        if (refused) throw refresh.refusal();
        return structuredClone(DESIGN_MAP);
      }
    );
    restore = () => getReferenceQuestions.mockRestore();
    const source: TextSource = {
      document: undefined,
      id: "comment-1",
      issue: "CORE-1",
      kind: "comment",
    };
    const sourceKey = ["references", "questions", "comment", "comment-1"];
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="Holding on #q2 for now."
          source={source}
        />,
        queryClient
      )
    );
    const sourceReads = () =>
      getReferenceQuestions.mock.calls.filter(([kind]) => kind === "comment");
    const documentReads = () =>
      getReferenceQuestions.mock.calls.filter(([kind]) => kind === "artifact");

    try {
      await act(async () => {});
      await waitFor(() =>
        expect(linked(view.container)).toEqual(["dispatch://CORE-1/ask/ask-design"])
      );
      expect(sourceReads()).toHaveLength(1);
      expect(documentReads()).toEqual([["artifact", "design-1"]]);

      refused = true;
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: sourceKey });
      });
      await waitFor(() => expect(queryClient.getQueryState(sourceKey)?.status).toBe("error"));
      await waitFor(() => expect(linked(view.container)).toEqual(refresh.linkAfter));
      expect(view.container).toHaveTextContent(refresh.textAfter);
      expect(sourceReads()).toHaveLength(2);
      expect(documentReads()).toEqual([["artifact", "design-1"]]);

      refused = false;
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: sourceKey });
      });
      await waitFor(() =>
        expect(linked(view.container)).toEqual(["dispatch://CORE-1/ask/ask-design"])
      );
      expect(sourceReads()).toHaveLength(3);
    } finally {
      view.unmount();
    }
  });
}
