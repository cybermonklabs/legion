import { z } from "zod";
import { ASK_TURNS } from "./dispatch-api-constants";
import { ActorSchema, InboundWriterSchema } from "./dispatch-api-core";
import { referenceChangesFields } from "./dispatch-api-refs";

/**
 * A document, a file or an image: the row, its versions and reviews, the blocks a reader
 * addresses it by, and the payloads of every `artifact.*` and `block.*` event.
 */

export const versionFields = {
  number: z.number().int(),
  named: z.boolean(),
  summary: z.string().nullable(),
  authors: z.array(ActorSchema),
  created_at: z.string(),
  /** How many bytes the version stores: a document's markdown (the rendering the version
   *  recorded), or a file's or an image's bytes. The server reads it from the stored row without
   *  rendering the document, so a list can name a document near the size cap without opening it.
   *  Absent on a document version from a server that predates it. */
  size: z.number().int().optional(),
  mime: z.string().optional(),
  /** The stored bytes' hash; present on a document version read as well as a file version. */
  sha256: z.string().optional(),
  /** What an approval of a document's version covers, and a review's `content_sha256` pins: the
   *  digest of its query's record where the pass that stated the version recorded one, else the
   *  sha256 of its stored markdown. Present on a document version read and on each document
   *  version of the artifact read; absent from every other version and from a server that
   *  predates it. */
  digest: z.string().optional(),
  /** A file's or an image's version token, `sha256:` and the SHA-256 of its bytes: what an upload
   *  replacing that version names as its precondition's `document`, and what `dispatch doc-read`
   *  prints for it. Absent on a document's version, whose token is its live tree's (`/text`), and
   *  from a server that predates it. */
  token: z.string().optional(),
};

export const VersionSchema = z.strictObject(versionFields).readonly();

/** The part an issue's document plays beside its spec: `verification` for the document created
 *  as `verification.md`, `plan` for the one created as `plan.md`. `decisions` is the role of an
 *  issue's decisions document an earlier release stored, which a server answers until the
 *  decisions step retires that document; this build gives it to no document. */
// kept for one release: contract-read-side
export const DocumentRoleSchema = z.enum(["verification", "plan", "decisions"]);

export type DocumentRole = z.output<typeof DocumentRoleSchema>;

/** Who gave a review: `person` for one a person gave, `plan_review` for a plan review's approval
 *  of a plan version. A review Dispatch carried forward to a later version keeps the kind of the
 *  review it carried, so a plan version restored to its approved text is still `plan_review`.
 *  Absent from a Dispatch older than review kinds, which wrote people's reviews alone. */
export const ArtifactReviewKindSchema = z.enum(["person", "plan_review"]);

export type ArtifactReviewKind = z.output<typeof ArtifactReviewKindSchema>;

/** One document an approval request names: the document, the version the request names, and
 *  `requested_version`, the version of it the agent last handed to the human. It is read both
 *  from the request (`AskApproval.documents`) and from a document's own approval
 *  (`ArtifactApproval.documents`), so the two carry one shape. */
export const AskApprovalDocumentSchema = z
  .strictObject({
    artifact_id: z.string(),
    name: z.string(),
    version: z.number().int(),
    requested_version: z.number().int(),
  })
  .readonly();

export type AskApprovalDocument = z.output<typeof AskApprovalDocumentSchema>;

/** The document's approval as of its latest version: `draft` has never been reviewed or
 *  requested; `awaiting` has an open approval ask; `approved` is approved at the latest version;
 *  `stale` is approved at an older version: a later version leaves the approval there unless
 *  Dispatch carries it to that version (`ArtifactReview`); a retired document's approval reads
 *  `stale` too, since its retirement supersedes it; `changes_requested` carries the reviewer's
 *  reason. */
