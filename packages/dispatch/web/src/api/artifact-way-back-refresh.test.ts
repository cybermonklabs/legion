import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import {
  blockQuery,
  questionReferences,
  questionsQuery,
  referencesQuery,
} from "../features/refs/reference-target";

import { ApiError } from "./client";
import { eventRefreshTargets, fileRemovalTargets } from "./event-refresh";
import { ownQuery, refreshQueries } from "./query-refresh";
import type { Artifact, DispatchEvent, ReferenceQuestions } from "./types";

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
// and a restore brings its text back, so both events refresh every block read of that document.
// The delete leaves block reads of another document, a comment or a message alone; the restore
// reads every block read again, since an edge at one of the document's blocks, which the delete
// left out of every answer, comes back with it.
test("an issue document's delete and restore refresh its pinned and unpinned block reads, and a delete leaves other blocks alone", () => {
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
  expect(staleAfter(wayBackEvent("artifact.removed"), reads)).toEqual([
    JSON.stringify(unpinned),
    JSON.stringify(pinned),
  ]);
  expect(staleAfter(wayBackEvent("artifact.restored"), reads)).toEqual(
    reads.map(([queryKey]) => JSON.stringify(queryKey))
  );
});

// A block link to a project's document is keyed by `dispatch://<PROJECT>/artifact/<slug>#b-...`,
// pinned or not. A delete and a restore refresh every block read of that document; the delete
// leaves another document's, another project's, or a comment's block on the document alone, and
// the restore reads every block read again, for the edges at the document's blocks it gives back.
test("a project document's delete and restore refresh its pinned and unpinned block reads, and a delete leaves other blocks alone", () => {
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
  expect(staleAfter(wayBackEvent("artifact.removed", null), reads)).toEqual([
    JSON.stringify(unpinned),
    JSON.stringify(pinned),
  ]);
  expect(staleAfter(wayBackEvent("artifact.restored", null), reads)).toEqual(
    reads.map(([queryKey]) => JSON.stringify(queryKey))
  );
});

