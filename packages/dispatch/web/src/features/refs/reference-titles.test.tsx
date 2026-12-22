import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import type { AskRead, CommentRead, IssueReferenceSummary, MessageRead } from "../../api/types";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { PlainText } from "./plain-text";
import { WHOLE_TEXT } from "./task-comments";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ASK_ID = "2a7f1c90-1f4e-4a2b-9c3d-5e6f70819a2b";

const summary: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Fix the thing",
};

function askRead(id: string, question: string): AskRead {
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
      created_at: "2026-01-01T00:00:00Z",
      edited_at: null,
      id,
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question,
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

function withQueries(queryClient: QueryClient, children: ReactNode): ReactNode {
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

function freshClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

const spies: { mockRestore(): void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

// An issue reference reads as its status mark and its key, on one line; its title is in the
// accessible name the element it renders into carries, after the key and the status's words.
test("an issue reference reads as its status mark and its key, its title in its name", async () => {
  const queryClient = freshClient();
  queryClient.setQueryData(["issue-summary", "CORE-1"], summary);
  const view = render(
    withQueries(
      queryClient,
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Tied to dispatch://CORE-1 here." />
    )
  );

  try {
    const link = await within(view.container).findByRole("link", {
      name: "CORE-1, In progress, Fix the thing",
    });
    expect(link.getAttribute("href")).toBe("/issues/CORE-1");
    const mark = link.querySelector("svg[data-status-glyph]");
    expect(mark).toHaveAttribute("aria-label", "In progress");
    expect(mark?.parentElement).toHaveClass("whitespace-nowrap");
    expect(link.textContent?.trim()).toBe("CORE-1");
  } finally {
    view.unmount();
  }
});

// A message reference reads as a citation - its issue's key, its kind and its author - as a
// comment's does, never as the head of what it says, which is its card's and its peek's.
test("a message reference reads as its citation, as a comment's does", async () => {
  const message: MessageRead = {
    message: {
      author: { id: "planner", kind: "session" },
      body: "## Shipped it\n\nThe deploy went out at noon.",
      created_at: "2026-01-01T00:00:00Z",
      deliveries: [],
      id: "4c9f3e12-3b60-4c4d-9e5f-70819a2b3c4d",
      in_reply_to: null,
      issue_key: "CORE-1",
    },
    replies: [],
  } as unknown as MessageRead;
  spies.push(spyOn(api, "getMessage").mockResolvedValue(message));
  const view = render(
    withQueries(
      freshClient(),
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="see dispatch://CORE-1/message/4c9f3e12-3b60-4c4d-9e5f-70819a2b3c4d"
      />
    )
  );

  try {
    const link = await within(view.container).findByRole("link");
    await waitFor(() => expect(link.textContent).toBe("CORE-1 · message by session:planner…"));
  } finally {
    view.unmount();
  }
});

// A reference link's text is the citation of the post it names, so the link prints how that post
// stands: a link to a post its author deleted says that it is deleted, and a link to a message
// its author edited marks it as edited. A deleted post's body is empty, and a headline cut from
// it is an empty title, which drew the link as an anchor with no text and no size: the reader
// could not see that the post cited anything, nor hover or click the link.
// The body, and so the link, draws only once the lazily loaded Markdown engine has, so each row
// loads the engine before it renders: its own 2 s wait is for the link alone, and the web-cold
// lane holds the engine's loads 2 to 3 s.
const DELETED_COMMENT = "5b0e2c41-7d3a-4f6e-8a1b-2c3d4e5f6a7b";
const DELETED_MESSAGE = "6c1f3d52-8e4b-4a7f-9b2c-3d4e5f6a7b8c";
const EDITED_MESSAGE = "7d2a4e63-9f5c-4b8a-8c3d-4e5f6a7b8c9d";
const DELETED_AT = "2026-11-13T12:00:00Z";

function messageRead(id: string, fields: Record<string, unknown>): MessageRead {
  return {
    message: {
      author: { id: "planner", kind: "session" },
      body: "",
      created_at: "2026-01-01T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id,
      in_reply_to: null,
      issue_key: "CORE-1",
      ...fields,
    },
    replies: [],
  } as unknown as MessageRead;
}

test("a reference to a deleted comment says it is deleted and never reads as an empty link", async () => {
  spies.push(
    spyOn(api, "getComment").mockResolvedValue({
      comment: {
        anchor: null,
        ask_id: null,
        author: { id: "alice", kind: "user" },
        body: "",
        created_at: "2026-01-01T00:00:00Z",
        deleted_at: DELETED_AT,
        deleted_by: { id: "alice", kind: "user" },
        deliveries: [],
        edited_at: null,
        id: DELETED_COMMENT,
        issue_key: "CORE-1",
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        suggestion: null,
        turn: null,
      },
      replies: [],
    } as unknown as CommentRead)
  );
  const view = render(
    withQueries(
      freshClient(),
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`see dispatch://CORE-1/comment/${DELETED_COMMENT}`}
      />
    )
  );

  try {
    const link = () => view.container.querySelector("a");
    await waitFor(() => expect(link()?.textContent ?? "").toContain("Deleted by alice"), {
      timeout: 2000,
    });
  } finally {
    view.unmount();
  }
});

test("a reference to a deleted message says it is deleted and never reads as an empty link", async () => {
  spies.push(
    spyOn(api, "getMessage").mockResolvedValue(
      messageRead(DELETED_MESSAGE, {
        deleted_at: DELETED_AT,
        deleted_by: { id: "alice", kind: "user" },
      })
    )
  );
  const view = render(
    withQueries(
      freshClient(),
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`see dispatch://CORE-1/message/${DELETED_MESSAGE}`}
      />
    )
  );

  try {
    const link = () => view.container.querySelector("a");
    await waitFor(() => expect(link()?.textContent ?? "").toContain("Deleted by alice"), {
      timeout: 2000,
    });
  } finally {
    view.unmount();
  }
});

// A deleted document keeps its address and every link to it, but neither summary lists it: an
// issue's leaves it out and a project document's answers `410 ARTIFACT_DELETED`. The names read
// answers its mark, so a link to it, in a comment or in another document's text, says who deleted
// it, and never reads as a missing target or as the document's name.
test("a reference to a deleted document says who deleted it, on an issue and on a project", async () => {
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve({
      targets: refs.map((ref) => ({
        deleted_at: DELETED_AT,
        deleted_by: { id: "bob", kind: "user" },
        gone: false,
        kind: "artifact",
        name: "Launch notes",
        ref,
      })),
    })
  );
  spies.push(
    getReferenceTargets,
    spyOn(api, "getProjectDocumentSummary").mockRejectedValue(
      new ApiError(410, {
        code: "ARTIFACT_DELETED",
        error:
          "artifact launch-notes (Launch notes) was deleted by user bob at 2026-11-13T12:00:00Z; dispatch artifact-restore brings it back",
      })
    )
  );
  for (const written of [
    "dispatch://CORE-1/artifact/launch-notes",
    "dispatch://CORE/artifact/launch-notes",
  ]) {
    const queryClient = freshClient();
    queryClient.setQueryData(["issue-summary", "CORE-1"], summary);
    const view = render(
      withQueries(
        queryClient,
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={`see ${written}`} />
      )
    );

    try {
      const link = () => view.container.querySelector("a");
      await waitFor(() => expect(link()?.textContent ?? "").toBe("Deleted by bob"), {
        timeout: 2000,
      });
      expect(link()?.querySelector("[data-post-deleted]")).not.toBeNull();
      expect(getReferenceTargets).toHaveBeenLastCalledWith([written]);
    } finally {
      view.unmount();
    }
  }
});

