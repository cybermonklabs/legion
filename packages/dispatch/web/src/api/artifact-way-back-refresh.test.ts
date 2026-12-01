import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";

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