export const ArtifactApprovalSchema = z
  .strictObject({
    state: z.enum(["draft", "awaiting", "approved", "stale", "changes_requested"]),
    latest_version: z.number().int(),
    version: z.number().int().optional(),
    by: ActorSchema.optional(),
    /** The latest review's `created_at`, which its `artifact.*` event shares. */
    at: z.string().optional(),
    /** The latest review's event sequence on the document's owner, which orders the review among
     *  the owner's events as they commit. Absent for a review recorded before Dispatch kept it, and
     *  on every read the release before that serves (during a rollout or a rollback), so a missing
     *  `seq` does not prove an older review. It orders; it does not say which versions the review
     *  covers, which is `version`: a carried approval's `seq` can be below its version's own
     *  `artifact.version`. */
    seq: z.number().int().optional(),
    reason: z.string().nullable().optional(),
    ask_id: z.string().nullable().optional(),
    content_sha256: z.string().optional(),
    content_sha256_source: z.enum(["insert", "backfill"]).optional(),
    requested_by: ActorSchema.optional(),
    /** Whose move the open request waits on (`Ask.waiting_on`), on `awaiting` alone: `agent` once a
     *  version moved it past the one its agent last handed to the human, or a reply left it with the
     *  agent; `human` otherwise. */
    waiting_on: z.enum(ASK_TURNS).optional(),
    /** The latest review's kind, so a reader can say an approval is a plan review's rather than a
     *  person's; absent while no review stands, and from a Dispatch older than review kinds. */
    kind: ArtifactReviewKindSchema.optional(),
    /** The version a carried approval was carried from (`artifact_review_carries`), and `null`
     *  for a person's own approval, for a plan review's approval, and where no review stands.
     *  Absent only from a Dispatch older than the carry record during a roll. A carried person's
     *  approval reads `kind: person` with the person as its actor, so this member is how a reader
     *  tells the carry from the person's own act. */
    carried_from_version: z.number().int().nullable().optional(),
    /** The digest of the document's latest version, the one an approval stands against (the
     *  version's `digest`, R14's hash gate): the record's digest of the query that covers it, and
     *  `null` while that record's digest is owed (`digest_owed`). The artifact read
     *  (`GET /api/v1/artifacts/{id}`) answers it for converted query documents. An unconverted
     *  or non-query document omits the hash-gate fields. */
    current_sha256: z
      .string()
      .regex(/^[0-9a-f]{64}$/)
      .nullable()
      .optional(),
    /** Whether the latest version still owes its record's digest, which Dispatch fills right after
     *  that version's write commits and announces in an `artifact.digest`: while it does, no gate
     *  reads the version approved, `current_sha256` is `null`, and `state` is the verdict on the
     *  newest version whose digest is known (`approved` where the approval pins that version's
     *  digest, `stale` where it pins none that matches), so the latest version is not judged yet.
     *  Answered beside `current_sha256`. */
    digest_owed: z.boolean().optional(),
    /** Every document the open request covers, each at the version the request names, this one
     *  included; absent when it covers this document alone. It is the request's own list
     *  (`AskApprovalDocument`), so each entry carries the `requested_version` the request records
     *  as well as the version it names. */
    documents: z.array(AskApprovalDocumentSchema).optional(),
  })
  .readonly();

export const artifactFields = {
  id: z.string(),
  issue_key: z.string().nullable(),
  /** `""` for an artifact an agent's conversation owns. */
  project: z.string(),
  /** The Envoy session whose conversation on the Agents page owns the artifact (a picture a person
   *  or the agent sent there), with `issue_key` null and `project` empty; null for an issue's or a
   *  project's artifact. The route table states the key on every artifact it answers, so the
   *  payload states it too: a reader tells "no session" from "an older Dispatch" by the value,
   *  never by the key's absence. */
  session_id: z.string().nullable(),
  /** `<issue key or project key>/<slug>`, or `agent/<session id>/<slug>` for a conversation's. */
  ref_key: z.string().optional(),
  slug: z.string(),
  name: z.string(),
  kind: z.enum(["doc", "image", "file"]),
  primary: z.boolean(),
  /** The part an issue's document plays beside its spec: `verification` for the document created
   *  as `verification.md`, `plan` for the one created as `plan.md`. It is set when the document is
   *  created; absent for every other document and from a Dispatch older than document roles. An
   *  issue's decisions document an earlier release stored answers `decisions` until the decisions
   *  step retires it, which clears the role (DocumentRoleSchema). */
  role: DocumentRoleSchema.optional(),
  created_by: ActorSchema,
  created_at: z.string(),
  /** The id of the room the document is edited in: its issue's tree artifact for a document of an
   *  issue room, its own id otherwise. Absent from a Dispatch older than the issue room. */
  room: z.string().optional(),
  /** The fragment of that room's Yjs document that holds the document, which an editor binds: the
   *  document's own id in an issue room, `prosemirror` otherwise. Absent from a Dispatch older than
   *  the issue room, and for an issue's decisions query, which no room holds. */
  fragment: z.string().optional(),
  versions: z.array(VersionSchema),
  /** Document approval, derived from version-pinned reviews; absent for non-document artifacts. */
  approval: ArtifactApprovalSchema.optional(),
};