// A document the issue's summary leaves out and the names read answers as gone is no deleted
// document: nothing answers to its address, so the link reads as the words its author wrote.
test("a reference to a document nothing answers to reads as the words its author wrote", async () => {
  spies.push(
    spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
      Promise.resolve({
        targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
      })
    )
  );
  const queryClient = freshClient();
  queryClient.setQueryData(["issue-summary", "CORE-1"], summary);
  const written = "dispatch://CORE-1/artifact/launch-notes";
  const view = render(
    withQueries(queryClient, <MarkdownBody taskComments={WHOLE_TEXT} markdown={`see ${written}`} />)
  );

  try {
    await waitFor(() => expect(view.container.textContent).toBe(`see ${written}`));
    expect(view.container.textContent).not.toContain("Deleted");
  } finally {
    view.unmount();
  }
});

test("a reference to an edited message marks it as edited, and one to a standing message does not", async () => {
  const standing = "8e3b5f74-af6d-4c9b-9d4e-5f6a7b8c9d0e";
  spies.push(
    spyOn(api, "getMessage").mockImplementation((_key: string, id: string) =>
      Promise.resolve(
        id === EDITED_MESSAGE
          ? messageRead(id, { body: "Shipped it, as corrected.", edited_at: DELETED_AT })
          : messageRead(id, { body: "Shipped it." })
      )
    )
  );
  const view = render(
    withQueries(
      freshClient(),
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`see dispatch://CORE-1/message/${EDITED_MESSAGE}\n\nand dispatch://CORE-1/message/${standing}`}
      />
    )
  );

  try {
    const paragraph = (id: string) =>
      view.container.querySelector(`a[data-dispatch-ref$="${id}"]`)?.closest("p")?.textContent ??
      "";
    const citation = "CORE-1 · message by session:planner…";
    await waitFor(() => expect(paragraph(EDITED_MESSAGE)).toBe(`see ${citation} · edited`));
    await waitFor(() => expect(paragraph(standing)).toBe(`and ${citation}`));
  } finally {
    view.unmount();
  }
});

