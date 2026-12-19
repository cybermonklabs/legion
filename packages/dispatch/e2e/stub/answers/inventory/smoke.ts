/** Inventory entries for `e2e/smoke.stub.e2e.ts`: the signed-in reader's empty Inbox.
 *
 *  Every request here is sent as `alice` and names no id of a state, so the shell's reads of every
 *  page (whoami, the credential requests, the pinned issues, the agents' state, the reply counts,
 *  the count of asks waiting on the reader and the priorities) serve rows of any state (inventory
 *  test row 8). */
import { agents, meAgentsState } from "../builders/agents";
import { asksWaitingCount } from "../builders/asks";
import { credentialRequests } from "../builders/credentials";
import { inbox, meReplies } from "../builders/inbox";
import { issuesList, meState } from "../builders/issues";
import { priorities, projects } from "../builders/projects";
import { whoami } from "../builders/whoami";
import { smokeState } from "../states/smoke";
import { defineHttpEntry, type InventoryEntry } from "../types";

const alice = { kind: "user", login: "alice" } as const;

export const smokeWhoami = defineHttpEntry(smokeState, {
  id: "smoke-whoami",
  answer: (ids) => whoami({ login: ids.person }),
  compare: [
    { kind: "value", pointer: "/kind" },
    { kind: "value", pointer: "/login" },
  ],
  minted: ["/event_head"],
  request: () => ({
    method: "GET",
    path: "/auth/whoami",
    principal: alice,
  }),
});

export const smokeInbox = defineHttpEntry(smokeState, {
  id: "smoke-inbox",
  answer: () => inbox(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/inbox",
    principal: alice,
  }),
});

export const smokeCredentialRequests = defineHttpEntry(smokeState, {
  id: "smoke-credential-requests",
  answer: () => credentialRequests(),
  compare: [{ kind: "length", pointer: "/pending" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/credential-requests",
    query: { approver: "me" },
    principal: alice,
  }),
});

export const smokePinnedIssues = defineHttpEntry(smokeState, {
  id: "smoke-pinned-issues",
  answer: () => issuesList(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/issues",
    query: { pinned: "true" },
    principal: alice,
  }),
});

export const smokeMeAgentsState = defineHttpEntry(smokeState, {
  id: "smoke-me-agents-state",
  answer: () => meAgentsState(),
  compare: [{ kind: "value", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/me/agents/state",
    principal: alice,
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
  request: () => ({
    method: "GET",
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", limit: "1" },
    principal: alice,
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
  request: () => ({
    method: "GET",
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", state: "inbox" },
    principal: alice,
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
  request: () => ({
    method: "GET",
    path: "/api/v1/priorities",
    query: { summary: "true" },
    principal: alice,
  }),
});

export const smokeProjects = defineHttpEntry(smokeState, {
  id: "smoke-projects",
  answer: () => projects(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/projects",
    principal: alice,
  }),
});

/** The sidebar's list of sessions, which every page after the Inbox reads. */
export const smokeAgents = defineHttpEntry(smokeState, {
  id: "smoke-agents",
  answer: () => agents(),
  compare: [{ kind: "length", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/agents",
    principal: alice,
  }),
});

/** The reader's own state of every issue: none held, which the issue and project pages read. */
export const smokeMeState = defineHttpEntry(smokeState, {
  id: "smoke-me-state",
  answer: () => meState(),
  compare: [{ kind: "value", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/me/state",
    principal: alice,
  }),
});

/** The asks part of the sidebar's Inbox number, which every page a person reads asks: no ask
 *  waits on the reader. */
export const smokeAsksWaitingCount = defineHttpEntry(smokeState, {
  id: "smoke-asks-waiting-count",
  answer: () => asksWaitingCount(),
  compare: [{ kind: "value", pointer: "/count" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/me/asks/waiting-count",
    principal: alice,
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
  smokeAgents,
  smokeMeState,
  smokeAsksWaitingCount,
];
