import type { NodeStateInput, PointerInput } from "../dispatch-api.generated";
import {
  MARKDOWN_DOCUMENT_MAX_BYTES,
  MAX_ISSUE_COMPONENTS,
  RESULT_CARRY_REASON_MAX,
} from "../dispatch-api-constants";
import { DISPATCH_SETTINGS, type DispatchSetting } from "../dispatch-api-core";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
  DISPATCH_BLOCK_UNITS,
  ISSUE_COMPONENTS_MODES,
  MAX_COMMENT_MENTIONS,
  NODE_VISIBILITIES,
  PATH_KEEPS_BYTES,
  PROJECT_KEY_PATTERN,
  uploadTypeFrom,
} from "../dispatch-tools-constants";
import { goBlankPattern, goTrimSpace } from "../go-blank";
import type { SchemaApi, SchemaNode, ToolArgumentsShape } from "../tool-schema";

export interface DispatchToolSpec {
  readonly name: string;
  readonly order: number;
  readonly description: string;
  readonly arguments: <E extends SchemaNode<E>>(z: SchemaApi<E>) => ToolArgumentsShape;
  readonly validation?: {
    readonly check: (value: unknown) => boolean;
    readonly message: string;
    readonly refusal?: (value: unknown) => string;
  };
  readonly strict?: boolean;
  readonly example: Readonly<Record<string, unknown>>;
  readonly dryRunHelp?: string;
}

export function dispatchToolSchema<E extends SchemaNode<E>>(
  spec: DispatchToolSpec,
  z: SchemaApi<E>,
  opts?: { readonly strict?: boolean }
): E {
  const shape = spec.arguments(z) as Record<string, E>;
  const strict = opts?.strict ?? spec.strict;
  const schemaOptions = strict === undefined ? undefined : { strict };
  return spec.validation === undefined
    ? z.object(shape, schemaOptions)
    : z.refineObject(
        shape,
        spec.validation.check,
        spec.validation.refusal ?? spec.validation.message,
        schemaOptions
      );
}

const ISSUE_REFERENCE =
  "An issue is a native KEY or external owner/repo#n reference. An external reference addresses an existing Dispatch issue, including one linked to that GitHub pull request; only dispatch issue with --external creates a native issue.";

const BOARD_NEIGHBOUR_REFUSAL =
  "The server refuses a key that does not exist, one of a project you may not see (in the same words), this issue itself, an empty value, and a pair the board does not hold in that order; a move between two neighbours of one rank while a process of an earlier release of Dispatch serves answers 409 RANK_CONTENDED, and so does any move whose place changed three times while it ran; you can retry either.";

const OWNER_REFERENCE =
  "Exactly one of issue and project is required. An issue is a native KEY or external owner/repo#n reference; a project is a project key such as CORE and addresses an unlinked project document named by artifact.";

const DOC_EDIT_ANCHOR_PLACEMENT_RULE =
  "With after or before, an insert or move normally lands beside the anchored block in its own parent. " +
  "The parent is the innermost typed block, list item or blockquote holding it, or the document. " +
  "To write beside a typed block, anchor on that typed block's own block:<id>. " +
  "If the parent cannot hold the content there, INSERT_DOES_NOT_FIT refuses the edit and writes nothing.\n\n" +
  "An insert of only pipe-table rows anchored in a cell places those rows beside that cell's row. " +
  "List-only inserts join the innermost list holding the anchor, unless an intervening typed block or blockquote holds the content. " +
  "A moved list item joins the innermost list holding its anchor. " +
  "Moving an item's paragraph moves that item only when the paragraph is its whole content. " +
  "Otherwise the move takes the paragraph alone. " +
  "For list content at a list's own anchor, before selects its start and after selects its end.\n\n" +
  "To write inside a container, insert with into or replace a paragraph's text in place. " +
  "Move does not accept into.";

const WRITE_REFUSAL_RETRY =
  "OVERLOADED (the server had no room for the request) and EDIT_QUEUE_FULL (too many writes " +
  "already waiting for the same document; any write to a document can get it) are refusals sent " +
  "before anything ran: wait the Retry-After they name and send the same call again. " +
  "But a write whose error also says it may or may not have taken effect, and any write that got " +
  "DATABASE_BUSY or COMMIT_OUTCOME_UNKNOWN, may have landed: the call already asked again under " +
  "its own Idempotency-Key, and a new call sends a new key, so read what it would have written " +
  "before sending the call again.";

const PRIORITY_SCHEDULING =
  "Numeric levels do not order delivery rank. " +
  "The admission line, the merge window and the next issue follow board rank. " +
  "The following P0 effects remain until a later change retires them: " +
  "starts bypass the ordinary admission cap and measured-signal limits subject to a separate P0 bound, " +
  "and a holder's resolved level determines which cap counts it. ";

const WRITE_RECIPIENTS_RULE =
  "The result lists receiving people, sessions and addressed roles from the write-time routing snapshot. " +
  "It says nobody only for a known empty audience. Unknown never means nobody. " +
  "An older server sends no recipient field, so the command prints no recipient line. " +
  "Claims and routes can change before publication. The published delivery record remains authoritative.";

const ASK_QUESTION_CONTRACT =
  "Name the concrete decision and who or what it affects. Keep only facts that change the decision. " +
  "State each choice and its consequence in the selectable options, not in the question. Neither a " +
  "recommendation nor a fixed number of options is required; give a recommendation only when you " +
  "have a clear reason. A request for one act only the person can do (an approval, a credential, " +
  "a grant, a setting of their own account) says what the act is, what it changes and how to do it, and gives no recommendation.";

const ASK_OPTIONS_CONTRACT =
  "The options field may be omitted. Offer only real choices that obey the applicable " +
  "constraints. Put each in a separate selectable option with a label and its consequence. " +
  "Do not invent alternatives for a free-text question or a request for one act. " +
  "For a request for one act, Done and Can't are optional completion responses.";

const RELEASE_ASK_OPTIONS = [
  {
    label: "Hold to Monday",
    description: "Release three days late, after a migration review.",
  },
  {
    label: "Ship Friday",
    description: "Release on time, with an unreviewed migration.",
  },
];

export const ASK_IS_FOR_A_PERSON =
  "An ask is a question for a person, never a request to another agent. Ask an agent by envoy_send or a comment on the issue.";

export const ASK_WAITS_ON_THE_ASSIGNEE =
  "An ask waits on its asked-of person, else the issue's assignee, else the project's default assignee; no agent hands one on.";

const HUMAN_AGREED_TO_DOCUMENT = "the human has agreed to every point in the document";

const DOCUMENT_OWNER_RULE =
  "Exactly one of issue and project is required; with project, artifact names the document.";
const NAMED_DOCUMENT_OWNER_RULE =
  "Exactly one of issue and project is required; artifact or ref must name the document.";

function documentOwnerValidation(
  requireArtifact: boolean,
  alwaysRequireArtifact = false
): NonNullable<DispatchToolSpec["validation"]> {
  return {
    check: (value) => {
      const input = value as {
        readonly issue?: unknown;
        readonly project?: unknown;
        readonly artifact?: unknown;
        readonly ref?: unknown;
      };
      const hasIssue = typeof input.issue === "string";
      const hasProject = typeof input.project === "string";
      const hasArtifact = typeof input.artifact === "string";
      const hasRef = typeof input.ref === "string";
      return (
        (hasIssue !== hasProject || (!hasIssue && !hasProject && hasRef)) &&
        (!hasProject || !requireArtifact || hasArtifact) &&
        (!alwaysRequireArtifact || hasArtifact || hasRef)
      );
    },
    message: alwaysRequireArtifact ? NAMED_DOCUMENT_OWNER_RULE : DOCUMENT_OWNER_RULE,
  };
}

const ARTIFACT_SOURCE_RULE =
  "Give at most one of path and content. A call with neither makes an empty document under the name, which a person or an agent writes in afterwards with dispatch doc-edit.";
