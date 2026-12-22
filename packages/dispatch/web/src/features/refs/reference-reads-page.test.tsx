import { expect, setSystemTime, spyOn, test } from "bun:test";
import { type Query, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import { type ReactNode, StrictMode } from "react";

import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { referenceTargetsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  ownQuery,
  type QueryOwner,
  refreshQueries,
} from "../../api/query-refresh";
import type {
  ArtifactWithTrees,
  Ask,
  AskRead,
  DispatchEvent,
  DocumentReferenceSummary,
  GraphReferences,
  IssueReferenceSummary,
  ReferenceQuestions,
  Version,
} from "../../api/types";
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
import { ReferenceReadsHeld } from "./reference-reads-held";
import {
  MarginReadTogether,
  PageReadTogether,
  ReadTogether,
  useHoldReadsTogether,
  usePageReadsPending,
} from "./reference-reads-together";
import { askQuery, commentQuery, useReferenceQuery } from "./reference-target";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

/** A record read by a link, with its result exposed without another renderer or any reads. */
function Record({ id }: { id: string }): ReactNode {
  const read = useReferenceQuery(commentQuery(id));
  return <output aria-label={id}>{read?.data?.comment.body ?? "waiting"}</output>;
}

/** A loading page that has not mounted its document view yet. */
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
            body: { comment: { ...comment, body: id, id }, replies: [] },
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

/** One task after the loader could have flushed: a negative assertion that a pause, a hold or
 *  a window focus sent nothing, or cleanup draining a closing loader before restoring its stub.
 *  It is not a delay that decides when a fact must arrive. */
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
      expect(reads.mock.calls).toEqual([[["/api/v1/comments/margin-comment"]]]);
    } finally {
      view.unmount();
      client.clear();
      reads.mockRestore();
    }
  });
}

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
    expect(reads.mock.calls).toEqual([[["/api/v1/comments/no-document"]]]);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

// A margin card keeps its body when its ask moves from decided to Needs you (`MarginAskCard`), so
// the body starts gathering its reads with no new paint. Its links are drawn already, so it holds
// the page's last request no longer, and a read mounted after it goes.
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
    expect(reads.mock.calls).toEqual([[["/api/v1/comments/after-margin-move"]]]);
  } finally {
    view.unmount();
    client.clear();
    await afterLoaderTurn();
    reads.mockRestore();
  }
});

// A page that gathers its reads keeps each record it reads fresh by events
// (`readTogetherOptions`), so a tab shown again past the app's staleness, with no event, sends no
// read of several records again for the comments it draws, and each keeps what it drew.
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
          "/api/v1/comments/conversation-first",
          "/api/v1/comments/conversation-second",
          "/api/v1/comments/conversation-third",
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
    expect(reads.mock.calls).toEqual([[["/api/v1/comments/first"]]]);
    expect(view.getByLabelText("second").textContent).toBe("waiting");
    view.rerender(tree("second", false));
    await waitFor(() => expect(view.getByLabelText("second").textContent).toBe("second"));
    expect(reads.mock.calls).toEqual([[["/api/v1/comments/first"]], [["/api/v1/comments/second"]]]);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

// This checks the query-function adapter, not just ReadsTogether.read's refresh argument: the
// event invalidates a query that holds data while another reader holds the last request. Only
// the event's refresh goes now; the initial read beside it still waits for that reader.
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
    expect(reads.mock.calls).toEqual([[["/api/v1/comments/cached"]]]);
    expect(view.getByLabelText("initial").textContent).toBe("waiting");
    view.rerender(tree(false));
    await waitFor(() => expect(view.getByLabelText("initial").textContent).toBe("initial"));
    expect(reads.mock.calls).toEqual([
      [["/api/v1/comments/cached"]],
      [["/api/v1/comments/initial"]],
    ]);
    expect(single).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
    single.mockRestore();
  }
});

/** The single read of `face.png`, a picture of agent session ses-1's conversation, as a member of
 *  a read of several records names it. */
const FACE_READ = "/api/v1/agents/ses-1/artifacts/face-png";

/** The bytes route of version `number` of `face.png`, which its picture draws. */
function faceBytes(number: number): string {
  return `${FACE_READ}/versions/${number}`;
}

