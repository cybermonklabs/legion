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
import { WriteRecipientsSchema } from "@legion/contracts/dispatch-api-v2";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";

export const writeRecipientsRow = /* @__PURE__ */ lazySchema("writeRecipientsRow", () => {
  const writeRecipient = WriteRecipientsSchema.shape.items.unwrap().element;
  return WriteRecipientsSchema.loose().extend({
    items: z.array(
      writeRecipient.loose().extend({
        attempts: z
          .array(writeRecipient.shape.attempts.unwrap().element.partial({ item_id: true }).loose())
          .optional(),
      })
    ),
    event_ids: WriteRecipientsSchema.shape.event_ids.unwrap(),
  });
});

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
    under: z.string().optional(),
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
  under: z.string().optional(),
}));

const suggestion = /* @__PURE__ */ lazySchema("suggestion", () => writeObject(threadComment));

const arrival = /* @__PURE__ */ lazySchema("arrival", () =>
  z.looseObject({ state: z.string(), error: z.string().nullish(), delivery: z.string() })
);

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

const actor = InboundActorSchema;

export type WriteRow = Pick<z.ZodType, "safeParse">;

const STORE_NOTHING = new WeakSet<WriteRow>();

function storesNothing<Row extends z.ZodType>(row: Row): Row {
  STORE_NOTHING.add(row);
  return row;
}

export function rowStores(row: WriteRow): boolean {
  return !STORE_NOTHING.has(row);
}

const emptied = /* @__PURE__ */ lazySchema("emptied", () =>
  z.union([z.undefined(), writeObject({ value: z.looseObject({}).nullable() })])
);

export const UNREAD_ANSWER: WriteRow = { safeParse: (data) => ({ success: true, data }) };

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
const claimedIssue = /* @__PURE__ */ lazySchema("claimedIssue", () =>
  writeObject({
    status: issueFields.status,
    claim: z.looseObject({ at: z.string() }).nullable(),
    legion_managed_status: z.boolean().optional(),
  })
);