const ARTIFACT_OWNER_AND_SOURCE_RULE = `${ARTIFACT_SOURCE_RULE} ${DOCUMENT_OWNER_RULE}`;

function brokenParts(parts: ReadonlyArray<readonly [boolean, string]>): string | undefined {
  const broken = parts.filter(([kept]) => !kept).map(([, message]) => message);
  return broken.length === 0 ? undefined : broken.join(" ");
}

export function withoutOwnerRule(refusal: string): string | undefined {
  const rule = DISPATCH_OWNER_RULES.find(
    (owner) => refusal === owner || refusal.startsWith(`${owner} `)
  );
  if (rule === undefined) return refusal;
  return refusal === rule ? undefined : refusal.slice(rule.length + 1);
}

const CONTENT_IS_MARKDOWN =
  "content is stored as a Markdown document, which rewrites other text (a JSONL file's lines come back joined into one paragraph)";

const DOCUMENT_IS_MARKDOWN =
  "a document holds Markdown, which rewrites other text (a JSONL file's lines come back joined into one paragraph)";

const ARTIFACT_CONTENT_NAME_RULE = `${CONTENT_IS_MARKDOWN}, so a document's name has the extension .md or .markdown or none, under content and under neither flag alike; upload any other file (.jsonl, .tsv, .json, .txt) with ${PATH_KEEPS_BYTES}.`;

const ARTIFACT_DOCUMENT_BYTES_ORDER = `in the order its upload refuses a Markdown file in: past ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB with CAP_EXCEEDED, and otherwise at the first NUL character or byte that is not UTF-8, with NUL_CHARACTER or INVALID_UTF8, Dispatch's own refusal of it, naming the field (content, or file for path), the character and where it stands.`;

function preconditionArgument<E extends SchemaNode<E>>(z: SchemaApi<E>): E {
  return z
    .object(
      {
        document: z
          .string({ min: 1 })
          .describe("Token for the exact canonical document returned by dispatch doc-read.")
          .optional(),
        blocks: z
          .array(
            z.object({
              id: z
                .string({ min: 1 })
                .describe("Stable block id dispatch doc-read --blocks lists."),
              token: z
                .string({ min: 1 })
                .describe("That block's full-state token, including inline marks."),
            }),
            { min: 1 }
          )
          .describe(
            "Every content block this batch changes, each with the token dispatch doc-read --blocks lists."
          )
          .optional(),
      },
      { strict: true }
    )
    .describe("Optional optimistic-concurrency guard; select exactly one of document or blocks.")
    .optional();
}

function deleteCountArgument<E extends SchemaNode<E>>(z: SchemaApi<E>): E {
  return z
    .number({ int: true, min: 0 })
    .describe(
      "The delete count your read printed (`Delete count: <n>`, beside the document token), the count of the read your content was made at. " +
        "Without it Dispatch reads the write as made at count 0, which it refuses for a document deleted at least once; the command line reads the document's text for the count just before it writes, which a write made from an older read should not rely on."
    )
    .optional();
}

function asOfArgument<E extends SchemaNode<E>>(
  z: SchemaApi<E>,
  parts: string,
  { json = false }: { readonly json?: boolean } = {}
): E {
  return z
    .string()
    .describe(
      "A past time in RFC 3339, such as 2026-11-10T12:00:00Z. The command reads Dispatch as it " +
        `stood at that time. ${parts} The first line, "Left out at <time>:", names each part ` +
        "that the command did not read and each field that Dispatch cannot give at that time. " +
        (json
          ? "With json, standard output is the JSON alone, and that line goes to standard error. "
          : "") +
        "A token that carries a cut reads at its cut, and its cut replaces this time."
    )
    .optional();
}

function uploadPreconditionArgument<E extends SchemaNode<E>>(z: SchemaApi<E>): E {
  return z
    .object(
      {
        document: z
          .string({ min: 1 })
          .describe(
            "Token of the version this upload replaces, as dispatch doc-read prints it for a document, a file or a picture."
          ),
      },
      { strict: true }
    )
    .describe(
      "The token of the version this upload replaces, which an upload over a document, a file or a picture the owner already holds names; a first upload under a name replaces nothing and names none."
    )
    .optional();
}

const artifactOwner = documentOwnerValidation(false);

const SPEC_FORM_ROOT_RULE =
  "root walks every issue under that root: name no issue, project, artifact, version, ref or terms with it.";

const SPEC_FORM_VERSION_RULE =
  "A version number belongs to one document, and an issue has several: with version, name the document with artifact (--artifact).";

const SPEC_FORM_DOCUMENT_ARGUMENTS = [
  "issue",
  "project",
  "artifact",
  "version",
  "ref",
  "terms",
] as const;

const specFormDocumentOwner = documentOwnerValidation(true);

function specFormRefusal(value: unknown): string | undefined {
  const input = value as Readonly<Record<string, unknown>> & {
    readonly root?: unknown;
    readonly version?: unknown;
    readonly artifact?: unknown;
  };
  if (input.root !== undefined) {
    return SPEC_FORM_DOCUMENT_ARGUMENTS.every((name) => input[name] === undefined)
      ? undefined
      : SPEC_FORM_ROOT_RULE;
  }
  return brokenParts([
    [specFormDocumentOwner.check(value), specFormDocumentOwner.message],
    [input.version === undefined || typeof input.artifact === "string", SPEC_FORM_VERSION_RULE],
  ]);
}

const SPEC_FORM_RULE = `${specFormDocumentOwner.message} ${SPEC_FORM_VERSION_RULE} ${SPEC_FORM_ROOT_RULE}`;

const specFormValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => specFormRefusal(value) === undefined,
  message: SPEC_FORM_RULE,
  refusal: (value) => specFormRefusal(value) ?? SPEC_FORM_RULE,
};

function artifactProblem(value: unknown): string | undefined {
  const input = value as {
    readonly name?: unknown;
    readonly path?: unknown;
    readonly content?: unknown;
  };
  const nameProblem =
    typeof input.path === "string" ||
    typeof input.name !== "string" ||
    uploadTypeFrom(input.name) !== "name"
      ? undefined
      : `${DOCUMENT_IS_MARKDOWN}, and ${JSON.stringify(input.name)} is not a Markdown name. Upload the file under the same name with ${PATH_KEEPS_BYTES}; a document takes a name whose extension is .md or .markdown, or one with no extension.`;
  return brokenParts([
    [artifactOwner.check(value), artifactOwner.message],
    [typeof input.path !== "string" || typeof input.content !== "string", ARTIFACT_SOURCE_RULE],
    [nameProblem === undefined, nameProblem ?? ""],
  ]);
}

const documentEditOwner = documentOwnerValidation(true);
const PRECONDITION_RULE = "A precondition selects exactly one of document or blocks.";

function preconditionKept(value: unknown): boolean {
  const input = value as { readonly precondition?: unknown };
  if (input.precondition === undefined) return true;
  if (typeof input.precondition !== "object" || input.precondition === null) return false;
  const precondition = input.precondition as {
    readonly document?: unknown;
    readonly blocks?: unknown;
  };
  return (typeof precondition.document === "string") !== Array.isArray(precondition.blocks);
}

const REPLACE_OP_KEYS: Readonly<Record<string, true>> = {
  op: true,
  find: true,
  with: true,
  occurrence: true,
};

const REPLACE_OP_RULE =
  'A replace names with and takes find, with and occurrence alone: with "" deletes the match on purpose, and a replace without with, or with its new text under another key such as markdown, would delete the match too.';