/** Version `number` of `face.png`. */
function faceVersion(number: number): Version {
  return {
    authors: [],
    created_at: `2026-12-0${number}T00:00:00Z`,
    named: false,
    number,
    summary: null,
  };
}

/** `face.png` as Dispatch answers its read, with versions 1 to `latest`. */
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

// No event announces an upload to an agent's conversation, so a page that gathers its reads keeps
// that read's own staleness, the client's: a window focus once it is stale reads it again, in a
// read of several records, and a picture that pins no version draws the version another client
// uploaded. The comment the same body links is kept fresh by events, so that focus reads it no
// more.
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
    // Another client uploads version 2, and no event says so.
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

/** `children` on an issue page that gathers its reads, drawn where the margin's open-ask cards
 *  are, which share the page's loader. */
function renderOnPage(client: QueryClient, children: ReactNode) {
  return render(
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>{children}</MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
}

/** The body a member carries for a read its single read's route refused for a busy moment. */
const BUSY = { code: "DATABASE_BUSY", error: "the database is busy" };

/** Spies the page's reads of several records: each member is the body `bodies` gives its read,
 *  as its single read's route answers it, except the first read of `refused`, which that route
 *  refuses for a busy moment (a 503). A read `bodies` does not name fails the request.
 *  Where `answered` is given, no answer goes before it resolves. */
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

/** `ask` as its single read answers it (`GET /api/v1/asks/{id}`), with a reply of each of
 *  `replies`' bodies. */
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

/** The ask that the q2 question block of document doc-d settles, which a `#q2` in a text bound to
 *  doc-d names and reads to title its link. */
const Q2_ASK: Ask = {
  ...anchoredAsk,
  anchor: null,
  block_id: "q2",
  id: "ask-2",
  question: "Which way round?",
};
const Q2_REFERENCE = "dispatch://CORE-1/ask/ask-2";
const Q2_ASK_READ = "/api/v1/asks/ask-2";

/** The question map of comment c-1's text, which the server binds to doc-d, and of doc-d's own. */
const COMMENT_MAP_READ = "/api/v1/references/questions?id=c-1&kind=comment";
const DOCUMENT_MAP_READ = "/api/v1/references/questions?id=doc-d&kind=artifact";

/** doc-d's question map, which the server answers for doc-d and for each text it binds to doc-d. */
const Q2_MAP: ReferenceQuestions = {
  document: "doc-d",
  questions: [{ ask: Q2_ASK.id, block_id: "q2", reference: Q2_REFERENCE }],
};

/** What the page's reads answer for a text bound to doc-d that writes `#q2`. */
const Q2_BODIES = {
  [COMMENT_MAP_READ]: Q2_MAP,
  [DOCUMENT_MAP_READ]: Q2_MAP,
  [Q2_ASK_READ]: askRead(Q2_ASK),
};

// A page that gathers its reads sends a question map in a read of several records and keeps it
// fresh by events (`readTogetherOptions`), so a window focus reads it again only while it stands
// in error. A map whose member the server refused for a busy moment would otherwise leave its
// `#id` plain text on the open page until an event: the focus reads it again, in the page's reads
// and never alone, and the `#id` becomes a link.
test("a question map whose read failed is read again on a window focus through the page's reads and links its #id", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const source: TextSource = { id: "c-1", issue: "CORE-1", kind: "comment" };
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

/** A margin card's thread as the card reads it (`useAskThreadRead`, through the client's own read
 *  of the ask), with each reply's body once it is read. */
function Thread({ ask }: { ask: Ask }): ReactNode {
  const thread = useAskThreadRead({ ask, getAskThread });
  return (
    <output aria-label={ask.id}>
      {thread.data?.replies?.map((reply) => reply.body).join(" | ") ?? "unread"}
    </output>
  );
}

// A margin card's thread is the ask's single read, sent in the page's reads under the card's own
// key (`useAskThreadRead`) and kept fresh by events, so a thread whose first read the server
// refused for a busy moment would stand without its replies on the open page until an event. A
// window focus reads it again, in the page's reads and never alone, and the card draws them.
test("a margin ask's thread whose read failed is read again on a window focus through the page's reads and draws its replies", async () => {
  const client = appClient();
  const card: Ask = { ...anchoredAsk, id: "ask-card" };
  const cardRead = "/api/v1/asks/ask-card";
  const replies = ["First reply on the card.", "Second reply on the card."];
  const reads = refuseFirstRead(cardRead, { [cardRead]: askRead(card, replies) });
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

// The ask a `#id` names is read by the link that draws it, in the page's reads, and kept fresh by
// events, so a link whose ask member the server refused for a busy moment would keep its written
// words on the open page until an event. A window focus reads that ask again, alone in the page's
// reads, and the link reads as its question; the map beside it, held 31 s past the app's
// staleness, is not read again.
test("the ask a #id names, whose read failed, is read again on a window focus through the page's reads and titles its link", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  // An ask block's ask names the document its block stands on, so a `#id` in its text reads that
  // document's map alone (`useQuestionMap`).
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

/** A comment that mounts on the page while a text's question map is still out. */
const LATE_COMMENT = "c-late";
const LATE_READ = `/api/v1/comments/${LATE_COMMENT}`;

// A text that writes a `#id` holds the page's reads while its question map is out
// (`useTextReferences`), so a read another reference makes meanwhile waits, and the ask the map
// names, which only that answer can name, goes with it - and with the read of the document the
// map is bound to - in the page's one last request rather than each in a request of its own.
test("a read made while a text's question map is out waits, and goes in one request with the ask the map names", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const source: TextSource = { id: "c-1", issue: "CORE-1", kind: "comment" };
  const bodies: { readonly [read: string]: unknown } = {
    ...Q2_BODIES,
    [LATE_READ]: {
      comment: { ...comment, body: "A late comment.", id: LATE_COMMENT },
      replies: [],
    },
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
  const tree = (late: boolean) => (
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/spec">
        <MarginReadTogether gathered>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2." source={source} />
          {late ? <Record id={LATE_COMMENT} /> : null}
        </MarginReadTogether>
      </PageReadTogether>
    </QueryClientProvider>
  );
  const view = render(tree(false));
  const body = within(view.container);
  try {
    await waitFor(() => expect(reads.mock.calls).toEqual([[[COMMENT_MAP_READ]]]));
    view.rerender(tree(true));
    await waitFor(() =>
      expect(client.getQueryState(["comment", LATE_COMMENT])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads).toHaveBeenCalledTimes(1);
    answerTheMap();
    await waitFor(() => expect(reads.mock.calls.length).toBeGreaterThan(1));
    expect(reads.mock.calls.map(([paths]) => [...paths].sort())).toEqual([
      [COMMENT_MAP_READ],
      [DOCUMENT_MAP_READ, LATE_READ, Q2_ASK_READ].sort(),
    ]);
    await waitFor(() => expect(body.getByRole("link").textContent).toBe(Q2_ASK.question));
    await waitFor(() =>
      expect(view.getByLabelText(LATE_COMMENT).textContent).toBe("A late comment.")
    );
    expect(reads).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    client.clear();
    reads.mockRestore();
  }
});

/** The summary of an issue the page already holds when a question map goes out, and of one a body
 *  that mounts while the map is out names. */
const HELD_ISSUE_SUMMARY_READ = "/api/v1/issues/CORE-3/summary";
const LATE_ISSUE_SUMMARY_READ = "/api/v1/issues/CORE-2/summary";

/** Issue `key`'s summary under `title`, listing no document. */
function bareIssueSummary(key: string, title: string): IssueReferenceSummary {
  return { documents: [], key, project: "CORE", status: "in_progress", title };
}

// A pinned spec block needs its graph read for its words and its issue's summary for the spec's
// slug. Both are known when the link mounts, so they share the page's opening request with the
// margin's reads. A summary that fails is the only member read again on window focus.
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
    const graph: GraphReferences = {
      edges: [],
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
      graphRead: `/api/v1/references?${new URLSearchParams({ to: reference })}`,
      reference,
      summary,
      summaryRead: issueSummaryRead(pin.key),
    };
  });
  const marginId = "beside-pinned-specs";
  const marginRead = `/api/v1/comments/${marginId}`;
  const marginBody = {
    comment: { ...comment, body: "Beside the specs.", id: marginId },
    replies: [],
  };
  const bodies: { [read: string]: unknown } = { [marginRead]: marginBody };
  for (const pin of pins) {
    bodies[pin.graphRead] = pin.graph;
    bodies[pin.summaryRead] = pin.summary;
  }
  const refused = issueSummaryRead("CORE-1");
  const answered = Promise.withResolvers<void>();
  const reads = refuseFirstRead(refused, bodies, answered.promise);
  // The original, ungathered hook is answered too: its control fails on the direct call or the
  // request's missing summaries, never on an unstubbed request reaching the network.
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => {
    const pin = pins.find((candidate) => candidate.key === key);
    if (pin === undefined) throw new Error(`this row has no summary for ${key}`);
    return pin.summary;
  });
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (reference) => {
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
        expect(client.getQueryState(["references", "to", pin.reference])?.fetchStatus).toBe(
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
            : `/issues/${pin.key}/artifacts/${pin.slug}?v=${pin.version}`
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
          `/issues/${pin.key}/artifacts/${pin.slug}?v=${pin.version}`
        );
      }
    });
    await afterLoaderTurn();
    expect(reads.mock.calls.slice(sent)).toEqual([[[refused]]]);
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(getReferences).not.toHaveBeenCalled();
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
    getReferences.mockRestore();
    getComment.mockRestore();
  }
});

