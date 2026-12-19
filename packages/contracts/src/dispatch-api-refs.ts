import { z } from "zod";
import type { GitHubSnippetAnswer } from "./dispatch-api.generated";
import { ActorOriginSchema, ActorSchema } from "./dispatch-api-core";
import type { GitHubSnippetMetadata } from "./dispatch-api-limits";

/** The typed client's snippet read. Only `snippet` is wire JSON. Metadata is read from the
 * response headers and request start. Null metadata supplies no reusable authority. */
export interface GitHubSnippetRead extends GitHubSnippetAnswer {
  readonly metadata: GitHubSnippetMetadata | null;
}

/**
 * The members of one `references_changed` entry (`ChangedReferenceSchema`, mirroring the server's
 * `model.ChangedReference`). `issue_key` means one thing for each kind that carries it: on an
 * `ask`, the issue whose ask list holds the ask's row; on an `issue`, the owner's mark, equal to
 * the entry's own `id`, set where the write named the issue only as the owner of content it
 * changed (its document or a block of one, its ask or a part of one, its comment, its message or a
 * block of either) and not the issue itself (`refs.CountedChanges`). A marked issue's count and
 * references read move, but not its own Referenced by panel, which lists only the edges into the
 * issue. An `issue` entry with no `issue_key`, or with another key, names the issue directly, as
 * every entry an older server wrote does.
 */
export const changedReferenceFields = {
  kind: z.enum(["issue", "ask", "artifact", "block"]),
  id: z.string(),
  /** On an `ask`, the issue whose ask list holds its row; on an `issue`, the owner's mark, equal
   *  to `id` (`changedReferenceFields`). */
  issue_key: z.string().nullable().optional(),
  artifact_id: z.string().nullable().optional(),
  ref: z.string().optional(),
};

/** One `references_changed` entry, strict: `changedReferenceFields`, whose `issue_key` names an
 *  ask's issue on an `ask` entry and marks an issue named only as the owner of changed content on
 *  an `issue` entry (`issue_key` equal to `id`). */
export const ChangedReferenceSchema = z.strictObject(changedReferenceFields).readonly();

/**
 * A node whose inbound reference edges one write moved, addressed the way the reads that show
 * it are keyed: an issue by key, an ask by id together with the issue or document whose ask list
 * holds its row, and a document or file (`artifact`) by its uuid (`id`, the node id its
 * `GET /api/v1/references` read reports) and its `ref`, the dispatch:// address its Referenced by
 * panel is opened on (`dispatch://CORE/artifact/runbook`, `dispatch://CORE-1/spec`,
 * `dispatch://CORE-1/artifact/notes-md`). An `artifact` entry carries neither `issue_key` nor
 * `artifact_id`; `ref` is absent for one whose owner names no address. A block of a document
 * (`block`) is named by its node id (`<document ref_key>#<block id>`, as its read reports it), its
 * `ref` (`dispatch://CORE-1/spec#b-intro`) and its document's uuid as `artifact_id`, whose panel
 * lists the edges at its blocks; a write names one whose inbound edges or whose text it moved. A
 * citation of a comment or message changes no row read by name and the graph query covers it. An
 * event written before `artifact` or `block` entries existed names none.
 */
export type ChangedReference = z.output<typeof ChangedReferenceSchema>;

/**
 * The reference-change pair every event that reports a graph write carries, mirroring the
 * server's embedded `model.ReferenceChangesPayload`: one shape, so a new payload family
 * spreads these fields rather than re-typing them.
 */
export const referenceChangesFields = {
  /** The nodes whose inbound reference edges this write moved, named so a reader carrying
   *  their batched backlink counts refreshes exactly those rows. Absent when the write moved
   *  no counted node, and on every event recorded before the field existed. */
  references_changed: z.array(ChangedReferenceSchema).optional(),
  /** The write moved more counted nodes of some kind than an event carries (`refs.CountedChangeLimit`
   *  of each kind): a reader that does not read `references_changed_truncated_kinds` refreshes
   *  every list that holds a count. */
  references_changed_truncated: z.boolean().optional(),
  /** The kinds whose targets the write cut from `references_changed`, set with
   *  `references_changed_truncated`; the targets of every other kind are still named. A reader
   *  refreshes every read of each kind listed, and only those. Absent from an event written
   *  before the field existed, whose truncation said nothing of its kinds. */
  references_changed_truncated_kinds: z.array(changedReferenceFields.kind).optional(),
};

export const ReferenceChangesPayloadSchema = z.strictObject(referenceChangesFields).readonly();

export type ReferenceChangesPayload = z.output<typeof ReferenceChangesPayloadSchema>;

/** Whose Inbox a write can have moved, mirroring the server's `ThreadLogins` payload field:
 *  sorted, `[]` when the write moves nobody's. On a comment, an ask or an issue message it is
 *  every login with a Replies row (the server's `user_threads`) on the write's thread once the
 *  write is in; on a direct (issue-less) message, which keeps no Replies row, it is the thread
 *  root author's login, the one Inbox that conversation's Agent row sits in. Each payload family
 *  names the event types that carry it; it is absent from every other type and from every event
 *  written before the field existed, which a reader takes as "anyone's Inbox may have moved". */
