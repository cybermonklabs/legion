import { expect, jest, setSystemTime, spyOn, test } from "bun:test";
import type {
  ArtifactWithTrees,
  Ask,
  AskRead,
  DispatchEvent,
  DocumentReferenceSummary,
  IssueReferenceSummary,
  ReferenceQuestions,
  Version,
} from "@legion/contracts";
import type { ArchitectureComponentRead } from "@legion/contracts/dispatch-api-v2";
import { type Query, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { memo, type ReactNode, StrictMode } from "react";
import { askAnswer } from "../../__tests__/ask-answers";
import { commentAnswer } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { graphNode, referencePage } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import { architectureTree } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { referenceTargetsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type { ReferenceNode } from "../../api/reference-links";
import { getAskThread } from "../ask-body/ask-writes";
import { useAskThreadRead } from "../inbox/useAskThreadRead";
import {
  appClient,
  focusPastStaleness,
  restoreWindowFocus,
} from "../issue-page/window-focus-fixture";
import { anchoredAsk, comment } from "../margin/margin-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { readTogetherOptions, useReferenceQuery } from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import {
  IndependentReadTogether,
  MarginReadTogether,
  PageReadTogether,
  ReadsTogether,
  ReadTogether,
  useHoldReadsTogether,
  usePageReadsPending,
  useReadsTogether,
} from "./reference-reads-together";
import { askQuery, commentQuery } from "./reference-target";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

function Record({ id }: { id: string }): ReactNode {
  const read = useReferenceQuery(commentQuery(id));
  return <output aria-label={id}>{read?.data?.comment.body ?? "waiting"}</output>;
}

function LoadingDocument(): ReactNode {
  usePageReadsPending(true);
  return null;
}

function Hold({ held }: { held: boolean }): ReactNode {
  useHoldReadsTogether(held);
  return null;
}

function answerReads() {
  return spyOn(api, "getReferenceReads").mockImplementation(
    async (reads) =>
      ({
        items: reads.map((read) => {
          const id = read.slice(read.lastIndexOf("/") + 1);
          return {
            body: { ...comment, body: id, id, replies: [] },
            read,
            status: 200,
          };
        }),
        limit: reads.length,
        offset: 0,
        total: reads.length,
      }) as never
  );
}

async function afterLoaderTurn(): Promise<void> {
  await act(async () => {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
  });
}

for (const outcome of ["failed", "empty", "unmounted"] as const) {
  test(`a ${outcome} document releases the margin's reads under StrictMode`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const reads = answerReads();
    const tree = (loading: boolean) => (
      <StrictMode>
        <QueryClientProvider client={client}>
          <PageReadTogether page="/issues/CORE-1/spec">
            {loading ? <LoadingDocument /> : null}
            {outcome === "unmounted" && !loading ? null : (
              <ReadTogether waiting={loading}>{null}</ReadTogether>
            )}
            <MarginReadTogether gathered>
              <Record id="margin-comment" />
            </MarginReadTogether>
          </PageReadTogether>
        </QueryClientProvider>
      </StrictMode>
    );
    const view = render(tree(true));
    try {
      await waitFor(() =>
        expect(client.getQueryState(["comment", "margin-comment"])?.fetchStatus).toBe("fetching")
      );
      await afterLoaderTurn();
      expect(reads).not.toHaveBeenCalled();
      view.rerender(tree(false));
      await waitFor(() =>
        expect(view.getByLabelText("margin-comment").textContent).toBe("margin-comment")
      );
      expect(reads.mock.calls).toEqual([[["/api/v2/comments/margin-comment"]]]);
    } finally {
      view.unmount();
      client.clear();
      reads.mockRestore();
    }
  });
}

test("an independent batch opens while the page loader still holds its document's reads", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = answerReads();
  const tree = (loading: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        {loading ? <LoadingDocument /> : null}
        <MarginReadTogether gathered>
          <Record id="document-comment" />
        </MarginReadTogether>
        <IndependentReadTogether>
          <Record id="list-first" />
          <Record id="list-second" />
        </IndependentReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(true));
  try {
    await waitFor(
      () => expect(view.getByLabelText("list-second")).toHaveTextContent("list-second"),
      { timeout: 1_000 }
    );
    expect(view.getByLabelText("list-first")).toHaveTextContent("list-first");
    expect(view.getByLabelText("document-comment")).toHaveTextContent("waiting");
    expect(reads.mock.calls).toEqual([
      [["/api/v2/comments/list-first", "/api/v2/comments/list-second"]],
    ]);
    view.rerender(tree(false));
    await waitFor(() =>
      expect(view.getByLabelText("document-comment")).toHaveTextContent("document-comment")
    );
    expect(reads.mock.calls.at(-1)).toEqual([["/api/v2/comments/document-comment"]]);
  } finally {
    view.unmount();
    await afterLoaderTurn();
    client.clear();
    reads.mockRestore();
  }
});

