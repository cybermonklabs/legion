/**
 * The row of each keyed write of `DispatchClient` (each POST and PATCH): what the method's callers
 * read of its 2xx answer, which `#writePayload` checks before any caller reads it. Dispatch answers a
 * write's 2xx only after the write committed, so a 2xx that names the call's key back and is not
 * this row is a landing whose answer was lost (`ANSWER_LOST`), never a failure of the call. A 2xx
 * that names no key back is no answer of the call's, whatever it holds.
 *
 * A row names only members a caller reads, and each in the form the route answers it in the
 * OpenAPI document the server generates (`packages/contracts/schemas/dispatch-openapi.json`):
 * required where the route always answers it, nullable where the route may answer null. A member a
 * caller reads only behind a guard of its own (`??`, `=== undefined`, an explicit refusal) is
 * named as optional: its absence is what that caller already handles, and a row stricter than
 * Dispatch's true answer would turn a good answer into `ANSWER_LOST`. A row keeps every member it
 * does not name, at every depth (`z.looseObject`), and the caller reads the answer as it came.
 * `__tests__/dispatch-write-rows.test.ts` drives every method against the least and the most
 * answer its route declares, and holds every row to that rule.
 *
 * Where `@legion/contracts` declares a member in the form the route answers, the row takes that
 * declaration (`issueFields`, `askFields`, `commentFields`, `messageFields`, `artifactFields`,
 * `versionFields`, `ArchitectureSourceSchema`, `ExternalLinkSchema`, `InboundActorSchema`).
 * Those declarations are the bus payloads' rows, and where a payload's form is not the route's (a
 * list the route answers as `null` when empty, a closed set of words the route answers as any
 * string), the row writes the route's form. No `@legion/contracts` schema holds a whole write's
 * answer: the answer types are generated from the OpenAPI document as TypeScript types alone.
 */