export const ArtifactSchema = z.strictObject(artifactFields).readonly();

export const WrittenArtifactCreatedEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema, ...referenceChangesFields })
  .readonly();

export type ArtifactCreatedEventPayload = z.output<typeof WrittenArtifactCreatedEventPayloadSchema>;

/** What a reader of the bus makes of an `artifact.created` payload: the three fields of the
 *  document a renderer names it by, each optional, and everything else dropped. */
export const ArtifactCreatedEventPayloadSchema = z.object({
  artifact: z
    .object({
      id: artifactFields.id.optional(),
      slug: artifactFields.slug.optional(),
      name: artifactFields.name.optional(),
    })
    .optional(),
});

/** `artifact.renamed`: a person corrected a document's title. `artifact` is the document as it
 *  now is, under its new name; `previous_name` is the name it carried before. The correction
 *  writes the name alone, so the slug and the reference key the document is cited by do not
 *  move. */
export const ArtifactRenamedEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema, previous_name: z.string() })
  .readonly();

export type ArtifactRenamedEventPayload = z.output<typeof ArtifactRenamedEventPayloadSchema>;

/** `artifact.removed`: a document of an issue that was still untouched is gone. `artifact` is the
 *  document as it stood when it was removed; nothing of it is left to read. */
export const ArtifactRemovedEventPayloadSchema = z
  .strictObject({ artifact: ArtifactSchema })
  .readonly();

export type ArtifactRemovedEventPayload = z.output<typeof ArtifactRemovedEventPayloadSchema>;

export const artifactVersionEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  version: VersionSchema,
  diff: z.string().optional(),
  /** The digest an approval of this version covers as its write commits (R14's hash gate): the
   *  sha256 of its stored markdown while `digest_owed`, the record's digest of its query otherwise;
   *  absent on versions of unconverted or non-query documents, and from older Dispatch. */
  content_sha256: z.string().optional(),
  /** Whether a query's record covers this version and its digest is not known yet: an
   *  `artifact.digest` for the version follows once Dispatch records it, and until then no gate
   *  reads the version approved. Absent on versions of unconverted or non-query documents. */
  digest_owed: z.boolean().optional(),
};

export const WrittenArtifactVersionEventPayloadSchema = z
  .strictObject({ ...artifactVersionEventPayloadFields, ...referenceChangesFields })
  .readonly();

export type ArtifactVersionEventPayload = z.output<typeof WrittenArtifactVersionEventPayloadSchema>;

/** What a reader of the bus makes of an `artifact.version` payload: the fields a renderer shows,
 *  each optional, and of the version only its number and summary. The version number is read as
 *  the stored field, so a fractional one is refused; no writer emits one. */
export const ArtifactVersionEventPayloadSchema = z.object({
  artifact_id: artifactVersionEventPayloadFields.artifact_id.optional(),
  name: artifactVersionEventPayloadFields.name.optional(),
  version: z
    .object({ number: versionFields.number.optional(), summary: versionFields.summary.optional() })
    .optional(),
  diff: artifactVersionEventPayloadFields.diff,
  content_sha256: artifactVersionEventPayloadFields.content_sha256,
  digest_owed: artifactVersionEventPayloadFields.digest_owed,
});

/** `artifact.human_edited`: a person's browser edits of a document, sent once the document has
 *  been quiet for 30 seconds after the last of them. `from_version` is the version before the
 *  quiet window's first version by a person, `to_version` the window's last one; `editors` names
 *  each person who wrote one, and the event's actor is the one who edited last. `diff` is the
 *  unified diff of the two versions' stored markdown, cut at its last line end within 4,096 bytes,
 *  `diff_truncated` then true; it is empty when a version is no longer stored. The event reaches
 *  each session the document credits and the issue's route, never a person. */
export const artifactHumanEditedEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  from_version: z.number().int(),
  to_version: z.number().int(),
  editors: z.array(z.string()).readonly(),
  diff: z.string(),
  diff_truncated: z.boolean(),
};

export const WrittenArtifactHumanEditedEventPayloadSchema = z
  .strictObject(artifactHumanEditedEventPayloadFields)
  .readonly();

export type ArtifactHumanEditedEventPayload = z.output<
  typeof WrittenArtifactHumanEditedEventPayloadSchema
>;

/** What a reader of the bus makes of an `artifact.human_edited` payload: every field optional,
 *  because a frame is untrusted and a missing one must not discard the event. */
