import { beforeAll, expect, test } from "bun:test";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { NodeAnswer, TreeNode } from "./issue-tree";
import { threadMarks } from "./outline-thread-read";
import type { NodeType } from "./page-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-1";

function node(
  type: NodeType,
  id: string,
  at: string,
  children: readonly TreeNode[] = [],
  answer?: NodeAnswer
): TreeNode {
  const kind = type === "issue" ? undefined : type;
  return {
    alsoUnder: [],
    ...(answer === undefined ? {} : { answer }),
    at,
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id,
    question: false,
    ...(kind === undefined ? {} : { reference: `dispatch://${KEY}/${kind}/${id}` }),
    replaced: false,
    text: id,
    transcluded: false,
    type,
    waiting: false,
  } as TreeNode;
}

test("each thread of the outline is marked on its newest write's row, under the thread's id", () => {
  const answer: NodeAnswer = {
    at: "2026-11-15T10:09:00Z",
    by: { id: "alice", kind: "user" },
    selected: [],
    text: "Yes.",
  };
  const root = node("issue", KEY, "2026-11-15T09:00:00Z", [
    node("comment", "c1", "2026-11-15T10:00:00Z", [
      node("comment", "c2", "2026-11-15T10:05:00Z", [
        node("comment", "c3", "2026-11-15T10:07:00Z"),
      ]),
      node("comment", "c4", "2026-11-15T10:06:00Z"),
    ]),
    node(
      "ask",
      "a1",
      "2026-11-15T10:01:00Z",
      [node("comment", "c5", "2026-11-15T10:08:00Z")],
      answer
    ),
    node(
      "ask",
      "a2",
      "2026-11-15T10:02:00Z",
      [node("comment", "c6", "2026-11-15T10:10:00Z")],
      answer
    ),
    node("message", "m1", "2026-11-15T10:03:00Z"),
  ]);

  expect(Object.fromEntries(threadMarks(root))).toEqual({
    c3: { at: "2026-11-15T10:07:00Z", issueKey: KEY, threadId: "c1" },
    a1: { at: "2026-11-15T10:09:00Z", issueKey: KEY, threadId: "a1" },
    c6: { at: "2026-11-15T10:10:00Z", issueKey: KEY, threadId: "a2" },
  });
});
