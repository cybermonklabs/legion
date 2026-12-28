import {
  type AcceptedMessageDelivery,
  ArchitectureSourceSchema,
  artifactFields,
  askFields,
  commentFields,
  DeliveryTakeSchema,
  ExternalLinkSchema,
  InboundActorSchema,
  issueFields,
  messageDeliveryFields,
  messageFields,
  readReason,
  SessionHeldReasonSchema,
  type SessionHeldResponse,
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

const components = /* @__PURE__ */ lazySchema("components", () =>
  z.looseObject({
    mode: z.string(),
    ids: z.array(z.string()).nullish(),
    reason: z.string().nullish(),
  })
);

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

const caughtAdvice = /* @__PURE__ */ lazySchema("caughtAdvice", () => z.unknown().optional());

const ask = /* @__PURE__ */ lazySchema("ask", () => ({
  id: askFields.id,
  issue_key: askFields.issue_key,
  artifact_id: askFields.artifact_id,
}));

const askWrite = /* @__PURE__ */ lazySchema("askWrite", () =>
  writeObject({
    ...ask,
    question: askFields.question,
    urgency: z.string(),
    waiting_on_person: z.string().optional(),
    advice: caughtAdvice,
  })
);

const threadComment = /* @__PURE__ */ lazySchema("threadComment", () => ({
  id: commentFields.id,
  joined_thread: z.string().optional(),
}));

const documentComment = /* @__PURE__ */ lazySchema("documentComment", () => ({
  ...threadComment,
  ask_waiting_on: z.string().optional(),
  advice,
}));

const suggestion = /* @__PURE__ */ lazySchema("suggestion", () => writeObject(threadComment));

const commentOwner = /* @__PURE__ */ lazySchema("commentOwner", () =>
  writeObject({
    id: commentFields.id,
    issue_key: commentFields.issue_key,
    artifact_id: commentFields.artifact_id,
  })
);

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

const pictureUpload = /* @__PURE__ */ lazySchema("pictureUpload", () => ({
  artifact: z.looseObject({ slug: artifactFields.slug }),
  version: z.looseObject({ number: versionFields.number }),
}));

const uploadedDocument = /* @__PURE__ */ lazySchema("uploadedDocument", () => ({
  id: artifactFields.id,
  slug: artifactFields.slug,
  name: artifactFields.name,
  primary: artifactFields.primary.optional(),
  role: z.string().optional(),
  issue_key: artifactFields.issue_key.optional(),
}));

const actor = /* @__PURE__ */ lazySchema("actor", () =>
  z.looseObject({
    ...InboundActorSchema.shape,
    act: z.looseObject(InboundActorSchema.shape.act.unwrap().shape).optional(),
  })
);

const STORE_NOTHING = new WeakSet<z.ZodType>();

/** `row`, marked as the row of a route that stores nothing (`rowStores`). Each row is a lazy
 *  schema, built at its route's first answer, and the mark is kept on the value `WRITE_ROWS`
 *  holds, which is the one a caller hands `rowStores`: a mark inside a builder would be on
 *  another object (`@legion/contracts/lazy-schema`). */
function storesNothing<Row extends z.ZodType>(row: Row): Row {
  STORE_NOTHING.add(row);
  return row;
}

export function rowStores(row: z.ZodType): boolean {
  return !STORE_NOTHING.has(row);
}

const advance = /* @__PURE__ */ lazySchema("advance", () =>
  z.looseObject(issueFields.advances.unwrap().unwrap().element.unwrap().shape)
);
const externalLink = /* @__PURE__ */ lazySchema("externalLink", () =>
  z.looseObject(ExternalLinkSchema.unwrap().shape)
);

const needsChange = /* @__PURE__ */ lazySchema("needsChange", () =>
  z.looseObject({
    added: z.array(z.string()).nullish(),
    removed: z.array(z.string()).nullish(),
  })
);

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
    needs_change: needsChange.optional(),
    advances: z.array(advance).nullable().optional(),
    external_links: z.array(externalLink).nullish(),
    advice,
  })
);

export type IssueNeedsAnswer = Pick<z.infer<typeof updatedIssue>, "needs" | "needs_change">;

