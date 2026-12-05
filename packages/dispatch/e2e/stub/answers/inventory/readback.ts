/** Inventory entries for `c-readback`'s four rows (`rows/readback.ts`, plan D4 and Verification). */
import { snoozeAsk } from "../builders/asks";
import {
  createIssueComment,
  createIssueCommentBadRequest,
  issueComments,
} from "../builders/comments";
import { inbox } from "../builders/inbox";
import { projects } from "../builders/projects";
import { readbackState } from "../states/readback";
import { textWithTree } from "../trees";
import { defineHttpEntry, type InventoryEntry } from "../types";

const alice = { kind: "user", login: "alice" } as const;

export const readbackComment = defineHttpEntry(readbackState, {
  id: "readback-comment",
  answer: (ids) =>
    createIssueComment({
      issue_key: ids.issueKey,
      ...textWithTree("body", "readback-comment-body"),
    }),
  compare: [
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/body" },
    { kind: "value", pointer: "/body_tree" },
  ],
  minted: ["/id", "/created_at"],
  request: (ids) => ({
    method: "POST",
    path: `/api/v1/issues/${ids.issueKey}/comments`,
    body: { body: "Read-back check comment." },
    principal: alice,
  }),
});

export const readbackCommentRefused = defineHttpEntry(readbackState, {
  id: "readback-comment-refused",
  answer: () => createIssueCommentBadRequest(),
  compare: [
    { kind: "value", pointer: "/code" },
    { kind: "value", pointer: "/error" },
  ],
  minted: [],
  request: (ids) => ({
    method: "POST",
    path: `/api/v1/issues/${ids.issueKey}/comments`,
    body: { body: "" },
    principal: alice,
  }),
});

export const readbackIssueComments = defineHttpEntry(readbackState, {
  id: "readback-issue-comments",
  answer: () => issueComments([]),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: `/api/v1/issues/${ids.issueKey}/comments`,
    principal: alice,
  }),
});

export const readbackSnooze = defineHttpEntry(readbackState, {
  id: "readback-snooze",
  answer: () => snoozeAsk({ snoozed_until: "2099-01-01T00:00:00Z" }),
  compare: [{ kind: "value", pointer: "/snoozed_until" }],
  minted: [],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/asks/${ids.askId}/snooze`,
    body: { snoozed_until: "2099-01-01T00:00:00Z" },
    principal: alice,
  }),
});

export const readbackInbox = defineHttpEntry(readbackState, {
  id: "readback-inbox",
  answer: (ids) =>
    inbox([
      {
        id: ids.askId,
        issue_key: ids.issueKey,
        artifact_id: null,
        block_id: null,
        author: { kind: "session", id: "e2e-seed" },
        kind: "question",
        ...textWithTree("question", "readback-ask-question"),
        options: [],
        multiple: false,
        urgency: "med",
        anchor: null,
        state: "open",
        answer: null,
        created_at: "2026-01-01T00:00:00Z",
        edited_at: null,
        asked_of: null,
        asked_of_by: null,
        asked_of_at: null,
        priority: null,
        resolved_priority: null,
        priority_from: null,
        last_reply: null,
        snoozed_until: null,
        issue: { key: ids.issueKey, title: "Readback issue", assignee: "alice" },
        thread: {
          replies: [],
          edits: [],
          answers: [],
          followers: [],
          claimant: null,
          route: null,
          route_status: null,
          route_holder: null,
          route_status_reason: null,
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/question" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/0/snoozed_until" },
  ],
  minted: ["/0/created_at"],
  request: () => ({
    method: "GET",
    path: "/api/v1/inbox",
    principal: alice,
  }),
});

export const readbackProjects = defineHttpEntry(readbackState, {
  id: "readback-projects",
  answer: () =>
    projects([
      {
        key: "CORE",
        name: "Core",
        open_asks: 1,
        gated_steps: [],
        proven_sessions: false,
        created_at: "2026-01-01T00:00:00Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/key" },
    { kind: "value", pointer: "/0/name" },
    { kind: "value", pointer: "/0/open_asks" },
  ],
  minted: ["/0/created_at"],
  request: () => ({
    method: "GET",
    path: "/api/v1/projects",
    principal: alice,
  }),
});

export const readbackInventory: readonly InventoryEntry[] = [
  readbackComment,
  readbackCommentRefused,
  readbackIssueComments,
  readbackSnooze,
  readbackInbox,
  readbackProjects,
];