export const ArtifactHumanEditedEventPayloadSchema = z.object({
  artifact_id: artifactHumanEditedEventPayloadFields.artifact_id.optional(),
  name: artifactHumanEditedEventPayloadFields.name.optional(),
  from_version: artifactHumanEditedEventPayloadFields.from_version.optional(),
  to_version: artifactHumanEditedEventPayloadFields.to_version.optional(),
  editors: artifactHumanEditedEventPayloadFields.editors.optional(),
  diff: artifactHumanEditedEventPayloadFields.diff.optional(),
  diff_truncated: artifactHumanEditedEventPayloadFields.diff_truncated.optional(),
});

/** `artifact.indexed`: the block-index reconciliation committed the block index of documents of
 *  the issue whose versions their writes left owed one, each version announced already by its own
 *  `artifact.version`. `artifact_ids` names each document whose owed index it cleared, sorted: the
 *  coverage read's `owed_documents` and gaps, the tree read, the decisions read, the indexed checks
 *  of a Verification document and a document's blocks answer from the index from then on. It is
 *  quiet: it wakes nobody. A reader that does not know the type refreshes what it holds, as for any
 *  event it cannot read. */
export const ArtifactIndexedEventPayloadSchema = z
  .strictObject({ artifact_ids: z.array(z.string()).readonly() })
  .readonly();

export type ArtifactIndexedEventPayload = z.output<typeof ArtifactIndexedEventPayloadSchema>;

/** `artifact.digest`: Dispatch recorded the record digest of a query document's version (the fill
 *  of a digest a write left owed, the first pass that states a deferred or repaired version, or
 *  the drain of the issue's queries) and states whether the document's newest review stands as an
 *  approval at that digest (R14's hash gate). It is quiet: it wakes nobody. */
export const artifactDigestEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  version: z.number().int(),
  content_sha256: z.string(),
  approval_current: z.boolean(),
  approved_version: z.number().int().optional(),
  approved_sha256: z.string().optional(),
};

export const WrittenArtifactDigestEventPayloadSchema = z
  .strictObject(artifactDigestEventPayloadFields)
  .readonly();

export type ArtifactDigestEventPayload = z.output<typeof WrittenArtifactDigestEventPayloadSchema>;

/** What a reader of the bus makes of an `artifact.digest` payload: every field optional, because a
 *  frame is untrusted and a missing one must not discard the event. */
export const ArtifactDigestEventPayloadSchema = z.object({
  artifact_id: artifactDigestEventPayloadFields.artifact_id.optional(),
  name: artifactDigestEventPayloadFields.name.optional(),
  version: artifactDigestEventPayloadFields.version.optional(),
  content_sha256: artifactDigestEventPayloadFields.content_sha256.optional(),
  approval_current: artifactDigestEventPayloadFields.approval_current.optional(),
  approved_version: artifactDigestEventPayloadFields.approved_version,
  approved_sha256: artifactDigestEventPayloadFields.approved_sha256,
});

/** `artifact.approved` and `artifact.changes_requested`: a human review of a document,
 *  pinned to `version`; `reason` is required for changes requested; `ask_id` names the
 *  approval ask the review answered, null when given from the document header with no
 *  approval ask open at that version. A third provenance is the carry: Dispatch records an
 *  `artifact.approved` in a human's name at a later version whose change since the version they
 *  approved is one the carry takes, such as restoring the exact text when no ask block in it has
 *  been decided since. Its `reason` names the carry and the version it follows, and its `ask_id`
 *  is null unless a request was open at the carry, which it answers (see `ArtifactReview`).
 *  This text carry runs on unconverted documents and documents no query covers. There a person's
 *  answer, resolution or decline of an ask can carry an approval if the only change is to the
 *  server-owned attributes of the ask block. If the same version includes a person's browser
 *  edits as well, the approval does not carry, and the request goes back to its agent. A closed
 *  issue's settlement carries nothing.
 *  On a converted issue's spec, Verification document or plan, only the cutover carries an
 *  approval across versions. After cutover a matching query digest keeps the existing approval
 *  current, as `artifact.digest` reports, without a synthetic `artifact.approved`. */