/**
 * Draws a text that writes `#q2` on an issue page that gathers its reads, and keeps its question
 * map's answer back until `answerTheMap`, so the text's reader holds the page's reads until then;
 * `rerender` draws `extra` beside the text. Each read is answered with its body in `Q2_BODIES`,
 * the two issue summaries above (CORE-3 renamed) and the late comment.
 */
function renderWhileMapIsOut(client: QueryClient) {
  const source: TextSource = { id: "c-1", issue: "CORE-1", kind: "comment" };
  const bodies: { readonly [read: string]: unknown } = {
    ...Q2_BODIES,
    [HELD_ISSUE_SUMMARY_READ]: bareIssueSummary("CORE-3", "The work, renamed"),
    [LATE_ISSUE_SUMMARY_READ]: bareIssueSummary("CORE-2", "The later work"),
    [LATE_READ]: {
      comment: { ...comment, body: "A late comment.", id: LATE_COMMENT },
      replies: [],
    },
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

/** Waits until the map has answered and the ask link and the late comment have drawn what the
 *  page's last request answered. */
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

// An issue's summary is a record like any other unless a document link holds for it, so the
// summary of an issue a body names when it mounts while a question map is out waits for the map's
// answer, and goes in the page's one last request with the ask the map names and the comment held
// beside it.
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

// An event's refresh of an issue summary the page holds is a refresh like any other, so while a
// question map is out it goes in a request of the refreshes alone, and every read held beside it
// stays held until the map answers, then goes in the page's one last request with the ask the map
// names.
test("an event's refresh of an issue's summary goes alone while a question map is out, and the held reads wait for the map", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  client.setQueryData(["issue-summary", "CORE-3"], bareIssueSummary("CORE-3", "The work"));
  // An update of CORE-3 as the feed carries it, naming no `changed` list, so it moves the title.
  // The feed's event union is wider than this row needs.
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

/** A comment a text links with a shortened id, and the whole id the graph read of that prefix
 *  answers. */
const SHORTENED = "dispatch://CORE-1/comment/5e6f7a8b";
const SHORTENED_WHOLE = "5e6f7a8b-0000-4000-8000-000000000009";
const SHORTENED_READ = `/api/v1/comments/${SHORTENED_WHOLE}`;

// A text that writes a shortened id holds the page's reads while that id's graph read is out
// (`useTextReferences`), so a read another reference makes meanwhile waits, and the record the
// graph read names, which only that answer can name, goes with it in the page's one last request.
test("a read made while a text's shortened id is out waits, and goes in one request with the record its graph read names", async () => {
  await warmMarkdownRenderer();
  const client = appClient();
  const graphRead = Promise.withResolvers<GraphReferences>();
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference) =>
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
            body: { comment: { ...comment, body: id, id }, replies: [] },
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
      expect(getReferences.mock.calls.map(([reference]) => reference)).toEqual([SHORTENED])
    );
    view.rerender(tree(true));
    await waitFor(() =>
      expect(client.getQueryState(["comment", LATE_COMMENT])?.fetchStatus).toBe("fetching")
    );
    await afterLoaderTurn();
    expect(reads).not.toHaveBeenCalled();
    await act(async () => {
      graphRead.resolve({
        edges: [],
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
    getReferences.mockRestore();
    reads.mockRestore();
  }
});

/** The delete's mark the names read answers for each deleted document the rows below link. */
const DELETE_MARK = {
  deleted_at: "2026-11-13T12:00:00Z",
  deleted_by: { id: "bob", kind: "user" },
} as const;

/** A deleted document a page links: its address, the issue it is of (null for a project's own
 *  document), and its id, slug and name, which its summary lists once it is restored. */
interface DeletedDocument {
  readonly address: string;
  readonly id: string;
  readonly issue: string | null;
  readonly name: string;
  readonly slug: string;
}

/** A document of CORE-1 and one of CORE-2, which their issues' summaries leave out while they are
 *  deleted, and one of project CORE, whose summary answers `410 ARTIFACT_DELETED` while it is. */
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

/** The single read of issue `key`'s summary. */
function issueSummaryRead(key: string): string {
  return `/api/v1/issues/${key}/summary`;
}

/** The single read of the summary of project CORE's document `slug`. */
function documentSummaryRead(slug: string): string {
  return `/api/v1/projects/CORE/artifacts/${slug}/summary`;
}

/** The single read of the names read of one address (`GET /api/v1/reference-targets`). */
function namesRead(address: string): string {
  return `/api/v1/reference-targets?${new URLSearchParams({ ref: address })}`;
}

/** A comment the page links beside its deleted documents. */
const LEAD_COMMENT = "c-lead";
const LEAD_READ = `/api/v1/comments/${LEAD_COMMENT}`;

/** What the names read answers for `document`'s address: its name, with the delete's mark until
 *  it is `restored`. */
function namesTarget(document: DeletedDocument, restored: boolean) {
  return {
    ...(restored ? {} : DELETE_MARK),
    gone: false,
    kind: "artifact",
    name: document.name,
    ref: document.address,
  };
}

/** What the single read `read` answers while the three documents are deleted, or once they are
 *  `restored`: each issue's summary leaves its document out until then, and lists it after; the
 *  project document's summary answers `410 ARTIFACT_DELETED` until then, and the document after;
 *  and the names read answers each document with the delete's mark until then. */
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
      body: { comment: { ...comment, body: "Read these first.", id: LEAD_COMMENT }, replies: [] },
      status: 200,
    };
  }
  throw new Error(`the page read ${read}, which this row does not answer`);
}

/** `document`'s restore as the feed carries it, written by another session than the reader's.
 *  The feed's event union is wider than this row needs. */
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

// A link to a document its summary does not list - one its issue's summary leaves out, or one
// whose project summary answers `410 ARTIFACT_DELETED` - reads the names read of its address,
// which answers whether a delete marked it. Each such link holds the page's reads while its
// summary is out (`useReferenceData`), so the names reads the first request's summaries make wait
// for the summary a later body's link reads in a request of its own, and all of them go in one
// request rather than one each. The summaries lead the requests they go in, and no hold keeps them
// back. A restore of each document, in one batch of the feed, reads the names reads again in one
// request, and each link then reads as its document.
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
  // A names read sent alone is answered too, so a page that sends one fails on the requests it
  // sent rather than on a request that reached the network.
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

    // A second after the reads began, so the scheduler's interval holds no refresh back.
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

/** A link to a document of an issue Dispatch holds no record of, whose summary it answers
 *  `404 NOT_FOUND`, and one to a project document whose summary it refuses for a busy moment. */
const UNKNOWN_ISSUE_DOCUMENT = "dispatch://CORE-9/artifact/plan";
const BUSY_DOCUMENT = "dispatch://CORE/artifact/runbook";

// A summary that fails lists no document a names read could mark, so the link that held the
// page's reads while it was out lets them go once it has failed: a refusal (a `404`) and a
// failure the page does not try again (a `503`, on a client that retries nothing) each release
// the hold, and a read another reference made meanwhile goes then.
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
        body: { comment: { ...comment, body: "A late comment.", id: LATE_COMMENT }, replies: [] },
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

/** An ask as a reference reads it, drawn under `label`. */
function AskRecord({ id, label }: { id: string; label: string }): ReactNode {
  const read = useReferenceQuery(askQuery(id));
  return <output aria-label={label}>{read?.data?.ask.question ?? "waiting"}</output>;
}

/** An ask read under its key with no single read named, as a document landed on an ask reads it
 *  (`ArtifactDocument`). */
function BareAskRecord({ id }: { id: string }): ReactNode {
  useQuery({ queryFn: () => api.getAsk(id), queryKey: ["ask", id] });
  return null;
}

/** A margin card's reference to an ask, which the page gathers, and `late`, another reader of the
 *  same ask drawn after it, whose render sets the query's options last. */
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

/** The card's read of several fails once, and its retry, run after `late` wrote the query's options
 *  (`wroteLast` checks it did), goes in the page's next read of several, with no single read. */
async function gatheredRetry(late: ReactNode, wroteLast: (query: Query) => void): Promise<void> {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: 1, retryDelay: 300 } },
  });
  const key = ["ask", Q2_ASK.id];
  const reads = refuseFirstRead(Q2_ASK_READ, { [Q2_ASK_READ]: askRead(Q2_ASK) });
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
    await afterLoaderTurn();
    reads.mockRestore();
    getAsk.mockRestore();
  }
}

