import type { NodeStateInput, PointerInput } from "../dispatch-api.generated";
import {
  MARKDOWN_DOCUMENT_MAX_BYTES,
  MAX_ISSUE_COMPONENTS,
  RESULT_CARRY_REASON_MAX,
} from "../dispatch-api-constants";
import { DISPATCH_SETTINGS, type DispatchSetting } from "../dispatch-api-core";
import { IDEMPOTENCY_KEY_MAX, IDEMPOTENCY_KEY_PATTERN } from "../dispatch-api-limits";
import { underAsk, underMessage } from "../dispatch-api-under";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
  DISPATCH_BLOCK_UNITS,
  ISSUE_COMPONENTS_MODES,
  MAX_COMMENT_MENTIONS,
  NODE_VISIBILITIES,
  PATH_KEEPS_BYTES,
  PRIORITY_SCHEDULING,
  PROJECT_KEY_PATTERN,
  uploadTypeFrom,
} from "../dispatch-tools-constants";
import { hasVisibleCharacter } from "../dispatch-verified-close";
import { goBlankPattern, goTrimSpace } from "../go-blank";
import { lazyList } from "../lazy-schema";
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
  "For issue, use a Dispatch key. The CLI also resolves owner/repo#n for a tracked GitHub issue or linked pull request. " +
  "Use dispatch read --issue to find the key for a catalogue call. Import missing GitHub issues with dispatch issue --external. " +
  "Link a pull request with dispatch issue-update --external-link.";

const BOARD_NEIGHBOUR_REFUSAL =
  "Use nonempty keys for other issues you can see. When using both flags, give the neighbors in board order. " +
  "On RANK_CONTENDED, read the board and retry. The place may have changed, or an older server may reject a tie between neighbors.";

const OWNER_REFERENCE =
  "In the CLI, choose one owner, or use --ref where supported. Where supported, select a document not attached to an issue with project and artifact. " +
  "For dispatch artifact, use project and name instead. For a conversation picture in dispatch doc-read, use only --ref dispatch://agent/<session>/artifact/<slug>. " +
  "Catalogue routes take the path value directly. If the route needs an artifact ID, read it from the issue or project artifact list with dispatch api.";

const DOC_EDIT_ANCHOR_PLACEMENT_RULE =
  "Use after or before to place content beside the block that holds the anchor, inside that block's container. " +
  "The container is the innermost typed block, list item, blockquote or document that holds the block. " +
  "To place content beside a typed block, anchor on that block's own block:<id>. " +
  "If the container cannot hold the content, Dispatch returns INSERT_DOES_NOT_FIT and writes nothing.\n\n" +
  "If inserting only pipe-table rows, anchor in a cell to place them beside its row. " +
  "List-only inserts join the innermost list containing the anchor, unless a typed block or blockquote intervenes. " +
  "A moved list item joins the innermost list containing its anchor. " +
  "Moving a paragraph moves its list item only when the paragraph is the item's entire content. Otherwise only the paragraph moves. " +
  "For list content at a list's own anchor, before selects its start and after selects its end.\n\n" +
  "To write inside a container, insert with into or replace a paragraph's text in place. " +
  "Move does not accept into.";

const WRITE_REFUSAL_RETRY =
  "When an outcome is uncertain, including DATABASE_BUSY or COMMIT_OUTCOME_UNKNOWN, check what was saved before retrying. " +
  "Automatic CLI retries use the same key for the request. A new CLI call uses a new key and can repeat the write. " +
  "On OVERLOADED or EDIT_QUEUE_FULL with no uncertain outcome, wait for Retry-After before resending. Check any separate picture uploads before resending the whole command.";

const WRITE_RECIPIENTS_RULE =
  "The CLI prints the people, sessions and roles selected when the write ran, when the response names them. Nobody means the audience was known and empty, among the events and recipients that you may see. " +
  "An unknown or missing audience does not mean nobody. Claims and routes may change before publication. Check the delivery record for the outcome.";

const ASK_QUESTION_CONTRACT =
  "State the decision, who or what it affects, and only the facts that change it. Put choices and consequences in options. " +
  "Recommend a choice only when you have a clear reason. For an action only the person can do, state what to do, what changes and how. Omit a recommendation for that action.";

const ASK_OPTIONS_CONTRACT =
  "Offer only real choices within the constraints. Give each a label and consequence. Use no choices for a free-text question. " +
  "For a request for one action, you may offer Done and Can't as completion responses.";

const ASK_BLOCK_FORM = `An ask block looks like this. The list at its end holds the options. Leave the list out if there are none.

\`\`\`md
:::ask{urgency="med"}
The context, then the question.

- First option: what it causes
- Second option: what it causes
:::
\`\`\``;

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
  "Use an ask for a person. To ask an agent, use envoy_send or comment on the issue.";

export const ASK_WAITS_ON_THE_ASSIGNEE =
  "Dispatch selects a person from the explicit recipient, issue assignee or project default, in that order. " +
  "That person is whom the ask addresses, not necessarily who replies next. A person's reply to an open ask gives the agent the turn. " +
  "Only a person can hand the ask to another person.";

const HUMAN_AGREED_TO_DOCUMENT = "the human has agreed to every point in the document";

const DOCUMENT_OWNER_RULE =
  "Use issue or a supported ref. For a document not attached to an issue, use project and artifact.";
