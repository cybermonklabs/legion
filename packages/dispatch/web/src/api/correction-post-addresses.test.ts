import { expect, test } from "bun:test";
import type { DispatchEvent, ReferenceTarget } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { markCorrectedPost } from "./corrected-post";
import { eventRefreshTargets } from "./event-refresh";
import { referenceTargetsQuery } from "./queries";
import { refreshQueries } from "./query-refresh";

const POST = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d";
const OTHER = "a1b2c3d4-9999-4999-8999-999999999999";
const ALICE = { id: "alice", kind: "user" } as const;

function correction(type: DispatchEvent["type"], payload: Record<string, unknown> = {}) {
  return {
    actor: ALICE,
    artifact_id: null,
    created_at: "2026-11-19T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: { id: POST, issue_key: "CORE-1", ...payload },
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

function refreshedNames(event: DispatchEvent, held: readonly string[][]): string[][] {
  const client = new QueryClient();
  for (const refs of held) {
    client.setQueryData(referenceTargetsQuery(refs).queryKey, { targets: [] });
  }
  refreshQueries(client, eventRefreshTargets(event, "bob"));
  return held.filter(
    (refs) => client.getQueryState(referenceTargetsQuery(refs).queryKey)?.isInvalidated === true
  );
}

test("a correction refreshes a names read naming the post by its whole id in any form, under any owner", () => {
  const forms = {
    comment: [
      [`dispatch://CORE-2/comment/${POST}#b-b1`],
      [`dispatch://CORE-2/comment/${POST}#b-b1@v2`],
      [`dispatch://CORE-12/comment/${POST}`],
      [`dispatch://ACME/artifact/roadmap-md/comment/${POST}`],
      [`dispatch://ACME/artifact/roadmap-md@v2/comment/${POST}`],
      [`dispatch://ACME/artifact/roadmap-md/comment/${POST}#b-b1`],
    ],
    message: [[`dispatch://CORE-2/message/${POST}#b-b1`], [`dispatch://CORE-12/message/${POST}`]],
  };
  for (const type of [
    "comment.edited",
    "comment.deleted",
    "message.edited",
    "message.deleted",
  ] as const) {
    const naming = type.startsWith("comment") ? forms.comment : forms.message;
    expect(refreshedNames(correction(type), naming), type).toEqual(naming);
  }
});

test("a correction leaves alone a names read naming the post by no form the server reads as the post", () => {
  const short = POST.slice(0, 8);
  const own = [[`dispatch://CORE-1/comment/${short}`]];
  const none = [
    [`dispatch://CORE-2/comment/${short}`],
    [`dispatch://CORE-2/comment/${POST.slice(0, 13)}`],
    [`dispatch://CORE-2/comment/${POST.toUpperCase()}`],
    [`dispatch://CORE-2/comment/${POST.replaceAll("-", "")}`],
    [`dispatch://CORE-2/message/${POST}`],
    [`dispatch://CORE-2/ask/${POST}`],
    [`dispatch://CORE-12/comment/${OTHER}`],
    [`dispatch://ACME/artifact/roadmap-md/comment/${short}`],
  ];
  for (const type of ["comment.edited", "comment.deleted"] as const) {
    expect(refreshedNames(correction(type), [...own, ...none]), type).toEqual(own);
  }
  expect(
    refreshedNames(correction("ask.edited", { anchor: null }), [[`dispatch://CORE-2/ask/${POST}`]])
  ).toEqual([]);
});

function member(ref: string, fields: Partial<ReferenceTarget> = {}): ReferenceTarget {
  return { gone: false, kind: "comment", name: "Hold the deploy.", ref, ...fields };
}

const tree = { content: [], type: "doc" };
const ANSWER = [
  member(`dispatch://CORE-2/comment/${POST}`),
  member(`dispatch://CORE-2/comment/${POST}#b-b1`, {
    kind: "block",
    name: "The first block.",
    text_tree: tree,
  }),
  member(`dispatch://CORE-1/comment/${POST.slice(0, 8)}`),
  member(`dispatch://CORE-2/comment/${POST.slice(0, 8)}`, { name: "Another CORE-2 comment." }),
  member(`dispatch://CORE-1/comment/${POST.slice(0, 9)}`, {
    ambiguous: true,
    gone: true,
    name: "",
  }),
  member(`dispatch://CORE-12/comment/${OTHER}`, { name: "Another post." }),
  member(`dispatch://CORE-2/message/${POST}`, { kind: "message", name: "A message." }),
];
const KEY = referenceTargetsQuery(ANSWER.map((target) => target.ref)).queryKey;
const UNRELATED = referenceTargetsQuery([`dispatch://CORE-12/comment/${OTHER}`]).queryKey;

function marked(event: DispatchEvent) {
  const client = new QueryClient();
  client.setQueryData(KEY, { targets: ANSWER });
  const unrelated = { targets: [member(`dispatch://CORE-12/comment/${OTHER}`)] };
  client.setQueryData(UNRELATED, unrelated);
  void client.invalidateQueries({ exact: true, queryKey: UNRELATED, refetchType: "none" });
  markCorrectedPost(client, event);
  return {
    targets: client.getQueryData<{ targets: ReferenceTarget[] }>(KEY)?.targets,
    unrelated: {
      same: client.getQueryData(UNRELATED) === unrelated,
      stale: client.getQueryState(UNRELATED)?.isInvalidated,
    },
  };
}

test("a delete writes its mark into each kept member naming the post, and no other", () => {
  const deletion = { deleted_at: "2026-11-19T00:00:00Z", deleted_by: ALICE };
  const [whole, block, own, ...untouched] = ANSWER;
  expect(marked(correction("comment.deleted", deletion))).toEqual({
    targets: [
      { ...whole, ...deletion, name: "" },
      { gone: true, kind: "block", name: "", ref: block?.ref ?? "", ...deletion },
      { ...own, ...deletion, name: "" },
      ...untouched,
    ],
    unrelated: { same: true, stale: true },
  });
  const anonymous = marked(correction("comment.deleted", { ...deletion, deleted_by: null }));
  expect(anonymous.targets?.[0]).toEqual({ ...whole, deleted_at: deletion.deleted_at, name: "" });
});

test("an edit writes its time into each kept member naming the post, and no other", () => {
  const editedAt = "2026-11-19T00:00:00Z";
  const [whole, block, own, ...untouched] = ANSWER;
  expect(marked(correction("comment.edited", { edited_at: editedAt }))).toEqual({
    targets: [
      { ...whole, edited_at: editedAt },
      { ...block, edited_at: editedAt } as ReferenceTarget,
      { ...own, edited_at: editedAt },
      ...untouched,
    ],
    unrelated: { same: true, stale: true },
  });
  const message = marked(correction("message.edited", { edited_at: editedAt }));
  expect(message.targets?.map((target) => target.edited_at ?? null)).toEqual([
    null,
    null,
    null,
    null,
    null,
    null,
    editedAt,
  ]);
});