// A block read that holds no data, as one made while its document was deleted, which answered
// `410 ARTIFACT_DELETED`, does, is reached by the document's address in its query key: a delete
// reaches the document's own, pinned and unpinned, on an issue's document and on a project's, and
// leaves another document's alone; a restore reads every block read again, the document's own
// failed ones among them.
test("a document's delete and restore refresh its pinned and unpinned block reads that hold no data, and a delete leaves another document's alone", async () => {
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
    for (const [type, expected] of [
      ["artifact.removed", [unpinned, pinned]],
      ["artifact.restored", [unpinned, pinned, other]],
    ] as const) {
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
      refreshQueries(queryClient, eventRefreshTargets(wayBackEvent(type, issueKey), "alice"));
      expect(reached).toEqual(expected.map((queryKey) => JSON.stringify(queryKey)));
      for (const owner of owners) owner.stop();
      queryClient.clear();
    }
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

/** The question map `GET /api/v1/references/questions` answers for a text of `document`: the
 *  document the text belongs to and its one question block, which ask-1 settled. */
function questionMap(document: string): ReferenceQuestions {
  return {
    document,
    questions: [
      { ask: "ask-1", block_id: "launch-date", reference: "dispatch://CORE-1/ask/ask-1" },
    ],
  };
}

// A text draws its `#id`s from the map of the document it belongs to (`useQuestionMap`): the
// document's own read (`["references", "questions", "artifact", <id>]`), once the read of the
// text's source has named that document. A delete makes both answer `410 ARTIFACT_DELETED` and a
// restore gives the map back, so both events read again the document's own map and each source
// map that names the document, on an issue's document and on a project's, and leave the maps of
// another document alone. A correction moves no question block and reads none of them.
test("a document's delete and restore read again its own question map and each source map naming it, and leave another document's alone", () => {
  const own = questionsQuery({ id: "artifact-3", issue: undefined, kind: "artifact" }).queryKey;
  const comment = questionsQuery({ id: "comment-1", issue: "CORE-1", kind: "comment" }).queryKey;
  const otherDocument = questionsQuery({
    id: "artifact-4",
    issue: undefined,
    kind: "artifact",
  }).queryKey;
  const otherComment = questionsQuery({
    id: "comment-9",
    issue: "CORE-1",
    kind: "comment",
  }).queryKey;
  const reads = [
    [own, questionMap("artifact-3")],
    [comment, questionMap("artifact-3")],
    [otherDocument, questionMap("artifact-4")],
    [otherComment, questionMap("artifact-4")],
  ] as const;
  for (const issueKey of ["CORE-1", null] as const) {
    for (const type of ["artifact.removed", "artifact.restored"] as const) {
      expect(staleAfter(wayBackEvent(type, issueKey), reads)).toEqual([
        JSON.stringify(own),
        JSON.stringify(comment),
      ]);
    }
    expect(staleAfter(wayBackEvent("artifact.renamed", issueKey), reads)).toEqual([]);
  }
});

// A comment on the document read while the document was deleted had its question map refused
// `410 ARTIFACT_DELETED` and holds no map, so it never learned the document's id, and the page
// started no read of the document's own map: each `#id` in it was plain text. The refusal names no
// document, so the restore reads again every source map that holds no data and answered it, and
// the document's own map; read again, the comment's map names the document, whose map resolves
// the `#id`. Another document's own map refused the same way, whose key names that document, and
// a source map refused for another reason stand. The refresh reaches a failed read through an
// owner (`ownQuery`), which here reads it again as a drawn text does.
test("a document's restore reads again a comment's question map that answered 410 while it was deleted, whose #id then resolves", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let deleted = true;
  const whileDeleted = (document: string) => () =>
    deleted
      ? Promise.reject(new ApiError(410, { code: "ARTIFACT_DELETED", error: "deleted" }))
      : Promise.resolve(questionMap(document));
  const comment = questionsQuery({ id: "comment-1", issue: "CORE-1", kind: "comment" }).queryKey;
  const own = questionsQuery({ id: "artifact-3", issue: undefined, kind: "artifact" }).queryKey;
  const otherDocument = questionsQuery({
    id: "artifact-4",
    issue: undefined,
    kind: "artifact",
  }).queryKey;
  const noDocument = questionsQuery({ id: "comment-9", issue: "CORE-1", kind: "comment" }).queryKey;
  const answers: readonly (readonly [QueryKey, () => Promise<ReferenceQuestions>])[] = [
    [comment, whileDeleted("artifact-3")],
    [own, whileDeleted("artifact-3")],
    [
      otherDocument,
      () => Promise.reject(new ApiError(410, { code: "ARTIFACT_DELETED", error: "deleted" })),
    ],
    [
      noDocument,
      () =>
        Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "belongs to no document" })),
    ],
  ];
  const reached: string[] = [];
  const readsAgain: Promise<void>[] = [];
  const owners = answers.map(([queryKey]) =>
    ownQuery(queryClient, queryKey, () => {
      reached.push(JSON.stringify(queryKey));
      readsAgain.push(queryClient.refetchQueries({ exact: true, queryKey }));
    })
  );
  for (const [queryKey, queryFn] of answers) {
    await queryClient.fetchQuery({ queryFn, queryKey }).catch(() => undefined);
  }
  deleted = false;
  refreshQueries(queryClient, eventRefreshTargets(wayBackEvent("artifact.restored"), "alice"));
  await Promise.all(readsAgain);
  expect([...reached].sort()).toEqual([JSON.stringify(comment), JSON.stringify(own)].sort());
  const document = queryClient.getQueryData<ReferenceQuestions>(comment)?.document;
  expect(document).toBe("artifact-3");
  const documentMap = questionsQuery({ id: document ?? "", issue: undefined, kind: "artifact" });
  expect(questionReferences(queryClient.getQueryData(documentMap.queryKey))).toEqual({
    "launch-date": "dispatch://CORE-1/ask/ask-1",
  });
  for (const owner of owners) owner.stop();
  queryClient.clear();
});

