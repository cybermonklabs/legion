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
import { z } from "zod";

export const writeRecipientsRow = z.looseObject({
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
});

export type WriteRecipientRow = z.output<typeof writeRecipientsRow>["items"][number];

export const writeRecipientFields = { write_recipients: z.unknown().optional() };

function writeObject<Shape extends Record<string, z.ZodType>>(shape: Shape) {
  return z.looseObject({ ...shape, ...writeRecipientFields });
}

const components = z.looseObject({
  mode: z.string(),
  ids: z.array(z.string()).nullish(),
  reason: z.string().nullish(),
});

const advice = z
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
  .optional();

const caughtAdvice = z.unknown().optional();

const ask = {
  id: askFields.id,
  issue_key: askFields.issue_key,
  artifact_id: askFields.artifact_id,
};

const askWrite = writeObject({
  ...ask,
  question: askFields.question,
  urgency: z.string(),
  waiting_on_person: z.string().optional(),
  advice: caughtAdvice,
});

const documentComment = {
  id: commentFields.id,
  ask_waiting_on: z.string().optional(),
  advice,
};

const suggestion = writeObject({ id: commentFields.id });

const commentOwner = writeObject({
  id: commentFields.id,
  issue_key: commentFields.issue_key,
  artifact_id: commentFields.artifact_id,
});

const {
  repo,
  branch,
  last_error,
  last_commit,
  last_sync_at,
  components: sourceComponents,
} = ArchitectureSourceSchema.unwrap().shape;
const architectureSource = z.looseObject({
  repo,
  branch,
  last_error,
  last_commit,
  last_sync_at,
  components: sourceComponents,
});

const pictureUpload = {
  artifact: z.looseObject({ slug: artifactFields.slug }),
  version: z.looseObject({ number: versionFields.number }),
};

const uploadedDocument = {
  id: artifactFields.id,
  slug: artifactFields.slug,
  name: artifactFields.name,
  primary: artifactFields.primary.optional(),
  role: z.string().optional(),
  issue_key: artifactFields.issue_key.optional(),
};

const actor = z.looseObject({
  ...InboundActorSchema.shape,
  act: z.looseObject(InboundActorSchema.shape.act.unwrap().shape).optional(),
});

const STORE_NOTHING = new WeakSet<z.ZodType>();

function storesNothing<Row extends z.ZodType>(row: Row): Row {
  STORE_NOTHING.add(row);
  return row;
}

export function rowStores(row: z.ZodType): boolean {
  return !STORE_NOTHING.has(row);
}

const advance = z.looseObject(issueFields.advances.unwrap().unwrap().element.unwrap().shape);
const externalLink = z.looseObject(ExternalLinkSchema.unwrap().shape);

const needsChange = z.looseObject({
  added: z.array(z.string()).nullish(),
  removed: z.array(z.string()).nullish(),
});

const updatedIssue = writeObject({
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
});

export type IssueNeedsAnswer = Pick<z.infer<typeof updatedIssue>, "needs" | "needs_change">;

const deliveryTake = z.looseObject(DeliveryTakeSchema.shape);

const acceptedDelivery = writeObject({
  message_id: z.string(),
  body: z.string(),
  delivery: z.string(),
  write_receipt: messageDeliveryFields.write_receipt,
  written_at: messageDeliveryFields.written_at,
  taken: deliveryTake.nullable().optional(),
  handoff: messageDeliveryFields.handoff,
  handed_over_at: messageDeliveryFields.handed_over_at,
  held_reason: messageDeliveryFields.held_reason,
  held_at: messageDeliveryFields.held_at,
  answered: z.boolean().optional(),
  reply_id: messageDeliveryFields.reply_id.optional(),
});

export type AcceptedDeliveryAnswer = Omit<
  AcceptedMessageDelivery,
  "held_reason" | "handoff" | "taken"
> &
  Pick<z.output<typeof acceptedDelivery>, "held_reason" | "handoff" | "taken">;