export const artifactReviewEventPayloadFields = {
  artifact_id: z.string(),
  name: z.string(),
  version: z.number().int(),
  actor: ActorSchema,
  reason: z.string().nullable(),
  ask_id: z.string().nullable(),
  /** Who gave the review; absent from a Dispatch older than review kinds. */
  kind: ArtifactReviewKindSchema.optional(),
  content_sha256: z.string().optional(),
  content_sha256_source: z.enum(["insert", "backfill"]).optional(),
  /** The version a carried approval was carried from (`artifact_review_carries`), and `null` for a
   *  person's own review or a plan review's; absent only from a Dispatch older than the carry
   *  record during a roll. */
  carried_from_version: z.number().int().nullable().optional(),
  /** Whether the review stands as an approval of its document once written (R14's hash gate);
   *  false for a request for changes, absent from a Dispatch before the hash gate. */
  approval_current: z.boolean().optional(),
};

export const WrittenArtifactReviewEventPayloadSchema = z
  .strictObject(artifactReviewEventPayloadFields)
  .readonly();

export type ArtifactReviewEventPayload = z.output<typeof WrittenArtifactReviewEventPayloadSchema>;

/** What a reader of the bus makes of an `artifact.approved` or `artifact.changes_requested`
 *  payload: every field optional, and the reviewer's `kind` an open string, since a frame
 *  retained from an earlier release may name a kind this one does not. */
export const ArtifactReviewEventPayloadSchema = z.object({
  artifact_id: artifactReviewEventPayloadFields.artifact_id.optional(),
  name: artifactReviewEventPayloadFields.name.optional(),
  version: artifactReviewEventPayloadFields.version.optional(),
  actor: InboundWriterSchema.optional(),
  reason: artifactReviewEventPayloadFields.reason.optional(),
  ask_id: artifactReviewEventPayloadFields.ask_id.optional(),
  content_sha256: artifactReviewEventPayloadFields.content_sha256,
  content_sha256_source: artifactReviewEventPayloadFields.content_sha256_source,
  carried_from_version: artifactReviewEventPayloadFields.carried_from_version,
  approval_current: artifactReviewEventPayloadFields.approval_current,
});

/** A server-owned typed-block attribute was restored from its indexed row. */
export const BlockRepairedEventPayloadSchema = z
  .strictObject({ block_id: z.string(), version: z.number().int(), disturbed_by: ActorSchema })
  .readonly();

export type BlockRepairedEventPayload = z.output<typeof BlockRepairedEventPayloadSchema>;

/** A browser-authored block breaks a rule settlement holds it to: an ask block it cannot read,
 *  which it marks malformed and awaits repair, or, with `block_type: "check"`, a check block whose
 *  `ci_check` breaks one of the four rules, which settlement deletes. `reason` is the ask's reason
 *  or the check's rule. An ask's event carries no `block_type`. */
export const BlockInvalidEventPayloadSchema = z
  .strictObject({
    block_id: z.string(),
    version: z.number().int(),
    reason: z.string(),
    disturbed_by: ActorSchema,
    block_type: z.literal("check").optional(),
  })
  .readonly();

export type BlockInvalidEventPayload = z.output<typeof BlockInvalidEventPayloadSchema>;

/** `decision.kept`, which a person's Keep appends on the decision's issue: the document, the
 *  decision's block (a `decision` block, or a section heading of a decisions document an earlier
 *  release stored, until that document is retired) and the version its text stood at. It wakes
 *  nobody - a Keep records that a person agreed, which asks its agent for nothing. */
export const DecisionKeptEventPayloadSchema = z
  .strictObject({
    artifact_id: z.string(),
    block_id: z.string(),
    changed_version: z.number().int(),
  })
  .readonly();

export type DecisionKeptEventPayload = z.output<typeof DecisionKeptEventPayloadSchema>;

/** `document.retired`: one event on the document's owner per retirement by `docs.RetireDocument`: the
 *  document, the role it played until its retirement cleared it (absent where it had none), why
 *  it was retired, the standing approval the retirement superseded (null where none stood), and
 *  `versions_through`, the document's newest version number when it was retired. */
export const DocumentRetiredEventPayloadSchema = z
  .strictObject({
    artifact_id: z.string(),
    ref_key: z.string(),
    name: z.string(),
    role: z.string().optional(),
    reason: z.string(),
    superseded_approval: z
      .strictObject({
        review_id: z.string(),
        approved_version: z.number().int(),
        approved_by: ActorSchema,
        kind: ArtifactReviewKindSchema,
      })
      .readonly()
      .nullable(),
    versions_through: z.number().int(),
  })
  .readonly();

export type DocumentRetiredEventPayload = z.output<typeof DocumentRetiredEventPayloadSchema>;