function replaceOpsProblem(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null || !("ops" in value)) return undefined;
  const ops = value.ops;
  if (!Array.isArray(ops)) return undefined;
  const problems: string[] = [];
  ops.forEach((op: unknown, index) => {
    if (typeof op !== "object" || op === null || !("op" in op) || op.op !== "replace") return;
    const foreign = Object.entries(op)
      .filter(([key, held]) => REPLACE_OP_KEYS[key] !== true && held !== undefined)
      .map(([key]) => key);
    if (foreign.length > 0) {
      problems.push(
        `ops[${index}] is a replace carrying ${foreign.join(" and ")}, which replace does not take: it takes find, with and occurrence, and its new text goes in with.`
      );
    }
    if (!("with" in op) || op.with === undefined) {
      problems.push(
        `ops[${index}] is a replace with no with, which would delete the text find matches: write the new text in with, or with "" to delete it on purpose.`
      );
    }
  });
  return problems.length === 0 ? undefined : problems.join(" ");
}

function documentEditProblem(value: unknown): string | undefined {
  const replaceProblem = replaceOpsProblem(value);
  return brokenParts([
    [documentEditOwner.check(value), documentEditOwner.message],
    [preconditionKept(value), PRECONDITION_RULE],
    [replaceProblem === undefined, replaceProblem ?? REPLACE_OP_RULE],
  ]);
}

const documentEditValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => documentEditProblem(value) === undefined,
  message: `${documentEditOwner.message} ${PRECONDITION_RULE} ${REPLACE_OP_RULE}`,
  refusal: (value) =>
    documentEditProblem(value) ??
    `${documentEditOwner.message} ${PRECONDITION_RULE} ${REPLACE_OP_RULE}`,
};

const commentOwner = documentOwnerValidation(true);
const COMMENT_TURN_RULE =
  "turn requires reply_to_ask: turn says who holds an open ask's thread after the reply. Pass reply_to_ask with the open ask's id, or drop turn.";

const COMMENT_MENTION_LIMIT_RULE = `mentions allow at most ${MAX_COMMENT_MENTIONS} targets`;

const MENTION_TARGET_PATTERNS = [
  /^role:[a-z0-9-]+$/,
  /^session:[A-Za-z0-9_-]+$/,
  /^person:[a-z0-9._%+'-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+$/,
] as const;
const COMMENT_MENTION_TARGET_RULE =
  "mention target must be role:<name>, session:<id>, or person:<login>";

const COMMENT_MENTION_REPEAT_RULE = "mentions must not repeat a target";

function mentionProblem(mentions: unknown): string | undefined {
  if (!Array.isArray(mentions)) return undefined;
  const seen = new Set<string>();
  let deliveryCount = 0;
  for (const target of mentions) {
    if (
      typeof target !== "string" ||
      !MENTION_TARGET_PATTERNS.some((pattern) => pattern.test(target))
    ) {
      return COMMENT_MENTION_TARGET_RULE;
    }
    if (seen.has(target)) return COMMENT_MENTION_REPEAT_RULE;
    seen.add(target);
    if (!target.startsWith("person:")) deliveryCount++;
  }
  return deliveryCount > MAX_COMMENT_MENTIONS ? COMMENT_MENTION_LIMIT_RULE : undefined;
}

function commentProblem(value: unknown): string | undefined {
  const input = value as {
    readonly turn?: unknown;
    readonly reply_to_ask?: unknown;
    readonly mentions?: unknown;
  };
  const mention = mentionProblem(input.mentions);
  return brokenParts([
    [commentOwner.check(value), commentOwner.message],
    [input.turn === undefined || typeof input.reply_to_ask === "string", COMMENT_TURN_RULE],
    [mention === undefined, mention ?? ""],
  ]);
}

const COMMENT_RULE = `${commentOwner.message} ${COMMENT_TURN_RULE} ${COMMENT_MENTION_LIMIT_RULE} for agent delivery. Each ${COMMENT_MENTION_TARGET_RULE}, and ${COMMENT_MENTION_REPEAT_RULE}.`;

const commentValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => commentProblem(value) === undefined,
  message: COMMENT_RULE,
  refusal: (value) => commentProblem(value) ?? COMMENT_RULE,
};

const ISSUE_UPDATE_FIELDS_RULE =
  "Issue update requires at least one field besides issue: status, title, labels, labels_add, priority, assignee, external_links, remove_external_link, route, parent, advances, components, repo, due_date, before, or after.";
const ISSUE_UPDATE_DONE_RULE =
  "status done requires reason, a non-empty note saying why the issue is closing, posted on the issue before it closes so the close carries its note";
const ISSUE_UPDATE_REASON_RULE = "reason goes only with status done";
const ISSUE_UPDATE_FENCE_RULE = "expected_sequence goes without reason and without status done";
const ISSUE_UPDATE_FENCE_REFUSAL = `${ISSUE_UPDATE_FENCE_RULE}: a close posts its reason on the issue as a message before the close is sent, and that message moves the issue's last event sequence, so a fenced close would always be refused 409 ISSUE_CHANGED and leave its reason on the issue. Drop expected_sequence to close the issue.`;
const ISSUE_UPDATE_LABELS_RULE = "labels_add goes without labels";
const ISSUE_UPDATE_LABELS_REFUSAL = `${ISSUE_UPDATE_LABELS_RULE}: labels replaces every label the issue holds and labels_add adds to them, so name the labels to add in labels_add alone, or the whole set in labels alone.`;
const ISSUE_UPDATE_REMOVE_LINK_RULE =
  "remove_external_link goes without external_links, reason and status done";
const ISSUE_UPDATE_REMOVE_LINK_REFUSAL = `${ISSUE_UPDATE_REMOVE_LINK_RULE}: the removal writes the links of the command's own read less one URL, fenced on that read's sequence, so it names no links to add or clear, and a close posts its reason first, which moves that sequence. Send those in a call of their own.`;

export const ISSUE_STATUS_OPTIONS = ["include_children", "unlink_children"] as const;

export function issueStatusOptionsOf(
  input: Readonly<Record<string, unknown>>
): (typeof ISSUE_STATUS_OPTIONS)[number][] {
  return ISSUE_STATUS_OPTIONS.filter((option) => input[option] === true);
}

export const ISSUE_UPDATE_PATCH_FIELDS = [
  "title",
  "labels",
  "labels_add",
  "priority",
  "assignee",
  "external_links",
  "remove_external_link",
  "route",
  "parent",
  "advances",
  "advances_revision",
  "components",
  "repo",
  "due_date",
  "before",
  "after",
] as const;

const ISSUE_UPDATE_OPTIONS_RULE =
  "include_children and unlink_children go with status, with reason when the status is done, with expected_sequence when it is not, and with no other field. include_children does not go with unlink_children.";
const ISSUE_UPDATE_RULE = `${ISSUE_UPDATE_FIELDS_RULE} ${ISSUE_UPDATE_DONE_RULE}; ${ISSUE_UPDATE_REASON_RULE}; ${ISSUE_UPDATE_FENCE_RULE}; ${ISSUE_UPDATE_LABELS_RULE}. ${ISSUE_UPDATE_REMOVE_LINK_RULE}. ${ISSUE_UPDATE_OPTIONS_RULE}`;

function issueStatusOptionsProblem(input: Readonly<Record<string, unknown>>): string | undefined {
  const options = issueStatusOptionsOf(input);
  const optionInput = input as {
    readonly include_children?: unknown;
    readonly unlink_children?: unknown;
    readonly status?: unknown;
  };
  if (options.length === 0) return undefined;
  const named = options.join(", ").replace(/, ([^,]*)$/, " and $1");
  const others = ISSUE_UPDATE_PATCH_FIELDS.filter((field) => input[field] !== undefined);
  return brokenParts([
    [
      !(optionInput.include_children === true && optionInput.unlink_children === true),
      "include_children does not go with unlink_children. The open children move with the issue or leave it, so name one of the two.",
    ],
    [
      typeof optionInput.status === "string",
      `status is required with ${named}. Add status, or drop ${named}.`,
    ],
    [
      others.length === 0,
      `With ${named}, give status alone, with reason when the status is done or expected_sequence when it is not. This call also names ${others.join(", ")}. Send those fields in a call of their own.`,
    ],
  ]);
}