const milestone = /* @__PURE__ */ lazySchema("milestone", () =>
  writeObject({
    id: z.string(),
    name: z.string(),
    order: z.number().refine(Number.isInteger),
    tasks: z.array(z.string()),
    missing_tasks: z.array(z.string()),
    done_at: z.string().nullable(),
    due_date: z.string().nullable(),
    due_date_by: InboundActorSchema.nullable(),
    due_date_set_at: z.string().nullable(),
    updated_at: z.string(),
    updated_by: InboundActorSchema,
    issues: z.array(z.string()).optional(),
    issue_details: z
      .array(
        z.looseObject({
          key: issueFields.key,
          title: issueFields.title,
          status: issueFields.status,
          closed_at: z.string().nullable(),
          due_date: z.string().nullable(),
        })
      )
      .optional(),
    omitted_issues: z.number().int().nonnegative().optional(),
    ask_details: z
      .array(
        z.looseObject({
          id: z.string(),
          title: z.string(),
          state: z.string(),
          recipient: z.string().nullable(),
          issue_key: z.string(),
        })
      )
      .optional(),
    waits_for: z
      .looseObject({
        milestones: z.array(z.string()),
        issues: z.array(z.string()),
        omitted_issues: z.number().int().nonnegative(),
        asks: z.array(z.string()).optional(),
        omitted_asks: z.number().int().nonnegative().optional(),
      })
      .optional(),
    expected_at: z.string().nullable().optional(),
    expected_first_at: z.string().nullable().optional(),
    expected_set_at: z.string().nullable().optional(),
    expected_set_by: InboundActorSchema.nullable().optional(),
    status: z.string().nullable().optional(),
    status_note: z.string().nullable().optional(),
    status_set_at: z.string().nullable().optional(),
    status_set_by: InboundActorSchema.nullable().optional(),
  })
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
  claimIssue: claimedIssue,
  releaseIssueClaim: claimedIssue,
  saveClaimPlan: /* @__PURE__ */ lazySchema("WRITE_ROWS.saveClaimPlan", () =>
    writeObject({ id: z.uuid(), version: z.number().int().positive() })
  ),
  putMilestone: /* @__PURE__ */ lazySchema("WRITE_ROWS.putMilestone", () =>
    milestone.extend({
      created: z.boolean(),
      dropped_tasks: z.array(z.string()).optional(),
      dropped_issues: z.array(z.string()).optional(),
    })
  ),
  removeMilestone: milestone,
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
    writeObject({ items: z.array(architectureSource).nullable() })
  ),
  requestApproval: /* @__PURE__ */ lazySchema("WRITE_ROWS.requestApproval", () =>
    writeObject({
      version: z.number().int(),
      coverage: z.array(z.string()).nullish(),
      coverage_unread: z.boolean().optional(),
      index_owed: z
        .looseObject({
          documents: z.array(z.looseObject({ issue: z.string(), slug: z.string() })),
          more: z.number().int().optional(),
        })
        .optional(),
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
      program: z.string(),
      commit: z.string(),
      deployed_at: z.string(),
      source: z.string(),
      url: z.string(),
      recorded_by: actor,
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
      id: z.string(),
      retracted: z.looseObject({ reason: z.string(), created_at: z.string(), actor }),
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
  followAsk: /* @__PURE__ */ lazySchema("WRITE_ROWS.followAsk", () =>
    writeObject({ session_id: z.string(), since: z.string() })
  ),
  unfollowAsk: emptied,
  followCommentThread: /* @__PURE__ */ lazySchema("WRITE_ROWS.followCommentThread", () =>
    writeObject({ session_id: z.string(), how: z.string() })
  ),
  unfollowCommentThread: emptied,
  deleteArtifact: emptied,
  writePersonWait: /* @__PURE__ */ lazySchema("WRITE_ROWS.writePersonWait", () =>
    writeObject({ id: z.string() })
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
    commentOwner.extend({
      lost: z.boolean().nullish(),
      sentence: z.string().nullish(),
      before_version: z.looseObject({ number: z.number(), exact: z.boolean() }).nullish(),
    })
  ),
  rejectSuggestion: commentOwner,
  editComment: commentOwner,
  deleteComment: commentOwner,
  message: /* @__PURE__ */ lazySchema("WRITE_ROWS.message", () =>
    writeObject({ id: messageFields.id, advice })
  ),
  editMessage: /* @__PURE__ */ lazySchema("WRITE_ROWS.editMessage", () =>
    writeObject({ id: messageFields.id, issue_key: messageFields.issue_key })
  ),
  deleteMessage: /* @__PURE__ */ lazySchema("WRITE_ROWS.deleteMessage", () =>
    writeObject({ id: messageFields.id, issue_key: messageFields.issue_key })
  ),
  agentMessage: /* @__PURE__ */ lazySchema("WRITE_ROWS.agentMessage", () =>
    writeObject({
      id: messageFields.id,
      deliveries: z.array(arrival).nullish(),
    })
  ),
  agentComment: /* @__PURE__ */ lazySchema("WRITE_ROWS.agentComment", () =>
    writeObject({
      id: commentFields.id,
      deliveries: z
        .array(
          z.union([arrival, z.looseObject({ target: z.string(), attempts: z.array(arrival) })])
        )
        .nullish(),
    })
  ),
  directReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.directReply", () =>
    writeObject({
      id: commentFields.id,
      body: commentFields.body,
      reply_to: commentFields.reply_to.optional(),
      answers: commentFields.answers.optional(),
      duplicate: z.boolean().optional(),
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
  deliveryReply: /* @__PURE__ */ lazySchema("WRITE_ROWS.deliveryReply", () => writeObject({})),
  acceptMessageDelivery: /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptMessageDelivery", () =>
    writeObject({
      message_id: z.string(),
      body: z.string(),
      delivery: z.string(),
    })
  ),
  acceptCommentDelivery: /* @__PURE__ */ lazySchema("WRITE_ROWS.acceptCommentDelivery", () =>
    writeObject({
      comment_id: z.string(),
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
  conversationNodes: /* @__PURE__ */ lazySchema("WRITE_ROWS.conversationNodes", () =>
    writeObject({
      nodes: z.array(
        z.looseObject({ address: z.string(), state: z.string(), revision: z.string() })
      ),
    })
  ),
  checkInReport: /* @__PURE__ */ lazySchema("WRITE_ROWS.checkInReport", () =>
    writeObject({
      id: commentFields.id,
      issue_key: commentFields.issue_key,
      body: z.string(),
      advice: z.looseObject({ check_in_report: z.array(z.string()).nullish() }).nullish(),
    })
  ),
  recordCheckInReminder: /* @__PURE__ */ lazySchema("WRITE_ROWS.recordCheckInReminder", () =>
    z.looseObject({
      reminder: z.looseObject({
        id: z.string(),
        due_at: z.string(),
        recorded_at: z.string(),
        message: z.string(),
      }),
      next_due_at: z.string(),
      now: z.string(),
    })
  ),
} satisfies Record<string, z.ZodType>;
