/** Inventory entries for `e2e/smoke.stub.e2e.ts`: the signed-in reader's empty Inbox. */
import { meAgentsState } from "../builders/agents";
import { credentialRequests } from "../builders/credentials";
import { inbox, meReplies } from "../builders/inbox";
import { issuesList } from "../builders/issues";
import { priorities, projects } from "../builders/projects";
import { whoami } from "../builders/whoami";
import { smokeState } from "../states/smoke";
import { defineHttpEntry, type InventoryEntry } from "../types";

export const smokeWhoami = defineHttpEntry(smokeState, {
  id: "smoke-whoami",
  answer: (ids) => whoami({ login: ids.person }),
  compare: [
    { kind: "value", pointer: "/kind" },
    { kind: "value", pointer: "/login" },
  ],
  minted: ["/event_head"],
  request: (ids) => ({
    method: "GET",
    path: "/auth/whoami",
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeInbox = defineHttpEntry(smokeState, {
  id: "smoke-inbox",
  answer: () => inbox(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/inbox",
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeCredentialRequests = defineHttpEntry(smokeState, {
  id: "smoke-credential-requests",
  answer: () => credentialRequests(),
  compare: [{ kind: "length", pointer: "/pending" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/credential-requests",
    query: { approver: "me" },
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokePinnedIssues = defineHttpEntry(smokeState, {
  id: "smoke-pinned-issues",
  answer: () => issuesList(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/issues",
    query: { pinned: "true" },
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeMeAgentsState = defineHttpEntry(smokeState, {
  id: "smoke-me-agents-state",
  answer: () => meAgentsState(),
  compare: [{ kind: "value", pointer: "" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/me/agents/state",
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeMeRepliesCount = defineHttpEntry(smokeState, {
  id: "smoke-me-replies-count",
  answer: () => meReplies({ limit: 1 }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
  ],
  minted: ["/as_of"],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", limit: "1" },
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeMeRepliesInbox = defineHttpEntry(smokeState, {
  id: "smoke-me-replies-inbox",
  answer: () => meReplies(),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
  ],
  minted: ["/as_of"],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", state: "inbox" },
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokePrioritiesSummary = defineHttpEntry(smokeState, {
  id: "smoke-priorities-summary",
  answer: () => priorities(),
  compare: [
    { kind: "length", pointer: "/priorities" },
    { kind: "present", pointer: "/empty" },
  ],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/priorities",
    query: { summary: "true" },
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeProjects = defineHttpEntry(smokeState, {
  id: "smoke-projects",
  answer: () => projects(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: "/api/v1/projects",
    principal: { kind: "user", login: ids.person },
  }),
});

export const smokeInventory: readonly InventoryEntry[] = [
  smokeWhoami,
  smokeInbox,
  smokeCredentialRequests,
  smokePinnedIssues,
  smokeMeAgentsState,
  smokeMeRepliesCount,
  smokeMeRepliesInbox,
  smokePrioritiesSummary,
  smokeProjects,
];
