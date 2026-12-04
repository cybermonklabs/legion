import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, type QueryKey, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueReferenceSummary, ReferenceTargets } from "../../api/types";
import { DispatchPicture } from "./DispatchPicture";
import { warmMarkdownRenderer } from "./markdown-engine";
import type { DispatchReferenceRoute } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PINNED_ROUTE: DispatchReferenceRoute = {
  key: "CORE-1",
  kind: "artifact",
  slug: "shot-png",
  version: 1,
};

const UNPINNED_ROUTE: DispatchReferenceRoute = {
  key: "CORE-1",
  kind: "artifact",
  slug: "shot-png",
};

function liveSummary(latest = 2): IssueReferenceSummary {
  return {
    documents: [
      {
        id: "img-1",
        kind: "image",
        latest_version: latest,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Issue one",
  };
}

function emptySummary(): IssueReferenceSummary {
  return {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Issue one",
  };
}

/** The names read's answer for `refs`, each live: one member per address, as Dispatch answers a
 *  request naming several (the reads that start in one tick go out as one request). */
function liveTarget(...refs: string[]): ReferenceTargets {
  return {
    targets: refs.map((ref) => ({ gone: false, kind: "artifact", name: "shot.png", ref })),
  };
}

/** The names read's answer for `refs`, each deleted by alice: one member per address. */
function deletedTarget(...refs: string[]): ReferenceTargets {
  return {
    targets: refs.map((ref) => ({
      deleted_at: "2026-12-01T10:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      gone: true,
      kind: "artifact",
      name: "shot.png",
      ref,
    })),
  };
}

function renderPicture(
  route: DispatchReferenceRoute,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  beside: ReactNode = null
) {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <a href="/issues/CORE-1/artifacts/shot-png">
          <DispatchPicture caption="shot.png" route={route} variant="block" />
        </a>
        {beside}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

/** The event a delete of the image appends, of its `version` alone where one is given, on its
 *  issue or, with `issueKey: null`, on its project, which the live stream hands the page's
 *  refresh (`eventRefreshTargets`) as another reader's write. */
function removedEvent(version?: number, issueKey: string | null = "CORE-1"): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: "img-1",
    created_at: "2026-12-01T10:00:00Z",
    id: 42,
    issue_key: issueKey,
    notify: false,
    payload: {
      artifact: {
        created_at: "2026-11-10T00:00:00Z",
        created_by: { id: "alice", kind: "user" },
        id: "img-1",
        issue_key: issueKey,
        kind: "image",
        name: "shot.png",
        primary: false,
        project: "CORE",
        ref_key: "CORE-1/shot-png",
        session_id: null,
        slug: "shot-png",
        versions: [],
      },
      ...(version === undefined ? {} : { version }),
    },
    project: "CORE",
    seq: 42,
    type: "artifact.removed",
  };
}

/** Records every `src` an `<img>` of the page is given from now on, in any commit, until `stop`:
 *  `sources` answers them, the changes not yet delivered to the record among them. */
function watchImageSources(): { readonly sources: () => string[]; readonly stop: () => void } {
  const sources: string[] = [];
  const record = (records: readonly MutationRecord[]) => {
    for (const change of records) {
      const nodes = change.type === "attributes" ? [change.target] : Array.from(change.addedNodes);
      for (const node of nodes) {
        if (!(node instanceof Element)) continue;
        const images = node instanceof HTMLImageElement ? [node] : node.querySelectorAll("img");
        for (const image of images) {
          const src = image.getAttribute("src");
          if (src !== null) sources.push(src);
        }
      }
    }
  };
  const observer = new MutationObserver(record);
  observer.observe(document.body, {
    attributeFilter: ["src"],
    attributes: true,
    childList: true,
    subtree: true,
  });
  return {
    sources: () => {
      record(observer.takeRecords());
      return sources;
    },
    stop: () => observer.disconnect(),
  };
}

/** The status of the read under `queryKey`, drawn beside a picture without reading it itself
 *  (`enabled: false`). Every observer of a read hears of its answer in one batch, so the commit
 *  that draws a failure of the read here draws the picture's answer to that failure too. */
function ReadStatus({ queryKey }: { readonly queryKey: QueryKey }): ReactNode {
  const read = useQuery({ enabled: false, queryKey });
  return <output data-testid="read-status">{read.status}</output>;
}

test("a pinned picture whose version is live draws the image after checking reference-targets", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(liveSummary(2));
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockResolvedValue(
    liveTarget("dispatch://CORE-1/artifact/shot-png@v1")
  );
  const view = renderPicture(PINNED_ROUTE);

  try {
    const img = await screen.findByRole("img", { name: "shot.png" });
    expect(img).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
    expect(getReferenceTargets).toHaveBeenCalledWith(["dispatch://CORE-1/artifact/shot-png@v1"]);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

test("a pinned picture whose version is deleted at load draws the Deleted link and never sets img src", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(liveSummary(2));
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockResolvedValue(
    deletedTarget("dispatch://CORE-1/artifact/shot-png@v1")
  );
  const view = renderPicture(PINNED_ROUTE);

  try {
    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

test("an unpinned picture whose file is live draws the latest version", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(liveSummary(3));
  const view = renderPicture(UNPINNED_ROUTE);

  try {
    const img = await screen.findByRole("img", { name: "shot.png" });
    expect(img).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("an unpinned picture whose file is deleted at load draws the Deleted link", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(emptySummary());
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockResolvedValue(
    deletedTarget("dispatch://CORE-1/artifact/shot-png")
  );
  const view = renderPicture(UNPINNED_ROUTE);

  try {
    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

test("a drawn picture switches to the Deleted link with no reload when artifact.removed arrives", async () => {
  let deleted = false;
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() =>
    Promise.resolve(deleted ? emptySummary() : liveSummary(2))
  );
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(deleted ? deletedTarget(...refs) : liveTarget(...refs))
  );
  const view = renderPicture(PINNED_ROUTE);

  try {
    await screen.findByRole("img", { name: "shot.png" });

    deleted = true;
    await act(async () => {
      refreshQueries(view.queryClient, eventRefreshTargets(removedEvent(1), "bob"));
    });

    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

// An event that changes nothing the picture shows: a picture whose summary was read before it
// mounted, as another reference on the page reads it, stays drawn while an issue's title change
// refreshes that summary, and after. Only a read that was stale when the picture mounted holds its
// bytes back (the rows of a picture opened again below); one an event marks stale after the mount
// keeps the picture until the refetch lands, which is how a delete takes it down (the row above).
test("a drawn picture stays drawn throughout the refetch an unrelated event makes of its summary", async () => {
  const refetch = Promise.withResolvers<IssueReferenceSummary>();
  const getIssueSummary = spyOn(api, "getIssueSummary")
    .mockResolvedValueOnce(liveSummary(2))
    .mockImplementation(() => refetch.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const earlier = renderPicture(UNPINNED_ROUTE, queryClient);
  try {
    await screen.findByRole("img", { name: "shot.png" });
  } finally {
    earlier.unmount();
  }
  // The refresh an issue's title change makes of the issue's summary (`issueSummaryOf` in
  // `event-refresh.ts`), which changes nothing the picture shows.
  const titleChangeRefresh = [{ exact: true, queryKey: ["issue-summary", "CORE-1"] }];
  // Every `<img>` a commit takes out of the page while the picture is drawn.
  const takenOut: Node[] = [];
  const observer = new MutationObserver((records) => {
    for (const record of records) {
      for (const node of Array.from(record.removedNodes)) {
        if (
          node instanceof HTMLImageElement ||
          (node instanceof Element && node.querySelector("img"))
        ) {
          takenOut.push(node);
        }
      }
    }
  });

  const view = renderPicture(UNPINNED_ROUTE, queryClient);
  try {
    const img = screen.getByRole("img", { name: "shot.png" });
    observer.observe(document.body, { childList: true, subtree: true });
    await act(async () => {
      refreshQueries(queryClient, titleChangeRefresh);
    });
    await waitFor(() => expect(getIssueSummary).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("img", { name: "shot.png" })).toBe(img);
    await act(async () => {
      refetch.resolve(liveSummary(2));
    });
    expect(screen.getByRole("img", { name: "shot.png" })).toBe(img);
    expect(takenOut).toEqual([]);
  } finally {
    observer.disconnect();
    view.unmount();
    queryClient.clear();
    getIssueSummary.mockRestore();
  }
});

// A picture drawn before the delete in this browser, page opened again: the Deleted link, and
// the cached bytes are not drawn. The page's query client still holds the first visit's live
// answers, which the delete's `artifact.removed` marks stale while no picture observes them
// (`event-refresh.ts`); a stale read hands its old answer to the next mount while it is read
// again, so the picture opened again must not set `src` from that live answer, which would draw
// the bytes the browser kept: the names read's for a pinned picture, the summary's for an
// unpinned one.
test.each([
  ["a pinned picture whose version", PINNED_ROUTE, 1],
  ["an unpinned picture whose image", UNPINNED_ROUTE, undefined],
] as const)(
  "%s is deleted after it drew, opened again, draws the Deleted link and never the cached bytes",
  async (_case, route, version) => {
    let deleted = false;
    // A version's delete leaves the file in its issue's summary; a whole delete takes it out.
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() =>
      Promise.resolve(deleted && version === undefined ? emptySummary() : liveSummary(2))
    );
    const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
      Promise.resolve(deleted ? deletedTarget(...refs) : liveTarget(...refs))
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    // First visit: the image draws and the browser caches its immutable version bytes.
    const firstVisit = renderPicture(route, queryClient);
    try {
      await screen.findByRole("img", { name: "shot.png" });
    } finally {
      firstVisit.unmount();
    }

    // The image or its version is deleted while the picture is off the page, and its event reaches
    // the client.
    deleted = true;
    await act(async () => {
      refreshQueries(queryClient, eventRefreshTargets(removedEvent(version), "bob"));
    });

    const images = watchImageSources();
    const secondVisit = renderPicture(route, queryClient);
    try {
      await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
      expect(screen.queryByRole("img")).toBeNull();
      expect(images.sources()).toEqual([]);
    } finally {
      images.stop();
      secondVisit.unmount();
      queryClient.clear();
      getIssueSummary.mockRestore();
      getReferenceTargets.mockRestore();
    }
  }
);

// The picture still live: the reads a refresh marked stale hold back `src` only until they answer
// again, and then the picture draws its version from that fresh answer.
test("a live picture opened again over answers a refresh marked stale draws once they answer again", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(liveSummary(2));
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(liveTarget(...refs))
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const firstVisit = renderPicture(PINNED_ROUTE, queryClient);
  try {
    await screen.findByRole("img", { name: "shot.png" });
  } finally {
    firstVisit.unmount();
  }
  const asked = getReferenceTargets.mock.calls.length;
  // A gap in the feed refreshes every read the client holds, each marked stale while unobserved.
  await act(async () => {
    refreshQueries(queryClient);
  });

  const secondVisit = renderPicture(PINNED_ROUTE, queryClient);
  try {
    expect(screen.queryByRole("img")).toBeNull();
    const img = await screen.findByRole("img", { name: "shot.png" });
    expect(img).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
    expect(getReferenceTargets.mock.calls.length).toBeGreaterThan(asked);
  } finally {
    secondVisit.unmount();
    queryClient.clear();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

// The bytes route answers 410 (img error): the `<img>` gives way to the reference's link on its own
// error, while every read still answers the version live, so the link reads the image's name; the
// delete's event then brings its mark.
test("when the image bytes request fails (410), the picture falls back to the Deleted link", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(liveSummary(2));
  let targetDeleted = false;
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(targetDeleted ? deletedTarget(...refs) : liveTarget(...refs))
  );
  const view = renderPicture(PINNED_ROUTE);

  try {
    const img = await screen.findByRole("img", { name: "shot.png" });
    const asked = getReferenceTargets.mock.calls.length;
    act(() => {
      img.dispatchEvent(new Event("error"));
    });
    expect(screen.queryByRole("img", { name: "shot.png" })).toBeNull();
    expect(screen.getByRole("link")).toHaveTextContent("shot.png");
    expect(getReferenceTargets).toHaveBeenCalledTimes(asked);

    targetDeleted = true;
    await act(async () => {
      refreshQueries(view.queryClient, eventRefreshTargets(removedEvent(1), "bob"));
    });
    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

/** A read Dispatch could not answer: a 503, which a read is asked again for. */
function unavailable(): Promise<never> {
  return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "try again" }));
}

// A picture opened again over answers a refresh marked stale, whose reads then fail to answer
// again. TanStack counts a failed fetch as one after the mount (`isFetchedAfterMount`) and keeps
// the answer the failure would have replaced, which may be from before a delete: the picture sets
// no `src` from it, and neither does the thumbnail of the link it reads as. The read it waits on
// is the names read for a pinned picture and the summary for an unpinned one.
test.each([
  [
    "a pinned picture",
    PINNED_ROUTE,
    ["reference-targets", ["dispatch://CORE-1/artifact/shot-png@v1"]],
  ],
  ["an unpinned picture", UNPINNED_ROUTE, ["issue-summary", "CORE-1"]],
] as const)(
  "%s opened again over answers a refresh marked stale sets no src when they fail to answer again",
  async (_case, route, read) => {
    let failing = false;
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() =>
      failing ? unavailable() : Promise.resolve(liveSummary(2))
    );
    const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
      failing ? unavailable() : Promise.resolve(liveTarget(...refs))
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    const firstVisit = renderPicture(route, queryClient);
    try {
      await screen.findByRole("img", { name: "shot.png" });
    } finally {
      firstVisit.unmount();
    }
    // A gap in the feed refreshes every read the client holds, each marked stale while
    // unobserved, and Dispatch then fails to answer them.
    await act(async () => {
      refreshQueries(queryClient);
    });
    failing = true;

    const images = watchImageSources();
    const secondVisit = renderPicture(route, queryClient, <ReadStatus queryKey={read} />);
    try {
      await waitFor(() => expect(screen.getByTestId("read-status")).toHaveTextContent("error"));
      expect(screen.queryByRole("img")).toBeNull();
      expect(images.sources()).toEqual([]);
    } finally {
      images.stop();
      secondVisit.unmount();
      queryClient.clear();
      getIssueSummary.mockRestore();
      getReferenceTargets.mockRestore();
    }
  }
);

// A project's picture whose document summary an event reads again, answered `410
// ARTIFACT_DELETED`: TanStack keeps the summary from before the refusal as the read's data, and
// the names read that would answer the delete's mark fails. The picture is taken down at the
// refusal, never drawn on from the summary it kept.
test("a project's picture is taken down when its summary answers 410 ARTIFACT_DELETED, though its names read fails", async () => {
  const route: DispatchReferenceRoute = { kind: "document", project: "CORE", slug: "shot-png" };
  let deleted = false;
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockImplementation(
    () =>
      deleted
        ? Promise.reject(
            new ApiError(410, {
              code: "ARTIFACT_DELETED",
              error: "shot.png was deleted by user alice at 2026-12-01T10:00:00Z.",
            })
          )
        : Promise.resolve({
            id: "img-1",
            kind: "image",
            latest_version: 2,
            name: "shot.png",
            project: "CORE",
            slug: "shot-png",
          })
  );
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation(unavailable);
  const view = renderPicture(
    route,
    undefined,
    <ReadStatus queryKey={["doc-summary", "CORE", "shot-png"]} />
  );

  try {
    const img = await screen.findByRole("img", { name: "shot.png" });
    expect(img).toHaveAttribute("src", "/api/v1/projects/CORE/artifacts/shot-png/versions/2");

    deleted = true;
    await act(async () => {
      refreshQueries(view.queryClient, eventRefreshTargets(removedEvent(undefined, null), "bob"));
    });
    await waitFor(() => expect(screen.getByTestId("read-status")).toHaveTextContent("error"));
    expect(screen.queryByRole("img", { name: "shot.png" })).toBeNull();
  } finally {
    view.unmount();
    getProjectDocumentSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});