function issueReasonProblem(input: {
  readonly status?: unknown;
  readonly reason?: unknown;
}): string | undefined {
  if (input.status === "done") {
    return typeof input.reason !== "string" || goTrimSpace(input.reason) === ""
      ? `${ISSUE_UPDATE_DONE_RULE}.`
      : undefined;
  }
  if (input.reason === undefined) return undefined;
  const status =
    typeof input.status === "string" ? `status ${input.status}` : "an update without status done";
  return `${ISSUE_UPDATE_REASON_RULE}: it is the note posted on the issue as it closes, and ${status} closes nothing. Drop reason, or set status done to close the issue.`;
}

function issueUpdateProblem(value: unknown): string | undefined {
  const input = value as {
    readonly status?: unknown;
    readonly reason?: unknown;
    readonly expected_sequence?: unknown;
    readonly title?: unknown;
    readonly labels?: unknown;
    readonly labels_add?: unknown;
    readonly priority?: unknown;
    readonly assignee?: unknown;
    readonly external_links?: unknown;
    readonly remove_external_link?: unknown;
    readonly route?: unknown;
    readonly parent?: unknown;
    readonly advances?: unknown;
    readonly components?: unknown;
    readonly repo?: unknown;
    readonly due_date?: unknown;
    readonly before?: unknown;
    readonly after?: unknown;
  };
  const reasonProblem = issueReasonProblem(input);
  const optionsProblem = issueStatusOptionsProblem(value as Readonly<Record<string, unknown>>);
  const broken = brokenParts([
    [reasonProblem === undefined, reasonProblem ?? ""],
    [
      input.expected_sequence === undefined ||
        (input.reason === undefined && input.status !== "done"),
      ISSUE_UPDATE_FENCE_REFUSAL,
    ],
    [input.labels === undefined || input.labels_add === undefined, ISSUE_UPDATE_LABELS_REFUSAL],
    [
      input.remove_external_link === undefined ||
        (input.external_links === undefined &&
          input.reason === undefined &&
          input.status !== "done"),
      ISSUE_UPDATE_REMOVE_LINK_REFUSAL,
    ],
    [optionsProblem === undefined, optionsProblem ?? ""],
  ]);
  if (broken !== undefined) return broken;
  const changesAField =
    typeof input.status === "string" ||
    typeof input.title === "string" ||
    Array.isArray(input.labels) ||
    Array.isArray(input.labels_add) ||
    typeof input.priority === "number" ||
    input.priority === null ||
    typeof input.assignee === "string" ||
    input.assignee === null ||
    Array.isArray(input.external_links) ||
    typeof input.remove_external_link === "string" ||
    typeof input.route === "string" ||
    typeof input.parent === "string" ||
    input.parent === null ||
    Array.isArray(input.advances) ||
    (typeof input.components === "object" && input.components !== null) ||
    typeof input.repo === "string" ||
    typeof input.due_date === "string" ||
    input.due_date === null ||
    typeof input.before === "string" ||
    typeof input.after === "string";
  return changesAField ? undefined : ISSUE_UPDATE_FIELDS_RULE;
}

const MESSAGE_OWNER_RULE =
  "issue is required unless in_reply_to names a message delivered to this session, which is the one message with no issue.";

const messageValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => {
    const input = value as { readonly issue?: unknown; readonly in_reply_to?: unknown };
    return typeof input.issue === "string" || typeof input.in_reply_to === "string";
  },
  message: MESSAGE_OWNER_RULE,
};

const readOwner = documentOwnerValidation(false);
const READ_OWNER_RULE =
  "Exactly one of issue and project is required; project alone lists its documents, and with artifact names one.";
const READ_MESSAGE_RULE =
  "message stands alone: it names the conversation, so name no issue, project, artifact, or ref with it.";
const READ_HISTORY_RULE =
  "history reads each body an edit or the delete of one post replaced, so it needs a ref naming one comment or one issue message: message stands alone and names a whole conversation, which keeps no history of its own.";
const READ_VIEWS = ["plan"] as const;
const READ_VIEW_RULE =
  "view reads one issue's Plan, so name it with issue alone: no project, artifact, ref, message, history, events, all_events or as_of.";

const DISPATCH_OWNER_RULES: readonly string[] = [
  DOCUMENT_OWNER_RULE,
  NAMED_DOCUMENT_OWNER_RULE,
  READ_OWNER_RULE,
  MESSAGE_OWNER_RULE,
];

function readProblem(value: unknown): string | undefined {
  const input = value as {
    readonly message?: unknown;
    readonly issue?: unknown;
    readonly project?: unknown;
    readonly artifact?: unknown;
    readonly ref?: unknown;
    readonly history?: unknown;
    readonly view?: unknown;
    readonly events?: unknown;
    readonly all_events?: unknown;
    readonly as_of?: unknown;
  };
  const historyKept = input.history !== true || typeof input.ref === "string";
  const viewKept =
    input.view === undefined ||
    (typeof input.issue === "string" &&
      input.project === undefined &&
      input.artifact === undefined &&
      input.ref === undefined &&
      input.message === undefined &&
      input.history === undefined &&
      input.events === undefined &&
      input.all_events === undefined &&
      input.as_of === undefined);
  if (typeof input.message !== "string") {
    return brokenParts([
      [readOwner.check(value), READ_OWNER_RULE],
      [historyKept, READ_HISTORY_RULE],
      [viewKept, READ_VIEW_RULE],
    ]);
  }
  const alone =
    input.issue === undefined &&
    input.project === undefined &&
    input.artifact === undefined &&
    input.ref === undefined;
  return brokenParts([
    [alone, READ_MESSAGE_RULE],
    [historyKept, READ_HISTORY_RULE],
    [viewKept, READ_VIEW_RULE],
  ]);
}

const readValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => readProblem(value) === undefined,
  message: `${READ_OWNER_RULE} ${READ_MESSAGE_RULE} ${READ_HISTORY_RULE} ${READ_VIEW_RULE}`,
  refusal: (value) =>
    readProblem(value) ??
    `${READ_OWNER_RULE} ${READ_MESSAGE_RULE} ${READ_HISTORY_RULE} ${READ_VIEW_RULE}`,
};

const COMPONENTS_RULE = "components mode explicit names ids, and mode none names a reason.";

function componentsArgument<E extends SchemaNode<E>>(z: SchemaApi<E>): E {
  return z
    .refineObject(
      {
        mode: z
          .enum(ISSUE_COMPONENTS_MODES)
          .describe(
            "inherit: take the parent chain's attachment within the issue's own project (the default; deletes this issue's own). explicit: attach to ids, which it requires. none: not architectural work, with the reason it requires."
          ),
        ids: z
          .array(z.string({ min: 1 }), { min: 1, max: MAX_ISSUE_COMPONENTS })
          .describe(
            "Required for mode explicit: bare component ids from the project's architecture model (web, dispatch-server), not external ones."
          )
          .optional(),
        reason: z
          .string({ min: 1 })
          .describe(
            "Required for mode none: why this issue is not architectural (process, hiring, ops)."
          )
          .optional(),
      },
      (value) => {
        const input = value as {
          readonly mode?: unknown;
          readonly ids?: unknown;
          readonly reason?: unknown;
        };
        if (input.mode === "explicit") return Array.isArray(input.ids) && input.ids.length > 0;
        if (input.mode === "none")
          return typeof input.reason === "string" && !goBlankPattern.test(input.reason);
        return true;
      },
      COMPONENTS_RULE
    )
    .describe(
      `Attach the issue to architecture components. Attach the root before decomposing it; children inherit unless they choose. ${COMPONENTS_RULE}`
    );
}

const SPEC_WRITING_POINTER = "Write a spec as skill://dispatch-writing-specs says.";

