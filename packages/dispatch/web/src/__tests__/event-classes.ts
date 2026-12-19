import type { EventType } from "../api/types";

/**
 * The measured event-class table of check `c-targeted-browser`: the classes of event the
 * real-browser rows of `e2e/question-map-load.e2e.ts` measure, one row each (`event class <name>`
 * in its title), and the class or classes each event type of the contract belongs to.
 * `event-class-inventory.test.ts` holds the table to the contract's own list of event types
 * (`EVENT_TYPE_MEMBERS`), so a type added later fails there until it is given a class here: no
 * type falls to a default.
 *
 * A row measures what a real event of its class reads of the four families of
 * `reference-read-ledger.test.ts`'s `PAGE` - issue summaries, asks, comments and reference lists -
 * on a page that holds reads of each family. What each row expects is written there from what the
 * event changes, never from `eventRefreshTargets`.
 */
export const EVENT_CLASSES = [
  "issue title",
  "issue status",
  "document inventory",
  "document version",
  "ask edit",
  "ask answer",
  "ask recipient",
  "comment edit",
  "comment delete",
  "comment reply",
  "backlink change",
  "access change",
  "truncated reference list",
] as const;

export type EventClass = (typeof EVENT_CLASSES)[number];

/**
 * What a class is, by what its events change of the four families' reads: the rule its row
 * measures, which every type assigned to it follows.
 */
export const EVENT_CLASS_RULES: Readonly<Record<EventClass, string>> = {
  "issue title":
    "an issue write that gives the issue a title: its summary, and its parent's panel, whose edge shows the title",
  "issue status": "an issue write that moves the issue's status: its summary",
  "document inventory":
    "a document of an issue made, renamed, removed, restored or retired: the issue's summary and the issue's panel",
  "document version":
    "a document's new version: its issue's summary, and each cited block it changed",
  "ask edit": "a write of an ask's own words, anchor or rewrite state: that ask's read",
  "ask answer": "an answer, a resolution or a review that settles an ask: that ask's read",
  "ask recipient": "a change of whom an ask reaches or who follows it: that ask's read",
  "comment edit":
    "a post's edit, or a change of a comment's state: the post's read, its root's and every block read of it",
  "comment delete": "a post's delete: the post's read, its root's and every block read of it",
  "comment reply": "a new reply: the read of the root it replies to, and of a block it names",
  "backlink change":
    "a write that moves reference edges (`references_changed`): the read of each target it names",
  "access change":
    "a write that moves none of the four families' reads: no read of them (the measured zero-read class)",
  "truncated reference list":
    "a write that cut a kind from `references_changed`: every read of that kind",
};

/** The two payload classes of every type whose payload carries the reference-graph changes of its
 *  write (`referenceChangesFields` in `@legion/contracts`'s `dispatch-api-refs.ts`). */
const MOVES_EDGES = ["backlink change", "truncated reference list"] as const;

/** Every event type, by the classes its events belong to. A type with more than one class has
 *  events of each: an issue write that renamed the issue, one that moved its status, one that
 *  moved neither. A type whose events read none of the four families is assigned the zero-read
 *  class, as explicitly as every other. */
export const EVENT_TYPE_CLASSES: Readonly<
  Record<EventType, readonly [EventClass, ...EventClass[]]>
> = {
  "access_group.changed": ["access change"],
  "architecture.sync_failed": ["access change"],
  "architecture.synced": ["access change"],
  "artifact.approved": ["ask answer"],
  "artifact.changes_requested": ["ask answer"],
  "artifact.created": ["document inventory", ...MOVES_EDGES],
  "artifact.human_edited": ["access change"],
  "artifact.removed": ["document inventory"],
  "artifact.renamed": ["document inventory"],
  "artifact.restored": ["document inventory", "truncated reference list"],
  "artifact.version": ["document version", ...MOVES_EDGES],
  "ask.anchor_refreshed": ["ask edit", ...MOVES_EDGES],
  "ask.answered": ["ask answer", ...MOVES_EDGES],
  "ask.asked_of": ["ask recipient", ...MOVES_EDGES],
  "ask.edited": ["ask edit", ...MOVES_EDGES],
  "ask.follower_added": ["ask recipient"],
  "ask.follower_removed": ["ask recipient"],
  "ask.handed_back": ["ask recipient", ...MOVES_EDGES],
  "ask.opened": ["ask edit", ...MOVES_EDGES],
  "ask.resolved": ["ask answer", ...MOVES_EDGES],
  "ask.rewrite_failed": ["ask edit"],
  "ask.rewriting": ["ask edit"],
  "block.invalid": ["access change"],
  "block.repaired": ["access change"],
  "check.state_changed": ["access change"],
  "child.added": ["backlink change"],
  "child.removed": ["backlink change"],
  "child.status": ["access change"],
  "comment.anchor_refreshed": ["comment edit", ...MOVES_EDGES],
  "comment.answered": ["comment reply", ...MOVES_EDGES],
  "comment.created": ["comment reply", ...MOVES_EDGES],
  "comment.deleted": ["comment delete", ...MOVES_EDGES],
  "comment.delivery": ["comment edit"],
  "comment.edited": ["comment edit", ...MOVES_EDGES],
  "comment.reopened": ["comment edit", ...MOVES_EDGES],
  "comment.resolved": ["comment edit", ...MOVES_EDGES],
  "decision.kept": ["access change"],
  "deploy.recorded": ["access change"],
  "document.retired": ["document inventory"],
  "github_repository.invalidated": ["access change"],
  "handoff.recorded": ["access change"],
  "issue.claimed": ["access change"],
  "issue.closed": ["issue status", ...MOVES_EDGES],
  "issue.created": ["issue title", ...MOVES_EDGES],
  "issue.deployed": ["access change"],
  "issue.pull_request_attribution_changed": ["access change"],
  "issue.pull_request_closed": ["access change"],
  "issue.released": ["access change"],
  "issue.role_holders_changed": ["access change"],
  "issue.updated": ["issue title", "issue status", "access change", ...MOVES_EDGES],
  "message.accepted": ["access change"],
  "message.answered": ["comment reply", ...MOVES_EDGES],
  "message.created": ["comment reply", ...MOVES_EDGES],
  "message.deleted": ["comment delete", ...MOVES_EDGES],
  "message.delivery": ["access change"],
  "message.edited": ["comment edit", ...MOVES_EDGES],
  "message.withdrawn": ["access change"],
  "priority.updated": ["access change"],
  "project.access_changed": ["access change"],
  "project.controller_changed": ["access change"],
  "project.created": ["access change"],
  "project.updated": ["access change"],
  "references.published": ["access change"],
  "result.recorded": ["access change"],
  "result.retracted": ["access change"],
  "role.undelivered": ["access change"],
  "settings.architecture_source.updated": ["access change"],
  "settings.project_default_assignee.updated": ["access change"],
  "settings.repo_project.updated": ["access change"],
  "settings.spec_source.updated": ["access change"],
  "subscription.remove_requested": ["access change"],
  "subscription.removed": ["access change"],
  "suggestion.accepted": ["comment edit", ...MOVES_EDGES],
  "suggestion.rejected": ["comment edit", ...MOVES_EDGES],
  "thread.follower_added": ["access change"],
  "thread.follower_removed": ["access change"],
  "user_agent_state.updated": ["access change"],
  "user_state.updated": ["access change"],
  "user_thread_state.updated": ["access change"],
};