// A document's own Referenced by read and the read of its parts (`part_of`), both keyed by its
// address, answer its node with the delete's mark, and leave out every edge at one of its blocks
// while it is deleted. Both events refresh them, on an issue's document and on a project's; the
// delete leaves another document's and another project's alone, and the restore reads every
// Referenced by read again, for the edges at the document's blocks it gives back.
test("a document's delete and restore refresh its Referenced by and its parts, and a delete leaves another document's alone", () => {
  const node = (id: string) => ({ edges: [], node: { id, kind: "artifact" } });
  for (const [issueKey, owner] of [
    ["CORE-1", "CORE-1"],
    [null, "CORE"],
  ] as const) {
    const panel = referencesQuery(`dispatch://${owner}/artifact/launch-notes`).queryKey;
    const parts = ["references", "to", `dispatch://${owner}/artifact/launch-notes`, "part_of"];
    const otherDocument = referencesQuery(`dispatch://${owner}/artifact/release-notes`).queryKey;
    const otherOwner = referencesQuery("dispatch://OPS/artifact/launch-notes").queryKey;
    const reads = [
      [panel, node("artifact-3")],
      [parts, node("artifact-3")],
      [otherDocument, node("artifact-4")],
      [otherOwner, node("artifact-5")],
    ] as const;
    expect(staleAfter(wayBackEvent("artifact.removed", issueKey), reads)).toEqual([
      JSON.stringify(panel),
      JSON.stringify(parts),
    ]);
    expect(staleAfter(wayBackEvent("artifact.restored", issueKey), reads)).toEqual(
      reads.map(([queryKey]) => JSON.stringify(queryKey))
    );
  }
});

// A document's own Referenced by read that holds no data, as one that failed does, names nothing
// to test, so both events reach it by its key, on an issue's document and on a project's. The
// delete leaves another document's failed read alone, and the restore reads it again with every
// Referenced by read.
test("a document's delete and restore refresh its own Referenced by read with no data, and a delete leaves another document's alone", async () => {
  for (const [issueKey, owner] of [
    ["CORE-1", "CORE-1"],
    [null, "CORE"],
  ] as const) {
    const panel = referencesQuery(`dispatch://${owner}/artifact/launch-notes`).queryKey;
    const other = referencesQuery(`dispatch://${owner}/artifact/release-notes`).queryKey;
    for (const [type, expected] of [
      ["artifact.removed", [panel]],
      ["artifact.restored", [panel, other]],
    ] as const) {
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const reached: string[] = [];
      const owners = [panel, other].map((queryKey) =>
        ownQuery(queryClient, queryKey, () => reached.push(JSON.stringify(queryKey)))
      );
      for (const queryKey of [panel, other]) {
        await queryClient
          .fetchQuery({
            queryFn: () => Promise.reject(new ApiError(500, { code: "INTERNAL", error: "boom" })),
            queryKey,
          })
          .catch(() => undefined);
      }
      refreshQueries(queryClient, eventRefreshTargets(wayBackEvent(type, issueKey), "alice"));
      expect(reached).toEqual(expected.map((queryKey) => JSON.stringify(queryKey)));
      for (const each of owners) each.stop();
      queryClient.clear();
    }
  }
});

// A project document's page and an ask card on it list the document's subscribers
// (`["subscribers", <id>]`), which a delete answers `410 ARTIFACT_DELETED` and a restore lists
// again. Both events refresh that read and leave another document's and an issue's alone.
test("a project document's delete and restore refresh its subscribers and leave another's alone", () => {
  const reads = [
    [["subscribers", "artifact-3"], []],
    [["subscribers", "artifact-4"], []],
    [["subscribers", "CORE-1"], []],
  ] as const;
  for (const type of ["artifact.removed", "artifact.restored"] as const) {
    expect(staleAfter(wayBackEvent(type, null), reads)).toEqual([
      JSON.stringify(["subscribers", "artifact-3"]),
    ]);
  }
});