test("a page with no document opens its margin reads at mount", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = answerReads();
  const view = render(
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/conversation">
        <MarginReadTogether gathered>
          <Record id="no-document" />
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(view.getByLabelText("no-document").textContent).toBe("no-document"));
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/no-document"]]]);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

test("a painted body that starts gathering its reads without remounting holds no read mounted after it", async () => {
  await warmMarkdownRenderer();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = answerReads();
  const markdown = "The existing margin question keeps its painted words.";
  const tree = (gathered: boolean, later: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/conversation">
        <MarginReadTogether gathered={gathered}>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
        </MarginReadTogether>
        <MarginReadTogether gathered>
          {later ? <Record id="after-margin-move" /> : null}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(false, false));
  try {
    await waitFor(() =>
      expect(view.getByText(markdown).closest("[data-markdown-pending]")).toBeNull()
    );
    const painted = view.getByText(markdown);
    view.rerender(tree(true, false));
    await afterLoaderTurn();
    expect(view.getByText(markdown)).toBe(painted);
    view.rerender(tree(true, true));
    await waitFor(() =>
      expect(view.getByLabelText("after-margin-move")).toHaveTextContent("after-margin-move")
    );
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/after-margin-move"]]]);
  } finally {
    view.unmount();
    client.clear();
    await afterLoaderTurn();
    reads.mockRestore();
  }
});

test("a tab shown again with no event sends no batched read again for the Conversation page's healthy comments", async () => {
  const client = appClient();
  const ids = ["conversation-first", "conversation-second", "conversation-third"];
  const reads = answerReads();
  const view = render(
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/conversation">
        <MarginReadTogether gathered>
          {ids.map((id) => (
            <Record id={id} key={id} />
          ))}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  try {
    await waitFor(() => {
      for (const id of ids) expect(view.getByLabelText(id)).toHaveTextContent(id);
    });
    expect(reads.mock.calls).toEqual([
      [
        [
          "/api/v2/comments/conversation-first",
          "/api/v2/comments/conversation-second",
          "/api/v2/comments/conversation-third",
        ],
      ],
    ]);
    const sent = reads.mock.calls.length;
    await focusPastStaleness(client);
    await afterLoaderTurn();
    expect(reads.mock.calls.slice(sent)).toEqual([]);
    for (const id of ids) expect(view.getByLabelText(id)).toHaveTextContent(id);
  } finally {
    view.unmount();
    client.clear();
    restoreWindowFocus();
    reads.mockRestore();
  }
});

test("a route change closes the old loader without opening the next document early", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = answerReads();
  const tree = (page: string, pending: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page={page}>
        {pending ? <LoadingDocument /> : null}
        <MarginReadTogether gathered>
          <Record id={page} />
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree("first", true));
  try {
    await waitFor(() =>
      expect(client.getQueryState(["comment", "first"])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads).not.toHaveBeenCalled();
    view.rerender(tree("second", true));
    await waitFor(() => expect(client.getQueryState(["comment", "first"])?.status).toBe("success"));
    await afterLoaderTurn();
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/first"]]]);
    expect(view.getByLabelText("second").textContent).toBe("waiting");
    view.rerender(tree("second", false));
    await waitFor(() => expect(view.getByLabelText("second").textContent).toBe("second"));
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/first"]], [["/api/v2/comments/second"]]]);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

test("a change of tab or record on one issue keeps that issue's reads together, so a margin card is not drawn again", () => {
  let draws = 0;
  const Card = memo(function Card(): ReactNode {
    useReadsTogether();
    draws += 1;
    return null;
  });
  const tree = (page: string) => (
    <PageReadTogether page={page}>
      <MarginReadTogether gathered>
        <Card />
      </MarginReadTogether>
    </PageReadTogether>
  );
  const view = render(tree("/issues/CORE-1"));
  try {
    for (const page of [
      "/issues/CORE-1/conversation",
      "/issues/CORE-1/activity",
      "/issues/CORE-1/threads",
      "/issues/CORE-1/asks/0195f3a4-7b2c-7d10-9a3e-5c1d2e3f4a5b",
    ]) {
      view.rerender(tree(page));
    }
    expect(draws, "a tab or a record of the same issue drew the card again").toBe(1);
    view.rerender(tree("/issues/CORE-2/conversation"));
    expect(draws, "another issue keeps the first issue's reads").toBe(2);
  } finally {
    view.unmount();
  }
});

for (const opened of [true, false]) {
  test(`after the issue's Threads tab ${opened ? "with a thread open" : "with no thread open"}, its Spec tab holds the reads that become ready in separate tasks and sends them together`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const reads = answerReads();
    const tree = (page: string, records: readonly string[], held: boolean) => (
      <QueryClientProvider client={client}>
        <PageReadTogether page={page}>
          {opened && page.endsWith("/threads") ? (
            <ReadTogether interactive waiting={false}>
              {null}
            </ReadTogether>
          ) : null}
          <MarginReadTogether gathered>
            <Hold held={held} />
            {records.map((id) => (
              <Record id={id} key={id} />
            ))}
          </MarginReadTogether>
        </PageReadTogether>
      </QueryClientProvider>
    );
    const view = render(tree("/issues/CORE-1/threads", [], false));
    try {
      await afterLoaderTurn();
      view.rerender(tree("/issues/CORE-1/spec", ["first"], true));
      await waitFor(() =>
        expect(client.getQueryState(["comment", "first"])?.fetchStatus).toBe("fetching")
      );
      await afterLoaderTurn();
      view.rerender(tree("/issues/CORE-1/spec", ["first", "second"], true));
      await waitFor(() =>
        expect(client.getQueryState(["comment", "second"])?.fetchStatus).toBe("fetching")
      );
      await afterLoaderTurn();
      expect(reads, "a read the Spec tab holds").not.toHaveBeenCalled();
      view.rerender(tree("/issues/CORE-1/spec", ["first", "second"], false));
      await waitFor(() => expect(view.getByLabelText("second").textContent).toBe("second"));
      expect(reads.mock.calls).toEqual([[["/api/v2/comments/first", "/api/v2/comments/second"]]]);
    } finally {
      view.unmount();
      client.clear();
      reads.mockRestore();
    }
  });
}

test("the issue's reads go at once while any of its threads stays open, and a hold applies again once the last one closes", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = answerReads();
  const tree = (threads: number, records: readonly string[], held = true) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/threads">
        {Array.from({ length: threads }, (_, at) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: the threads differ only by their place.
          <ReadTogether interactive key={at} waiting={false}>
            {null}
          </ReadTogether>
        ))}
        <MarginReadTogether gathered>
          <Hold held={held} />
          {records.map((id) => (
            <Record id={id} key={id} />
          ))}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(2, []));
  try {
    view.rerender(tree(1, ["first"]));
    await waitFor(() => expect(view.getByLabelText("first").textContent).toBe("first"));
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/first"]]]);
    view.rerender(tree(0, ["first", "second"]));
    await waitFor(() =>
      expect(client.getQueryState(["comment", "second"])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads.mock.calls, "a read held once no thread is open").toEqual([
      [["/api/v2/comments/first"]],
    ]);
    view.rerender(tree(0, ["first", "second"], false));
    await waitFor(() => expect(view.getByLabelText("second").textContent).toBe("second"));
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/first"]], [["/api/v2/comments/second"]]]);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

test("an event's refetch of cached data goes through a reader's hold without releasing its wave", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["comment", "cached"], {
    comment: { ...comment, body: "before the event", id: "cached" },
    replies: [],
  });
  const reads = answerReads();
  const single = spyOn(api, "getComment");
  const tree = (held: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <Hold held={held} />
          <Record id="cached" />
          <Record id="initial" />
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(true));
  try {
    await waitFor(() =>
      expect(client.getQueryState(["comment", "initial"])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads).not.toHaveBeenCalled();
    await act(async () => {
      await client.invalidateQueries({ exact: true, queryKey: ["comment", "cached"] });
    });
    expect(view.getByLabelText("cached").textContent).toBe("cached");
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/cached"]]]);
    expect(view.getByLabelText("initial").textContent).toBe("waiting");
    view.rerender(tree(false));
    await waitFor(() => expect(view.getByLabelText("initial").textContent).toBe("initial"));
    expect(reads.mock.calls).toEqual([
      [["/api/v2/comments/cached"]],
      [["/api/v2/comments/initial"]],
    ]);
    expect(single).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
    single.mockRestore();
  }
});

const FACE_READ = "/api/v1/agents/ses-1/artifacts/face-png";

function faceBytes(number: number): string {
  return `/api/v2/artifacts/artifact-face/versions/${number}`;
}

function faceVersion(number: number): Version {
  return {
    authors: [],
    created_at: `2026-12-0${number}T00:00:00Z`,
    named: false,
    number,
    summary: null,
  };
}

function face(latest: number): ArtifactWithTrees {
  return {
    created_at: "2026-12-01T00:00:00Z",
    created_by: { id: "ses-1", kind: "session" },
    id: "artifact-face",
    issue_key: null,
    kind: "image",
    name: "face.png",
    primary: false,
    project: "",
    ref_key: "agent/ses-1/face-png",
    session_id: "ses-1",
    slug: "face-png",
    versions: Array.from({ length: latest }, (_, index) => faceVersion(index + 1)),
  };
}

test("a window focus reads an agent's picture again through the page's reads and draws its new version", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  let latest = 1;
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockImplementation(async () =>
    face(latest)
  );
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: { ...comment, body: "Seen it.", id: "c-1" },
    replies: [],
  });
  const reads = spyOn(api, "getReferenceReads");
  const view = render(
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={
              "See [it](dispatch://CORE-1/comment/c-1).\n\n![face.png](dispatch://agent/ses-1/artifact/face-png)"
            }
          />
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const body = within(view.container);
  try {
    expect(await body.findByRole("img", { name: "face.png" })).toHaveAttribute("src", faceBytes(1));
    await waitFor(() => expect(client.getQueryState(["comment", "c-1"])?.status).toBe("success"));
    const sent = reads.mock.calls.length;
    latest = 2;
    await focusPastStaleness(client);
    await waitFor(() =>
      expect(body.getByRole("img", { name: "face.png" })).toHaveAttribute("src", faceBytes(2))
    );
    expect(reads.mock.calls.slice(sent)).toEqual([[[FACE_READ]]]);
    expect(getAgentArtifact).toHaveBeenCalledTimes(2);
    expect(getComment).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    client.clear();
    restoreWindowFocus();
    getAgentArtifact.mockRestore();
    getComment.mockRestore();
    reads.mockRestore();
  }
});

function onPage(client: QueryClient, children: ReactNode) {
  return (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>{children}</MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
}

function renderOnPage(client: QueryClient, children: ReactNode) {
  return render(onPage(client, children));
}

const BUSY = { code: "DATABASE_BUSY", error: "the database is busy" };

function refuseFirstRead(
  refused: string,
  bodies: { readonly [read: string]: unknown },
  answered?: Promise<void>
) {
  let refusing = true;
  return spyOn(api, "getReferenceReads").mockImplementation(async (reads) => {
    if (answered !== undefined) await answered;
    return {
      items: reads.map((read) => {
        if (read === refused && refusing) {
          refusing = false;
          return { body: BUSY, read, status: 503 };
        }
        if (!Object.hasOwn(bodies, read)) {
          throw new Error(`the page read ${read}, which this row does not answer`);
        }
        return { body: bodies[read], read, status: 200 };
      }),
      limit: reads.length,
      offset: 0,
      total: reads.length,
    } as never;
  });
}

function askRead(ask: Ask, replies: readonly string[] = []): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: replies.map((body, index) => ({
      ...comment,
      anchor: null,
      ask_id: ask.id,
      body,
      id: `${ask.id}-reply-${index}`,
    })),
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

const Q2_ASK: Ask = {
  ...anchoredAsk,
  anchor: null,
  block_id: "q2",
  id: "ask-2",
  question: "Which way round?",
};
const Q2_REFERENCE = "dispatch://CORE-1/ask/ask-2";
const Q2_ASK_READ = "/api/v2/asks/ask-2?include=thread";

const COMMENT_MAP_READ = "/api/v1/references/questions?id=c-1&kind=comment";
const DOCUMENT_MAP_READ = "/api/v1/references/questions?id=doc-d&kind=artifact";

const Q2_MAP: ReferenceQuestions = {
  document: "doc-d",
  questions: [{ ask: Q2_ASK.id, block_id: "q2", reference: Q2_REFERENCE }],
};

const Q2_BODIES = {
  [COMMENT_MAP_READ]: Q2_MAP,
  [DOCUMENT_MAP_READ]: Q2_MAP,
  [Q2_ASK_READ]: askAnswer(askRead(Q2_ASK)),
};

test("a question map whose read failed is read again on a window focus through the page's reads and links its #id", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const source: TextSource = { document: undefined, id: "c-1", issue: "CORE-1", kind: "comment" };
  const mapKey = ["references", "questions", "comment", "c-1"];
  const reads = refuseFirstRead(COMMENT_MAP_READ, Q2_BODIES);
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions");
  const getAsk = spyOn(api, "getAsk");
  const view = renderOnPage(
    client,
    <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2." source={source} />
  );
  const body = within(view.container);
  try {
    await waitFor(() => expect(client.getQueryState(mapKey)?.status).toBe("error"));
    expect(reads.mock.calls).toEqual([[[COMMENT_MAP_READ]]]);
    expect(getReferenceQuestions).not.toHaveBeenCalled();
    expect(client.getQueryState(mapKey)?.error).toMatchObject({ status: 503 });
    await waitFor(() => expect(view.container).toHaveTextContent("Holding on #q2."));
    expect(body.queryByRole("link")).toBeNull();
    const sent = reads.mock.calls.length;
    await focusPastStaleness(client);
    await waitFor(() => {
      const link = body.getByRole("link");
      expect(link).toHaveAttribute("data-dispatch-ref", Q2_REFERENCE);
      expect(link).toHaveTextContent(Q2_ASK.question);
    });
    expect(reads.mock.calls[sent]).toEqual([[COMMENT_MAP_READ]]);
    expect(getReferenceQuestions).not.toHaveBeenCalled();
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    restoreWindowFocus();
    reads.mockRestore();
    getReferenceQuestions.mockRestore();
    getAsk.mockRestore();
  }
});

function Thread({ ask }: { ask: Ask }): ReactNode {
  const thread = useAskThreadRead({ ask, getAskThread });
  return (
    <output aria-label={ask.id}>
      {thread.data?.replies?.map((reply) => reply.body).join(" | ") ?? "unread"}
    </output>
  );
}

test("a margin ask's thread whose read failed is read again on a window focus through the page's reads and draws its replies", async () => {
  const client = appClient();
  const card: Ask = { ...anchoredAsk, id: "ask-card" };
  const cardRead = "/api/v2/asks/ask-card?include=thread";
  const replies = ["First reply on the card.", "Second reply on the card."];
  const reads = refuseFirstRead(cardRead, { [cardRead]: askAnswer(askRead(card, replies)) });
  const getAsk = spyOn(api, "getAsk");
  const view = renderOnPage(client, <Thread ask={card} />);
  try {
    await waitFor(() =>
      expect(client.getQueryState(["ask-thread", card.id])?.status).toBe("error")
    );
    expect(client.getQueryState(["ask-thread", card.id])?.error).toMatchObject({ status: 503 });
    expect(reads.mock.calls).toEqual([[[cardRead]]]);
    expect(view.getByLabelText(card.id).textContent).toBe("unread");
    const sent = reads.mock.calls.length;
    await focusPastStaleness(client);
    await waitFor(() => expect(view.getByLabelText(card.id).textContent).toBe(replies.join(" | ")));
    expect(reads.mock.calls.slice(sent)).toEqual([[[cardRead]]]);
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    restoreWindowFocus();
    reads.mockRestore();
    getAsk.mockRestore();
  }
});

test("the ask a #id names, whose read failed, is read again on a window focus through the page's reads and titles its link", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const source: TextSource = { document: "doc-d", id: "ask-1", issue: "CORE-1", kind: "ask" };
  const reads = refuseFirstRead(Q2_ASK_READ, Q2_BODIES);
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions");
  const getAsk = spyOn(api, "getAsk");
  const view = renderOnPage(
    client,
    <MarkdownBody taskComments={WHOLE_TEXT} markdown="Or as #q2 says." source={source} />
  );
  const body = within(view.container);
  try {
    await waitFor(() => expect(client.getQueryState(["ask", Q2_ASK.id])?.status).toBe("error"));
    expect(client.getQueryState(["ask", Q2_ASK.id])?.error).toMatchObject({ status: 503 });
    expect(reads.mock.calls).toEqual([[[DOCUMENT_MAP_READ]], [[Q2_ASK_READ]]]);
    expect(body.getByRole("link").textContent).toBe("#q2");
    const sent = reads.mock.calls.length;
    await focusPastStaleness(client);
    await waitFor(() => expect(body.getByRole("link").textContent).toBe(Q2_ASK.question));
    expect(reads.mock.calls.slice(sent)).toEqual([[[Q2_ASK_READ]]]);
    expect(getAsk).not.toHaveBeenCalled();
    expect(getReferenceQuestions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    restoreWindowFocus();
    reads.mockRestore();
    getReferenceQuestions.mockRestore();
    getAsk.mockRestore();
  }
});

test("an ask read among the page's reads and the same ask read alone put one value in the cache", async () => {
  const read = askRead(Q2_ASK, ["A reply."]);
  const alone: string[] = [];
  const gathered: string[] = [];
  answerRequests(
    http.get("/api/v2/asks/:id", ({ request }) => {
      const { pathname, search } = new URL(request.url);
      alone.push(`${pathname}${search}`);
      return Response.json(askAnswer(read));
    })
  );
  const together = new ReadsTogether(async (paths) => {
    gathered.push(...paths);
    return {
      items: paths.map((path) => ({ body: { ...askAnswer(read) }, read: path, status: 200 })),
    };
  });
  together.open();
  const query = askQuery(Q2_ASK.id);
  const clients = { alone: appClient(), gathered: appClient() };
  await clients.alone.fetchQuery(query);
  await clients.gathered.fetchQuery(readTogetherOptions(query, together));
  expect({ alone, gathered }).toEqual({ alone: [Q2_ASK_READ], gathered: [Q2_ASK_READ] });
  expect(clients.alone.getQueryData<AskRead>(query.queryKey)).toStrictEqual(read);
  expect(clients.gathered.getQueryData<AskRead>(query.queryKey)).toStrictEqual(read);
});

const RELAY: ArchitectureComponentRead = {
  dependencies: [],
  depends_on: [],
  done: 0,
  external: false,
  id: "relay",
  issues: [],
  own_done: 0,
  own_total: 0,
  parent: null,
  paths: [],
  prose: "",
  prose_tree: displayTree(""),
  source: "acme/widgets",
  title: "The relay",
  total: 0,
};

test("a component's link reads its project's architecture alone, while the page still holds its reads, and not again on a window focus", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const sent: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/:project/architecture", ({ request }) => {
      sent.push(new URL(request.url).pathname);
      return Response.json(architectureTree({ components: [RELAY] }));
    })
  );
  const reads = answerReads();
  const tree = (held: boolean) => (
    <>
      <Hold held={held} />
      <Record id="held-comment" />
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="See dispatch://CORE/component/relay." />
    </>
  );
  const view = renderOnPage(client, tree(true));
  try {
    await waitFor(() => expect(view.getByRole("link")).toHaveTextContent("The relay"));
    expect(reads).not.toHaveBeenCalled();
    expect(view.getByLabelText("held-comment")).toHaveTextContent("waiting");
    await focusPastStaleness(client);
    await afterLoaderTurn();
    expect(sent).toEqual(["/api/v2/projects/CORE/architecture"]);
    view.rerender(onPage(client, tree(false)));
    await waitFor(() =>
      expect(view.getByLabelText("held-comment")).toHaveTextContent("held-comment")
    );
    expect(reads.mock.calls).toEqual([[["/api/v2/comments/held-comment"]]]);
  } finally {
    view.unmount();
    client.clear();
    restoreWindowFocus();
    reads.mockRestore();
  }
});