const checkResultRecorded = writeObject({
  line: z.string(),
  result: z.looseObject({
    id: z.string(),
    verdict: z.string(),
    role: z.string(),
    check_block_id: z.string(),
    check_issue_key: z.string(),
    commit_sha: z.string(),
  }),
});
const checkResultDryRun = storesNothing(z.looseObject({ line: z.string() }));

export const WRITE_ROWS = {
  issue: writeObject({
    key: issueFields.key,
    title: issueFields.title,
    project: issueFields.project,
    assignee: issueFields.assignee.optional(),
    repo: issueFields.repo.optional(),
    due_date: issueFields.due_date,
    advice: caughtAdvice,
  }),
  markdownRoundTrip: storesNothing(z.looseObject({ markdown: z.string() })),
  fileRoundTrip: storesNothing(z.looseObject({ markdown: z.string() })),
  related: storesNothing(z.looseObject({ outcome: z.string() })),
  updateIssue: updatedIssue,
  updateIssueComponents: updatedIssue.extend({ components }),
  claimIssue: writeObject({
    status: issueFields.status,
    claim: z.looseObject({ at: z.string() }).nullable(),
    legion_managed_status: z.boolean().optional(),
  }),
  changeIssueStatus: writeObject({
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
  }),
  dryRunStatusChange: storesNothing(z.looseObject({})),
  ask: askWrite,
  artifactAsk: askWrite,
  editAsk: writeObject({ ...ask, question: askFields.question }),
  resolveAsk: writeObject({
    ...ask,
    resolution: z.looseObject({ reason: z.string() }).optional(),
  }),
  answerAsk: writeObject({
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
  }),
  createProject: writeObject({
    key: z.string(),
    name: z.string(),
    created_at: z.string(),
    default_assignee: z.string().optional(),
  }),
  syncArchitectureSources: z.union([
    z.array(architectureSource),
    writeObject({ value: z.array(architectureSource) }),
  ]),
  syncArchitectureSource: architectureSource.extend(writeRecipientFields),
  requestApproval: writeObject({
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
  }),
  planApprove: writeObject({ version: z.number().int() }),
  recordDeploy: writeObject({
    deploy: z.looseObject({
      program: z.string(),
      commit: z.string(),
      deployed_at: z.string(),
      source: z.string(),
      url: z.string(),
      recorded_by: actor,
    }),
  }),
  reviewArtifact: writeObject({
    version: z.number().int(),
    state: z.string(),
    ask_id: z.string().nullable(),
    reason: z.string().nullable(),
    actor,
  }),
  recordResult: checkResultRecorded,
  dryRunResult: checkResultDryRun,
  carryResult: checkResultRecorded,
  dryRunCarryResult: checkResultDryRun,
  retractResult: writeObject({
    result_id: z.string(),
    reason: z.string(),
    created_at: z.string(),
    actor,
  }),
  recordSpecCheckResult: writeObject({
    id: z.string(),
    seq: z.number().int(),
    attestation: z.looseObject({
      predicate: z.looseObject({ check: z.string(), verdict: z.string() }),
    }),
  }),
  comment: writeObject({ ...documentComment, issue_key: commentFields.issue_key }),
  artifactComment: writeObject(documentComment),
  suggest: suggestion,
  artifactSuggest: suggestion,
  resolveComment: commentOwner,
  reopenComment: commentOwner,
  acceptSuggestion: commentOwner.extend({ lost: z.boolean().nullish() }),
  rejectSuggestion: commentOwner,
  editComment: commentOwner,
  message: writeObject({ id: messageFields.id, advice }),
  editMessage: writeObject({ id: messageFields.id, issue_key: messageFields.issue_key }),
  agentMessage: writeObject({
    id: messageFields.id,
    deliveries: z
      .array(
        z.looseObject({ state: z.string(), error: z.string().nullish(), delivery: z.string() })
      )
      .nullish(),
  }),
  messageReply: z.union([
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
  ]),
  deliveryReply: writeObject({
    reply_reason: z.string().optional(),
    state: z.string().optional(),
    error: messageDeliveryFields.error.optional(),
    reply_id: messageDeliveryFields.reply_id.optional(),
    withdrawn_at: messageDeliveryFields.withdrawn_at,
    write_receipt_expired_at: messageDeliveryFields.write_receipt_expired_at,
  }),
  acceptMessageDelivery: acceptedDelivery,
  recoverMessageDelivery: acceptedDelivery,
  confirmMessageDeliveryWritten: acceptedDelivery,
  recordMessageDeliveryHandoff: acceptedDelivery,
  clearMessageDeliveryHandoff: acceptedDelivery,
  setMessageDeliveryHeld: acceptedDelivery,
  setSessionHeld: writeObject({
    session_id: z.string(),
    held_count: z.number().int().nonnegative(),
    held_reason: readReason(SessionHeldReasonSchema).nullish(),
  }),
  docEdit: writeObject({
    applied: z.number().int(),
    version: z.looseObject({ number: versionFields.number }).nullable(),
    changed: z.boolean().optional(),
    unchanged_ops: z.array(z.number().int()).nullish(),
    lost_ops: z.array(z.number().int()).nullish(),
    written: z.string().optional(),
    token: z.string().optional(),
    advice: caughtAdvice,
  }),
  nameArtifactVersion: writeObject({}),
  renameArtifact: writeObject({
    id: artifactFields.id,
    slug: artifactFields.slug,
    name: artifactFields.name,
  }),
  writeHandoff: writeObject({
    id: z.string(),
    issue_key: z.string(),
    phase: z.string(),
    version: z.number().int(),
  }),
  projectArtifact: writeObject({
    artifact: z.looseObject({ ...uploadedDocument, project: artifactFields.project }),
    version: pictureUpload.version,
    advice,
  }),
  agentArtifact: writeObject(pictureUpload),
  artifact: writeObject({
    artifact: z.looseObject(uploadedDocument),
    version: pictureUpload.version,
    advice,
  }),
  restoreArtifact: z.looseObject({
    id: artifactFields.id,
    slug: artifactFields.slug,
    name: artifactFields.name,
  }),
  invokeLens: z.looseObject({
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
  }),
  addLensFinding: z.looseObject({
    address: z.string(),
    lens: z.string(),
    visibility: z.string(),
  }),
  writeRisk: z.looseObject({
    address: z.string(),
    lens: z.string(),
    visibility: z.string(),
    prevented_by: z.array(z.string()).nullable(),
  }),
  writeConstraint: z.looseObject({
    address: z.string(),
    visibility: z.string(),
    standard: z.string().nullable(),
    reference: z.string().nullable(),
    measurement: z.string().nullable(),
    value: z.string().nullable(),
    taken_where: z.string().nullable(),
  }),
  writePointer: z.looseObject({
    action: z.string(),
    kind: z.string(),
    node: z.looseObject({ address: z.string() }),
    to: z.looseObject({ address: z.string() }),
    from: z.looseObject({ address: z.string() }).nullable(),
  }),
  writeNodeState: z.looseObject({
    previous: z.string(),
    node: z.looseObject({
      address: z.string(),
      kind: z.string(),
      state: z.string(),
      visibility: z.string(),
    }),
  }),
  settleNode: z.looseObject({
    previous: z.string(),
    node: z.looseObject({
      address: z.string(),
      kind: z.string(),
      state: z.string(),
      visibility: z.string(),
    }),
  }),
  convertPremortem: z.looseObject({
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
  }),
} satisfies Record<string, z.ZodType>;

export type SessionHeldAnswer = Omit<SessionHeldResponse, "held_reason"> &
  Pick<z.output<typeof WRITE_ROWS.setSessionHeld>, "held_reason">;