import {
  ArchitectureSourceSchema,
  artifactFields,
  askFields,
  commentFields,
  ExternalLinkSchema,
  InboundActorSchema,
  issueFields,
  messageFields,
  versionFields,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";

export const writeRecipientsRow = /* @__PURE__ */ lazySchema("writeRecipientsRow", () =>
  z.looseObject({
    known: z.boolean(),
    items: z.array(
      z.looseObject({
        kind: z.string(),
        id: z.string(),
        state: z.string(),
        session_id: z.string().optional(),
        attempts: z
          .array(
            z.looseObject({
              item_id: z.string().optional(),
              target: z.string(),
              session_id: z.string().optional(),
              state: z.string(),
              kept: z.boolean(),
              attempt: z.number().int(),
              delivery: z.string(),
            })
          )
          .optional(),
      })
    ),
    event_ids: z.array(z.number().int()),
  })
);

export type WriteRecipientRow = z.output<typeof writeRecipientsRow>["items"][number];

export const writeRecipientFields = /* @__PURE__ */ lazySchema("writeRecipientFields", () => ({
  write_recipients: z.unknown().optional(),
}));

function writeObject<Shape extends Record<string, z.ZodType>>(shape: Shape) {
  return z.looseObject({ ...shape, ...writeRecipientFields });
}

/** The components of an issue as `architectureGuidance` and `componentsChange` read them. The
 *  route answers `ids` as `null` when empty, where the payload's `IssueComponentsSchema` has a
 *  list, and `mode` as any string. */
const components = /* @__PURE__ */ lazySchema("components", () =>
  z.looseObject({
    mode: z.string(),
    ids: z.array(z.string()).nullish(),
    reason: z.string().nullish(),
  })
);

/** A write's `advice`, as `renderAdvice` reads it (`dispatch-commands/advice.ts`) where no `try`
 *  of the caller's own catches what it throws; the route answers `WriteAdvice` on an issue's
 *  write and `DocumentWriteAdvice` on a project document's, which carries no `issue_status`,
 *  `session_writes_since_human` or `your_open_asks`. `decision_blocks` is read only as
 *  `=== 0`, which an absent count leaves unprinted. Its `suggestions`, `declined_asks` and
 *  `decision_block_checks` are read inside a `try` that prints a line of its own for any shape
 *  (`related-check.ts`), so the row names none of them. */
const advice = /* @__PURE__ */ lazySchema("advice", () =>
  z
    .looseObject({
      decision_blocks: z.number().int().optional(),
      issue_status: z.string().optional(),
      legion_managed_status: z.boolean().optional(),
      session_writes_since_human: z.number().int().optional(),
      your_open_asks: z
        .array(z.looseObject({ id: z.string(), question: z.string() }))
        .nullable()
        .optional(),
      unparsed_openers: z
        .looseObject({ count: z.number().int(), examples: z.array(z.string()).nullable() })
        .optional(),
      moved_approval_request: z
        .looseObject({
          ask_id: z.string(),
          issue: z.string().optional(),
          project: z.string().optional(),
          documents: z
            .array(
              z.looseObject({
                artifact_id: z.string(),
                name: z.string(),
                primary: z.boolean(),
                role: z.string().optional(),
                requested_version: z.number().int(),
                version: z.number().int(),
              })
            )
            .nullable(),
        })
        .optional(),
      superseded_approval: z
        .looseObject({
          version: z.number().int(),
          approved_version: z.number().int(),
          approved_by: z.string(),
          design_gates: z.array(z.looseObject({ issue: z.string(), step: z.string() })).optional(),
        })
        .optional(),
    })
    .optional()
);

/** The advice of a write whose caller renders it inside `otherAdviceLines`, which prints one line
 *  of its own for advice it cannot show (`issueCommand`, `askCommand`, `docEditCommand`): that
 *  `try` is the caller's guard, so the row names the member and none of its members. */
const caughtAdvice = /* @__PURE__ */ lazySchema("caughtAdvice", () => z.unknown().optional());

/** An ask as `askCommand`, `editAskCommand` and `askOwnerDetails` read it. */
const ask = /* @__PURE__ */ lazySchema("ask", () => ({
  id: askFields.id,
  issue_key: askFields.issue_key,
  artifact_id: askFields.artifact_id,
}));

/** An ask's write: `askCommand` reads the question, the urgency, whom it waits on and the advice
 *  too. The route answers `urgency` as any string, where the payload has the set of urgencies. */
const askWrite = /* @__PURE__ */ lazySchema("askWrite", () =>
  writeObject({
    ...ask,
    question: askFields.question,
    urgency: z.string(),
    waiting_on_person: z.string().optional(),
    advice: caughtAdvice,
  })
);

/** A comment's write as `commentCommand` reads it on a document of a project, where the details
 *  name the document rather than an issue. */
const documentComment = /* @__PURE__ */ lazySchema("documentComment", () => ({
  id: commentFields.id,
  ask_waiting_on: z.string().optional(),
  advice,
}));

/** A suggestion as `suggestCommand` reads it: its id alone. */
const suggestion = /* @__PURE__ */ lazySchema("suggestion", () =>
  writeObject({ id: commentFields.id })
);

/** A comment as `commentOwnerResult` reads it after a write on that one comment: its id and its
 *  owner, the issue or the document. */
const commentOwner = /* @__PURE__ */ lazySchema("commentOwner", () =>
  writeObject({
    id: commentFields.id,
    issue_key: commentFields.issue_key,
    artifact_id: commentFields.artifact_id,
  })
);

/** One architecture source as `architectureSyncLines` reads it; the payload's declaration is the
 *  route's form. */
const architectureSource = /* @__PURE__ */ lazySchema("architectureSource", () => {
  const {
    repo,
    branch,
    last_error,
    last_commit,
    last_sync_at,
    components: sourceComponents,
  } = ArchitectureSourceSchema.unwrap().shape;
  return z.looseObject({
    repo,
    branch,
    last_error,
    last_commit,
    last_sync_at,
    components: sourceComponents,
  });
});

/** An upload's stored document and version, as `textWithPictures` reads them for a picture. */
const pictureUpload = /* @__PURE__ */ lazySchema("pictureUpload", () => ({
  artifact: z.looseObject({ slug: artifactFields.slug }),
  version: z.looseObject({ number: versionFields.number }),
}));

/** An upload's stored document as `artifactCommand` reads it, the picture's `slug` among its
 *  members. `primary` is read as `primary || name === "spec.md"`, which an absent flag leaves to
 *  the name. The route answers `role` as any string, where the payload has the set of roles. */
const uploadedDocument = /* @__PURE__ */ lazySchema("uploadedDocument", () => ({
  id: artifactFields.id,
  slug: artifactFields.slug,
  name: artifactFields.name,
  primary: artifactFields.primary.optional(),
  role: z.string().optional(),
  issue_key: artifactFields.issue_key.optional(),
}));

/** The person or session a review or a retraction names, as `actorText` reads it. */
const actor = InboundActorSchema;

/** The rows of the POSTs that store nothing, each marked where `WRITE_ROWS` holds it
 *  (`storesNothing`), the one place the flag is kept: Dispatch's parse and render of a text
 *  (`markdownRoundTrip` and `fileRoundTrip`, `POST /api/v1/markdown/round-trip` and
 *  `POST /api/v1/markdown/file-round-trip`: their handlers, `postMarkdownRoundTrip` and
 *  `postFileRoundTrip`, parse and render the text and answer it, and call no store), the
 *  related-item check (`related`, `POST /api/v1/projects/{key}/related`: its
 *  handler's `answerRelated` runs `relatedCheck` with `record` unset, so no related_checks record
 *  is written), a result's dry run (`dryRunResult`, a validation-only preview,
 *  `POST /api/v1/issues/{key}/results/dry-run`: its handler, `dryRunCheckResult`, records nothing
 *  and appends no event), and either of those routes a spec binds (`callRouteStoringNothing`,
 *  `BOUND_POSTS_STORING_NOTHING`). */
const STORE_NOTHING = new WeakSet<z.ZodType>();

/** `row`, marked as the row of a route that stores nothing (`rowStores`). Each row is a lazy
 *  schema, built at its route's first answer, and the mark is kept on the value `WRITE_ROWS`
 *  holds, which is the one a caller hands `rowStores`: a mark inside a builder would be on
 *  another object (`@legion/contracts/lazy-schema`). */
function storesNothing<Row extends z.ZodType>(row: Row): Row {
  STORE_NOTHING.add(row);
  return row;
}

/** Whether the route whose 2xx `row` reads stores what it is sent. A 2xx of one that stores
 *  nothing and gives no answer made nothing, so it is no landing (`DispatchClient.#writePayload`). */
export function rowStores(row: z.ZodType): boolean {
  return !STORE_NOTHING.has(row);
}

/** The pattern of each POST a tool spec binds (`DispatchToolSpec.routes`, `@legion/contracts`)
 *  that stores nothing, which `DispatchClient.callRoute` reads into `callRouteStoringNothing`:
 *  the round trip `dispatch_check_markdown` binds, `markdownRoundTrip`'s route, and the dry run
 *  `dispatch_check_result` binds, `dryRunResult`'s. Every other POST and PATCH a spec binds
 *  stores what it is sent, and `callRoute` reads it into `callRoute`'s row. */
export const BOUND_POSTS_STORING_NOTHING: Readonly<Partial<Record<string, true>>> = {
  "/api/v1/markdown/round-trip": true,
  "/api/v1/issues/{key}/results/dry-run": true,
};

/** A priority an issue advances and a link it carries, in the payload's forms (`issueFields`,
 *  `ExternalLinkSchema`), whose items refuse a member they do not name: here each keeps it, as
 *  every row does. */
const advance = /* @__PURE__ */ lazySchema("advance", () =>
  z.looseObject(issueFields.advances.unwrap().unwrap().element.unwrap().shape)
);
const externalLink = /* @__PURE__ */ lazySchema("externalLink", () =>
  z.looseObject(ExternalLinkSchema.unwrap().shape)
);

/** What a write of `needs_add` or `needs_remove` did to the issue's blocked-by links, as Dispatch
 *  answers it (`needs_change`): the keys the write added and the keys it removed. The blocker
 *  commands read each list behind a `?? []` of their own. */
const needsChange = /* @__PURE__ */ lazySchema("needsChange", () =>
  z.looseObject({
    added: z.array(z.string()).nullish(),
    removed: z.array(z.string()).nullish(),
  })
);

/** An issue as `issueUpdateCommand` reads the answer of its PATCH (`WRITE_ROWS.updateIssue`), and
 *  the blocker commands (`dispatch-commands/blockers.ts`) read the answer of theirs. */
const updatedIssue = /* @__PURE__ */ lazySchema("updatedIssue", () =>
  writeObject({
    key: issueFields.key,
    status: issueFields.status,
    title: issueFields.title.optional(),
    priority: issueFields.priority.optional(),
    assignee: issueFields.assignee.optional(),
    route: issueFields.route.optional(),
    parent: issueFields.parent.optional(),
    components: components.optional(),
    repo: issueFields.repo.optional(),
    resolved_repo: issueFields.resolved_repo.optional(),
    due_date: issueFields.due_date,
    labels: issueFields.labels.nullish(),
    blocked_by: issueFields.blocked_by.nullish(),
    needs: issueFields.needs.nullish(),
    /** Absent from the answer to a write that names neither `needs_add` nor `needs_remove`, and
     *  from every answer of a Dispatch older than those members, which the blocker commands refuse
     *  (`needsChangeFrom`). */
    needs_change: needsChange.optional(),
    advances: z.array(advance).nullable().optional(),
    external_links: z.array(externalLink).nullish(),
    advice,
  })
);

/** The members of an issue update's answer the blocker commands read beside the issue's own. */
export type IssueNeedsAnswer = Pick<z.infer<typeof updatedIssue>, "needs" | "needs_change">;

export const WRITE_ROWS = {
  /** `issueCommand` reads `project` on a created issue's check lines (`relatedCheckLines`, which
   *  prints it where no check was made), so the row names it. It reads `components` only inside
   *  `otherAdviceLines`, whose `try` prints a line of its own, so the row names none of it. It
   *  reads `repo` and `due_date` behind a check of their own (`refuseUnsavedRepository`,
   *  `refuseUnsavedDueDate`), which says what an answer without them means, so both are optional. */
  issue: /* @__PURE__ */ lazySchema("WRITE_ROWS.issue", () =>
    writeObject({
      key: issueFields.key,
      title: issueFields.title,
      project: issueFields.project,
      assignee: issueFields.assignee.optional(),
      repo: issueFields.repo.optional(),
      due_date: issueFields.due_date,
      advice: caughtAdvice,
    })
  ),
  markdownRoundTrip: storesNothing(
    /* @__PURE__ */ lazySchema("WRITE_ROWS.markdownRoundTrip", () =>
      z.looseObject({ markdown: z.string() })
    )
  ),
  fileRoundTrip: storesNothing(
    /* @__PURE__ */ lazySchema("WRITE_ROWS.fileRoundTrip", () =>
      z.looseObject({ markdown: z.string() })
    )
  ),
  related: storesNothing(
    /* @__PURE__ */ lazySchema("WRITE_ROWS.related", () => z.looseObject({ outcome: z.string() }))
  ),
  /** `issueUpdateCommand` reads the key and the status on every path, and each other member only
   *  where the call wrote it. The blocker commands also read `needs_change`, behind their own
   *  older-server check, and the whole list as `needs` or `blocked_by`, behind their own `?? []`. */
  updateIssue: updatedIssue,
  /** The same write where the call wrote `components`: `componentsChange` reads them with no guard
   *  of its own, so this row requires them (`DispatchClient.updateIssue` picks it). */
  updateIssueComponents: /* @__PURE__ */ lazySchema("WRITE_ROWS.updateIssueComponents", () =>
    updatedIssue.extend({ components })
  ),
  claimIssue: /* @__PURE__ */ lazySchema("WRITE_ROWS.claimIssue", () =>
    writeObject({
      status: issueFields.status,
      claim: z.looseObject({ at: z.string() }).nullable(),
      legion_managed_status: z.boolean().optional(),
    })
  ),
  /** `statusChangeCommand` reads each changed issue's key, status and parent, and the named
   *  issue's status and the URLs of its links, the links behind a `?? []` of its own. */
  changeIssueStatus: /* @__PURE__ */ lazySchema("WRITE_ROWS.changeIssueStatus", () =>
    writeObject({
      changed: z
        .array(
          z.looseObject({
            key: issueFields.key,
            status: issueFields.status,
            parent: z.string().nullable(),
          })
        )
        .nullable(),
      issue: z.looseObject({
        status: issueFields.status,
        external_links: z.array(externalLink).nullish(),
      }),
    })
  ),
  ask: askWrite,
  artifactAsk: askWrite,
  editAsk: /* @__PURE__ */ lazySchema("WRITE_ROWS.editAsk", () =>
    writeObject({ ...ask, question: askFields.question })
  ),
  resolveAsk: /* @__PURE__ */ lazySchema("WRITE_ROWS.resolveAsk", () =>
    writeObject({
      ...ask,
      resolution: z.looseObject({ reason: z.string() }).optional(),
    })
  ),
  /** An answer as `answerCommand` reads it: the ask's state, and the answer Dispatch recorded,
   *  which it prints - whose it is, the session or token that made it (`act`, whose members
   *  `actorActText` reads behind guards of its own), the labels it chose and its text. The route
   *  answers `selected` as `null` where it chose none, and `answer` as null on an ask with none,
   *  which the command refuses. */
  answerAsk: /* @__PURE__ */ lazySchema("WRITE_ROWS.answerAsk", () =>
    writeObject({
      ...ask,
      state: z.string(),
      answer: z
        .looseObject({
          user: z.string(),
          selected: z.array(z.string()).nullable(),
          text: z.string().nullable(),
          act: z
            .looseObject({ session: z.string().optional(), token_name: z.string().optional() })
            .optional(),
        })
        .nullable(),
    })
  ),
  createProject: /* @__PURE__ */ lazySchema("WRITE_ROWS.createProject", () =>
    writeObject({
      key: z.string(),
      name: z.string(),
      created_at: z.string(),
      default_assignee: z.string().optional(),
    })
  ),
  /** Dispatch answers a project with no source 404 `SOURCE_NOT_FOUND`, so a 2xx holds one. */
  syncArchitectureSources: /* @__PURE__ */ lazySchema("WRITE_ROWS.syncArchitectureSources", () =>
    z.union([z.array(architectureSource), writeObject({ value: z.array(architectureSource) })])
  ),
  syncArchitectureSource: /* @__PURE__ */ lazySchema("WRITE_ROWS.syncArchitectureSource", () =>
    architectureSource.extend(writeRecipientFields)
  ),
  /** `requestApprovalCommand` reads `approval` where the answer holds no ask, which the route
   *  always answers, and its `by` through `?.`. */
  requestApproval: /* @__PURE__ */ lazySchema("WRITE_ROWS.requestApproval", () =>
    writeObject({
      version: z.number().int(),
      coverage: z.array(z.string()).nullish(),
      coverage_unread: z.boolean().optional(),
      ask: z
        .looseObject({
          ...ask,
          question: askFields.question,
          waiting_on_person: z.string().optional(),
        })
        .nullable(),
      approval: z.looseObject({ by: z.looseObject({ id: z.string() }).nullish() }),
    })
  ),
  planApprove: /* @__PURE__ */ lazySchema("WRITE_ROWS.planApprove", () =>
    writeObject({ version: z.number().int() })
  ),
  /** `deployCommand` prints the recorded build: its program, commit, time, source, recorder and
   *  link, and the whole answer under `--json`. */
  recordDeploy: /* @__PURE__ */ lazySchema("WRITE_ROWS.recordDeploy", () =>
    writeObject({
      deploy: z.looseObject({
        program: z.string(),
        commit: z.string(),
        deployed_at: z.string(),
        source: z.string(),
        url: z.string(),
        recorded_by: actor,
      }),
    })
  ),
  reviewArtifact: /* @__PURE__ */ lazySchema("WRITE_ROWS.reviewArtifact", () =>
    writeObject({
      version: z.number().int(),
      state: z.string(),
      ask_id: z.string().nullable(),
      reason: z.string().nullable(),
      actor,
    })
  ),
  recordResult: /* @__PURE__ */ lazySchema("WRITE_ROWS.recordResult", () =>
    writeObject({
      line: z.string(),
      result: z.looseObject({
        id: z.string(),
        verdict: z.string(),
        role: z.string(),
        check_block_id: z.string(),
        check_issue_key: z.string(),
        commit_sha: z.string(),
      }),
    })
  ),
  dryRunResult: storesNothing(
    /* @__PURE__ */ lazySchema("WRITE_ROWS.dryRunResult", () =>
      z.looseObject({ line: z.string(), result: z.unknown() })
    )
  ),
  retractResult: /* @__PURE__ */ lazySchema("WRITE_ROWS.retractResult", () =>
    writeObject({
      result_id: z.string(),
      reason: z.string(),
      created_at: z.string(),
      actor,
    })
  ),
  recordSpecCheckResult: /* @__PURE__ */ lazySchema("WRITE_ROWS.recordSpecCheckResult", () =>
    writeObject({
      id: z.string(),
      seq: z.number().int(),
      attestation: z.looseObject({
        predicate: z.looseObject({ check: z.string(), verdict: z.string() }),
      }),
    })
  ),
  comment: /* @__PURE__ */ lazySchema("WRITE_ROWS.comment", () =>
    writeObject({ ...documentComment, issue_key: commentFields.issue_key })
  ),
  artifactComment: /* @__PURE__ */ lazySchema("WRITE_ROWS.artifactComment", () =>
    writeObject(documentComment)
  ),
  suggest: suggestion,
  artifactSuggest: suggestion,
  resolveComment: commentOwner,
  reopenComment: commentOwner,
  /** `acceptSuggestionCommand` also reads `lost`, which it says nothing of where it is absent. */
  acceptSuggestion: /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptSuggestion", () =>
    commentOwner.extend({ lost: z.boolean().nullish() })
  ),
  rejectSuggestion: commentOwner,
  editComment: commentOwner,
  message: /* @__PURE__ */ lazySchema("WRITE_ROWS.message", () =>
    writeObject({ id: messageFields.id, advice })
  ),
  /** `editMessageCommand` reads the id and the issue, which it refuses when null. */
  editMessage: /* @__PURE__ */ lazySchema("WRITE_ROWS.editMessage", () =>
    writeObject({ id: messageFields.id, issue_key: messageFields.issue_key })
  ),
  agentMessage: /* @__PURE__ */ lazySchema("WRITE_ROWS.agentMessage", () =>
    writeObject({
      id: messageFields.id,
      deliveries: z
        .array(
          z.looseObject({ state: z.string(), error: z.string().nullish(), delivery: z.string() })
        )
        .nullish(),
    })
  ),
  messageReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.messageReply", () =>
    writeObject({
      id: messageFields.id,
      body: messageFields.body,
      in_reply_to: messageFields.in_reply_to.optional(),
      duplicate: z.boolean().optional(),
    })
  ),
  /** `postDeliveryReply` reads nothing of the answer: any object Dispatch answers is the row. */
  deliveryReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.deliveryReply", () => writeObject({})),
  acceptMessageDelivery: /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptMessageDelivery", () =>
    writeObject({
      message_id: z.string(),
      body: z.string(),
      delivery: z.string(),
    })
  ),
  docEdit: /* @__PURE__ */ lazySchema("WRITE_ROWS.docEdit", () =>
    writeObject({
      applied: z.number().int(),
      version: z.looseObject({ number: versionFields.number }).nullable(),
      changed: z.boolean().optional(),
      unchanged_ops: z.array(z.number().int()).nullish(),
      lost_ops: z.array(z.number().int()).nullish(),
      written: z.string().optional(),
      token: z.string().optional(),
      advice: caughtAdvice,
    })
  ),
  /** No caller of `nameArtifactVersion` reads its answer: any object Dispatch answers is the row. */
  nameArtifactVersion: /* @__PURE__ */ lazySchema("WRITE_ROWS.nameArtifactVersion", () =>
    writeObject({})
  ),
  /** `artifactRenameCommand` names the document by its id, its slug and its new name. */
  renameArtifact: /* @__PURE__ */ lazySchema("WRITE_ROWS.renameArtifact", () =>
    writeObject({
      id: artifactFields.id,
      slug: artifactFields.slug,
      name: artifactFields.name,
    })
  ),
  writeHandoff: /* @__PURE__ */ lazySchema("WRITE_ROWS.writeHandoff", () =>
    writeObject({
      id: z.string(),
      issue_key: z.string(),
      phase: z.string(),
      version: z.number().int(),
    })
  ),
  projectArtifact: /* @__PURE__ */ lazySchema("WRITE_ROWS.projectArtifact", () =>
    writeObject({
      artifact: z.looseObject({ ...uploadedDocument, project: artifactFields.project }),
      version: pictureUpload.version,
      advice,
    })
  ),
  agentArtifact: /* @__PURE__ */ lazySchema("WRITE_ROWS.agentArtifact", () =>
    writeObject(pictureUpload)
  ),
  artifact: /* @__PURE__ */ lazySchema("WRITE_ROWS.artifact", () =>
    writeObject({
      artifact: z.looseObject(uploadedDocument),
      version: pictureUpload.version,
      advice,
    })
  ),
  /** `callBoundRoute` (`dispatch-commands/route-tools.ts`) prints a bound write's answer as it
   *  came and reads no member of it, so any object Dispatch answers is the row: every POST and
   *  PATCH a spec binds answers one. */
  callRoute: /* @__PURE__ */ lazySchema("WRITE_ROWS.callRoute", () => z.looseObject({})),
  /** The same, for a bound POST that stores nothing (`BOUND_POSTS_STORING_NOTHING`). */
  callRouteStoringNothing: storesNothing(
    /* @__PURE__ */ lazySchema("WRITE_ROWS.callRouteStoringNothing", () => z.looseObject({}))
  ),
  /** `artifactRestoreCommand` prints the restored document by its name and slug, and names its
   *  owner from the call's own arguments. */
  restoreArtifact: /* @__PURE__ */ lazySchema("WRITE_ROWS.restoreArtifact", () =>
    z.looseObject({
      id: artifactFields.id,
      slug: artifactFields.slug,
      name: artifactFields.name,
    })
  ),
  invokeLens: /* @__PURE__ */ lazySchema("WRITE_ROWS.invokeLens", () =>
    z.looseObject({
      address: z.string(),
      kind: z.string(),
      on: z.string(),
      visibility: z.string(),
      author: z.looseObject({ kind: z.string(), id: z.string() }).nullable(),
      triggered_by: z.string().nullable(),
      verdict: z.string().nullable(),
      findings: z
        .array(z.looseObject({ address: z.string(), text: z.string(), visibility: z.string() }))
        .nullable(),
    })
  ),
  addLensFinding: /* @__PURE__ */ lazySchema("WRITE_ROWS.addLensFinding", () =>
    z.looseObject({
      address: z.string(),
      lens: z.string(),
      visibility: z.string(),
    })
  ),
  writeRisk: /* @__PURE__ */ lazySchema("WRITE_ROWS.writeRisk", () =>
    z.looseObject({
      address: z.string(),
      lens: z.string(),
      visibility: z.string(),
      prevented_by: z.array(z.string()).nullable(),
    })
  ),
  writeConstraint: /* @__PURE__ */ lazySchema("WRITE_ROWS.writeConstraint", () =>
    z.looseObject({
      address: z.string(),
      visibility: z.string(),
      standard: z.string().nullable(),
      reference: z.string().nullable(),
      measurement: z.string().nullable(),
      value: z.string().nullable(),
      taken_where: z.string().nullable(),
    })
  ),
  writePointer: /* @__PURE__ */ lazySchema("WRITE_ROWS.writePointer", () =>
    z.looseObject({
      action: z.string(),
      kind: z.string(),
      node: z.looseObject({ address: z.string() }),
      to: z.looseObject({ address: z.string() }),
      from: z.looseObject({ address: z.string() }).nullable(),
    })
  ),
  writeNodeState: /* @__PURE__ */ lazySchema("WRITE_ROWS.writeNodeState", () =>
    z.looseObject({
      previous: z.string(),
      node: z.looseObject({
        address: z.string(),
        kind: z.string(),
        state: z.string(),
        visibility: z.string(),
      }),
    })
  ),
  settleNode: /* @__PURE__ */ lazySchema("WRITE_ROWS.settleNode", () =>
    z.looseObject({
      previous: z.string(),
      node: z.looseObject({
        address: z.string(),
        kind: z.string(),
        state: z.string(),
        visibility: z.string(),
      }),
    })
  ),
  convertPremortem: /* @__PURE__ */ lazySchema("WRITE_ROWS.convertPremortem", () =>
    z.looseObject({
      summary: z.string(),
      dry_run: z.boolean(),
      already_converted: z.boolean(),
      document: z.looseObject({ address: z.string() }),
      lens: z.looseObject({ address: z.string().nullable() }),
      risks: z
        .array(
          z.looseObject({
            number: z.number().int(),
            address: z.string().nullable(),
            heading: z.string(),
            prevented_by: z.array(z.string()).nullable(),
          })
        )
        .nullable(),
    })
  ),
} satisfies Record<string, z.ZodType>;