const LATE_COMMENT = "c-late";
const LATE_READ = `/api/v2/comments/${LATE_COMMENT}`;

const HELD_ISSUE_SUMMARY_READ = "/api/v1/issues/CORE-3/summary";
const LATE_ISSUE_SUMMARY_READ = "/api/v1/issues/CORE-2/summary";

function bareIssueSummary(key: string, title: string): IssueReferenceSummary {
  return { documents: [], key, project: "CORE", status: "in_progress", title };
}

test("pinned spec block links share the page's opening reads and retry only a failed slug summary on focus", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const pins = [
    {
      current: "Ship it on Monday.",
      id: "11111111-1111-4111-8111-111111111111",
      key: "CORE-1",
      pinned: "Ship it on Friday.",
      slug: "design-md",
      version: 2,
    },
    {
      current: "Launch in spring.",
      id: "22222222-2222-4222-8222-222222222222",
      key: "CORE-2",
      pinned: "Launch in winter.",
      slug: "launch-plan",
      version: 3,
    },
  ].map((pin) => {
    const live = `dispatch://${pin.key}/spec#b-${pin.id}`;
    const reference = `${live}@v${pin.version}`;
    const summary: IssueReferenceSummary = {
      ...bareIssueSummary(pin.key, `The work of ${pin.key}`),
      documents: [
        {
          id: `spec-${pin.key}`,
          kind: "doc",
          latest_version: pin.version + 1,
          name: pin.slug,
          primary: true,
          slug: pin.slug,
        },
      ],
    };
    const graph: ReferenceNode = {
      node: graphNode({
        block_id: pin.id,
        changed_version: pin.version + 1,
        document: `dispatch://${pin.key}/spec`,
        id: `${pin.key}/spec#${pin.id}`,
        issue_key: pin.key,
        kind: "block",
        pin: { ref: reference, state: "changed", text: pin.pinned, version: pin.version },
        project: "CORE",
        ref: live,
        text: pin.current,
      }),
    };
    return {
      ...pin,
      graph,
      graphRead: `/api/v2/references?${new URLSearchParams({ to: reference, limit: "1" })}`,
      reference,
      summary,
      summaryRead: issueSummaryRead(pin.key),
    };
  });
  const marginId = "beside-pinned-specs";
  const marginRead = `/api/v2/comments/${marginId}`;
  const marginBody = {
    comment: { ...comment, body: "Beside the specs.", id: marginId },
    replies: [],
  };
  const bodies: { [read: string]: unknown } = { [marginRead]: commentAnswer(marginBody) };
  for (const pin of pins) {
    bodies[pin.graphRead] = referencePage(pin.graph.node);
    bodies[pin.summaryRead] = pin.summary;
  }
  const refused = issueSummaryRead("CORE-1");
  const answered = Promise.withResolvers<void>();
  const reads = refuseFirstRead(refused, bodies, answered.promise);
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => {
    const pin = pins.find((candidate) => candidate.key === key);
    if (pin === undefined) throw new Error(`this row has no summary for ${key}`);
    return pin.summary;
  });
  const getReferenceNode = spyOn(api, "getReferenceNode").mockImplementation(async (reference) => {
    const pin = pins.find((candidate) => candidate.reference === reference);
    if (pin === undefined) throw new Error(`this row has no block for ${reference}`);
    return pin.graph;
  });
  const getComment = spyOn(api, "getComment").mockResolvedValue(marginBody);
  const tree = (loading: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        {loading ? <LoadingDocument /> : null}
        <MarginReadTogether gathered>
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={`See ${pins.map((pin) => pin.reference).join(" and ")}.`}
          />
          <Record id={marginId} />
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(true));
  const link = (reference: string) =>
    view.container.querySelector(`a[data-dispatch-ref="${reference}"]`);
  try {
    await waitFor(() => {
      for (const pin of pins) {
        expect(client.getQueryState(["references", "to", pin.reference, "node"])?.fetchStatus).toBe(
          "fetching"
        );
        expect(link(pin.reference)).not.toBeNull();
      }
      expect(client.getQueryState(["comment", marginId])?.fetchStatus).toBe("fetching");
    });
    await afterLoaderTurn();
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(reads).not.toHaveBeenCalled();
    for (const pin of pins) {
      expect(link(pin.reference)).toHaveAttribute("href", `/issues/${pin.key}/spec#b-${pin.id}`);
    }
    expect(view.getByLabelText(marginId)).toHaveTextContent("waiting");

    view.rerender(tree(false));
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    const opening = [marginRead, ...pins.flatMap((pin) => [pin.graphRead, pin.summaryRead])];
    expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([[...opening].sort()]);
    expect(getIssueSummary).not.toHaveBeenCalled();
    for (const pin of pins) {
      expect(link(pin.reference)).toHaveAttribute("href", `/issues/${pin.key}/spec#b-${pin.id}`);
    }

    await act(async () => answered.resolve());
    await waitFor(() => {
      expect(client.getQueryState(["issue-summary", "CORE-1"])?.status).toBe("error");
      for (const pin of pins) {
        expect(link(pin.reference)?.textContent).toBe(pin.pinned);
        expect(link(pin.reference)).toHaveAttribute(
          "href",
          pin.summaryRead === refused
            ? `/issues/${pin.key}/spec#b-${pin.id}`
            : `/issues/${pin.key}/artifacts/${pin.slug}?v=${pin.version}#b-${pin.id}`
        );
      }
      expect(view.getByLabelText(marginId)).toHaveTextContent("Beside the specs.");
    });
    expect(client.getQueryState(["issue-summary", "CORE-1"])?.error).toMatchObject({ status: 503 });
    const sent = reads.mock.calls.length;
    await focusPastStaleness(client);
    await waitFor(() => {
      for (const pin of pins) {
        expect(link(pin.reference)?.textContent).toBe(pin.pinned);
        expect(link(pin.reference)).toHaveAttribute(
          "href",
          `/issues/${pin.key}/artifacts/${pin.slug}?v=${pin.version}#b-${pin.id}`
        );
      }
    });
    await afterLoaderTurn();
    expect(reads.mock.calls.slice(sent)).toEqual([[[refused]]]);
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(getReferenceNode).not.toHaveBeenCalled();
    expect(getComment).not.toHaveBeenCalled();
    expect(view.getByLabelText(marginId)).toHaveTextContent("Beside the specs.");
  } finally {
    view.unmount();
    client.clear();
    await act(async () => answered.resolve());
    await afterLoaderTurn();
    restoreWindowFocus();
    reads.mockRestore();
    getIssueSummary.mockRestore();
    getReferenceNode.mockRestore();
    getComment.mockRestore();
  }
});