// The issue's references read (the Artifacts tab's) carries each document it reaches with the
// delete's mark, and leaves out every edge at a block of a deleted one, so an issue document's
// delete and restore refresh that issue's read. The delete leaves another issue's alone, and the
// restore reads every issue's references read again, for the rows at the document's blocks it
// gives back.
test("an issue document's delete and restore refresh the issue's references, and a delete leaves another issue's alone", () => {
  const references = { linked_from: [], links: [], members: [], truncated: false };
  const reads = [
    [["issue", "CORE-1", "references"], references],
    [["issue", "CORE-2", "references"], references],
  ] as const;
  expect(staleAfter(wayBackEvent("artifact.removed"), reads)).toEqual([
    JSON.stringify(["issue", "CORE-1", "references"]),
  ]);
  expect(staleAfter(wayBackEvent("artifact.restored"), reads)).toEqual(
    reads.map(([queryKey]) => JSON.stringify(queryKey))
  );
});

/** An edge of a graph read from `node`, the other end of the edge, as `GET /api/v1/references`
 *  lists it. */
function edgeFrom(node: { readonly id: string; readonly kind: string; readonly parent?: unknown }) {
  return { created_at: "2026-11-10T00:00:00Z", direction: "in", kind: "mentions", node };
}

// A Referenced by read of another node lists each edge with its other end's node, which for the
// deleted document carries the delete's mark (`ReferencedBy` draws it), and which for a block of
// it is left out while it is deleted. A delete refreshes each read that holds such an edge,
// whether the page reads another document's panel or an issue's, on an issue's document and on a
// project's, and leaves a read whose edges hold another document, or a comment, alone; a restore
// reads every Referenced by read again, these among them.
test("a document's delete and restore refresh another node's Referenced by read that lists an edge from it, and a delete leaves one that does not alone", () => {
  const fromDocument = referencesQuery("dispatch://CORE-1/artifact/release-notes").queryKey;
  const fromBlock = referencesQuery("dispatch://CORE-2").queryKey;
  const fromOther = referencesQuery("dispatch://CORE-3").queryKey;
  const reads = [
    [
      fromDocument,
      {
        edges: [edgeFrom({ id: "artifact-3", kind: "artifact" })],
        node: { id: "artifact-4", kind: "artifact" },
      },
    ],
    [
      fromBlock,
      {
        edges: [
          edgeFrom({
            id: "CORE-1/launch-notes#intro",
            kind: "block",
            parent: { id: "artifact-3", kind: "artifact" },
          }),
        ],
        node: { id: "CORE-2", kind: "issue" },
      },
    ],
    [
      fromOther,
      {
        edges: [
          edgeFrom({ id: "artifact-4", kind: "artifact" }),
          edgeFrom({ id: "comment-1", kind: "comment" }),
        ],
        node: { id: "CORE-3", kind: "issue" },
      },
    ],
  ] as const;
  for (const issueKey of ["CORE-1", null] as const) {
    expect(staleAfter(wayBackEvent("artifact.removed", issueKey), reads)).toEqual([
      JSON.stringify(fromDocument),
      JSON.stringify(fromBlock),
    ]);
    expect(staleAfter(wayBackEvent("artifact.restored", issueKey), reads)).toEqual(
      reads.map(([queryKey]) => JSON.stringify(queryKey))
    );
  }
});