// The retry of a card's read keeps the page's reads (`firstAttemptFunction`) though the
// Conversation's reference of the same ask, held until it comes near, wrote the query's options
// last.
test("a gathered read's retry after its read of several fails goes through the page's reads, whoever rendered last", async () => {
  await gatheredRetry(
    <ReferenceReadsHeld.Provider value={true}>
      <AskRecord id={Q2_ASK.id} label="conversation" />
    </ReferenceReadsHeld.Provider>,
    // The card's options carry a `staleTime`, the Conversation's none.
    (query) => expect(query.options).not.toHaveProperty("staleTime")
  );
});

// A reader whose options name no single read, drawn after the card, leaves the query no meta for
// the retry to read; the retry keeps the page's reads all the same.
test("a gathered read's retry goes through the page's reads after a reader that names no single read wrote the query's options", async () => {
  await gatheredRetry(<BareAskRecord id={Q2_ASK.id} />, (query) =>
    expect(query.meta).toBeUndefined()
  );
});

// The Conversation, drawn before the card, starts the fetch of the ask they share as a single read
// of its own. Its retry keeps that read (`firstAttemptFunction`) though the card, which gathers the
// ask, wrote the query's options last.
test("the Conversation's own fetch keeps its single read for its retry, whoever rendered last", async () => {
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
    // The card's options carry a `staleTime`, the Conversation's none.
    expect(client.getQueryCache().find({ queryKey: key })?.options).toHaveProperty("staleTime");
    await waitFor(() =>
      expect(view.getByLabelText("conversation").textContent).toBe(Q2_ASK.question)
    );
    await afterLoaderTurn();
    expect(getAsk.mock.calls).toEqual([[Q2_ASK.id], [Q2_ASK.id]]);
    expect(reads).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    await afterLoaderTurn();
    reads.mockRestore();
    getAsk.mockRestore();
  }
});