test("a reference whose target is missing reads as the words its author wrote", async () => {
  const getAsk = spyOn(api, "getAsk").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no ask" })
  );
  spies.push(getAsk);
  const written = `dispatch://CORE-1/ask/${ASK_ID}`;
  const view = render(
    withQueries(
      freshClient(),
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`see ${written}`} />
    )
  );

  try {
    // Once Dispatch has answered that the ask does not exist, never the short form `CORE-1 ask`
    // and never the key and kind a citation reads while the ask loads: a target that never
    // resolves reads as the page's words, with no link (R8).
    await waitFor(() =>
      expect(view.container.querySelector("[data-dispatch-missing]")?.textContent).toBe(written)
    );
    expect(getAsk).toHaveBeenCalledWith(ASK_ID);
    expect(within(view.container).queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a reference whose id is a prefix reads the item under the whole id, caching nothing under the prefix", async () => {
  const whole = `dispatch://CORE-1/ask/${ASK_ID}`;
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: ASK_ID, kind: "ask", ref: whole }),
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead(ASK_ID, "Ship it?"));
  spies.push(getReferences, getAsk);
  const queryClient = freshClient();
  const view = render(
    withQueries(
      queryClient,
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="See dispatch://CORE-1/ask/2a7f1c90 here." />
    )
  );

  try {
    // The link appears once the prefix resolves, and the paint that draws it replaces the
    // element, so the anchor is read from the container each time rather than held.
    const link = () => view.container.querySelector("a");
    await waitFor(() => expect(link()?.textContent).toBe("CORE-1 · question by session:planner…"));
    expect(link()?.getAttribute("data-dispatch-ref")).toBe(whole);
    expect(getReferences).toHaveBeenCalledWith("dispatch://CORE-1/ask/2a7f1c90");
    expect(getAsk).toHaveBeenCalledWith(ASK_ID);
    expect(getAsk).not.toHaveBeenCalledWith("2a7f1c90");
    // One cache entry per record, under the whole id: nothing is kept under the prefix.
    expect(queryClient.getQueryData(["ask", ASK_ID])).toBeDefined();
    expect(queryClient.getQueryData(["ask", "2a7f1c90"])).toBeUndefined();
  } finally {
    view.unmount();
  }
});

/** The issue summary reads a body draws `markdown` with - painted, or as its plain-text
 *  projection - once its one real key has drawn. */
async function summaryReads(
  markdown: string,
  projects: readonly string[] | undefined,
  drawn: "painted" | "projected" = "painted"
): Promise<string[]> {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation((key: string) =>
    key === "CORE-1"
      ? Promise.resolve(summary)
      : Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: `no issue ${key}` }))
  );
  const queryClient = freshClient();
  if (projects !== undefined) {
    queryClient.setQueryData(
      ["projects"],
      projects.map((key) => ({ key, name: key }))
    );
  }
  const view = render(
    withQueries(
      queryClient,
      drawn === "painted" ? (
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      ) : (
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
          {(text) => <span data-testid="line">{text ?? ""}</span>}
        </PlainText>
      )
    )
  );
  try {
    // Every key the text writes is asked in the one batch its first reading starts, so once the
    // real one has been read, every read the text makes has been made. The painted link names
    // it by its key, its status and its title; the projection writes the key alone, as the text
    // already wrote it, so it is the summary's read that says the real one has been read.
    if (drawn === "painted") {
      await within(view.container).findByRole("link", {
        name: "CORE-1, In progress, Fix the thing",
      });
    } else {
      await waitFor(() =>
        expect(queryClient.getQueryState(["issue-summary", "CORE-1"])?.status).toBe("success")
      );
      expect(view.getByTestId("line").textContent).toBe("Encoded as UTF-16, tracked in CORE-1.");
    }
    return getIssueSummary.mock.calls.map(([key]) => key);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
}

