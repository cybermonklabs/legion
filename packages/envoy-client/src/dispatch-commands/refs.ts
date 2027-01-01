import { isIdPrefix } from "@legion/contracts";
import { commandLine, commandName } from "../dispatch-command";
import {
  dispatchChildRef,
  dispatchDocumentRef,
  dispatchIssueRef,
  type ItemKind,
  type Owner,
  type ParsedDispatchRef,
  parseDispatchRef,
} from "../dispatch-owner";
import { ToolInputError } from "../tool-input-errors";
import { optionalString, stringArg, type ToolArguments } from "./context";

const canonicalUUIDPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const compactUUIDPattern = /^[0-9a-f]{32}$/i;

export function normalizeUUID(value: string): string | undefined {
  let compact = value;
  if (value.slice(0, 9).toLowerCase() === "urn:uuid:") {
    compact = value.slice(9);
  } else if (value.length === 38 && value.startsWith("{") && value.endsWith("}")) {
    compact = value.slice(1, -1);
  }
  if (canonicalUUIDPattern.test(compact)) compact = compact.replaceAll("-", "");
  if (!compactUUIDPattern.test(compact)) return undefined;
  return `${compact.slice(0, 8)}-${compact.slice(8, 12)}-${compact.slice(12, 16)}-${compact.slice(16, 20)}-${compact.slice(20)}`.toLowerCase();
}

export const askIdProblem = "ask must be a bare ask id or a dispatch://.../ask/<id> reference";
export const answerAskIdProblem =
  "ask must be a whole ask id (uuid) or a dispatch://.../ask/<uuid> reference that holds the whole id: an answer names the one ask it answers";
export const commentIdProblem =
  "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - " +
  "or a dispatch://.../comment/<id> reference";
export const messageIdProblem =
  "in_reply_to must be a full message id (uuid), a dispatch://KEY/message/<id> reference, or a block of one (dispatch://KEY/message/<id>#b-<block id>)";

export function askIdOf(ask: string): string {
  return ask.startsWith("dispatch://") ? (parseDispatchRef(ask)?.id ?? ask) : ask;
}

export function askId(args: ToolArguments): string {
  return askIdOf(stringArg(args, "ask"));
}

export function messageIdOf(value: string): string | undefined {
  const id = value.startsWith("dispatch://")
    ? (() => {
        const reference = parseDispatchRef(value);
        return reference?.kind === "message" ? reference.id : undefined;
      })()
    : value;
  return id === undefined ? undefined : normalizeUUID(id);
}

export const messageArgumentProblem = (argument: "message" | "ref"): string =>
  `${argument} must be a full message id (uuid) or a dispatch://KEY/message/<id> reference`;

export type IssueMessageRef = ParsedDispatchRef & {
  readonly owner: Extract<Owner, { kind: "issue" }>;
};

export function messageArgumentId(
  value: string
): { readonly id: string; readonly ref?: IssueMessageRef } | undefined {
  if (!value.startsWith("dispatch://")) {
    const bare = normalizeUUID(value);
    return bare === undefined ? undefined : { id: bare };
  }
  const ref = parseDispatchRef(value);
  if (ref?.kind !== "message") return undefined;
  const full = normalizeUUID(ref.id);
  const owner = ref.owner;
  if (owner.kind !== "issue") return full === undefined ? undefined : { id: full };
  if (full === undefined && !isIdPrefix(ref.id)) return undefined;
  return { id: full ?? ref.id, ref: { ...ref, owner } };
}

type ItemBlockRef = ParsedDispatchRef & {
  readonly item: NonNullable<ParsedDispatchRef["item"]>;
  readonly block: string;
};

function itemBlockOf(value: string): ItemBlockRef | undefined {
  const ref = parseDispatchRef(value);
  return ref?.item === undefined || ref.block === undefined
    ? undefined
    : { ...ref, item: ref.item, block: ref.block };
}

export function commentRefOf(value: string): ParsedDispatchRef | undefined {
  const ref = parseDispatchRef(value);
  return ref !== null && (ref.item?.kind ?? ref.kind) === "comment" ? ref : undefined;
}

export function refTarget(ref: ParsedDispatchRef, kind: "ask" | "comment", id: string): string {
  const ownerRef =
    ref.owner.kind === "issue"
      ? dispatchIssueRef(ref.owner.issue)
      : dispatchDocumentRef(ref.owner.project, `${ref.artifact}`);
  return dispatchChildRef(ownerRef, kind, id);
}
function article(kind: string): string {
  return kind === "ask" ? "an ask" : `a ${kind}`;
}

