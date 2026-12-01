import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { blockQuery } from "../features/refs/reference-target";

import { ApiError } from "./client";
import { eventRefreshTargets } from "./event-refresh";
import { ownQuery, refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

type WayBackType = "artifact.renamed" | "artifact.removed" | "artifact.restored";

/** A correction, a delete or a restore as the feed carries it, on an issue or, with
 *  `issueKey: null`, on a project's own document, written by another session than the reader's.
 *  The feed's event union is wider than these rows need. */
function wayBackEvent(type: WayBackType, issueKey: string | null = "CORE-1"): DispatchEvent {
  return {
    actor: { id: "ses-other", kind: "session" },
    artifact_id: "artifact-3",
    created_at: "2026-11-11T00:00:00Z",
    id: 12,
    issue_key: issueKey,
    notify: true,
    payload: {
      artifact: { id: "artifact-3", name: "Launch notes", slug: "launch-notes" },
      ...(type === "artifact.renamed" ? { previous_name: "Lauch notes" } : {}),
    },
    project: "CORE",
    seq: 4,
    type,
  } as unknown as DispatchEvent;
}

/** The keys `event` marks stale, as JSON, so a key is compared whole. */
function refreshedKeys(event: DispatchEvent): string[] {
  return eventRefreshTargets(event, "alice").map((target) => JSON.stringify(target.queryKey));
}

/** Which of `reads` - each a key and the answer the page holds under it - the feed marks stale on
 *  `event`, through the very refresh the feed makes (`refreshQueries`). */
function staleAfter(
  event: DispatchEvent,
  reads: readonly (readonly [QueryKey, unknown])[]
): string[] {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const [queryKey, data] of reads) queryClient.setQueryData(queryKey, data);
  refreshQueries(queryClient, eventRefreshTargets(event, "alice"));
  const stale = reads
    .filter(([queryKey]) => queryClient.getQueryState(queryKey)?.isInvalidated === true)
    .map(([queryKey]) => JSON.stringify(queryKey));
  queryClient.clear();
  return stale;
}

// An open document list and an open document page both move on their own: the list read, the
// document's own read and the summary a reference to it draws from are all marked stale, as they
// are for the creation a delete undoes.
test("a correction, a delete and a restore refresh the issue's document list, the document and the summary", () => {
  for (const type of ["artifact.renamed", "artifact.removed", "artifact.restored"] as const) {
    const keys = refreshedKeys(wayBackEvent(type));
    expect(keys).toContain(JSON.stringify(["artifacts", "CORE-1"]));
    expect(keys).toContain(JSON.stringify(["artifact", "artifact-3"]));
    expect(keys).toContain(JSON.stringify(["issue-summary", "CORE-1"]));
    // Each moves the `attached_to` edge the issue's backlink panel lists.
    expect(keys).toContain(JSON.stringify(["references", "to", "dispatch://CORE-1"]));
    // None writes a version, so what a version moves stands.
    expect(keys).not.toContain(JSON.stringify(["issue", "CORE-1", "coverage"]));
  }
});

// The issue's page draws a document from the issue read, and the address of one that read no
// longer holds draws the deleted page from the list with the deleted documents
// (`DeletedDocumentRoute`). Another session's delete marks both stale, so the open live document
// becomes the deleted page, and its restore the reverse; a read of another issue stands.
test("another session's delete and restore of an issue's document move its open page between live and deleted", () => {
  const reads = [
    [["issue", "CORE-1"], { key: "CORE-1" }],
    [["artifacts", "CORE-1", "include_deleted"], []],
    [["artifacts", "CORE-2", "include_deleted"], []],
  ] as const;
  for (const type of ["artifact.removed", "artifact.restored"] as const) {
    expect(staleAfter(wayBackEvent(type), reads)).toEqual([
      JSON.stringify(["issue", "CORE-1"]),
      JSON.stringify(["artifacts", "CORE-1", "include_deleted"]),
    ]);
  }
});

// A project document's page reads the document by `project/slug`, which a delete answers
// `410 ARTIFACT_DELETED` and the page then draws from the project's list with its deleted
// documents. Another session's delete and restore mark the page's read and that list stale, and
// leave another document's page as it stands.
test("another session's delete and restore of a project's document move its open page between live and deleted", () => {
  const reads = [
    [["artifact-ref", "CORE/launch-notes"], { id: "artifact-3" }],
    [["artifact-ref", "CORE/release-notes"], { id: "artifact-4" }],
    [["project", "CORE", "artifacts", "include_deleted"], []],
  ] as const;
  for (const type of ["artifact.removed", "artifact.restored"] as const) {
    expect(staleAfter(wayBackEvent(type, null), reads)).toEqual([
      JSON.stringify(["artifact-ref", "CORE/launch-notes"]),
      JSON.stringify(["project", "CORE", "artifacts", "include_deleted"]),
    ]);
  }
});

