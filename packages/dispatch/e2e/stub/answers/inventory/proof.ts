/** Proof-only inventory entries served to no row: the dashboard build poll and the table of
 *  writes' named-read proofs. */
import { putMeAgentState } from "../builders/agents";
import { putMeDocumentRead } from "../builders/artifacts";
import { createIssueComment } from "../builders/comments";
import { putMeThreadRead } from "../builders/inbox";
import { putMeIssueState } from "../builders/issues";
import { dashboardBuilds } from "../builders/shell";
import {
  buildPollState,
  proofAgentStateState,
  proofCommentCitingState,
  proofDocumentReadState,
  proofIssueStateState,
  proofThreadReadState,
} from "../states/proof";
import { textWithTree } from "../trees";
import { defineHttpEntry, type InventoryEntry } from "../types";

const alice = { kind: "user", login: "alice" } as const;

export const proofDashboardBuilds = defineHttpEntry(buildPollState, {
  id: "proof-dashboard-builds",
  answer: (ids) => dashboardBuilds({ live: [ids.entryChunk], serving: ids.entryChunk }),
  compare: [
    { kind: "value", pointer: "/live" },
    { kind: "value", pointer: "/serving" },
  ],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/dashboard/builds",
    principal: alice,
  }),
});

export const proofCommentCiting = defineHttpEntry(proofCommentCitingState, {
  id: "proof-comment-citing",
  answer: (ids) =>
    createIssueComment({
      issue_key: ids.childKey,
      ...textWithTree("body", "proof-citing-comment", { citedKey: ids.citedKey }),
    }),
  compare: [
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/body" },
    { kind: "value", pointer: "/body_tree" },
    { kind: "value", pointer: "/author/id" },
  ],
  minted: ["/id", "/created_at"],
  request: (ids) => ({
    method: "POST",
    path: `/api/v1/issues/${ids.childKey}/comments`,
    body: { body: `Follows dispatch://${ids.citedKey}.` },
    principal: alice,
  }),
});

export const proofAgentStateReadReplies = defineHttpEntry(proofAgentStateState, {
  id: "proof-agent-state-read-replies",
  answer: () => putMeAgentState({ unread_replies: 0 }),
  compare: [{ kind: "value", pointer: "/unread_replies" }],
  minted: [],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/agents/${ids.sessionId}/state`,
    body: { read_replies: [ids.replyId] },
    principal: alice,
  }),
});

export const proofThreadReadMark = defineHttpEntry(proofThreadReadState, {
  id: "proof-thread-read-mark",
  answer: () => putMeThreadRead(),
  compare: [{ kind: "empty" }],
  minted: [],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/threads/${ids.threadId}/read`,
    body: { read_through: ids.readThrough },
    principal: alice,
  }),
});

export const proofDocumentReadMark = defineHttpEntry(proofDocumentReadState, {
  id: "proof-document-read-mark",
  answer: (ids) => putMeDocumentRead({ artifact_id: ids.artifactId, version: 1 }),
  compare: [
    { kind: "value", pointer: "/artifact_id" },
    { kind: "value", pointer: "/version" },
  ],
  minted: ["/read_at"],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/documents/${ids.artifactId}/read`,
    body: { version: 1 },
    principal: alice,
  }),
});

export const proofIssueStateReadMark = defineHttpEntry(proofIssueStateState, {
  id: "proof-issue-state-read-mark",
  answer: () => putMeIssueState({ pinned: false, last_read_seq: 1, dismissed: [], seq: 1 }),
  compare: [
    { kind: "value", pointer: "/pinned" },
    { kind: "value", pointer: "/last_read_seq" },
    { kind: "value", pointer: "/seq" },
  ],
  minted: [],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/issues/${ids.issueKey}/state`,
    body: { last_read_seq: 1, seq: 1 },
    principal: alice,
  }),
});

export const proofInventory: readonly InventoryEntry[] = [
  proofDashboardBuilds,
  proofCommentCiting,
  proofAgentStateReadReplies,
  proofThreadReadMark,
  proofDocumentReadMark,
  proofIssueStateReadMark,
];