const NAMED_DOCUMENT_OWNER_RULE =
  "Name the document by a supported ref, or give artifact with issue or project. With project, select a document not attached to an issue.";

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
  "Use at most one of path and content. Only the CLI reads a local path. Omit both to create a new empty document under an unused name. " +
  "Missing or blank inline content cannot create an issue's plan or Verification document. This check does not apply to Markdown file uploads, even zero-byte ones.";
const ARTIFACT_OWNER_RULE = "Use one of issue or project and give the upload's name.";
const ARTIFACT_OWNER_AND_SOURCE_RULE = `${ARTIFACT_SOURCE_RULE} ${ARTIFACT_OWNER_RULE}`;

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

const DOCUMENT_IS_MARKDOWN =
  "a document stores Markdown, so parsing can join lines of other text such as JSONL";

const ARTIFACT_CONTENT_NAME_RULE =
  "For content or an empty document, use a name ending in .md or .markdown, or a name with no extension. " +
  `To preserve bytes in files such as JSONL, TSV, JSON or plain text, upload with ${PATH_KEEPS_BYTES}.`;

const ARTIFACT_DOCUMENT_BYTES_ORDER =
  `checking the ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB limit first (CAP_EXCEEDED), then the first NUL_CHARACTER or INVALID_UTF8 error. ` +
  "Byte errors name the field and position: content for inline text or file for a path upload.";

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
        "It counts deletes of the whole document, not the deletes this change makes: a document never deleted has count 0. " +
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
      "Read at a past RFC 3339 time, such as 2026-11-10T12:00:00Z. " +
        `${parts} The first line, "Left out at <time>:", lists what the read omitted or Dispatch could not supply. ` +
        (json
          ? "With json, standard output is the JSON alone, and that line goes to standard error. "
          : "") +
        "A credential restricted to one historical time always reads at that time, even without --as-of."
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
      "For an ordinary replacement, use the version token from dispatch doc-read. Omit it for a new name or when no token exists. " +
        "When converting an issue's plan or Verification file or picture to a document, use --force without a token."
    )
    .optional();
}

const artifactOwner = { ...documentOwnerValidation(false), message: ARTIFACT_OWNER_RULE };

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
const COMMENT_OWNER_RULE =
  "Use issue or a supported ref, unless reply_to alone names a comment. For a document not attached to an issue, use project and artifact.";
const COMMENT_UNDER_RULE =
  "under places the comment in its issue's conversation tree: name no project, artifact, quote, occurrence, reply_to or reply_to_ask with it.";
const COMMENT_UNDER_EXCLUDES = [
  "project",
  "artifact",
  "quote",
  "occurrence",
  "reply_to",
  "reply_to_ask",
] as const;
const askOwner = documentOwnerValidation(true);
const ASK_UNDER_RULE =
  "under places the ask in its issue's conversation tree: name no project, artifact or anchor with it.";
const ASK_UNDER_EXCLUDES = ["project", "artifact", "anchor"] as const;
const ASK_RESPONDS_TO_RULE =
  "responds_to places the ask beside an earlier ask or comment of its issue's conversation tree: name no project, artifact or anchor with it.";
const COMMENT_RESPONDS_TO_RULE =
  "responds_to places the comment beside an earlier ask or comment of its issue's conversation tree: name no project, artifact, quote, occurrence, reply_to or reply_to_ask with it.";
const AFTER_RULE =
  "after goes with under: it names the node right above the new place among the nodes right under under's node, or the under address itself for the first place.";

function afterHasUnder(input: Readonly<Record<string, unknown>>): boolean {
  return input["after"] === undefined || input["under"] !== undefined;
}

function standsUnderAlone(
  input: Readonly<Record<string, unknown>>,
  excludes: readonly string[],
  field: "under" | "responds_to" = "under"
): boolean {
  return input[field] === undefined || excludes.every((name) => input[name] === undefined);
}

function askProblem(value: unknown): string | undefined {
  return brokenParts([
    [askOwner.check(value), askOwner.message],
    [
      standsUnderAlone(value as Readonly<Record<string, unknown>>, ASK_UNDER_EXCLUDES),
      ASK_UNDER_RULE,
    ],
    [
      standsUnderAlone(
        value as Readonly<Record<string, unknown>>,
        ASK_UNDER_EXCLUDES,
        "responds_to"
      ),
      ASK_RESPONDS_TO_RULE,
    ],
    [afterHasUnder(value as Readonly<Record<string, unknown>>), AFTER_RULE],
  ]);
}

const ASK_RULE = `${askOwner.message} ${ASK_UNDER_RULE} ${ASK_RESPONDS_TO_RULE} ${AFTER_RULE}`;

const askValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => askProblem(value) === undefined,
  message: ASK_RULE,
  refusal: (value) => askProblem(value) ?? ASK_RULE,
};
const COMMENT_BARE_REPLY_EXCLUDES = ["issue", "project", "artifact", "quote", "ref"] as const;
const COMMENT_TURN_RULE =
  "turn requires reply_to_ask or an under that names an ask: turn says who holds an open ask's thread after the reply. Pass reply_to_ask with the open ask's id or under with its address, or drop turn. With responds_to, add under with the address of the ask that the row responds_to names stands under.";
