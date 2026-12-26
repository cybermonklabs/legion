import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import {
  blockQuery,
  questionReferences,
  questionsQuery,
  referencesQuery,
} from "../features/refs/reference-target";

import { ApiError } from "./client";
import { eventRefreshTargets } from "./event-refresh";
import { ownQuery, refreshQueries } from "./query-refresh";
import type { DispatchEvent, ReferenceQuestions } from "./types";

type WayBackType = "artifact.renamed" | "artifact.removed" | "artifact.restored";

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

function refreshedKeys(event: DispatchEvent): string[] {
  return eventRefreshTargets(event, "alice").map((target) => JSON.stringify(target.queryKey));
}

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

test("a correction, a delete and a restore refresh the issue's document list, the document and the summary", () => {
  for (const type of ["artifact.renamed", "artifact.removed", "artifact.restored"] as const) {
    const keys = refreshedKeys(wayBackEvent(type));
    expect(keys).toContain(JSON.stringify(["artifacts", "CORE-1"]));
    expect(keys).toContain(JSON.stringify(["artifact", "artifact-3"]));
    expect(keys).toContain(JSON.stringify(["issue-summary", "CORE-1"]));
    expect(keys).toContain(JSON.stringify(["references", "to", "dispatch://CORE-1"]));
    expect(keys).not.toContain(JSON.stringify(["issue", "CORE-1", "coverage"]));
  }
});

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

test("a project document's correction, delete and restore refresh its list, its page and its reference summary", () => {
  for (const type of ["artifact.renamed", "artifact.removed", "artifact.restored"] as const) {
    const keys = refreshedKeys(wayBackEvent(type, null));
    expect(keys).toContain(JSON.stringify(["project", "CORE", "artifacts"]));
    expect(keys).toContain(JSON.stringify(["artifact", "artifact-3"]));
    expect(keys).toContain(JSON.stringify(["artifact-ref"]));
    expect(keys).toContain(JSON.stringify(["doc-summary", "CORE"]));
  }
});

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

function questionMap(document: string): ReferenceQuestions {
  return {
    document,
    questions: [
      { ask: "ask-1", block_id: "launch-date", reference: "dispatch://CORE-1/ask/ask-1" },
    ],
  };
}

test("a document's delete and restore read again its own question map and each source map naming it, and leave another document's alone", () => {
  const own = questionsQuery({ id: "artifact-3", kind: "artifact" }).queryKey;
  const comment = questionsQuery({ id: "comment-1", kind: "comment" }).queryKey;
  const otherDocument = questionsQuery({ id: "artifact-4", kind: "artifact" }).queryKey;
  const otherComment = questionsQuery({ id: "comment-9", kind: "comment" }).queryKey;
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

test("a document's restore reads again a comment's question map that answered 410 while it was deleted, whose #id then resolves", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let deleted = true;
  const whileDeleted = (document: string) => () =>
    deleted
      ? Promise.reject(new ApiError(410, { code: "ARTIFACT_DELETED", error: "deleted" }))
      : Promise.resolve(questionMap(document));
  const comment = questionsQuery({ id: "comment-1", kind: "comment" }).queryKey;
  const own = questionsQuery({ id: "artifact-3", kind: "artifact" }).queryKey;
  const otherDocument = questionsQuery({ id: "artifact-4", kind: "artifact" }).queryKey;
  const noDocument = questionsQuery({ id: "comment-9", kind: "comment" }).queryKey;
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
  const documentMap = questionsQuery({ id: document ?? "", kind: "artifact" });
  expect(questionReferences(queryClient.getQueryData(documentMap.queryKey))).toEqual({
    "launch-date": "dispatch://CORE-1/ask/ask-1",
  });
  for (const owner of owners) owner.stop();
  queryClient.clear();
});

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

test("a document's delete and restore refresh its own Referenced by read with no data, and a delete leaves another document's alone", async () => {
  for (const [issueKey, owner] of [
    ["CORE-1", "CORE-1"],
    [null, "CORE"],
  ] as const) {
    const panel = referencesQuery(`dispatch://${owner}/artifact/launch-notes`).queryKey;
    const name = [...panel, "node"];
    const other = referencesQuery(`dispatch://${owner}/artifact/release-notes`).queryKey;
    for (const [type, expected] of [
      ["artifact.removed", [panel, name]],
      ["artifact.restored", [panel, name, other]],
    ] as const) {
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const reached: string[] = [];
      const owners = [panel, name, other].map((queryKey) =>
        ownQuery(queryClient, queryKey, () => reached.push(JSON.stringify(queryKey)))
      );
      for (const queryKey of [panel, name, other]) {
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

function edgeFrom(node: { readonly id: string; readonly kind: string; readonly parent?: unknown }) {
  return { created_at: "2026-11-10T00:00:00Z", direction: "in", kind: "mentions", node };
}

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

test("a remote document removal refreshes closed reference counts and opened pages", () => {
  const counts = ["issue", "CORE-2", "references"];
  const page = ["issue", "CORE-2", "references", "out"];
  const summary = ["issue", "CORE-2", "summary"];
  const reads = [
    [counts, { referenced_by_count: 0, references_count: 1, truncated: false }],
    [
      page,
      {
        pageParams: [0],
        pages: [
          {
            items: [
              {
                also_references: false,
                row: {
                  kinds: ["mentions"],
                  name: "Launch notes",
                  node: { id: "artifact-3", kind: "artifact" },
                  via: { id: "comment-1", kind: "comment" },
                },
              },
            ],
            limit: 50,
            offset: 0,
            total: 1,
          },
        ],
      },
    ],
    [summary, {}],
  ] as const;
  expect(staleAfter(wayBackEvent("artifact.removed", "CORE-1"), reads)).toEqual([
    JSON.stringify(counts),
    JSON.stringify(page),
  ]);
});

test("a citation refreshes the cited issue's detail forms, reference counts and opened pages without refreshing unrelated references", () => {
  const shared = ["issue", "CORE-2"];
  const stored = ["issue", "CORE-2", "page", "stored"];
  const storedOrLive = ["issue", "CORE-2", "page", "stored_or_live"];
  const counts = ["issue", "CORE-2", "references"];
  const outgoing = ["issue", "CORE-2", "references", "out"];
  const incoming = ["issue", "CORE-2", "references", "in"];
  const unrelated = ["issue", "CORE-3", "references", "in"];
  const summary = ["issue", "CORE-2", "summary"];
  const reads = [shared, stored, storedOrLive, counts, outgoing, incoming, unrelated, summary].map(
    (queryKey) => [queryKey, {}] as const
  );
  const event = {
    ...wayBackEvent("artifact.restored"),
    payload: {
      id: "message-1",
      references_changed: [{ id: "CORE-2", kind: "issue" }],
    },
    type: "message.created",
  } as unknown as DispatchEvent;

  expect(staleAfter(event, reads)).toEqual(
    [shared, stored, storedOrLive, counts, outgoing, incoming].map((key) => JSON.stringify(key))
  );
});