// Another issue's references read (the Artifacts tab's) holds the deleted document where the
// issue links to it or is linked from it, each row with the document's node and its mark, or, from
// a build before the one-hop read, as one of its members, read whole with the mark. A delete
// refreshes each such read, on an issue's document and on a project's, and leaves an issue's read
// that holds only other documents alone; a restore reads every issue's references read again,
// these among them.
test("a document's delete and restore refresh another issue's references read that holds it, and a delete leaves one that does not alone", () => {
  const via = { kind: "mentions" };
  const row = (id: string) => ({
    kinds: ["mentions"],
    name: id,
    node: { id, kind: "artifact" },
    via,
  });
  const links = ["issue", "CORE-2", "references"];
  const linkedFrom = ["issue", "CORE-3", "references"];
  const members = ["issue", "CORE-4", "references"];
  const other = ["issue", "CORE-9", "references"];
  const reads = [
    [links, { linked_from: [], links: [row("artifact-3")], members: [], truncated: false }],
    [linkedFrom, { linked_from: [row("artifact-3")], links: [], members: [], truncated: false }],
    [members, { members: [{ artifact: { id: "artifact-3" }, depth: 1, via }], truncated: false }],
    [
      other,
      {
        linked_from: [row("artifact-4")],
        links: [row("artifact-5")],
        members: [{ artifact: { id: "artifact-4" }, depth: 1, via }],
        truncated: false,
      },
    ],
  ] as const;
  for (const issueKey of ["CORE-1", null] as const) {
    expect(staleAfter(wayBackEvent("artifact.removed", issueKey), reads)).toEqual([
      JSON.stringify(links),
      JSON.stringify(linkedFrom),
      JSON.stringify(members),
    ]);
    expect(staleAfter(wayBackEvent("artifact.restored", issueKey), reads)).toEqual(
      reads.map(([queryKey]) => JSON.stringify(queryKey))
    );
  }
});

// A restore gives back every edge at one of the document's blocks, which the delete left out of
// every answer. Another node's Referenced by read whose only edge from the document was at one of
// its blocks holds nothing that names the document, so the restore reads every Referenced by read
// again, on an issue's document and on a project's; the delete, which reads only those that hold
// the document, leaves it alone.
test("a document's restore reads again another node's Referenced by read whose only edge from it, at one of its blocks, its answer left out", () => {
  const panel = referencesQuery("dispatch://CORE-2").queryKey;
  const reads = [
    [
      panel,
      {
        edges: [edgeFrom({ id: "comment-1", kind: "comment" })],
        node: { id: "CORE-2", kind: "issue" },
      },
    ],
  ] as const;
  for (const issueKey of ["CORE-1", null] as const) {
    expect(staleAfter(wayBackEvent("artifact.restored", issueKey), reads)).toEqual([
      JSON.stringify(panel),
    ]);
    expect(staleAfter(wayBackEvent("artifact.removed", issueKey), reads)).toEqual([]);
  }
});

// Another issue's references read whose only row at the document is a link to one of its blocks
// lost that row with the delete, so while the document is deleted it holds nothing that names the
// document. The restore gives the row back, so it reads every issue's references read again, on an
// issue's document and on a project's; the delete, which reads only those that hold the document,
// leaves it alone.
test("a document's restore reads again another issue's references read whose only row at it, a link to one of its blocks, its answer left out", () => {
  const references = ["issue", "CORE-2", "references"];
  const otherRow = {
    kinds: ["mentions"],
    name: "Release notes",
    node: { id: "artifact-4", kind: "artifact" },
    via: { kind: "mentions" },
  };
  const reads = [
    [references, { linked_from: [], links: [otherRow], members: [], truncated: false }],
  ] as const;
  for (const issueKey of ["CORE-1", null] as const) {
    expect(staleAfter(wayBackEvent("artifact.restored", issueKey), reads)).toEqual([
      JSON.stringify(references),
    ]);
    expect(staleAfter(wayBackEvent("artifact.removed", issueKey), reads)).toEqual([]);
  }
});