// The name a reference to a project's document shows moves with a correction, and a delete and a
// restore move whether it shows the document or its delete, so that summary read is marked stale
// beside the project's own list.
test("a project document's correction, delete and restore refresh its list, its page and its reference summary", () => {
  for (const type of ["artifact.renamed", "artifact.removed", "artifact.restored"] as const) {
    const keys = refreshedKeys(wayBackEvent(type, null));
    expect(keys).toContain(JSON.stringify(["project", "CORE", "artifacts"]));
    expect(keys).toContain(JSON.stringify(["artifact", "artifact-3"]));
    expect(keys).toContain(JSON.stringify(["artifact-ref"]));
    expect(keys).toContain(JSON.stringify(["doc-summary", "CORE"]));
  }
});

// A reference to a project's document read while the document was deleted holds no summary: the
// read answered `410 ARTIFACT_DELETED`. Its restore reaches that read, as a creation reaches a
// read that found nothing, so the reference shows the document's name again; a read of another
// project's document stands. A failed read is marked stale already, so the row watches the
// refresh reach each read through an owner (`ownQuery`), which is told of each one.
test("a project document's restore refreshes a reference summary read while it was deleted", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const deleted = ["doc-summary", "CORE", "launch-notes"];
  const otherProject = ["doc-summary", "OPS", "launch-notes"];
  const reached: string[] = [];
  const owners = [deleted, otherProject].map((queryKey) =>
    ownQuery(queryClient, queryKey, () => reached.push(JSON.stringify(queryKey)))
  );
  for (const queryKey of [deleted, otherProject]) {
    await queryClient
      .fetchQuery({
        queryFn: () =>
          Promise.reject(new ApiError(410, { code: "ARTIFACT_DELETED", error: "deleted" })),
        queryKey,
      })
      .catch(() => undefined);
  }
  refreshQueries(
    queryClient,
    eventRefreshTargets(wayBackEvent("artifact.restored", null), "alice")
  );
  expect(reached).toEqual([JSON.stringify(deleted)]);
  for (const owner of owners) owner.stop();
  queryClient.clear();
});
// A link to a block of an issue's document reads its block graph entry (`blockQuery`,
// `staleTime: Infinity`), pinned or not. A delete makes that block read `410 ARTIFACT_DELETED`
// and a restore brings its text back, so both events refresh every block read of that document,
// leaving block reads of another document, a comment or a message alone.
test("an issue document's delete and restore refresh its pinned and unpinned block reads and leave other blocks alone", () => {
  const unpinned = blockQuery("dispatch://CORE-1/artifact/launch-notes#b-intro").queryKey;
  const pinned = blockQuery("dispatch://CORE-1/artifact/launch-notes#b-intro@v2").queryKey;
  const otherDocument = blockQuery("dispatch://CORE-1/artifact/release-notes#b-intro").queryKey;
  const otherIssue = blockQuery("dispatch://CORE-2/artifact/launch-notes#b-intro").queryKey;
  const commentBlock = blockQuery("dispatch://CORE-1/comment/comment-1#b-b1").queryKey;
  const messageBlock = blockQuery("dispatch://CORE-1/message/message-1#b-b1").queryKey;
  const blockData = (id: string, parentId: string) => ({
    edges: [],
    node: { id, kind: "block", parent: { id: parentId, kind: "artifact" } },
  });
  const reads = [
    [unpinned, blockData("CORE-1/launch-notes#intro", "artifact-3")],
    [pinned, blockData("CORE-1/launch-notes#intro", "artifact-3")],
    [otherDocument, blockData("CORE-1/release-notes#intro", "artifact-4")],
    [otherIssue, blockData("CORE-2/launch-notes#intro", "artifact-5")],
    [commentBlock, { edges: [], node: { id: "comment/comment-1#b1", kind: "block" } }],
    [messageBlock, { edges: [], node: { id: "message/message-1#b1", kind: "block" } }],
  ] as const;
  for (const type of ["artifact.removed", "artifact.restored"] as const) {
    expect(staleAfter(wayBackEvent(type), reads)).toEqual([
      JSON.stringify(unpinned),
      JSON.stringify(pinned),
    ]);
  }
});