export function replyBlockProblem(
  field: "reply_to" | "in_reply_to" | "reply_to_ask",
  kind: ItemKind,
  value: string
): string | undefined {
<<<<<<< branch
  if (!value.startsWith("dispatch://")) return undefined;
  if (field === "in_reply_to" && !/^dispatch:\/\/[^#]*#b-/.test(value)) return undefined;
||||||| below both
  if (!/^dispatch:\/\/[^#]*#b-/.test(value)) return undefined;
  const form = `dispatch://KEY/${kind}/<id>#b-<block id>`;
=======
  if (!value.startsWith("dispatch://") || !value.includes("#b-")) return undefined;
  const form = `dispatch://KEY/${kind}/<id>#b-<block id>`;
>>>>>>> main
  const ref = parseDispatchRef(value);
  if (ref?.kind === kind) return undefined;
  const form = `dispatch://KEY/${kind}/<id>#b-<block id>`;
  if (ref?.kind !== "block") {
    return `${field} ${value} names no block; a block of ${article(kind)} reads ${form}`;
  }
  const other = ref.item?.kind;
  if (other !== kind) {
    const answer =
      other === "comment"
        ? `; answer it with ${commandLine("dispatch_comment", { reply_to: value })}`
        : other === "message"
          ? `; answer it with ${commandLine("dispatch_message", { in_reply_to: value })}`
          : other === "ask"
            ? `; answer it with ${commandLine("dispatch_comment", { reply_to_ask: value })}`
            : "";
    const named = other === undefined ? "a document" : article(other);
    const answers =
      kind === "ask"
        ? "reply_to_ask answers a part of the ask it names"
        : `${article(kind)} reply answers a block of ${article(kind)}`;
    return `${field} ${value} names a block of ${named}, but ${answers} (${form})${answer}`;
  }
  if (ref.pin !== undefined) {
    return `${field} ${value} names revision ${ref.pin} of the block, but a reply answers the block whatever its text becomes: drop @v${ref.pin}`;
  }
  return undefined;
}

export function replyToProblem(value: string): string | undefined {
  if (/^dispatch:\/\/[^#]*#b-/.test(value)) return replyBlockProblem("reply_to", "comment", value);
  if (!value.startsWith("dispatch://") || commentRefOf(value) !== undefined) return undefined;
  return (
    itemRefProblem(value) ??
    "reply_to must be a comment id (a whole uuid, or a unique start of at least 8 hex characters), " +
      "a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> reference, " +
      "or a block of one (#b-<block id>); reply_to_ask replies under an ask"
  );
}

export function refOwnerName(ref: ParsedDispatchRef): string {
  return ref.owner.kind === "issue"
    ? ref.owner.issue
    : `${ref.owner.project}/${ref.artifact ?? ref.id}`;
}

interface RefItem {
  readonly id: string;
  readonly issue_key: string | null;
  readonly artifact_id?: string | null | undefined;
  readonly anchor?: { readonly artifact_id: string } | null | undefined;
  readonly block_artifact?: { readonly id: string } | undefined;
  readonly approval?: { readonly artifact_id: string } | undefined;
}

export async function refuseItemOffRef(
  tool: string,
  kind: "ask" | "comment" | "message",
  ref: ParsedDispatchRef,
  refText: string,
  item: RefItem,
  documentId: () => Promise<string>
): Promise<void> {
  if (ref.owner.kind === "issue") {
    if (item.issue_key === ref.owner.issue) return;
  } else if (item.issue_key === null) {
    const id = await documentId();
    if (
      [
        item.artifact_id,
        item.anchor?.artifact_id,
        item.block_artifact?.id,
        item.approval?.artifact_id,
      ].includes(id)
    )
      return;
  }
  const where =
    item.issue_key === null
      ? kind === "message"
        ? "no issue: it is a message of a direct conversation"
        : "another document"
      : `${item.issue_key}; name it dispatch://${item.issue_key}/${kind}/${item.id}`;
  throw new ToolInputError(tool, [
    `${refText} names ${kind} ${item.id} on ${refOwnerName(ref)}, but it is on ${where}`,
  ]);
}

export interface PrefixCandidates<Item> {
  readonly refusal: (matched: readonly Item[], candidates: readonly Item[]) => string;
}

export async function resolveIdPrefix<Item extends { readonly id: string }>(
  tool: string,
  kind: "ask" | "comment" | "message",
  id: string,
  ownerName: string,
  list: () => Promise<readonly Item[]>,
  candidates?: PrefixCandidates<Item>
): Promise<string> {
  const fullID = normalizeUUID(id);
  if (fullID !== undefined) return fullID;
  const digits = id.replaceAll("-", "");
  if (!isIdPrefix(id) || digits.length < 8) {
    throw new ToolInputError(tool, [
      `${kind} id ${id} must be a full uuid or a prefix of at least 8 hex characters`,
    ]);
  }
  const hyphenated = digits
    .replace(/^(.{8})(.{0,4})(.{0,4})(.{0,4})/, "$1-$2-$3-$4-")
    .replace(/-+$/, "");
  if (!`${hyphenated}-`.startsWith(id)) {
    throw new ToolInputError(tool, [
      `${kind} id ${id} must have the hyphens of a uuid in their places: write ${hyphenated}`,
    ]);
  }
  const prefix = id.toLowerCase();
  const all = await list();
  const matches = all.filter((item) => item.id.toLowerCase().startsWith(prefix));
  if (matches.length === 1 && matches[0] !== undefined) return matches[0].id;
  if (candidates !== undefined) {
    throw new ToolInputError(tool, [candidates.refusal(matches, all)], { aboutAFlag: false });
  }
  throw new ToolInputError(tool, [
    matches.length === 0
      ? `${kind} id ${id} matches none of the ${kind}s on ${ownerName}; use the full id`
      : `${kind} id ${id} matches ${matches.length} ${kind}s on ${ownerName}; use the full id`,
  ]);
}
export interface ReplyTarget {
  readonly id: string;
  readonly block?: string;
}

export function messageInReplyTo(args: ToolArguments): ReplyTarget | undefined {
  const inReplyTo = optionalString(args, "in_reply_to");
  if (inReplyTo === undefined) return undefined;
  const block = itemBlockOf(inReplyTo);
  if (block !== undefined && block.item.kind !== "message") return undefined;
  const id = messageIdOf(block?.item.id ?? inReplyTo);
  return id === undefined
    ? undefined
    : { id, ...(block === undefined ? {} : { block: block.block }) };
}

export function itemReplyTo(
  args: ToolArguments,
  field: "reply_to" | "reply_to_ask"
): (ReplyTarget & { readonly ref?: ParsedDispatchRef }) | undefined {
  const replyTo = optionalString(args, field);
  if (replyTo === undefined) return undefined;
  const ref =
    field === "reply_to" ? commentRefOf(replyTo) : (parseDispatchRef(replyTo) ?? undefined);
  if (ref === undefined) return { id: replyTo };
  if (ref.item !== undefined && ref.block !== undefined) {
    return { id: ref.item.id, block: ref.block, ref };
  }
  return { id: ref.id, ref };
}
export function innerRefProblem(
  tool: string,
  ref: ParsedDispatchRef,
  refText: string
): string | undefined {
  if (
    ref.kind !== "ask" &&
    ref.kind !== "comment" &&
    ref.kind !== "message" &&
    ref.kind !== "log" &&
    ref.kind !== "children" &&
    ref.kind !== "comments" &&
    ref.kind !== "tab" &&
    ref.kind !== "block"
  ) {
    return undefined;
  }
  if (tool === "dispatch_read" || tool === "dispatch_ask") return undefined;
  const owner = refOwnerName(ref);
  const itemKind = ref.item?.kind ?? ref.kind;
  const documentArgument =
    ref.kind === "block" && ref.item === undefined && tool !== "dispatch_comment"
      ? ` and artifact ${ref.id}`
      : tool === "dispatch_suggest" || (ref.kind === "tab" && tool !== "dispatch_comment")
        ? " and artifact <the document's slug>"
        : "";
  const ownerArguments =
    ref.owner.kind === "issue"
      ? `issue ${ref.owner.issue}${documentArgument}`
      : `project ${ref.owner.project} and artifact ${ref.artifact}`;
  const partRef = ref.pin === undefined ? refText : refText.slice(0, -`@v${ref.pin}`.length);
  const fix =
    tool === "dispatch_comment" && itemKind === "ask"
      ? `reply under it with reply_to_ask ${ref.item === undefined ? ref.id : partRef} and ${ownerArguments}`
      : tool === "dispatch_comment" && itemKind === "comment"
        ? `reply in its thread with reply_to ${ref.id} and ${ownerArguments}`
        : `read it with dispatch read, or name ${owner} with ${ownerArguments}`;
  const item =
    ref.kind === "ask"
      ? "an ask"
      : ref.kind === "log"
        ? "the event log"
        : ref.kind === "children"
          ? "the children"
          : ref.kind === "comments"
            ? "the comments"
            : ref.kind === "tab"
              ? `the ${ref.id} tab`
              : ref.kind === "block"
                ? `block ${ref.block}${ref.item === undefined ? "" : ` of ${article(ref.item.kind)}`}`
                : `a ${ref.kind}`;
  return `ref ${refText} names ${item} on ${owner}; dispatch ${commandName(tool)} would act on ${owner} and drop the ${ref.kind}: ${fix}`;
}

const documentItemPattern =
  /^dispatch:\/\/([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)\/artifact\/[^/@]+(?:@v\d+)?\/(ask|comment)\/([^/]+)$/;
const versionedProjectItemPattern =
  /^dispatch:\/\/([A-Z][A-Z0-9]{1,9})\/artifact\/([^/@]+)@v\d+\/(ask|comment)\/([^/]+)$/;

export function itemRefProblem(value: string): string | undefined {
  const throughDocument = value.match(documentItemPattern);
  if (throughDocument !== null) {
    const [, issue, kind, id] = throughDocument;
    return `${value} names ${kind === "ask" ? "an ask" : "a comment"} through its document, which Dispatch does not address; name it dispatch://${issue}/${kind}/${id}`;
  }
  const versioned = value.match(versionedProjectItemPattern);
  if (versioned !== null) {
    const [, project, slug, kind, id] = versioned;
    const item = kind === "ask" ? "an ask" : "a comment";
    return `${value} names ${item} at a document version, which ${item} does not have; name it dispatch://${project}/artifact/${slug}/${kind}/${id}`;
  }
  return undefined;
}
