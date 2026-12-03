import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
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
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <a href="/issues/CORE-1/artifacts/shot-png">
          <DispatchPicture caption="shot.png" route={route} variant="block" />
        </a>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, queryClient };
}

// Row 1: pinned @vN, version live -> the picture draws.
test("row 1: pinned picture whose version is live draws the image after checking reference-targets", async () => {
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

// Row 2: pinned @vN, version deleted at load -> the Deleted link; no request for the bytes.
test("row 2: pinned picture whose version is deleted at load draws the Deleted link and never sets img src", async () => {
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

// Row 3: unpinned, file live -> the latest version draws.
test("row 3: unpinned picture whose file is live draws the latest version", async () => {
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

// Row 4: unpinned, file deleted at load -> the Deleted link.
test("row 4: unpinned picture whose file is deleted at load draws the Deleted link", async () => {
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

// Row 5: either -> drawn, then artifact.removed arrives -> the Deleted link, with no reload.
test("row 5: a drawn picture switches to the Deleted link with no reload when artifact.removed arrives", async () => {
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
    const removed: DispatchEvent = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-12-01T10:00:00Z",
      id: 42,
      issue_key: "CORE-1",
      notify: false,
      payload: {
        artifact: {
          created_at: "2026-11-10T00:00:00Z",
          created_by: { id: "alice", kind: "user" },
          id: "img-1",
          issue_key: "CORE-1",
          kind: "image",
          name: "shot.png",
          primary: false,
          project: "CORE",
          ref_key: "CORE-1/shot-png",
          session_id: null,
          slug: "shot-png",
          versions: [],
        },
        version: 1,
      },
      project: "CORE",
      seq: 42,
      type: "artifact.removed",
    };
    await act(async () => {
      refreshQueries(view.queryClient, eventRefreshTargets(removed, "bob"));
    });

    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

// Row 6: either -> drawn before the delete in this browser, page opened again -> the Deleted link;
// the cached bytes are not drawn.
test("row 6: a pinned picture drawn before deletion and opened again checks reference-targets and does not draw cached bytes", async () => {
  let deleted = false;
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() =>
    Promise.resolve(deleted ? emptySummary() : liveSummary(2))
  );
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(deleted ? deletedTarget(...refs) : liveTarget(...refs))
  );

  // First visit: the image draws and the browser caches its immutable version bytes.
  const firstVisit = renderPicture(PINNED_ROUTE);
  try {
    await screen.findByRole("img", { name: "shot.png" });
  } finally {
    firstVisit.unmount();
  }

  // The version is deleted, then the page is opened again (fresh query client, browser cache
  // still holds the bytes). Because DispatchPicture waits for reference-targets before setting
  // src, no <img> is ever mounted with the cached URL.
  deleted = true;
  const secondVisit = renderPicture(PINNED_ROUTE);
  try {
    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    secondVisit.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

// Row 7: either -> the bytes route answers 410 (img error) -> the Deleted link.
test("row 7: when the image bytes request fails (410), the picture falls back to the Deleted link", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(liveSummary(2));
  let targetDeleted = false;
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve(targetDeleted ? deletedTarget(...refs) : liveTarget(...refs))
  );
  const view = renderPicture(PINNED_ROUTE);

  try {
    const img = await screen.findByRole("img", { name: "shot.png" });
    // Suppose a race caused the bytes route to answer 410 after initial check; img fires onError.
    targetDeleted = true;
    await act(async () => {
      await view.queryClient.invalidateQueries({ queryKey: ["reference-targets"] });
      img.dispatchEvent(new Event("error"));
    });

    await waitFor(() => expect(screen.getByText("Deleted by alice")).not.toBeNull());
    expect(screen.queryByRole("img")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});