// A block link to a project's document is keyed by `dispatch://<PROJECT>/artifact/<slug>#b-...`,
// pinned or not. A delete and a restore refresh every block read of that document and leave
// another document's, another project's, or a comment's block on the document alone.
test("a project document's delete and restore refresh its pinned and unpinned block reads and leave other blocks alone", () => {
  const unpinned = blockQuery("dispatch://CORE/artifact/launch-notes#b-intro").queryKey;
  const pinned = blockQuery("dispatch://CORE/artifact/launch-notes#b-intro@v2").queryKey;
  const otherDocument = blockQuery("dispatch://CORE/artifact/release-notes#b-intro").queryKey;
  const otherProject = blockQuery("dispatch://OPS/artifact/launch-notes#b-intro").queryKey;
  const documentCommentBlock = blockQuery(
    "dispatch://CORE/artifact/launch-notes/comment/comment-1#b-b1"
  ).queryKey;
  const blockData = (id: string, parentId: string) => ({
    edges: [],
    node: { id, kind: "block", parent: { id: parentId, kind: "artifact" } },
  });
  const reads = [
    [unpinned, blockData("CORE/launch-notes#intro", "artifact-3")],
    [pinned, blockData("CORE/launch-notes#intro", "artifact-3")],
    [otherDocument, blockData("CORE/release-notes#intro", "artifact-4")],
    [otherProject, blockData("OPS/launch-notes#intro", "artifact-5")],
    [documentCommentBlock, { edges: [], node: { id: "comment/comment-1#b1", kind: "block" } }],
  ] as const;
  for (const type of ["artifact.removed", "artifact.restored"] as const) {
    expect(staleAfter(wayBackEvent(type, null), reads)).toEqual([
      JSON.stringify(unpinned),
      JSON.stringify(pinned),
    ]);
  }
});

// A block read made while its document was deleted answered `410 ARTIFACT_DELETED` and holds no
// data. A restore reaches both the pinned and the unpinned failed block reads of that document -
// on an issue's document and on a project's - by the document's address in the query key, while
// leaving another document's failed block read alone.
test("a document's restore refreshes pinned and unpinned block reads that answered 410 while it was deleted", async () => {
  const cases = [
    {
      issueKey: "CORE-1",
      other: blockQuery("dispatch://CORE-1/artifact/release-notes#b-intro").queryKey,
      pinned: blockQuery("dispatch://CORE-1/artifact/launch-notes#b-intro@v2").queryKey,
      unpinned: blockQuery("dispatch://CORE-1/artifact/launch-notes#b-intro").queryKey,
    },
    {
      issueKey: null,
      other: blockQuery("dispatch://CORE/artifact/release-notes#b-intro").queryKey,
      pinned: blockQuery("dispatch://CORE/artifact/launch-notes#b-intro@v2").queryKey,
      unpinned: blockQuery("dispatch://CORE/artifact/launch-notes#b-intro").queryKey,
    },
  ] as const;
  for (const { issueKey, other, pinned, unpinned } of cases) {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const reached: string[] = [];
    const keys = [unpinned, pinned, other];
    const owners = keys.map((queryKey) =>
      ownQuery(queryClient, queryKey, () => reached.push(JSON.stringify(queryKey)))
    );
    for (const queryKey of keys) {
      await queryClient
        .fetchQuery({
          queryFn: () =>
            Promise.reject(new ApiError(410, { code: "ARTIFACT_DELETED", error: "deleted" })),
          queryKey,
        })
        .catch(() => undefined);
    }
    refreshQueries(
      queryClient,
      eventRefreshTargets(wayBackEvent("artifact.restored", issueKey), "alice")
    );
    expect(reached).toEqual([JSON.stringify(unpinned), JSON.stringify(pinned)]);
    for (const owner of owners) owner.stop();
    queryClient.clear();
  }
});

// A block read with no data (for instance a failed read before the delete) is reached on
// `artifact.removed` too by its query key, while a rename leaves block reads alone.
test("a document's delete refreshes a block read with no data and a rename leaves block reads alone", async () => {
  const unpinned = blockQuery("dispatch://CORE-1/artifact/launch-notes#b-intro").queryKey;
  const pinned = blockQuery("dispatch://CORE-1/artifact/launch-notes#b-intro@v2").queryKey;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reached: string[] = [];
  const owners = [unpinned, pinned].map((queryKey) =>
    ownQuery(queryClient, queryKey, () => reached.push(JSON.stringify(queryKey)))
  );
  for (const queryKey of [unpinned, pinned]) {
    await queryClient
      .fetchQuery({
        queryFn: () => Promise.reject(new ApiError(500, { code: "INTERNAL", error: "boom" })),
        queryKey,
      })
      .catch(() => undefined);
  }
  refreshQueries(queryClient, eventRefreshTargets(wayBackEvent("artifact.renamed"), "alice"));
  expect(reached).toEqual([]);
  refreshQueries(queryClient, eventRefreshTargets(wayBackEvent("artifact.removed"), "alice"));
  expect(reached).toEqual([JSON.stringify(unpinned), JSON.stringify(pinned)]);
  for (const owner of owners) owner.stop();
  queryClient.clear();
});