function renderWhileMapIsOut(client: QueryClient) {
  const source: TextSource = { document: undefined, id: "c-1", issue: "CORE-1", kind: "comment" };
  const bodies: { readonly [read: string]: unknown } = {
    ...Q2_BODIES,
    [HELD_ISSUE_SUMMARY_READ]: bareIssueSummary("CORE-3", "The work, renamed"),
    [LATE_ISSUE_SUMMARY_READ]: bareIssueSummary("CORE-2", "The later work"),
    [LATE_READ]: { ...comment, body: "A late comment.", id: LATE_COMMENT, replies: [] },
  };
  const { promise: mapAnswered, resolve: answerTheMap } = Promise.withResolvers<void>();
  const reads = spyOn(api, "getReferenceReads").mockImplementation(async (paths) => {
    if (paths.includes(COMMENT_MAP_READ)) await mapAnswered;
    return {
      items: paths.map((read) => ({ body: bodies[read], read, status: 200 })),
      limit: paths.length,
      offset: 0,
      total: paths.length,
    } as never;
  });
  const tree = (extra: ReactNode) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2." source={source} />
          {extra}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(null));
  return {
    answerTheMap,
    reads,
    rerender: (extra: ReactNode) => view.rerender(tree(extra)),
    view,
  };
}

async function waitForTheMapsWave(view: RenderResult): Promise<void> {
  await waitFor(() =>
    expect(
      view.container.querySelector(`a[data-dispatch-ref="${Q2_REFERENCE}"]`)?.textContent
    ).toBe(Q2_ASK.question)
  );
  await waitFor(() =>
    expect(view.getByLabelText(LATE_COMMENT).textContent).toBe("A late comment.")
  );
}