// A word of prose shaped like an issue key - `UTF-16`, `SHA-256` - is a key only where its
// prefix is a project. Where the page already holds its project list (the sidebar reads it),
// no such word costs a read; where it holds none yet, every key-shaped word is asked, as before.
test("a key-shaped word whose prefix is no project asks nothing where the page holds its projects", async () => {
  const markdown = "Encoded as UTF-16, tracked in CORE-1.";
  expect(await summaryReads(markdown, ["CORE"])).toEqual(["CORE-1"]);
  expect(await summaryReads(markdown, undefined)).toEqual(["UTF-16", "CORE-1"]);
});

// The plain-text projection keeps the same rule (`project-keys.ts`): the label and the line
// beside it ask the same reads.
test("a key-shaped word whose prefix is no project costs the projection no read where the page holds its projects", async () => {
  const markdown = "Encoded as UTF-16, tracked in CORE-1.";
  expect(await summaryReads(markdown, ["CORE"], "projected")).toEqual(["CORE-1"]);
  expect(await summaryReads(markdown, undefined, "projected")).toEqual(["UTF-16", "CORE-1"]);
});

test.each(["painted", "projected"])(
  "the %s text waits for the pending project list before reading bare issue keys",
  async (drawn) => {
    const client = freshClient();
    const { promise, resolve } = Promise.withResolvers<{ key: string }[]>();
    const projects = client.fetchQuery({
      queryKey: projectsQuery().queryKey,
      queryFn: () => promise,
    });
    const read = spyOn(api, "getIssueSummary").mockImplementation((key) =>
      key === "CORE-1"
        ? Promise.resolve(summary)
        : Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "Not an issue" }))
    );
    spies.push(read);
    const markdown = "Encoded as UTF-8, tracked in CORE-1.";
    const view = render(
      withQueries(
        client,
        drawn === "painted" ? (
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
        ) : (
          <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
            {(text) => <span>{text}</span>}
          </PlainText>
        )
      )
    );
    try {
      expect(view.container.textContent).toContain("UTF-8");
      await act(async () => {
        resolve([{ key: "CORE" }]);
        await projects;
      });
      await waitFor(() =>
        expect(client.getQueryState(["issue-summary", "CORE-1"])?.status).toBe("success")
      );
      expect(read.mock.calls.map(([key]) => key)).toEqual(["CORE-1"]);
    } finally {
      view.unmount();
      client.clear();
    }
  }
);

test.each(["paused", "fetching"] as const)(
  "a cached bare issue stays linked when the project list is %s",
  async (fetchStatus) => {
    const client = freshClient();
    const { promise, resolve } = Promise.withResolvers<{ key: string }[]>();
    const projectKey = projectsQuery().queryKey;
    onlineManager.setOnline(fetchStatus === "fetching");
    const projects = client.fetchQuery({ queryKey: projectKey, queryFn: () => promise });
    const settled = projects.catch(() => undefined);
    client.setQueryData(["issue-summary", "CORE-2"], { ...summary, key: "CORE-2" });
    const read = spyOn(api, "getIssueSummary").mockRejectedValue(new Error("Unexpected read"));
    spies.push(read);
    const view = render(
      withQueries(
        client,
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="Encoded as UTF-8, tracked in CORE-2." />
      )
    );
    try {
      expect(client.getQueryState(projectKey)?.fetchStatus).toBe(fetchStatus);
      expect(client.getQueryData(projectKey)).toBeUndefined();
      expect(
        within(view.container).getByRole("link", { name: "CORE-2, In progress, Fix the thing" })
      ).toHaveAttribute("href", "/issues/CORE-2");
      expect(within(view.container).queryByRole("link", { name: /UTF-8/ })).toBeNull();
      expect(read).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      client.clear();
      resolve([]);
      await settled;
      onlineManager.setOnline(true);
    }
  }
);