const CI_CHECK_RULE =
  "A check block whose ci_check names the CI check run that proves it names neither merge-bot nor " +
  "merge-window, whose runs prove no check, carries no run, keeps when before_merge, and names its " +
  "negative_control. Its ci_check names the job that runs the check, " +
  "never ci-ok (or ci-ok (<why>)), which judges every job of a run and passes on a run that tested " +
  "nothing; a check the document already holds with ci-ok keeps it. A write that adds a " +
  "check block, or changes a check's ci_check, ci_repo, run, when or negative_control, so that it " +
  "breaks one of those rules is refused with 400 INVALID_CI_CHECK, which names the block and the " +
  "rule. To add or change ci_check on a check with a recorded result, write a new check block under a new id, " +
  "or reuse the block if Dispatch recorded the result for a job it treated as absent. " +
  'A check may carry ci_repo="<owner>/<repo>". It names the GitHub repository at whose pull ' +
  "request heads Dispatch reads that check. For a CI-derived check, name the repository whose " +
  "CI runs ci_check. Give ci_repo when the issue has pull requests in more than one repository " +
  "and the check applies to only one: Dispatch reads it at that repository's heads alone. " +
  "ci_repo is valid without ci_check and derives no CI result on its own. A ci_repo that is " +
  "not one valid owner/repo pair is refused with the same 400 INVALID_CI_CHECK.";

const CHECK_BRANCHES_RULE =
  "When present, a check's branches attribute must list one or more entries separated by whitespace. " +
  "Each entry is a Git branch name or <owner>/<repo>:<branch> with a valid GitHub owner and repository name. " +
  "A repository name cannot end in .git, regardless of letter case. " +
  "If a write adds or changes branches, Dispatch refuses an empty list or any invalid entry with 400 INVALID_CHECK_BRANCHES.";
const CHECK_WRITE_RULES = `${CI_CHECK_RULE} ${CHECK_BRANCHES_RULE} `;

const PLAN_ROLE_WRITE_RULE =
  'A plan_role block defines a role: write :::plan_role{#<name> type="<type>" model="<model>"}, then the role\'s prompt in markdown, then :::. ' +
  "Its id is the role's name, type and model are the role's type and model, and its body is the role's prompt; a plan_task's steps may name it. ";

const PLAN_TASK_WRITE_RULES =
  "A plan_task's size is the task's estimate, a whole number of minutes from 1 to 10000, written as the count (size=\"90\"); " +
  "a write refuses any other form, such as a unit (90m, 1h30m), a fraction, a sign or a zero. " +
  "A plan_task's issue names one issue, written as dispatch://<KEY>. " +
  "A plan_task's attests names plan_task blocks in the same document. " +
  "A plan_task's workspace says where the task works: issue, its issue's working copy, which an absent workspace also means; worktree, a working copy of its own; or pod, a pod of its own. " +
  "Dispatch reads attests and pull_request from block schema 20 and workspace from 22; it refuses to introduce pull_request before schema 23, and attests and workspace before schema 24. " +
  PLAN_ROLE_WRITE_RULE;

const CHECK_PROVED_BY_CI =
  "Dispatch records your result for a check with `ci_check` only if it verifies that the named job had " +
  "no runs or only skipped runs at the repository and commit you tested. Dispatch treats the whole-suite " +
  "job named `ci` as absent for an individual check. For any other job, " +
  "a counted run takes precedence there, even if Dispatch finds it after you record your result";

function imagesArgument<E extends SchemaNode<E>>(z: SchemaApi<E>, owner: string): E {
  return z
    .array(z.string({ min: 1 }), { min: 1 })
    .describe(
      `Optional local picture files to show inline: PNG, JPEG, GIF or WebP (by their bytes, not their name), each at most 25 MiB. Each is uploaded to ${owner} and appended after a blank line as one ![<file name>](dispatch://…@vN) line, in this order; those lines count toward the bound Dispatch holds the text to, which it names in its refusal.`
    )
    .optional();
}

export const DISPATCH_ITEM_BLOCKS = 32768;

const BODY_BLOCK_RULE =
  `Each block (a paragraph, list, quote, table or code block) holds at most ${DISPATCH_BLOCK_UNITS} ` +
  `characters and a body at most ${DISPATCH_ITEM_BLOCKS} blocks; Dispatch refuses a longer one and ` +
  "names it, and `dispatch limits` prints the bounds. A body holding an ask block (`:::ask`) " +
  "is refused however short it is, since nobody can answer a question put in a comment or a " +
  "message: ask the question in the issue's own document, as an ask block there, or open an " +
  "ask with `dispatch ask`.";

const COMMENT_ARGUMENT =
  "Comment id (uuid), or a dispatch://KEY/comment/<id> or " +
  "dispatch://PROJECT/artifact/<slug>/comment/<id> reference; a reference accepts an " +
  "8+ character id prefix that is unique on its owner.";

const SUGGESTION_DECISION_RULE =
  "Any session or human may decide any suggestion on an open issue or project document, once: " +
  "a suggestion already accepted or rejected is refused 409 ALREADY_ACTIONED, a comment that is " +
  "no suggestion 400 INVALID_SUGGESTION, a deleted suggestion 409 POST_DELETED, one whose quoted " +
  "text the document no longer holds 409 ANCHOR_ORPHANED (close its thread with dispatch " +
  "resolve-comment), and one on a closed issue 409 ISSUE_CLOSED.";

const FOLLOW_TARGET_RULE =
  "Name exactly one of ask and comment: ask for an ask, comment for a comment thread.";

function threadCommentArgument<E extends SchemaNode<E>>(z: SchemaApi<E>): E {
  return z
    .string()
    .describe(
      `Any comment of the thread, its first or a reply. ${COMMENT_ARGUMENT} A bare 8+ hex prefix of its id works too, and the result names the comment's full id.`
    )
    .optional();
}

function followTargetArguments<E extends SchemaNode<E>>(z: SchemaApi<E>): ToolArgumentsShape {
  return {
    ask: z
      .string()
      .describe(
        "Ask id (uuid); an 8+ hex prefix unique among this session's own open asks works too."
      )
      .optional(),
    comment: threadCommentArgument(z),
  };
}

function oneOfTwoValidation(
  first: string,
  second: string,
  rule: string
): NonNullable<DispatchToolSpec["validation"]> {
  return {
    check: (value) => {
      const input = value as Readonly<Record<string, unknown>>;
      return (input[first] === undefined) !== (input[second] === undefined);
    },
    message: rule,
  };
}

const followTargetValidation = oneOfTwoValidation("ask", "comment", FOLLOW_TARGET_RULE);

const FOLLOWERS_TARGET_RULE =
  "Name exactly one of comment and issue: comment for the sessions that follow a comment thread, issue for the sessions subscribed to an issue.";

const followersTargetValidation = oneOfTwoValidation("comment", "issue", FOLLOWERS_TARGET_RULE);

const MESSAGE_ARGUMENT =
  "Message id (uuid), or a dispatch://KEY/message/<id> reference; a reference accepts an " +
  "8+ character id prefix that is unique on its owner.";

const ASK_BOUND_RULE =
  "Dispatch bounds an ask's question and its options together, refuses a longer one and names " +
  "the bound, and `dispatch limits` prints it. An ask is short and asks one thing; its reasoning " +
  "goes in the document, not in the question.";

export const DISPATCH_ASK_QUESTION_MAX_UNITS = 1000;
const CLI_ASK_QUESTION_BOUND =
  `The dispatch ask command accepts at most ${DISPATCH_ASK_QUESTION_MAX_UNITS} UTF-16 units ` +
  "in the submitted question, not counting options or references and images the command appends.";

export const DISPATCH_HANDOFF_BODY_MAX = 262144;

export const STEP_ANSWERS_MAX = 16;

export const HANDOFF_PHASE_PATTERN = /^[a-z][a-z0-9-]{0,31}$/;

export const HANDOFF_PHASE_RULE_WORDS =
  "a lowercase letter, then up to 31 lowercase letters, digits or hyphens, such as implement";

