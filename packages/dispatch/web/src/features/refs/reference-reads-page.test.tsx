import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import { type ReactNode, StrictMode } from "react";

import { api } from "../../api/client";
import type { ArtifactWithTrees, Version } from "../../api/types";
import {
  appClient,
  focusPastStaleness,
  restoreWindowFocus,
} from "../issue-page/window-focus-fixture";
import { comment } from "../margin/margin-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  MarginReadTogether,
  PageReadTogether,
  ReadTogether,
  useHoldReadsTogether,
  usePageReadsPending,
} from "./reference-reads-together";
import { commentQuery, useReferenceQuery } from "./reference-target";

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

/** One task after the loader could have flushed. Used only to assert that a pause held a read,
 *  after its query is observed fetching. It is not a delay that decides when a fact must arrive. */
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