test("an issue a body names while a question map is out is read in the one last request with the ask the map names", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const page = renderWhileMapIsOut(client);
  try {
    await waitFor(() => expect(page.reads.mock.calls).toEqual([[[COMMENT_MAP_READ]]]));
    page.rerender(
      <>
        <Record id={LATE_COMMENT} />
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="And to dispatch://CORE-2." />
      </>
    );
    await waitFor(() =>
      expect(client.getQueryState(["issue-summary", "CORE-2"])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(page.reads).toHaveBeenCalledTimes(1);
    page.answerTheMap();
    await waitForTheMapsWave(page.view);
    expect(page.reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
      [COMMENT_MAP_READ],
      [DOCUMENT_MAP_READ, LATE_ISSUE_SUMMARY_READ, LATE_READ, Q2_ASK_READ].sort(),
    ]);
  } finally {
    page.view.unmount();
    client.clear();
    page.reads.mockRestore();
  }
});

test("an event's refresh of an issue's summary goes alone while a question map is out, and the held reads wait for the map", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  client.setQueryData(["issue-summary", "CORE-3"], bareIssueSummary("CORE-3", "The work"));
  const renamed = {
    actor: { id: "bob", kind: "user" },
    created_at: "2026-12-12T00:00:00Z",
    id: 30,
    issue_key: "CORE-3",
    notify: true,
    payload: { key: "CORE-3" },
    project: "CORE",
    seq: 30,
    type: "issue.updated",
  } as unknown as DispatchEvent;
  const page = renderWhileMapIsOut(client);
  try {
    await waitFor(() => expect(page.reads.mock.calls).toEqual([[[COMMENT_MAP_READ]]]));
    page.rerender(
      <>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="Tied to dispatch://CORE-3." />
        <Record id={LATE_COMMENT} />
      </>
    );
    await waitFor(() =>
      expect(client.getQueryState(["comment", LATE_COMMENT])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(page.reads).toHaveBeenCalledTimes(1);
    act(() => {
      refreshQueries(client, eventRefreshTargets(renamed, "alice"));
    });
    await waitFor(() =>
      expect(client.getQueryData<IssueReferenceSummary>(["issue-summary", "CORE-3"])?.title).toBe(
        "The work, renamed"
      )
    );
    expect(page.reads.mock.calls[1]).toEqual([[HELD_ISSUE_SUMMARY_READ]]);
    await afterLoaderTurn();
    expect(page.reads).toHaveBeenCalledTimes(2);
    page.answerTheMap();
    await waitForTheMapsWave(page.view);
    expect(page.reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
      [COMMENT_MAP_READ],
      [HELD_ISSUE_SUMMARY_READ],
      [DOCUMENT_MAP_READ, LATE_READ, Q2_ASK_READ].sort(),
    ]);
  } finally {
    page.view.unmount();
    client.clear();
    page.reads.mockRestore();
  }
});

