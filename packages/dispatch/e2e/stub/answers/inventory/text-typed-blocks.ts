/** Inventory entries for `e2e/text-typed-blocks.stub.e2e.ts`: the Conversation of one issue whose
 *  one comment is a decision block, in the text-typed-blocks state (`states/text-typed-blocks.ts`).
 *
 *  The comment's body is `texts.json`'s `text-typed-blocks-decision-body`, in the body mode
 *  `api/text_trees.go` reads a comment in. The shell's reads, the project list and the issue's
 *  empty asks, handoffs, messages and subscribers are entries of other families
 *  (`rows/text-typed-blocks.ts`). */
import { agentStates } from "../builders/agents";
import { issueComments } from "../builders/comments";
import { issueDetail, issueEvents } from "../builders/issues";
import { defineGetEntry, deriveCommentThreadPage, deriveGetEntry } from "../get-entry";
import { TEXT_TYPED_BLOCKS_TITLE, textTypedBlocksState } from "../states/text-typed-blocks";
import { textWithTree } from "../trees";
import type { InventoryEntry } from "../types";

const ISSUE_CREATED = "2026-12-04T18:11:28.422929Z";
const alice = { kind: "user", id: "alice", proven: true } as const;

export const textTypedBlocksIssue = defineGetEntry(textTypedBlocksState, {
  id: "text-typed-blocks-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.issueKey,
      title: TEXT_TYPED_BLOCKS_TITLE,
      assignee: "alice",
      created_by: alice,
      created_at: ISSUE_CREATED,
      updated_at: ISSUE_CREATED,
      primary_artifact_id: ids.specId,
      comment_count: 1,
      artifacts: [
        {
          id: ids.specId,
          issue_key: ids.issueKey,
          project: "CORE",
          session_id: null,
          ref_key: `${ids.issueKey}/spec`,
          slug: "spec",
          name: "spec.md",
          kind: "doc",
          primary: true,
          created_by: alice,
          created_at: "2026-12-04T18:11:28.423398Z",
          versions: [
            {
              number: 1,
              named: false,
              summary: null,
              authors: [alice],
              created_at: ISSUE_CREATED,
              size: 0,
            },
          ],
          approval: { state: "draft", latest_version: 1, carries_version: null },
        },
      ],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/last_seq" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "length", pointer: "/open_asks" },
  ],
  minted: ["/created_at", "/updated_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}`,
});

/** The one comment, whose body is the decision block the row reads as a card. */
export const textTypedBlocksIssueComments = defineGetEntry(textTypedBlocksState, {
  id: "text-typed-blocks-issue-comments",
  answer: (ids) =>
    issueComments([
      {
        id: ids.commentId,
        issue_key: ids.issueKey,
        artifact_id: null,
        author: { kind: "session", id: "e2e-text-blocks-agent" },
        ...textWithTree("body", "text-typed-blocks-decision-body"),
        anchor: null,
        reply_to: null,
        answers: null,
        ask_id: null,
        turn: null,
        resolved: false,
        resolved_by: null,
        resolved_at: null,
        edited_at: null,
        deleted_at: null,
        deleted_by: null,
        suggestion: null,
        created_at: "2026-12-04T18:11:28.433202Z",
        mentions: [],
        deliveries: [],
        reply_block: null,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/body" },
    { kind: "value", pointer: "/0/body_tree" },
  ],
  minted: ["/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/comments`,
});

/** The Conversation's read of the same issue's comments, as a page of their threads. */
export const textTypedBlocksIssueCommentsPage = deriveCommentThreadPage(
  textTypedBlocksState,
  textTypedBlocksIssueComments,
  "text-typed-blocks-issue-comments-page"
);

/** The issue's whole event feed, which is the one `issue.created` (the comment, written straight
 *  into `comments`, appends none), whichever window the page reads it with: the first event or
 *  the newest. */
export const textTypedBlocksIssueEvents = defineGetEntry(textTypedBlocksState, {
  id: "text-typed-blocks-issue-events",
  answer: (ids) =>
    issueEvents([
      {
        id: 2,
        issue_key: ids.issueKey,
        artifact_id: null,
        project: "CORE",
        seq: 1,
        type: "issue.created",
        actor: alice,
        notify: true,
        created_at: ISSUE_CREATED,
        payload: {
          key: ids.issueKey,
          rank: "U",
          repo: null,
          claim: null,
          route: null,
          title: TEXT_TYPED_BLOCKS_TITLE,
          labels: [],
          number: 1,
          parent: null,
          status: "triage",
          changed: ["title", "status", "rank", "assignee"],
          project: "CORE",
          advances: [],
          assignee: "alice",
          due_date: null,
          last_seq: 1,
          priority: null,
          ancestors: [],
          closed_at: null,
          blocked_by: [],
          needs: [],
          components: { ids: [], mode: "inherit", reason: null, unknown: [], inherited_from: null },
          created_at: ISSUE_CREATED,
          created_by: alice,
          updated_at: ISSUE_CREATED,
          priority_from: null,
          resolved_repo: null,
          external_links: [],
          plan_artifact_id: "",
          advances_revision: 0,
          resolved_priority: null,
          primary_artifact_id: ids.specId,
          decisions_artifact_id: "",
          verification_artifact_id: "",
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/seq" },
    { kind: "value", pointer: "/0/type" },
    { kind: "value", pointer: "/0/issue_key" },
    { kind: "value", pointer: "/0/payload/needs" },
  ],
  minted: ["/0/id", "/0/created_at"],
  path: (ids) => `/api/v1/issues/${ids.issueKey}/events`,
});

export const textTypedBlocksIssueEventsFirst = deriveGetEntry(textTypedBlocksIssueEvents, {
  id: "text-typed-blocks-issue-events-first",
  query: { after: "0", limit: "1" },
});

export const textTypedBlocksIssueEventsHead = deriveGetEntry(textTypedBlocksIssueEvents, {
  id: "text-typed-blocks-issue-events-head",
  query: { limit: "1", order: "desc" },
});

/** The comment writer's state, which the Conversation reads: none, as it is not live. */
export const textTypedBlocksAgentStates = defineGetEntry(textTypedBlocksState, {
  id: "text-typed-blocks-agent-states",
  answer: () => agentStates(),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
  ],
  path: "/api/v1/agents/states",
  query: { id: "e2e-text-blocks-agent" },
});

export const textTypedBlocksInventory: readonly InventoryEntry[] = [
  textTypedBlocksIssue,
  textTypedBlocksIssueCommentsPage,
  textTypedBlocksIssueComments,
  textTypedBlocksIssueEventsFirst,
  textTypedBlocksIssueEventsHead,
  textTypedBlocksIssueEvents,
  textTypedBlocksAgentStates,
];