const acceptedDelivery = /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptMessageDelivery", () =>
  writeObject({
    message_id: z.string(),
    body: z.string(),
    delivery: z.string(),
    write_receipt: messageDeliveryFields.write_receipt,
    written_at: messageDeliveryFields.written_at,
    taken: z.looseObject(DeliveryTakeSchema.shape).nullable().optional(),
    handoff: messageDeliveryFields.handoff,
    handed_over_at: messageDeliveryFields.handed_over_at,
    held_reason: messageDeliveryFields.held_reason,
    held_at: messageDeliveryFields.held_at,
    answered: z.boolean().optional(),
    reply_id: messageDeliveryFields.reply_id.optional(),
  })
);

export type AcceptedDeliveryAnswer = Omit<
  AcceptedMessageDelivery,
  "held_reason" | "handoff" | "taken"
> &
  Pick<z.output<typeof acceptedDelivery>, "held_reason" | "handoff" | "taken">;

const checkResultRecorded = /* @__PURE__ */ lazySchema("checkResultRecorded", () =>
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
);
const checkResultDryRun = storesNothing(
  /* @__PURE__ */ lazySchema("checkResultDryRun", () => z.looseObject({ line: z.string() }))
);

export const WRITE_ROWS = {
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
  updateIssue: updatedIssue,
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
  dryRunStatusChange: storesNothing(
    /* @__PURE__ */ lazySchema("WRITE_ROWS.dryRunStatusChange", () => z.looseObject({}))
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
  syncArchitectureSources: /* @__PURE__ */ lazySchema("WRITE_ROWS.syncArchitectureSources", () =>
    z.union([z.array(architectureSource), writeObject({ value: z.array(architectureSource) })])
  ),
  syncArchitectureSource: /* @__PURE__ */ lazySchema("WRITE_ROWS.syncArchitectureSource", () =>
    architectureSource.extend(writeRecipientFields)
  ),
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
  recordResult: checkResultRecorded,
  dryRunResult: checkResultDryRun,
  carryResult: checkResultRecorded,
  dryRunCarryResult: checkResultDryRun,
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
  acceptSuggestion: /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptSuggestion", () =>
    commentOwner.extend({ lost: z.boolean().nullish() })
  ),
  rejectSuggestion: commentOwner,
  editComment: commentOwner,
  message: /* @__PURE__ */ lazySchema("WRITE_ROWS.message", () =>
    writeObject({ id: messageFields.id, advice })
  ),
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
  directReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.directReply", () =>
    writeObject({
      id: commentFields.id,
      body: commentFields.body,
      reply_to: commentFields.reply_to,
      answers: commentFields.answers,
      duplicate: z.boolean().optional(),
    })
  ),
  messageReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.messageReply", () =>
    z.union([
      writeObject({
        id: messageFields.id,
        body: messageFields.body,
        in_reply_to: messageFields.in_reply_to.optional(),
        duplicate: z.boolean().optional(),
      }),
      writeObject({
        message_id: messageDeliveryFields.message_id,
        withdrawn_at: messageDeliveryFields.withdrawn_at,
      }),
    ])
  ),
  deliveryReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.deliveryReply", () =>
    writeObject({
      reply_reason: z.string().optional(),
      state: z.string().optional(),
      error: messageDeliveryFields.error.optional(),
      reply_id: messageDeliveryFields.reply_id.optional(),
      withdrawn_at: messageDeliveryFields.withdrawn_at,
      write_receipt_expired_at: messageDeliveryFields.write_receipt_expired_at,
    })
  ),
  acceptMessageDelivery: acceptedDelivery,
  acceptCommentDelivery: /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptCommentDelivery", () =>
    writeObject({
      comment_id: z.string(),
      body: z.string(),
      delivery: z.string(),
    })
  ),
  recoverMessageDelivery: acceptedDelivery,
  confirmMessageDeliveryWritten: acceptedDelivery,
  recordMessageDeliveryHandoff: acceptedDelivery,
  clearMessageDeliveryHandoff: acceptedDelivery,
  setMessageDeliveryHeld: acceptedDelivery,
  setSessionHeld: /* @__PURE__ */ lazySchema("WRITE_ROWS.setSessionHeld", () =>
    writeObject({
      session_id: z.string(),
      held_count: z.number().int().nonnegative(),
      held_reason: readReason(SessionHeldReasonSchema).nullish(),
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
  nameArtifactVersion: /* @__PURE__ */ lazySchema("WRITE_ROWS.nameArtifactVersion", () =>
    writeObject({})
  ),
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

export type SessionHeldAnswer = Omit<SessionHeldResponse, "held_reason"> &
  Pick<z.output<typeof WRITE_ROWS.setSessionHeld>, "held_reason">;