const COMMENT_UNDER_MESSAGE_RULE =
  "an under that names a message makes the comment a reply to that message, and a reply to a message takes no mentions: drop mentions, and reach another party with a comment on the issue.";
const COMMENT_AFTER_MESSAGE_RULE =
  "an under that names a message makes the comment a reply in that message's thread, which takes no after or responds_to: drop them.";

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

export function isBareCommentReply(input: Readonly<Record<string, unknown>>): boolean {
  return (
    typeof input["reply_to"] === "string" &&
    COMMENT_BARE_REPLY_EXCLUDES.every((name) => input[name] === undefined)
  );
}

function commentProblem(value: unknown): string | undefined {
  const input = value as Readonly<Record<string, unknown>> & {
    readonly turn?: unknown;
    readonly reply_to_ask?: unknown;
    readonly mentions?: unknown;
    readonly under?: unknown;
    readonly after?: unknown;
    readonly responds_to?: unknown;
  };
  const mention = mentionProblem(input.mentions);
  return brokenParts([
    [isBareCommentReply(input) || commentOwner.check(value), COMMENT_OWNER_RULE],
    [
      input.turn === undefined ||
        typeof input.reply_to_ask === "string" ||
        (typeof input.under === "string" && underAsk(input.under)),
      COMMENT_TURN_RULE,
    ],
    [standsUnderAlone(input, COMMENT_UNDER_EXCLUDES), COMMENT_UNDER_RULE],
    [standsUnderAlone(input, COMMENT_UNDER_EXCLUDES, "responds_to"), COMMENT_RESPONDS_TO_RULE],
    [
      typeof input.under !== "string" ||
        underMessage(input.under) === undefined ||
        !Array.isArray(input.mentions) ||
        input.mentions.length === 0,
      COMMENT_UNDER_MESSAGE_RULE,
    ],
    [afterHasUnder(input), AFTER_RULE],
    [
      (input.after === undefined && input.responds_to === undefined) ||
        typeof input.under !== "string" ||
        underMessage(input.under) === undefined,
      COMMENT_AFTER_MESSAGE_RULE,
    ],
    [mention === undefined, mention ?? ""],
  ]);
}

const COMMENT_RULE = `${COMMENT_OWNER_RULE} ${COMMENT_TURN_RULE} ${COMMENT_UNDER_RULE} ${COMMENT_RESPONDS_TO_RULE} ${COMMENT_UNDER_MESSAGE_RULE} ${AFTER_RULE} ${COMMENT_AFTER_MESSAGE_RULE} ${COMMENT_MENTION_LIMIT_RULE} for agent delivery. Each ${COMMENT_MENTION_TARGET_RULE}, and ${COMMENT_MENTION_REPEAT_RULE}.`;

const commentValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => commentProblem(value) === undefined,
  message: COMMENT_RULE,
  refusal: (value) => commentProblem(value) ?? COMMENT_RULE,
};

const ISSUE_UPDATE_FIELDS_RULE =
  "Issue update requires at least one field besides issue: status, title, labels, labels_add, priority, assignee, external_links, remove_external_link, route, parent, advances, components, repo, due_date, before, or after.";
const ISSUE_UPDATE_DONE_RULE =
  "status done requires a nonblank reason. An ordinary close posts it before closing; a fold records it on the event; an ended close sends it as the reason of Dispatch's close request";
const ISSUE_UPDATE_REASON_RULE = "reason goes only with status done";
const ISSUE_UPDATE_FENCE_RULE = "expected_sequence goes without reason and without status done";
const ISSUE_UPDATE_FENCE_REFUSAL = `${ISSUE_UPDATE_FENCE_RULE}. Posting the closing reason changes the issue's sequence. Omit expected_sequence to close the issue.`;
const ISSUE_UPDATE_FOLD_SEQUENCE_REFUSAL =
  "A fold or an ended close requires --expected-sequence. Before the first attempt, read the child's last_seq with dispatch api --path '/api/v2/issues/<child>?exclude=artifacts' and pass it as --expected-sequence. If a fold's reply is lost, repeat the same command with the original value. If an ended close's reply is lost, read the issue and run the command again only if it is not closed: each run sends a new request_id, so Dispatch answers a repeat of a close that took effect with CLOSE_REVISION_STALE.";
const ISSUE_UPDATE_ENDED_RULE =
  "ended goes with status done, reason and expected_sequence alone, and without folded_into";
const ISSUE_UPDATE_ENDED_REFUSAL = `${ISSUE_UPDATE_ENDED_RULE}: an ended close sends one close request to Dispatch for work that was abandoned or superseded, and names no carrier. Use folded_into alone for a fold, and send other fields in a call of their own.`;
const ISSUE_UPDATE_ENDED_REASON_REFUSAL =
  "an ended close's reason needs a visible character, a letter, digit, punctuation mark or symbol: Dispatch records it on the cancelled close for the person who reads why the work ended.";
const ISSUE_UPDATE_LABELS_RULE = "labels_add goes without labels";
const ISSUE_UPDATE_LABELS_REFUSAL = `${ISSUE_UPDATE_LABELS_RULE}. Use labels_add to keep existing labels or labels to replace the full set.`;
const ISSUE_UPDATE_REMOVE_LINK_RULE =
  "remove_external_link goes without external_links, reason and status done";