const SHORTENED = "dispatch://CORE-1/comment/5e6f7a8b";
const SHORTENED_WHOLE = "5e6f7a8b-0000-4000-8000-000000000009";
const SHORTENED_READ = `/api/v2/comments/${SHORTENED_WHOLE}`;

test("a read made while a text's shortened id is out waits, and goes in one request with the record its graph read names", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const graphRead = Promise.withResolvers<ReferenceNode>();
  const getReferenceNode = spyOn(api, "getReferenceNode").mockImplementation((reference) =>
    reference === SHORTENED
      ? graphRead.promise
      : Promise.reject(
          new Error(`the page read the graph of ${reference}, which this row does not answer`)
        )
  );
  const reads = spyOn(api, "getReferenceReads").mockImplementation(
    async (paths) =>
      ({
        items: paths.map((read) => {
          const id = read.slice(read.lastIndexOf("/") + 1);
          return {
            body: { ...comment, body: id, id, replies: [] },
            read,
            status: 200,
          };
        }),
        limit: paths.length,
        offset: 0,
        total: paths.length,
      }) as never
  );
  const tree = (late: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={`See ${SHORTENED}.`} />
          {late ? <Record id={LATE_COMMENT} /> : null}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(false));
  try {
    await waitFor(() =>
      expect(getReferenceNode.mock.calls.map(([reference]) => reference)).toEqual([SHORTENED])
    );
    view.rerender(tree(true));
    await waitFor(() =>
      expect(client.getQueryState(["comment", LATE_COMMENT])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads).not.toHaveBeenCalled();
    await act(async () => {
      graphRead.resolve({
        node: graphNode({
          id: SHORTENED_WHOLE,
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${SHORTENED_WHOLE}`,
        }),
      });
    });
    await waitFor(() => expect(reads).toHaveBeenCalled());
    expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
      [LATE_READ, SHORTENED_READ].sort(),
    ]);
    await waitFor(() =>
      expect(client.getQueryState(["comment", SHORTENED_WHOLE])?.status).toBe("success")
    );
    await waitFor(() => expect(view.getByLabelText(LATE_COMMENT).textContent).toBe(LATE_COMMENT));
    expect(reads).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    client.clear();
    getReferenceNode.mockRestore();
    reads.mockRestore();
  }
});

const DELETE_MARK = {
  deleted_at: "2026-11-13T12:00:00Z",
  deleted_by: { id: "bob", kind: "user" },
} as const;

interface DeletedDocument {
  readonly address: string;
  readonly id: string;
  readonly issue: string | null;
  readonly name: string;
  readonly slug: string;
}

const LAUNCH_NOTES: DeletedDocument = {
  address: "dispatch://CORE-1/artifact/launch-notes",
  id: "doc-launch",
  issue: "CORE-1",
  name: "Launch notes",
  slug: "launch-notes",
};
const DRAFT_PLAN: DeletedDocument = {
  address: "dispatch://CORE-2/artifact/draft-plan",
  id: "doc-draft",
  issue: "CORE-2",
  name: "Draft plan",
  slug: "draft-plan",
};
const DESIGN_NOTES: DeletedDocument = {
  address: "dispatch://CORE/artifact/design-notes",
  id: "doc-design",
  issue: null,
  name: "Design notes",
  slug: "design-notes",
};
const DELETED_DOCUMENTS = [LAUNCH_NOTES, DRAFT_PLAN, DESIGN_NOTES];

function issueSummaryRead(key: string): string {
  return `/api/v1/issues/${key}/summary`;
}

function documentSummaryRead(slug: string): string {
  return `/api/v1/projects/CORE/artifacts/${slug}/summary`;
}

function namesRead(address: string): string {
  return `/api/v1/reference-targets?${new URLSearchParams({ ref: address })}`;
}

const LEAD_COMMENT = "c-lead";
const LEAD_READ = `/api/v2/comments/${LEAD_COMMENT}`;

function namesTarget(document: DeletedDocument, restored: boolean) {
  return {
    ...(restored ? {} : DELETE_MARK),
    gone: false,
    kind: "artifact",
    name: document.name,
    ref: document.address,
  };
}

function deletedDocumentsMember(
  read: string,
  restored: boolean
): { readonly body: unknown; readonly status: number } {
  for (const key of ["CORE-1", "CORE-2"]) {
    if (read !== issueSummaryRead(key)) continue;
    const listed = restored ? DELETED_DOCUMENTS.filter((document) => document.issue === key) : [];
    const summary: IssueReferenceSummary = {
      documents: listed.map(({ id, name, slug }) => ({
        id,
        kind: "doc",
        latest_version: 1,
        name,
        primary: false,
        slug,
      })),
      key,
      project: "CORE",
      status: "in_progress",
      title: `The work of ${key}`,
    };
    return { body: summary, status: 200 };
  }
  if (read === documentSummaryRead(DESIGN_NOTES.slug)) {
    const summary: DocumentReferenceSummary = {
      id: DESIGN_NOTES.id,
      kind: "doc",
      latest_version: 1,
      name: DESIGN_NOTES.name,
      project: "CORE",
      slug: DESIGN_NOTES.slug,
    };
    return restored
      ? { body: summary, status: 200 }
      : {
          body: {
            code: "ARTIFACT_DELETED",
            error: "artifact design-notes (Design notes) was deleted by user bob",
          },
          status: 410,
        };
  }
  const named = DELETED_DOCUMENTS.find((document) => read === namesRead(document.address));
  if (named !== undefined) {
    return { body: { targets: [namesTarget(named, restored)] }, status: 200 };
  }
  if (read === LEAD_READ) {
    return {
      body: { ...comment, body: "Read these first.", id: LEAD_COMMENT, replies: [] },
      status: 200,
    };
  }
  throw new Error(`the page read ${read}, which this row does not answer`);
}

function restoreOf(document: DeletedDocument, seq: number): DispatchEvent {
  return {
    actor: { id: "ses-other", kind: "session" },
    artifact_id: document.id,
    created_at: "2026-12-12T00:00:00Z",
    id: seq,
    issue_key: document.issue,
    notify: true,
    payload: { artifact: { id: document.id, name: document.name, slug: document.slug } },
    project: "CORE",
    seq,
    type: "artifact.restored",
  } as unknown as DispatchEvent;
}

test("the names reads of a page's deleted documents go in one request, though their summaries answer in two", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  let restored = false;
  const leadAnswered = Promise.withResolvers<void>();
  const lateAnswered = Promise.withResolvers<void>();
  const reads = spyOn(api, "getReferenceReads").mockImplementation(async (paths) => {
    if (paths.includes(issueSummaryRead("CORE-1"))) await leadAnswered.promise;
    if (paths.includes(issueSummaryRead("CORE-2"))) await lateAnswered.promise;
    return {
      items: paths.map((read) => ({ ...deletedDocumentsMember(read, restored), read })),
      limit: paths.length,
      offset: 0,
      total: paths.length,
    } as never;
  });
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation(
    async (refs) =>
      ({
        targets: refs.map((ref) => {
          const named = DELETED_DOCUMENTS.find((document) => document.address === ref);
          if (named === undefined) {
            throw new Error(`the page named ${ref}, which this row does not answer`);
          }
          return namesTarget(named, restored);
        }),
      }) as never
  );
  const tree = (late: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={`See ${LAUNCH_NOTES.address}, ${DESIGN_NOTES.address} and dispatch://CORE-1/comment/${LEAD_COMMENT}.`}
          />
          {late ? (
            <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Then ${DRAFT_PLAN.address}.`} />
          ) : null}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(false));
  const link = (document: DeletedDocument) =>
    view.container.querySelector(`a[data-dispatch-ref="${document.address}"]`);
  const firstSummaries = [issueSummaryRead("CORE-1"), documentSummaryRead(DESIGN_NOTES.slug)];
  try {
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    const [lead = []] = reads.mock.calls[0] ?? [];
    expect(lead.slice(0, 2).sort()).toEqual([...firstSummaries].sort());
    expect(lead.slice(2)).toEqual([LEAD_READ]);
    view.rerender(tree(true));
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(2));
    expect(reads.mock.calls[1]).toEqual([[issueSummaryRead("CORE-2")]]);
    await act(async () => leadAnswered.resolve());
    await waitFor(() => {
      for (const document of [LAUNCH_NOTES, DESIGN_NOTES]) {
        expect(
          client.getQueryState(referenceTargetsQuery([document.address]).queryKey)
        ).toBeDefined();
      }
    });
    await afterLoaderTurn();
    await act(async () => lateAnswered.resolve());
    await waitFor(() => {
      for (const document of DELETED_DOCUMENTS) {
        expect(link(document)?.textContent).toBe("Deleted by bob");
        expect(link(document)?.querySelector("[data-post-deleted]")).not.toBeNull();
      }
    });
    expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
      [...firstSummaries, LEAD_READ].sort(),
      [issueSummaryRead("CORE-2")],
      DELETED_DOCUMENTS.map((document) => namesRead(document.address)).sort(),
    ]);
    expect(getReferenceTargets).not.toHaveBeenCalled();

    setSystemTime(new Date(Date.now() + MIN_REFETCH_INTERVAL_MS));
    restored = true;
    const sent = reads.mock.calls.length;
    act(() => {
      DELETED_DOCUMENTS.forEach((document, index) => {
        refreshQueries(client, eventRefreshTargets(restoreOf(document, 40 + index), "alice"));
      });
    });
    await waitFor(() => {
      for (const document of DELETED_DOCUMENTS) {
        expect(link(document)).toHaveTextContent(document.name);
      }
      expect(view.container.querySelector("[data-post-deleted]")).toBeNull();
    });
    const refreshes = reads.mock.calls.slice(sent).map(([paths]) => paths);
    expect(refreshes).toHaveLength(1);
    expect(refreshes[0]).toEqual(
      expect.arrayContaining(DELETED_DOCUMENTS.map((document) => namesRead(document.address)))
    );
    expect(getReferenceTargets).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    setSystemTime();
    reads.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

const UNKNOWN_ISSUE_DOCUMENT = "dispatch://CORE-9/artifact/plan";
const BUSY_DOCUMENT = "dispatch://CORE/artifact/runbook";

test("a document link whose summary fails holds the page's reads no longer, and a read made meanwhile goes", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const summaries = [issueSummaryRead("CORE-9"), documentSummaryRead("runbook")];
  const members: { readonly [read: string]: { readonly body: unknown; readonly status: number } } =
    {
      [issueSummaryRead("CORE-9")]: {
        body: { code: "NOT_FOUND", error: "no issue CORE-9" },
        status: 404,
      },
      [documentSummaryRead("runbook")]: { body: BUSY, status: 503 },
      [LATE_READ]: {
        body: { ...comment, body: "A late comment.", id: LATE_COMMENT, replies: [] },
        status: 200,
      },
    };
  const summariesAnswered = Promise.withResolvers<void>();
  const reads = spyOn(api, "getReferenceReads").mockImplementation(async (paths) => {
    if (paths.includes(issueSummaryRead("CORE-9"))) await summariesAnswered.promise;
    return {
      items: paths.map((read) => {
        const member = members[read];
        if (member === undefined) {
          throw new Error(`the page read ${read}, which this row does not answer`);
        }
        return { ...member, read };
      }),
      limit: paths.length,
      offset: 0,
      total: paths.length,
    } as never;
  });
  const tree = (late: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={`See ${UNKNOWN_ISSUE_DOCUMENT} and ${BUSY_DOCUMENT}.`}
          />
          {late ? <Record id={LATE_COMMENT} /> : null}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(false));
  try {
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    view.rerender(tree(true));
    await waitFor(() =>
      expect(client.getQueryState(["comment", LATE_COMMENT])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads).toHaveBeenCalledTimes(1);
    await act(async () => summariesAnswered.resolve());
    await waitFor(() =>
      expect(view.getByLabelText(LATE_COMMENT).textContent).toBe("A late comment.")
    );
    expect(client.getQueryState(["issue-summary", "CORE-9"])?.error).toMatchObject({
      status: 404,
    });
    expect(client.getQueryState(["doc-summary", "CORE", "runbook"])?.error).toMatchObject({
      status: 503,
    });
    expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
      [...summaries].sort(),
      [LATE_READ],
    ]);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

function AskRecord({ id, label }: { id: string; label: string }): ReactNode {
  const read = useReferenceQuery(askQuery(id));
  return <output aria-label={label}>{read?.data?.ask.question ?? "waiting"}</output>;
}

function BareAskRecord({ id }: { id: string }): ReactNode {
  useQuery({ queryFn: () => api.getAsk(id), queryKey: ["ask", id] });
  return null;
}

function sharedAskPage(client: QueryClient, late: ReactNode) {
  return (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/conversation">
        <MarginReadTogether gathered>
          <AskRecord id={Q2_ASK.id} label="card" />
        </MarginReadTogether>
        {late}
      </PageReadTogether>
    </QueryClientProvider>
  );
}

async function gatheredRetry(late: ReactNode, wroteLast: (query: Query) => void): Promise<void> {
  jest.useFakeTimers();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: 1, retryDelay: 300 } },
  });
  const key = ["ask", Q2_ASK.id];
  const reads = refuseFirstRead(Q2_ASK_READ, { [Q2_ASK_READ]: askAnswer(askRead(Q2_ASK)) });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead(Q2_ASK));
  const view = render(sharedAskPage(client, late));
  try {
    await waitFor(() => expect(client.getQueryState(key)?.fetchFailureCount).toBe(1));
    const query = client.getQueryCache().find({ queryKey: key });
    if (query === undefined) throw new Error("the card's read made no query");
    wroteLast(query);
    await waitFor(() => expect(view.getByLabelText("card").textContent).toBe(Q2_ASK.question));
    expect(reads.mock.calls).toEqual([[[Q2_ASK_READ]], [[Q2_ASK_READ]]]);
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    realClock();
    await afterLoaderTurn();
    reads.mockRestore();
    getAsk.mockRestore();
  }
}

test("a gathered read's retry after its read of several fails goes through the page's reads, whoever rendered last", async () => {
  await gatheredRetry(
    <ReferenceReadsHeld.Provider value={true}>
      <AskRecord id={Q2_ASK.id} label="conversation" />
    </ReferenceReadsHeld.Provider>,
    (query) => expect(query.options).not.toHaveProperty("staleTime")
  );
});

test("a gathered read's retry goes through the page's reads after a reader that names no single read wrote the query's options", async () => {
  await gatheredRetry(<BareAskRecord id={Q2_ASK.id} />, (query) =>
    expect(query.meta).toBeUndefined()
  );
});

test("the Conversation's own fetch keeps its single read for its retry, whoever rendered last", async () => {
  jest.useFakeTimers();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: 1, retryDelay: 300 } },
  });
  const key = ["ask", Q2_ASK.id];
  const reads = spyOn(api, "getReferenceReads");
  const getAsk = spyOn(api, "getAsk")
    .mockRejectedValueOnce(new Error("refused"))
    .mockResolvedValue(askRead(Q2_ASK));
  const view = render(
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/conversation">
        <AskRecord id={Q2_ASK.id} label="conversation" />
        <MarginReadTogether gathered>
          <AskRecord id={Q2_ASK.id} label="card" />
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(client.getQueryState(key)?.fetchFailureCount).toBe(1));
    expect(client.getQueryCache().find({ queryKey: key })?.options).toHaveProperty("staleTime");
    await waitFor(() =>
      expect(view.getByLabelText("conversation").textContent).toBe(Q2_ASK.question)
    );
    await tick(0);
    expect(getAsk.mock.calls).toEqual([[Q2_ASK.id], [Q2_ASK.id]]);
    expect(reads).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    realClock();
    await afterLoaderTurn();
    reads.mockRestore();
    getAsk.mockRestore();
  }
});

test("the Conversation's own fetch of an ask a card gathers reads it alone after the card's read fails", async () => {
  const client = appClient();
  const key = ["ask", Q2_ASK.id];
  const reads = refuseFirstRead(Q2_ASK_READ, { [Q2_ASK_READ]: askAnswer(askRead(Q2_ASK)) });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead(Q2_ASK));
  const conversation = (held: boolean) => (
    <ReferenceReadsHeld.Provider value={held}>
      <AskRecord id={Q2_ASK.id} label="conversation" />
    </ReferenceReadsHeld.Provider>
  );
  const view = render(sharedAskPage(client, conversation(true)));
  try {
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe("error"));
    expect(reads.mock.calls).toEqual([[[Q2_ASK_READ]]]);
    view.rerender(sharedAskPage(client, conversation(false)));
    await waitFor(() =>
      expect(view.getByLabelText("conversation").textContent).toBe(Q2_ASK.question)
    );
    await afterLoaderTurn();
    expect(getAsk.mock.calls).toEqual([[Q2_ASK.id]]);
    expect(reads.mock.calls).toEqual([[[Q2_ASK_READ]]]);
  } finally {
    view.unmount();
    client.clear();
    await afterLoaderTurn();
    reads.mockRestore();
    getAsk.mockRestore();
  }
});