const HANDOFF_PHASE_RULE = `phase is not a handoff phase: ${HANDOFF_PHASE_RULE_WORDS}`;

export function isJsonObjectText(text: string): boolean {
  try {
    const parsed: unknown = JSON.parse(text);
    return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed);
  } catch {
    return false;
  }
}

function handoffProblem(value: unknown): string | undefined {
  const { phase, body } = value as { readonly phase?: unknown; readonly body?: unknown };
  if (typeof phase === "string" && !HANDOFF_PHASE_PATTERN.test(phase)) return HANDOFF_PHASE_RULE;
  if (typeof body !== "string") return undefined;
  if (!isJsonObjectText(body)) {
    return 'body is not one JSON object: a handoff body is a JSON object such as {"head":"<the commit your phase ended at>","note":"<one paragraph for the next role>"}';
  }
  return undefined;
}

const HANDOFF_RULE = `${HANDOFF_PHASE_RULE}; the body is one JSON object.`;

const handoffValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => handoffProblem(value) === undefined,
  message: HANDOFF_RULE,
  refusal: (value) => handoffProblem(value) ?? HANDOFF_RULE,
};

const REVIEW_REASON_RULE =
  "verdict changes_requested requires reason, a non-empty note saying what must change before the document can be approved.";

const reviewValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => {
    const input = value as { readonly verdict?: unknown; readonly reason?: unknown };
    return (
      input.verdict !== "changes_requested" ||
      (typeof input.reason === "string" && goTrimSpace(input.reason) !== "")
    );
  },
  message: REVIEW_REASON_RULE,
};

const ANSWER_RULE =
  "An answer gives at least one option or a text: options, the labels of the options it chooses, or text, its own words.";

const answerValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => {
    const input = value as { readonly options?: unknown; readonly text?: unknown };
    return (
      (Array.isArray(input.options) && input.options.length > 0) ||
      (typeof input.text === "string" && goTrimSpace(input.text) !== "")
    );
  },
  message: ANSWER_RULE,
};

const RESULT_REQUIRED_FIELDS = ["issue", "check", "verdict", "commit"] as const;

const RESULT_RECORD_FIELDS = [
  ...RESULT_REQUIRED_FIELDS,
  "role",
  "surface",
  "run",
  "observed",
  "negative_control",
  "failed",
  "skipped",
  "excluded",
  "screenshots",
] as const;
const RESULT_NOT_RETRACT_FIELDS = [...RESULT_RECORD_FIELDS, "carried_from"] as const;

const RESULT_CARRY_REQUIRED = ["issue", "check", "commit"] as const;
const RESULT_CARRY_REFUSED = [
  ["verdict", "--verdict"],
  ["run", "--run"],
  ["surface", "--surface"],
  ["observed", "--observed"],
  ["negative_control", "--negative-control"],
  ["failed", "--failed"],
  ["skipped", "--skipped"],
  ["excluded", "--excluded"],
] as const;
const RESULT_CARRY_REASON = `One nonblank line of at most ${RESULT_CARRY_REASON_MAX} characters.`;
const RESULT_CARRY_RULE =
  "Use --carried-from <earlier commit> with --issue, --check, --commit and --reason to carry a pass. " +
  `Give a reason that the pass still holds. ${RESULT_CARRY_REASON} Omit ${RESULT_CARRY_REFUSED.map(([, flag]) => flag).join(", ")}.`;

const RESULT_PROJECT_FIELDS: readonly string[] = ["check", "verdict", "commit", "observed"];

const RESULT_PROJECT_REQUIRED = ["check", "verdict", "commit"] as const;

const RESULT_RETRACT_RULE =
  "Pass retract with the id of a result recorded before, and reason with why that result is " +
  "wrong, to retract it.";

const RESULT_PROJECT_RULE =
  "With project, the call records a CI job's result of a check of the spec files. It takes " +
  "project, check, verdict, commit and observed, and no other argument.";

const RESULT_NOT_PROJECT_FIELDS = [
  ...RESULT_RECORD_FIELDS.filter((field) => !RESULT_PROJECT_FIELDS.includes(field)),
  "carried_from",
  "retract",
  "reason",
] as const;

const RESULT_SHAPE_RULE =
  `${RESULT_RETRACT_RULE} A call with retract takes reason and no other argument. ` +
  "A new result based on a run takes issue, check, verdict and commit. " +
  `${RESULT_CARRY_RULE} ${RESULT_PROJECT_RULE}`;

const DEPLOY_REPO = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const DEPLOY_PROGRAM = /^[a-z0-9-]{1,64}$/;
const DEPLOY_TIME =
  /^(\d{4})-(\d{2})-(\d{2})T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/;

function deployRepoProblem(value: unknown): string | undefined {
  const input = value as { readonly repo?: unknown };
  return typeof input.repo !== "string" || !DEPLOY_REPO.test(input.repo)
    ? "repo must be owner/repo"
    : undefined;
}

const MERGE_BOT_DAY = /^\d{4}-\d{2}-\d{2}$/;

function mergeBotDayProblem(value: unknown): string | undefined {
  const repo = deployRepoProblem(value);
  if (repo !== undefined) return repo;
  const day = (value as Record<string, unknown>).day;
  return typeof day === "string" && MERGE_BOT_DAY.test(day)
    ? undefined
    : "day must be a UTC date, YYYY-MM-DD";
}

function deployProblem(value: unknown): string | undefined {
  const input = value as {
    readonly program?: unknown;
    readonly commit?: unknown;
    readonly deployed_at?: unknown;
  };
  const repo = deployRepoProblem(input);
  if (repo !== undefined) return repo;
  if (typeof input.program !== "string" || !DEPLOY_PROGRAM.test(input.program))
    return "program must be 1 to 64 lowercase letters, digits or hyphens";
  if (typeof input.commit !== "string" || !COMMIT_ID_PATTERN.test(input.commit))
    return `commit must be ${COMMIT_ID_RULE_WORDS}`;
  if (input.deployed_at !== undefined) {
    const value = input.deployed_at;
    if (typeof value !== "string") return "deployed_at must be RFC3339";
    const parts = DEPLOY_TIME.exec(value);
    const timestamp = Date.parse(value);
    if (parts === null || !Number.isFinite(timestamp)) return "deployed_at must be RFC3339";
    const calendar = new Date(`${parts[1]}-${parts[2]}-${parts[3]}T00:00:00Z`);
    if (calendar.toISOString().slice(0, 10) !== value.slice(0, 10))
      return "deployed_at must be a valid calendar date";
    if (timestamp > Date.now() + 5 * 60 * 1000)
      return "deployed_at must not be more than five minutes in the future";
  }
  return undefined;
}

function resultProblem(value: unknown): string | undefined {
  const input = value as Record<string, unknown>;
  const { carried_from, project, reason, retract, verdict } = input;
  if (project !== undefined) {
    const others = RESULT_NOT_PROJECT_FIELDS.filter((field) => input[field] !== undefined);
    if (others.length > 0) {
      return `${RESULT_PROJECT_RULE} This call also carries ${others.join(", ")}.`;
    }
    const missing = RESULT_PROJECT_REQUIRED.filter((field) => input[field] === undefined);
    if (missing.length > 0) {
      return `a CI job's result needs ${missing.join(", ")}. ${RESULT_PROJECT_RULE}`;
    }
    return undefined;
  }
  if (typeof retract === "string") {
    if (typeof reason !== "string" || goTrimSpace(reason) === "") {
      return "retract needs reason, the words that say why the result is wrong.";
    }
    const carried = RESULT_NOT_RETRACT_FIELDS.filter((field) => input[field] !== undefined);
    if (carried.length > 0) {
      return `retract takes reason alone, and this call also carries ${carried.join(", ")}. Retract the result, then record a new one with a call of its own.`;
    }
    return undefined;
  }
  if (carried_from !== undefined) {
    const refused = RESULT_CARRY_REFUSED.filter(([field]) => input[field] !== undefined);
    if (refused.length > 0) {
      return `--carried-from cannot be used with ${refused.map(([, flag]) => flag).join(", ")}.`;
    }
    if (
      typeof reason !== "string" ||
      goTrimSpace(reason) === "" ||
      /[\r\n\u0085\u2028\u2029]/u.test(reason) ||
      [...reason].length > RESULT_CARRY_REASON_MAX
    ) {
      return `--carried-from needs --reason. ${RESULT_CARRY_REASON}`;
    }
    const missing = RESULT_CARRY_REQUIRED.filter((field) => input[field] === undefined);
    return missing.length === 0
      ? undefined
      : `--carried-from needs ${missing.map((field) => `--${field}`).join(", ")}.`;
  }
  if (verdict === "could_not_run") {
    return "verdict could_not_run goes with project alone: a role's result of a check of a Verification document is pass or fail.";
  }
  if (reason !== undefined) {
    return "Use --reason with --retract or --carried-from. Otherwise omit --reason.";
  }
  const missing = RESULT_REQUIRED_FIELDS.filter((field) => input[field] === undefined);
  if (missing.length > 0) {
    return `recording a result needs ${missing.join(", ")}. ${RESULT_RETRACT_RULE}`;
  }
  return undefined;
}