// Deleting a single version of a file appends `artifact.removed` with `version` in its payload.
// It refreshes the artifact's versions (`["artifact", id]`, `["artifacts", key]` or
// `["project", project, "artifacts"]`, and `["artifact-ref", …]`) as well as pinned
// `reference-targets` reads naming that version.
test("artifact.removed with a version refreshes the artifact's versions and pinned reference-targets", () => {
  const baseIssue = wayBackEvent("artifact.removed", "CORE-1");
  const issueVersionDelete = {
    ...baseIssue,
    payload: { ...baseIssue.payload, version: 1 },
  } as DispatchEvent;
  const pinnedTargetKey = ["reference-targets", ["dispatch://CORE-1/artifact/launch-notes@v1"]];
  const issueReads = [
    [["artifact", "artifact-3"], { id: "artifact-3", versions: [] }],
    [["artifact", "artifact-3", "version", 1], { version: 1 }],
    [["artifacts", "CORE-1"], []],
    [["issue", "CORE-1"], { key: "CORE-1" }],
    [pinnedTargetKey, { targets: [] }],
  ] as const;
  expect(staleAfter(issueVersionDelete, issueReads)).toEqual([
    JSON.stringify(["artifact", "artifact-3"]),
    JSON.stringify(["artifact", "artifact-3", "version", 1]),
    JSON.stringify(["artifacts", "CORE-1"]),
    JSON.stringify(["issue", "CORE-1"]),
    JSON.stringify(pinnedTargetKey),
  ]);

  const baseProject = wayBackEvent("artifact.removed", null);
  const projectVersionDelete = {
    ...baseProject,
    payload: { ...baseProject.payload, version: 1 },
  } as DispatchEvent;
  const pinnedProjectKey = ["reference-targets", ["dispatch://CORE/artifact/launch-notes@v1"]];
  const projectReads = [
    [["artifact", "artifact-3"], { id: "artifact-3", versions: [] }],
    [["artifact-ref", "CORE/launch-notes"], { id: "artifact-3" }],
    [["project", "CORE", "artifacts"], []],
    [pinnedProjectKey, { targets: [] }],
  ] as const;
  expect(staleAfter(projectVersionDelete, projectReads)).toEqual([
    JSON.stringify(["artifact", "artifact-3"]),
    JSON.stringify(["artifact-ref", "CORE/launch-notes"]),
    JSON.stringify(["project", "CORE", "artifacts"]),
    JSON.stringify(pinnedProjectKey),
  ]);
});

// The tab that deletes a file or one version of it refreshes, whether or not its live stream is
// up, what the delete's own `artifact.removed` refreshes (`fileRemovalTargets`): among them the
// summary a reference to the file draws from - its issue's, or a project file's own - and the
// names reads of its address, pinned and unpinned, which events alone keep fresh.
test("a file's delete in its own tab refreshes the summary that lists it and the names reads of its address", () => {
  const file: Artifact = {
    created_at: "2026-11-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-3",
    issue_key: "CORE-1",
    kind: "image",
    name: "Launch notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE-1/launch-notes",
    session_id: null,
    slug: "launch-notes",
    versions: [],
  };
  const owners = [
    [file, ["issue-summary", "CORE-1"], "dispatch://CORE-1/artifact/launch-notes"],
    [
      { ...file, issue_key: null, ref_key: "CORE/launch-notes" },
      ["doc-summary", "CORE", "launch-notes"],
      "dispatch://CORE/artifact/launch-notes",
    ],
  ] as const;
  for (const [removed, summary, address] of owners) {
    for (const version of [undefined, 1]) {
      const reads = [
        [summary, { id: "artifact-3", kind: "image", latest_version: 2, name: "Launch notes" }],
        [["reference-targets", [address]], { targets: [] }],
        [["reference-targets", [`${address}@v1`]], { targets: [] }],
      ] as const;
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      for (const [queryKey, data] of reads) queryClient.setQueryData(queryKey, data);
      refreshQueries(queryClient, fileRemovalTargets(removed, version, "alice"));
      const fresh = reads
        .filter(([queryKey]) => queryClient.getQueryState(queryKey)?.isInvalidated !== true)
        .map(([queryKey]) => JSON.stringify(queryKey));
      expect(fresh, `the delete of ${removed.ref_key} at version ${version}`).toEqual([]);
      queryClient.clear();
    }
  }
});