export const threadLoginsFields = {
  thread_logins: z.array(z.string()).optional(),
};

export const ThreadLoginsPayloadSchema = z.strictObject(threadLoginsFields).readonly();

export type ThreadLoginsPayload = z.output<typeof ThreadLoginsPayloadSchema>;

/** What of an item an event carries, on the `comment.*`, `suggestion.*` and `message.*` payloads.
 *
 *  `body_truncated` is that `body` is the first part of the item's body and not all of it. A
 *  comment, comment edit, message or broadcast body is bounded block by block
 *  (`DISPATCH_BLOCK_UNITS` on each block, `DISPATCH_ITEM_BLOCKS` on how many it holds), so one
 *  body can be far longer than the `DISPATCH_EVENT_BODY_MAX` UTF-16 units an event carries, and
 *  the rest is one read away: `GET /api/v1/comments/{id}` or `GET /api/v1/messages/{id}`. Envoy's
 *  webhook normalizer writes a field of the same name, a string (`"true"`), on the payload of a
 *  GitHub review whose body it cut; that is another payload and another field, and a reader must
 *  not take one for the other.
 *
 *  `payload_omitted` is that the message bus refused this event whole, so Dispatch's outbox
 *  published a stand-in in its place: the payload holds the original's top-level fields that are
 *  short enough to send and, whatever their size, a reply's `ask_sessions`, which tells each
 *  reader whether the ask is its own, and a document comment's `project_key` and
 *  `artifact_slug`, which name the document a reply posts into; nothing else, so `body` and every
 *  other long field is absent. The item itself answers the rest. */
export const carriedBodyFields = {
  body_truncated: z.boolean().optional(),
  payload_omitted: z.boolean().optional(),
};

export const CarriedBodyPayloadSchema = z.strictObject(carriedBodyFields).readonly();

export type CarriedBodyPayload = z.output<typeof CarriedBodyPayloadSchema>;

export const replyBlockFields = {
  node: z.string(),
  ref: z.string().optional(),
  block_id: z.string(),
  text: z.string(),
  removed: z.boolean(),
  edited_at: z.string().optional(),
  deleted_at: z.string().optional(),
  quote: z.string().optional(),
  occurrence: z.number().int().optional(),
};

/** An actor as the OpenAPI document reads it (`Actor`): a `kind` that is any string and one
 *  object for every kind. The plain `ReplyBlock` reading carries this one, because the split owns
 *  that name and holds it to the document's shape (`dispatch-api-owned.ts`), which the written
 *  reading's `ActorSchema` is not (`dispatch-api-core.ts`, above `WrittenActor`). */
const DocumentActorSchema = z.object({
  kind: z.string(),
  id: z.string(),
  act: z
    .object({
      session: z.string().optional(),
      token_id: z.string().optional(),
      token_name: z.string().optional(),
      scopes: z.array(z.string()).optional(),
    })
    .optional(),
  origin: ActorOriginSchema.optional(),
  owner: z.string().optional(),
  service: z.string().optional(),
  project: z.string().optional(),
});

/** The block a reply answers: its node id (`comment/<uuid>#b2`, or `ask/<uuid>#b2` for a part of
 *  the ask the reply names), its reference (absent for a block of a direct message, which has no
 *  address), its id, its text cut to at most 480 characters, and earlier where a reference would
 *  cross the cut (the last text it held once removed), and whether its item's current revision
 *  no longer holds it. `edited_at` is the time the quoted comment or message was last edited by
 *  its author, so a read that prints the reply without its parent still says the parent was
 *  edited; absent means nobody edited it. `deleted_at` and `deleted_by` are the mark of the
 *  quoted comment or message once its author deleted it: the block then reads removed with no
 *  text, and the mark says the post itself is gone; absent while the post stands. Every mark is
 *  absent on a part of an ask and from a Dispatch older than it.
 *  `quote` and `occurrence` are the words of the block the reply quotes and which of their
 *  matches in the block's plain text they are, counted from 0, as the reply stored them: both or
 *  neither, absent on a reply that quotes nothing, from an answer where the quoted post is
 *  deleted, and from a Dispatch older than them. */
export const WrittenReplyBlockSchema = z
  .strictObject({ ...replyBlockFields, deleted_by: ActorSchema.optional() })
  .readonly();

/** The block a reply answers, as a comment or message event payload carries it (`ReplyBlock`).
 *  An event recorded before the field, or by a Dispatch older than it, carries none. A reply's
 *  delete event (`comment.deleted`, `message.deleted`) carries it with every field but `text`,
 *  `quote` and `occurrence`: `text` is empty and the other two absent, because a delete event
 *  carries no text of another post. A bus frame may carry a field this release does not know, so
 *  the inbound reading strips rather than refuses. */
export const ReplyBlockSchema = z.object({
  ...replyBlockFields,
  deleted_by: DocumentActorSchema.optional(),
});

/** The exported type is this plain reading's, not the `Written` one's: `ReplyBlock` is the name a
 *  payload carries, so the type is what a reader of the bus makes of that field. This reading is
 *  mutually assignable with the shape the document declares (`dispatch-api-owned.ts`); the
 *  written one is too, but for `deleted_by`, which it reads as the actor Dispatch writes. */
export type ReplyBlock = z.output<typeof ReplyBlockSchema>;