// The Conversation keeps its own reads (c-doc-links step (8)): once the card's read of several has
// failed, the Conversation's reference, coming near, fetches the ask it shares with the card as a
// single read of its own, not with the function the card's fetch ran.
test("the Conversation's own fetch of an ask a card gathers reads it alone after the card's read fails", async () => {
  const client = appClient();
  const key = ["ask", Q2_ASK.id];
  const reads = refuseFirstRead(Q2_ASK_READ, { [Q2_ASK_READ]: askRead(Q2_ASK) });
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

/** A reader of Q2's thread (`useAskThreadRead`): a card of the margin's Needs you gathers the read
 *  into the page's reads, a Conversation card reads it alone, and a card held off the screen is
 *  not enabled. */
interface ThreadReader {
  readonly enabled: boolean;
  readonly gathers: boolean;
  readonly name: string;
}

function ThreadRead({ enabled }: { enabled: boolean }): ReactNode {
  useAskThreadRead({ ask: Q2_ASK, enabled, getAskThread });
  return null;
}

/** The requests one refresh of Q2's thread sends, with the thread already read and drawn by
 *  `readers` in their order, so the last of them writes the query's options last: each read of
 *  several by its members, and each single read of the ask by its id. `refresh` asks for it, as an
 *  event batch or an owner does. */
async function threadRefreshRequests(
  readers: readonly ThreadReader[],
  refresh: (client: QueryClient) => void
): Promise<{ several: string[][]; single: string[] }> {
  const client = appClient();
  const key = ["ask-thread", Q2_ASK.id];
  client.setQueryData(key, askRead(Q2_ASK));
  const answered = askRead(Q2_ASK, ["after the refresh"]);
  const reads = spyOn(api, "getReferenceReads").mockImplementation(
    async (paths) =>
      ({
        items: paths.map((read) => ({ body: answered, read, status: 200 })),
        limit: paths.length,
        offset: 0,
        total: paths.length,
      }) as never
  );
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(answered);
  const view = render(
    <QueryClientProvider client={client}>
      <PageReadTogether page="/issues/CORE-1/conversation">
        {readers.map(({ enabled, gathers, name }) =>
          gathers ? (
            <MarginReadTogether gathered key={name}>
              <ThreadRead enabled={enabled} />
            </MarginReadTogether>
          ) : (
            <ThreadRead enabled={enabled} key={name} />
          )
        )}
      </PageReadTogether>
    </QueryClientProvider>
  );
  try {
    await afterLoaderTurn();
    expect(reads).not.toHaveBeenCalled();
    expect(getAsk).not.toHaveBeenCalled();
    await act(async () => refresh(client));
    await waitFor(() => expect(client.getQueryData<AskRead>(key)?.replies).toHaveLength(1));
    await afterLoaderTurn();
    return {
      several: reads.mock.calls.map(([paths]) => [...paths]),
      single: getAsk.mock.calls.map(([id]) => id),
    };
  } finally {
    view.unmount();
    client.clear();
    await afterLoaderTurn();
    reads.mockRestore();
    getAsk.mockRestore();
  }
}

const eventRefresh = (client: QueryClient) =>
  refreshQueries(client, [{ queryKey: ["ask-thread", Q2_ASK.id] }]);
const CARD: ThreadReader = { enabled: true, gathers: true, name: "card" };
const SECOND_CARD: ThreadReader = { enabled: true, gathers: true, name: "second card" };
const CONVERSATION: ThreadReader = { enabled: true, gathers: false, name: "conversation" };

test("an event's refresh of a thread every enabled reader gathers goes in one read of several", async () => {
  expect(await threadRefreshRequests([CARD, SECOND_CARD], eventRefresh)).toEqual({
    several: [[Q2_ASK_READ]],
    single: [],
  });
  const offScreen: ThreadReader = { ...CONVERSATION, enabled: false };
  expect(await threadRefreshRequests([offScreen, CARD], eventRefresh)).toEqual({
    several: [[Q2_ASK_READ]],
    single: [],
  });
});

// Today's page draws the open approval request in the margin's Needs you and in the Conversation,
// and the event batch after its review refreshes the thread before or after the Conversation's
// card draws the review's answer, by the machine's timing alone.
for (const [order, readers] of [
  ["the gathering card drew last", [CONVERSATION, CARD]],
  ["the reader of its own drew last", [CARD, CONVERSATION]],
] as const) {
  test(`an event's refresh of a thread one enabled reader reads alone is a single read: ${order}`, async () => {
    expect(await threadRefreshRequests(readers, eventRefresh)).toEqual({
      several: [],
      single: [Q2_ASK.id],
    });
  });
}

test("an owner's read of a thread no enabled reader draws runs the options the thread holds", async () => {
  let owner: QueryOwner | undefined;
  const held: ThreadReader = { ...CARD, enabled: false };
  const requests = await threadRefreshRequests([held], (client) => {
    owner = ownQuery(client, ["ask-thread", Q2_ASK.id], () => undefined);
    owner.read();
  });
  owner?.stop();
  expect(requests).toEqual({ several: [[Q2_ASK_READ]], single: [] });
});