const ISSUE_UPDATE_REMOVE_LINK_REFUSAL = `${ISSUE_UPDATE_REMOVE_LINK_RULE}. Remove the link in a separate call.`;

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
  "folded_into",
  "ended",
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
  "Use include_children or unlink_children with status. Give reason for done. For other statuses you can give expected_sequence. Omit all other update fields.";
const ISSUE_UPDATE_RULE = `${ISSUE_UPDATE_FIELDS_RULE} ${ISSUE_UPDATE_DONE_RULE}. ${ISSUE_UPDATE_REASON_RULE}. Outside a fold or an ended close, ${ISSUE_UPDATE_FENCE_RULE}. A fold or an ended close requires expected_sequence. ${ISSUE_UPDATE_ENDED_RULE}. ${ISSUE_UPDATE_LABELS_RULE}. ${ISSUE_UPDATE_REMOVE_LINK_RULE}. ${ISSUE_UPDATE_OPTIONS_RULE}`;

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
    readonly folded_into?: unknown;
    readonly ended?: unknown;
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
  const ended = input.ended === true;
  const fields = value as Readonly<Record<string, unknown>>;
  const endedAlone =
    ISSUE_UPDATE_PATCH_FIELDS.every((field) => field === "ended" || fields[field] === undefined) &&
    issueStatusOptionsOf(fields).length === 0;
  const broken = brokenParts([
    [reasonProblem === undefined, reasonProblem ?? ""],
    [
      input.folded_into === undefined || input.status === "done",
      "folded_into goes only with status done.",
    ],
    [!ended || (input.status === "done" && endedAlone), ISSUE_UPDATE_ENDED_REFUSAL],
    [
      !ended || typeof input.reason !== "string" || hasVisibleCharacter(input.reason),
      ISSUE_UPDATE_ENDED_REASON_REFUSAL,
    ],
    [
      (input.folded_into === undefined && !ended) || input.expected_sequence !== undefined,
      ISSUE_UPDATE_FOLD_SEQUENCE_REFUSAL,
    ],
    [
      input.expected_sequence === undefined ||
        input.folded_into !== undefined ||
        ended ||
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
  "Use issue, project or ref. A project alone lists its documents. To select one, add artifact.";
const READ_MESSAGE_RULE =
  "Use message without issue, project, artifact, ref or comment to read a conversation.";
const READ_COMMENT_RULE =
  "Use comment without issue, project, artifact, ref or message to read a conversation.";
const READ_HISTORY_RULE = "For history, use ref to name one comment or issue message.";
const READ_VIEWS = ["plan", "conversation"] as const;
const READ_VIEW_RULE =
  "Use view plan or conversation with issue alone. Omit project, artifact, ref, message, comment, history, events, all_events and as_of.";
const READ_REFERENCE_DIRECTIONS = ["in", "out"] as const;
const READ_MENTIONS_PAGE_LIMIT = 100;
const READ_REFERENCES_RULE =
  "Use references with issue alone, and offset only with references. Omit project, artifact, ref, message, comment, history, view, events, all_events and as_of.";
const READ_RULE = `${READ_OWNER_RULE} ${READ_MESSAGE_RULE} ${READ_COMMENT_RULE} ${READ_HISTORY_RULE} ${READ_VIEW_RULE} ${READ_REFERENCES_RULE}`;

const DISPATCH_OWNER_RULES: readonly string[] = [
  DOCUMENT_OWNER_RULE,
  NAMED_DOCUMENT_OWNER_RULE,
  COMMENT_OWNER_RULE,
  ARTIFACT_OWNER_RULE,
  READ_OWNER_RULE,
  MESSAGE_OWNER_RULE,
];

function readProblem(value: unknown): string | undefined {
  const input = value as {
    readonly message?: unknown;
    readonly comment?: unknown;
    readonly issue?: unknown;
    readonly project?: unknown;
    readonly artifact?: unknown;
    readonly ref?: unknown;
    readonly history?: unknown;
    readonly view?: unknown;
    readonly events?: unknown;
    readonly all_events?: unknown;
    readonly as_of?: unknown;
    readonly references?: unknown;
    readonly offset?: unknown;
  };
  const historyKept = input.history !== true || typeof input.ref === "string";
  const issueAlone =
    typeof input.issue === "string" &&
    input.project === undefined &&
    input.artifact === undefined &&
    input.ref === undefined &&
    input.message === undefined &&
    input.comment === undefined &&
    input.history === undefined &&
    input.events === undefined &&
    input.all_events === undefined &&
    input.as_of === undefined;
  const viewKept = input.view === undefined || issueAlone;
  const referencesKept =
    input.references === undefined
      ? input.offset === undefined
      : issueAlone && input.view === undefined;
  const conversation =
    typeof input.message === "string"
      ? { other: input.comment, rule: READ_MESSAGE_RULE }
      : typeof input.comment === "string"
        ? { other: input.message, rule: READ_COMMENT_RULE }
        : undefined;
  if (conversation === undefined) {
    return brokenParts([
      [readOwner.check(value), READ_OWNER_RULE],
      [historyKept, READ_HISTORY_RULE],
      [viewKept, READ_VIEW_RULE],
      [referencesKept, READ_REFERENCES_RULE],
    ]);
  }
  const alone =
    input.issue === undefined &&
    input.project === undefined &&
    input.artifact === undefined &&
    input.ref === undefined &&
    conversation.other === undefined;
  return brokenParts([
    [alone, conversation.rule],
    [historyKept, READ_HISTORY_RULE],
    [viewKept, READ_VIEW_RULE],
    [referencesKept, READ_REFERENCES_RULE],
  ]);
}

const readValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => readProblem(value) === undefined,
  message: READ_RULE,
  refusal: (value) => readProblem(value) ?? READ_RULE,
};

const COMPONENTS_RULE = "components mode explicit names ids, and mode none names a reason.";

function componentsArgument<E extends SchemaNode<E>>(z: SchemaApi<E>): E {
  return z
    .refineObject(
      {
        mode: z
          .enum(ISSUE_COMPONENTS_MODES)
          .describe(
            "inherit takes a same-project ancestor's attachment and clears your own. explicit attaches to ids. none requires a reason."
          ),
        ids: z
          .array(z.string({ min: 1 }), { min: 1, max: MAX_ISSUE_COMPONENTS })
          .describe(
            "For explicit, use component IDs from this project's architecture model, such as web or dispatch-server. Omit external components."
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
      "Attach the root issue to architecture components before splitting the work. Children inherit unless they set their own attachment."
    );
}

const SPEC_WRITING_POINTER = "Follow skill://dispatch-writing-specs when writing a spec.";

const CI_CHECK_RULE =
  "To derive a check result from CI, set ci_check to the job that runs the check. Set when to before_merge, supply negative_control, and omit run. " +
  "To add or change ci_check when a result already exists, write a new check with a new ID. " +
  "You can reuse the existing block if Dispatch recorded the result for a job it treated as absent. " +
  "Use a specific job name, not ci, merge-bot, merge-window, ci-ok or ci-ok (<why>). An unchanged ci-ok check can stay. " +
  "These CI rules apply only to checks with ci_check. Dispatch checks them when a write adds one or changes ci_check, ci_repo, run, when or negative_control. " +
  'Set ci_repo="<owner>/<repo>" when a check applies to only one of the issue\'s pull request repositories. ' +
  "Dispatch compares the check at pull request heads only in that repository. ci_repo alone does not derive a result. " +
  "On INVALID_CI_CHECK, correct the named block, including an invalid ci_repo pair.";

const CHECK_BRANCHES_RULE =
  "If you set branches, give one or more whitespace-separated Git branch names or <owner>/<repo>:<branch> entries. " +
  "Use a valid GitHub owner and repository. A repository name cannot end in .git, regardless of letter case. " +
  "On INVALID_CHECK_BRANCHES, correct the empty list or invalid entry.";
const CHECK_WRITE_RULES = `${CI_CHECK_RULE} ${CHECK_BRANCHES_RULE} `;

const PLAN_ROLE_WRITE_RULE =
  'Define a role with :::plan_role{#<name> type="<type>" model="<model>"}, its prompt in Markdown, and a closing :::; open and close with more colons than any fence in the prompt has. ' +
  "A plan_task can name the role in steps. ";

const PLAN_TASK_WRITE_RULES =
  'Set plan_task size to a whole number of minutes from 1 to 10000, such as size="90". Omit signs and units. ' +
  "The plan_task issue attribute names one issue as dispatch://<KEY>. The attests attribute names plan_task blocks in the same document. " +
  "Set workspace to issue for the issue's working copy, worktree for its own working copy, or pod for its own pod. " +
  "Omitting workspace uses issue. To first add attests, use block schema 25 or later; to first add pull_request or workspace, use 27 or later. " +
  "Reads show attests and pull_request from schema 20, and workspace from schema 22. " +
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
      `In the CLI, attach local PNG, JPEG, GIF or WebP files, each up to 25 MiB. The command checks the bytes, not the extension. ` +
        `The CLI uploads to ${owner} and appends a Markdown image reference per file, in order after a blank line. ` +
        "A post refusal does not undo those uploads. Check the post and uploads before retrying. For an issue or project, use dispatch read to list artifact slugs. " +
        "Listing conversation uploads requires the person scope: dispatch api --path '/api/v2/agents/<session>/artifacts?limit=200'. " +
        "It lists the oldest first. If total is more than 200, read the newest with &offset=<total minus 200>. " +
        "To reuse a saved picture, embed its Markdown reference and omit its --image flag. If you cannot verify the upload, do not resend the file. " +
        "If the post needs that picture, recover its reference before posting. " +
        "Catalogue calls take picture references in text, not local paths. Image references count toward the server's text limit."
    )
    .optional();
}

export const DISPATCH_ITEM_BLOCKS = 32768;

const BODY_BLOCK_RULE =
  `Use at most ${DISPATCH_BLOCK_UNITS} UTF-16 units per block and ${DISPATCH_ITEM_BLOCKS} blocks per body. Dispatch refuses larger bodies. Run dispatch limits for the bounds. ` +
  "For an ask, add a :::ask block to the issue's document or use dispatch ask. Comments and messages reject ask blocks.";

const COMMENT_ARGUMENT =
  "Comment id (uuid), or a dispatch://KEY/comment/<id> or " +
  "dispatch://PROJECT/artifact/<slug>/comment/<id> reference; a reference accepts an " +
  "8+ character id prefix that is unique on its owner.";

const SUGGESTION_DECISION_RULE =
  "Any session or person may decide a suggestion on an open issue or a project document. Each suggestion takes one decision total. " +
  "On ALREADY_ACTIONED, read the existing decision. On ANCHOR_ORPHANED, use dispatch resolve-comment to close the thread.";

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
  "The server limits the question and options together. Use dispatch limits to read the bound. Ask one thing and put the reasoning in the document.";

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

const reviewOwner = documentOwnerValidation(true);

function reviewProblem(value: unknown): string | undefined {
  const input = value as { readonly verdict?: unknown; readonly reason?: unknown };
  return brokenParts([
    [reviewOwner.check(value), reviewOwner.message],
    [
      input.verdict !== "changes_requested" ||
        (typeof input.reason === "string" && goTrimSpace(input.reason) !== ""),
      REVIEW_REASON_RULE,
    ],
  ]);
}

const REVIEW_RULE = `${reviewOwner.message} ${REVIEW_REASON_RULE}`;

const reviewValidation: NonNullable<DispatchToolSpec["validation"]> = {
  check: (value) => reviewProblem(value) === undefined,
  message: REVIEW_RULE,
  refusal: (value) => reviewProblem(value) ?? REVIEW_RULE,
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
  "request_id",
  "ran",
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
  ["request_id", "--request-id"],
  ["ran", "--ran"],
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
  const day = (value as Record<string, unknown>)["day"];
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
  if (input["ran"] === false && verdict === "pass") {
    return "ran false records an attempt that did not run, which proves nothing: its verdict is fail.";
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
  "issue's Verification document. With project, it prints stored spec-file check results at " +
  "the commit. Use reads to list the project's historical CI-results run receipts there.";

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
      return `With project, the read needs commit (${COMMIT_ID_RULE_WORDS}) to list results or historical run receipts.`;
    }
    if (input["reads"] === true && input["check"] !== undefined) {
      return "reads (--reads) lists historical CI-results run receipts and cannot be used with check (--check). Drop --check to read receipts or --reads to read that check's results.";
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

export const API_ROUTE_PATTERN = /^\/api\/v[12](?=[/?]|$)/;
const API_V1_ROUTE_PATTERN = /^\/api\/v1(?=[/?]|$)/;
const API_APPROVAL_CORRECTION_PATH =
  /^\/api\/v2\/asks\/[\da-fA-F]{8}(?:-[\da-fA-F]{4}){3}-[\da-fA-F]{12}\/approval-review-corrections(?=\?|$)/;

const SESSION_MOVE_API_PATH = "/api/v2/session-moves";

export function isSessionMoveAPIPath(path: string): boolean {
  return path === SESSION_MOVE_API_PATH;
}

export function isSessionMoveRoute(route: string): boolean {
  const decoded = route
    .replace(/%[0-9a-f]{2}/gi, (octet) => String.fromCharCode(Number.parseInt(octet.slice(1), 16)))
    .replace(/\/+/g, "/");
  return decoded === SESSION_MOVE_API_PATH || decoded.startsWith(`${SESSION_MOVE_API_PATH}/`);
}

const API_ROUTE_REWRITTEN = /["<>^`{|}]/;

export const DISPATCH_API_METHODS = ["POST", "PUT", "PATCH", "DELETE"] as const;

export type DispatchApiMethod = (typeof DISPATCH_API_METHODS)[number];

export type DispatchKeyedCreateOutcome =
  | { readonly status: "created"; readonly receipt: unknown }
  | { readonly status: "replayed"; readonly receipt: unknown }
  | { readonly status: "committed_no_receipt" }
  | { readonly status: "in_flight" }
  | { readonly status: "refused"; readonly code: string };

const API_PATH_RULE =
  'path begins /api/v1 or /api/v2, or is /auth/whoami for a GET. The /api/v2 catalogue requires a GET to that exact path. Under /api/v2/session-moves, only that exact path is sent, with method POST. It names no scheme or host; every character is printable ASCII other than a space, a backslash and #. No character before the query is ", <, >, ^, `, {, | or }, and no segment before the query is . or ..';

const API_BODY_RULE =
  "body goes only with method: a call that names no method is a GET, which sends no body.";
const API_OWNER_RULE = "expect_owner goes only with a GET.";
const API_KEY_RULE =
  "idempotency_key goes only with a POST under /api/v1 or an approval correction.";
const API_KEYED_OUTCOME_RULE = "keyed_outcome requires a POST with an idempotency_key.";
const API_CORRECTION_RULE = "An approval correction requires keyed_outcome and an idempotency_key.";

const API_CALL_RULE = `${API_PATH_RULE}; ${API_BODY_RULE} ${API_OWNER_RULE} ${API_KEY_RULE} ${API_KEYED_OUTCOME_RULE} ${API_CORRECTION_RULE}`;

function apiPathProblem(value: unknown): string | undefined {
  const { path, method } = value as { readonly path?: unknown; readonly method?: unknown };
  if (typeof path !== "string") return undefined;
  const named = JSON.stringify(path);
  if (isSessionMoveAPIPath(path)) {
    return method === "POST" ? undefined : `path ${named} requires method POST.`;
  }
  const route = path.split("?", 1)[0] ?? "";
  if (route.replace(/\/+$/, "") === "/api/v2" && path !== "/api/v2") {
    return `path ${named} is not the exact /api/v2 catalogue path.`;
  }
  if (API_APPROVAL_CORRECTION_PATH.test(path) && method !== "POST")
    return `path ${named} requires method POST.`;
  const readOnly =
    path === "/api/v2" ||
    path === "/auth/whoami" ||
    /^\/api\/v2\/events\/[1-9]\d*$/.test(route) ||
    /^\/api\/v2\/asks\/[\da-fA-F]{8}(?:-[\da-fA-F]{4}){3}-[\da-fA-F]{12}\/my-answers$/.test(route);
  if (readOnly && method !== undefined) return `path ${named} requires a GET.`;
  if (path !== "/auth/whoami" && !API_ROUTE_PATTERN.test(path)) {
    return `path ${named} is no route under /api/v1 or /api/v2: give the route alone, beginning /api/v1 or /api/v2, with no scheme or host (dispatch api --path /api/v2 lists every route of /api/v2).`;
  }
  if (!/^[!-~]*$/.test(path) || /[\\#]/.test(path)) {
    return `path ${named} holds a space, a backslash, a # or a character outside printable ASCII: percent-encode it.`;
  }
  if (API_ROUTE_REWRITTEN.test(route)) {
    return `path ${named} holds before its query a character a URL parser rewrites in a path (", <, >, ^, \`, {, | or }): percent-encode it.`;
  }
  if (route.split("/").some((segment) => /^(?:\.|%2e){1,2}$/i.test(segment))) {
    return `path ${named} holds a . or .. segment: name the route itself.`;
  }
  if (isSessionMoveRoute(route)) {
    return `path ${named} is a session-move request this command does not send: it sends only ${SESSION_MOVE_API_PATH}, exactly so, with method POST.`;
  }
  return undefined;
}

export function dispatchApiCallProblem(value: unknown): string | undefined {
  const pathProblem = apiPathProblem(value);
  if (pathProblem !== undefined) return pathProblem;
  const { path, method, body, expect_owner, idempotency_key, keyed_outcome } = value as {
    readonly path?: unknown;
    readonly method?: unknown;
    readonly body?: unknown;
    readonly expect_owner?: unknown;
    readonly idempotency_key?: unknown;
    readonly keyed_outcome?: unknown;
  };
  if (expect_owner !== undefined && method !== undefined) return API_OWNER_RULE;
  const correction = typeof path === "string" && API_APPROVAL_CORRECTION_PATH.test(path);
  if (correction && (keyed_outcome !== true || idempotency_key === undefined))
    return API_CORRECTION_RULE;
  if (keyed_outcome === true && idempotency_key === undefined) return API_KEYED_OUTCOME_RULE;
  if (idempotency_key !== undefined) {
    if (
      method !== "POST" ||
      typeof path !== "string" ||
      !(correction || API_V1_ROUTE_PATTERN.test(path))
    )
      return API_KEY_RULE;
    if (typeof idempotency_key !== "string" || !IDEMPOTENCY_KEY_PATTERN.test(idempotency_key))
      return `idempotency_key needs 1 to ${IDEMPOTENCY_KEY_MAX} letters, digits, dots, underscores, colons or hyphens.`;
  }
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
  "After creating the item, Dispatch waits up to five seconds for the related-item check. " +
  "If its search by meaning runs out of time, the dispatch command runs the check once more, for up to five seconds and writing nothing, and shows that list if it was searched by meaning. " +
  "The result lists matches, says none were found, or explains why the check could not run and suggests a dispatch search. Use dispatch related to check without writing.";

const BLOCK_INDEX_OWED_RULE =
  "Dispatch first checks document access and whether the command permits references from that issue or project. " +
  "If the newest version still needs indexing, a block reference without @vN can return BLOCK_INDEX_OWED, naming the document and version. " +
  "A visible decision or reading resolves if its state is not gone. Every other block ID returns BLOCK_INDEX_OWED, including hidden and unknown IDs. " +
  "Wait for Retry-After and start a new call. Unsaved edits can keep the index behind. " +
  "A write retried under the same Idempotency-Key returns the same refusal";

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
  "botec (GET /api/v2/lens-kinds lists every kind); an id the catalogue " +
  "does not hold is refused with 400 INVALID_POINTER";

const REASONING_WRITE_RULE =
  "The write adds no event and sends no notification. Readers see the change when they read the node. A refusal stores nothing.";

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

const CONVERSATION_SOURCES =
  "an ask a person answered (dispatch://KEY/ask/<id>), a comment or message a person wrote, " +
  "an agent's comment or message a person replied to (dispatch://KEY/comment/<id>, dispatch://KEY/message/<id>), " +
  "or a constraint (dispatch://constraint/<uuid>)";

const CONVERSATION_NODE_ANSWER =
  "The answer gives the node's address, state and revision. " +
  "A session's write starts proposed and waits for a person to accept it in the issue's Conversation tab; a session's change of a settled node makes it proposed again. " +
  "A stale --revision is refused with 409 NODE_CHANGED, and so is a change of words or a field a person wrote when the write names no --revision. A done or canceled issue takes no write.";

const CHECK_WHENS = ["before_merge", "after_merge", "default_branch"] as const;

const CHECK_SURFACES = ["browser", "cli", "api"] as const;

const CHECK_SUBJECTS = ["code", "production", "graph"] as const;

const CHECK_PROCEDURES = ["program", "query", "agent"] as const;

function conversationNodeRevision<E extends SchemaNode<E>>(z: SchemaApi<E>, alsoNeeded = ""): E {
  return z
    .string({ min: 1 })
    .describe(
      "With --node: the node's revision, as `dispatch read --issue KEY --view conversation` or the last write of the node printed it. " +
        "Dispatch refuses the write with 409 NODE_CHANGED when the node changed since. " +
        `Give it when you change the words or a field a person wrote${alsoNeeded}: without it the change is refused. It may be left out otherwise.`
    )
    .optional();
}

function checkArguments<E extends SchemaNode<E>>(z: SchemaApi<E>): Record<string, E> {
  return {
    text: z
      .string({ min: 1 })
      .describe("What the check does and what it shows. Required to create.")
      .optional(),
    negative_control: z
      .string({ min: 1 })
      .describe("The change to the code or data that must make the check fail.")
      .optional(),
    when: z
      .enum(CHECK_WHENS)
      .describe("When the check must pass; before_merge when absent.")
      .optional(),
    surface: z.enum(CHECK_SURFACES).describe("Where the check looks.").optional(),
    run: z.string({ min: 1 }).describe("The command or steps that run the check.").optional(),
    ci_check: z.string({ min: 1 }).describe("The CI job whose result proves the check.").optional(),
    ci_repo: z
      .string({ min: 1 })
      .describe("The owner/repo whose pull requests the check applies to.")
      .optional(),
    branches: z
      .string({ min: 1 })
      .describe("The branches whose pull requests the check applies to.")
      .optional(),
    subject: z
      .enum(CHECK_SUBJECTS)
      .describe("What the check looks at: the code, or the live deploy for production and graph.")
      .optional(),
    procedure: z
      .enum(CHECK_PROCEDURES)
      .describe(
        "What decides the check: a program runs a test; a query or an agent decides one with no test."
      )
      .optional(),
    program: z
      .string({ min: 1 })
      .describe(
        "For a production or graph check: the program, as dispatch deploy names it, whose live deploy the check reads."
      )
      .optional(),
    runner: z.string({ min: 1 }).describe("The test runner, such as go or bun.").optional(),
    selector: z.string({ min: 1 }).describe("The test the runner runs.").optional(),
    job: z.string({ min: 1 }).describe("The CI job that runs the test.").optional(),
    time_limit: z
      .string({ min: 1 })
      .describe(
        "How long a result of the check counts, as a Go duration such as 720h. With none, a result does not expire."
      )
      .optional(),
    statement: z
      .string({ min: 1 })
      .describe(
        "Only for a check in a change request of The Spec: the statement field that request gives the check. Leave it unset otherwise."
      )
      .optional(),
    base: z
      .string({ min: 1 })
      .describe(
        "Only for a check in a change request of The Spec: the version of The Spec the change was written against. Leave it unset otherwise."
      )
      .optional(),
    removes: z
      .boolean()
      .describe(
        "Only for a check in a change request of The Spec: the removes field that request gives the check. Leave it unset otherwise."
      )
      .optional(),
  };
}

export const FIRST_CHECK_PREFIX = "check_";

function firstCheckArguments<E extends SchemaNode<E>>(z: SchemaApi<E>): Record<string, E> {
  return Object.fromEntries(
    Object.entries(checkArguments(z)).map(([name, schema]) => [FIRST_CHECK_PREFIX + name, schema])
  );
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

function lazyToolSpecs<const T extends readonly DispatchToolSpec[]>(
  build: () => T
): readonly T[number][] {
  return lazyList("dispatchToolSpecs", () => byOrderThenName(build()));
}

export {
  API_CALL_RULE,
  ARTIFACT_CONTENT_NAME_RULE,
  ARTIFACT_DOCUMENT_BYTES_ORDER,
  ARTIFACT_OWNER_AND_SOURCE_RULE,
  ARTIFACT_SOURCE_RULE,
  ASK_BLOCK_FORM,
  ASK_BOUND_RULE,
  ASK_OPTIONS_CONTRACT,
  ASK_QUESTION_CONTRACT,
  answerValidation,
  artifactProblem,
  askValidation,
  asOfArgument,
  BLOCK_INDEX_OWED_RULE,
  BOARD_NEIGHBOUR_REFUSAL,
  BODY_BLOCK_RULE,
  CHECK_PROVED_BY_CI,
  CHECK_WRITE_RULES,
  CLI_ASK_QUESTION_BOUND,
  COMMENT_ARGUMENT,
  CONVERSATION_NODE_ANSWER,
  CONVERSATION_SOURCES,
  checkArguments,
  commentValidation,
  componentsArgument,
  configProblem,
  conversationNodeRevision,
  DELIVERY_RANK_INPUT_RULE,
  DOC_EDIT_ANCHOR_PLACEMENT_RULE,
  deleteCountArgument,
  deployProblem,
  deployRepoProblem,
  documentEditValidation,
  documentOwnerValidation,
  FOLLOW_TARGET_RULE,
  firstCheckArguments,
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
  lazyToolSpecs,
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
  READ_MENTIONS_PAGE_LIMIT,
  READ_REFERENCE_DIRECTIONS,
  READ_VIEWS,
  REASONING_WRITE_RULE,
  RELATED_CHECK_RESULT,
  RELEASE_ASK_OPTIONS,
  RESULT_CARRY_REASON,
  RESULT_CARRY_RULE,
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