const RESULTS_OWNER_RULE =
  "Exactly one of issue and project is required. With issue, the read prints the checks of the " +
  "issue's Verification document. With project, it prints the results that CI jobs and " +
  "Dispatch's own reads of CI-results runs stored for checks of the spec files at commit, or " +
  "with reads the reads Dispatch recorded of the project's CI-results runs at commit.";

function resultsProblem(value: unknown): string | undefined {
  const input = value as Record<string, unknown>;
  const { issue, project, commit } = input;
  if ((issue === undefined) === (project === undefined)) {
    return RESULTS_OWNER_RULE;
  }
  if (project !== undefined) {
    const issueOnly = ["at", "brief", "as_of"].filter((field) => input[field] !== undefined);
    if (issueOnly.length > 0) {
      return `With project, the read takes commit, check, reads and json alone, and this call also carries ${issueOnly.join(", ")}.`;
    }
    if (commit === undefined) {
      return `With project, the read needs commit, the commit (${COMMIT_ID_RULE_WORDS}) whose results, or with reads whose CI-results run reads, it prints.`;
    }
    if (input.reads === true && input.check !== undefined) {
      return "reads (--reads) lists the project's CI-results run reads at commit rather than results, so it does not go with check (--check): drop --check to read the run reads, or drop --reads to read that check's results.";
    }
    return undefined;
  }
  const projectOnly = ["commit", "check", "reads"].filter((field) => input[field] !== undefined);
  return projectOnly.length === 0
    ? undefined
    : `With issue, the read takes at, brief, as_of and json alone, and this call also carries ${projectOnly.join(", ")}.`;
}

export const SEARCH_QUERY_HINT = "search with a short phrase of a few words, not a passage";

export const SEARCH_KIND_DEPTH = 100;

export const SEARCH_TOTAL_CAP = 1000;

export const PROJECT_KEY_RULE =
  "an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE";

export const DISPATCH_PLANS_DEFAULT_COUNT = 20;

const projectKeyValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => {
    const { project } = value as { readonly project?: unknown };
    return typeof project !== "string" || PROJECT_KEY_PATTERN.test(project);
  },
  message: `project is not a project key: ${PROJECT_KEY_RULE}`,
};

const DELIVERY_RANK_INPUT_RULE =
  "With project (a valid project key), body requires returned and starting and forbids issues; " +
  "without project, body requires issues and forbids returned, starting, holding and waiting.";

const SOURCE_REPO_PATTERN = /^[A-Za-z0-9_-]+\/(?!\.\.?$)[A-Za-z0-9._-]+$/;

export const API_ROUTE_PATTERN = /^\/api\/v1(?=[/?]|$)/;

export function isSessionMoveAPIPath(path: string): boolean {
  return path === "/api/v2/session-moves";
}

const API_ROUTE_REWRITTEN = /["<>^`{}]/;

export const DISPATCH_API_METHODS = ["POST", "PUT", "PATCH", "DELETE"] as const;

export type DispatchApiMethod = (typeof DISPATCH_API_METHODS)[number];

const API_PATH_RULE =
  'path begins /api/v1 or is /api/v2/session-moves with method POST. It names no scheme or host; every character is printable ASCII other than a space, a backslash and #. No character before the query is ", <, >, ^, `, { or }, and no segment before the query is . or ..';

const API_BODY_RULE =
  "body goes only with method: a call that names no method is a GET, which sends no body.";

const API_CALL_RULE = `${API_PATH_RULE}; ${API_BODY_RULE}`;

function apiPathProblem(value: unknown): string | undefined {
  const { path, method } = value as { readonly path?: unknown; readonly method?: unknown };
  if (typeof path !== "string") return undefined;
  const named = JSON.stringify(path);
  if (isSessionMoveAPIPath(path)) {
    return method === "POST" ? undefined : `path ${named} requires method POST.`;
  }
  if (!API_ROUTE_PATTERN.test(path)) {
    return `path ${named} is no route under /api/v1: give the route alone, beginning /api/v1, with no scheme or host (dispatch api --path /api/v1 lists every route).`;
  }
  if (!/^[!-~]*$/.test(path) || /[\\#]/.test(path)) {
    return `path ${named} holds a space, a backslash, a # or a character outside printable ASCII: percent-encode it.`;
  }
  const route = path.split("?", 1)[0] ?? "";
  if (API_ROUTE_REWRITTEN.test(route)) {
    return `path ${named} holds before its query a character a URL parser rewrites in a path (", <, >, ^, \`, { or }): percent-encode it.`;
  }
  if (route.split("/").some((segment) => /^(?:\.|%2e){1,2}$/i.test(segment))) {
    return `path ${named} holds a . or .. segment: name the route itself.`;
  }
  return undefined;
}

function apiCallProblem(value: unknown): string | undefined {
  const pathProblem = apiPathProblem(value);
  if (pathProblem !== undefined) return pathProblem;
  const { method, body } = value as { readonly method?: unknown; readonly body?: unknown };
  return body !== undefined && method === undefined ? API_BODY_RULE : undefined;
}

export const ISSUE_ROUTE_STATUSES = [
  "live",
  "holder_unresponsive",
  "no_holder",
  "unknown",
] as const;

export const DOC_EDIT_OPS = [
  "replace",
  "delete",
  "insert",
  "retype",
  "move",
  "delete_row",
  "delete_column",
] as const;

const RELATED_CHECK_RESULT =
  "Dispatch then runs the related-item check (waiting at most five seconds; dispatch related runs " +
  "it without writing), and the result says, right after the line naming what was created, " +
  "which items it found and how it searched, that it searched and found nothing, or that no " +
  "check was made, why, and the dispatch search to run instead.";

const BLOCK_INDEX_OWED_RULE =
  "Document visibility and issue-scope checks run first. " +
  "A block address in a visible document whose newest markdown version is not indexed returns " +
  "409 BLOCK_INDEX_OWED, naming the document and version. Visible stored decision or reading " +
  "nodes that are not gone still resolve, but all other block ids answer alike, whether unknown " +
  "or hidden. The refusal's Retry-After is a retry interval, not an indexing deadline: unsaved " +
  "edits can keep the index owed, so a new call can be refused again. Send the call again after " +
  "its Retry-After, as a new call: a write sent again under the same Idempotency-Key gets this " +
  "refusal back";

const NODE_UNDER_ISSUE =
  "the dispatch:// address of a node of the issue you may see: the issue itself " +
  "(dispatch://KEY-1), a document (dispatch://KEY-1/spec) or one of its blocks " +
  "(dispatch://KEY-1/spec#b-<id>), an ask, a comment or a message or one of their blocks, or a " +
  "lens (dispatch://lens/<uuid>), a finding (dispatch://lens/<uuid>#b-<id>), a risk " +
  "(dispatch://risk/<uuid>) or a constraint (dispatch://constraint/<uuid>) of the issue; any " +
  "other node is 404 NOT_FOUND, but a block of a visible document of the issue whose block " +
  "index is owed is 409 BLOCK_INDEX_OWED";

const LENS_KIND_RULE =
  "kind is the id of a lens_kind of the catalogue, such as pre-mortem, trade-off, inversion or " +
  "botec (GET /api/v1/schema/blocks lists every kind under lens_kinds); an id the catalogue " +
  "does not hold is refused with 400 INVALID_POINTER";

const REASONING_WRITE_RULE =
  "The write appends no event and notifies nobody: a reader finds what it wrote by reading it. " +
  "A refused write stores nothing.";

export const POINTER_KINDS = [
  "has_kind",
  "triggered_by",
  "constrained_by",
  "prevented_by",
] as const satisfies readonly PointerInput["kind"][];

export const POINTER_ACTIONS = [
  "append",
  "retract",
  "retarget",
] as const satisfies readonly PointerInput["action"][];

export const WRITABLE_NODE_STATES = [
  "proposed",
  "overtaken",
  "live",
  "gone",
] as const satisfies readonly NodeStateInput["state"][];

function reasoningVisibility<E extends SchemaNode<E>>(z: SchemaApi<E>, what: string): E {
  return z
    .enum(NODE_VISIBILITIES)
    .describe(
      `Who ${what} for: project or author. Left out, it is the visibility of the node it is written under or on, and project where there is none; project under or on a node reserved for its author is refused with 400 VISIBILITY_WIDER_THAN_PARENT, naming both nodes. author keeps it to you alone and is refused with 403 AUTHOR_NAMES_NOBODY under the deployment's shared agent token, which proves no author.`
    )
    .optional();
}

const POINTER_FROM_RULE =
  "from goes with action retarget, and a retarget names it: the far end the node's pointer is at now.";

function configProblem(value: unknown): string | undefined {
  const input = value as {
    action?: unknown;
    setting?: unknown;
    value?: unknown;
    project?: unknown;
  };
  const { action, setting, project } = input;
  if (!projectKeyValidation.check(value)) return projectKeyValidation.message;
  if (action === "list")
    return setting === undefined && input.value === undefined
      ? undefined
      : "list takes no setting or value.";
  if (typeof setting !== "string" || setting === "") return "A setting is required.";
  const [name, ...source] = setting.split("/");
  if (!name || !Object.hasOwn(DISPATCH_SETTINGS, name)) return `Unknown setting ${setting}.`;
  const entry: DispatchSetting = DISPATCH_SETTINGS[name as keyof typeof DISPATCH_SETTINGS];
  if (entry.scope === "project" && project === undefined)
    return "A project setting requires --project.";
  if (entry.scope === "deployment" && project !== undefined)
    return `${name} is a deployment setting and takes no project.`;
  if (action === "get")
    return input.value === undefined && source.length === 0
      ? undefined
      : "get takes only a setting.";
  if (action !== "set" && action !== "unset") return "Choose list, get, set or unset.";
  if ((action === "set") !== (typeof input.value === "string"))
    return "set requires a value; unset takes none.";
  if (entry.shape === "readonly") return entry.readOnlyReason;
  if (action === "unset" && entry.shape !== "source" && entry.unset === "unsupported")
    return `${name} cannot be changed that way.`;
  if (entry.shape === "source") {
    if (!SOURCE_REPO_PATTERN.test(source.join("/")))
      return `Use ${name}/owner/name to name a source.`;
    if (action === "set" && typeof input.value === "string" && input.value.trim() === "")
      return "A source branch must not be blank.";
  } else if (source.length !== 0) return `Unexpected path after ${name}.`;
  if (
    action === "set" &&
    entry.shape === "boolean" &&
    input.value !== "true" &&
    input.value !== "false"
  )
    return "Expected true or false.";
  if (action === "set" && entry.shape === "object") {
    let parsed: unknown;
    try {
      parsed = JSON.parse(input.value as string);
    } catch {
      return "Expected valid JSON.";
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed))
      return "Expected a JSON object.";
    const fields: readonly string[] = entry.fields;
    const strays = Object.keys(parsed).filter(
      (key) => !fields.includes(key) && !entry.readOnlyFields.includes(key)
    );
    if (strays.length > 0)
      return `${strays.map((key) => JSON.stringify(key)).join(", ")} ${strays.length === 1 ? "is no field" : "are no fields"} of ${name}, which takes ${fields.join(", ")}.`;
    if (
      entry.requiredStringFields?.some(
        (field) => typeof (parsed as Record<string, unknown>)[field] !== "string"
      )
    )
      return `Expected a JSON object with string ${entry.requiredStringFields.join(" and ")}.`;
  }
  return undefined;
}

function byOrderThenName<const T extends readonly DispatchToolSpec[]>(
  specs: T
): readonly T[number][] {
  return [...specs].sort(
    (left, right) =>
      left.order - right.order || (left.name < right.name ? -1 : left.name > right.name ? 1 : 0)
  );
}

export {
  API_CALL_RULE,
  ARTIFACT_CONTENT_NAME_RULE,
  ARTIFACT_DOCUMENT_BYTES_ORDER,
  ARTIFACT_OWNER_AND_SOURCE_RULE,
  ARTIFACT_SOURCE_RULE,
  ASK_BOUND_RULE,
  ASK_OPTIONS_CONTRACT,
  ASK_QUESTION_CONTRACT,
  answerValidation,
  apiCallProblem,
  artifactProblem,
  asOfArgument,
  BLOCK_INDEX_OWED_RULE,
  BOARD_NEIGHBOUR_REFUSAL,
  BODY_BLOCK_RULE,
  byOrderThenName,
  CHECK_PROVED_BY_CI,
  CHECK_WRITE_RULES,
  CLI_ASK_QUESTION_BOUND,
  COMMENT_ARGUMENT,
  commentValidation,
  componentsArgument,
  configProblem,
  DELIVERY_RANK_INPUT_RULE,
  DOC_EDIT_ANCHOR_PLACEMENT_RULE,
  deleteCountArgument,
  deployProblem,
  deployRepoProblem,
  documentEditValidation,
  documentOwnerValidation,
  FOLLOW_TARGET_RULE,
  FOLLOWERS_TARGET_RULE,
  followersTargetValidation,
  followTargetArguments,
  followTargetValidation,
  HUMAN_AGREED_TO_DOCUMENT,
  handoffValidation,
  ISSUE_REFERENCE,
  ISSUE_UPDATE_RULE,
  imagesArgument,
  issueUpdateProblem,
  LENS_KIND_RULE,
  MESSAGE_ARGUMENT,
  mergeBotDayProblem,
  messageValidation,
  NODE_UNDER_ISSUE,
  OWNER_REFERENCE,
  PLAN_TASK_WRITE_RULES,
  POINTER_FROM_RULE,
  PRIORITY_SCHEDULING,
  preconditionArgument,
  projectKeyValidation,
  READ_VIEWS,
  REASONING_WRITE_RULE,
  RELATED_CHECK_RESULT,
  RELEASE_ASK_OPTIONS,
  RESULT_CARRY_REASON,
  RESULT_CARRY_RULE,
  RESULT_RETRACT_RULE,
  RESULT_SHAPE_RULE,
  RESULTS_OWNER_RULE,
  readValidation,
  reasoningVisibility,
  resultProblem,
  resultsProblem,
  reviewValidation,
  SOURCE_REPO_PATTERN,
  SPEC_WRITING_POINTER,
  SUGGESTION_DECISION_RULE,
  specFormValidation,
  threadCommentArgument,
  uploadPreconditionArgument,
  WRITE_RECIPIENTS_RULE,
  WRITE_REFUSAL_RETRY,
};
