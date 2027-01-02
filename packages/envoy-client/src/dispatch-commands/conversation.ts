import {
  type AcceptSuggestionResponse,
  type Actor,
  type Advised,
  type Artifact,
  type Comment,
  type CommentWriteResponse,
  type CreateCommentInput,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  deliveryCauseText,
  type Message,
  type MessageDelivery,
  type MessageDeliveryMode,
  type WithWriteRecipients,
  writeUnder,
} from "@legion/contracts";
import { actorText } from "../actor-text";
import { textHead } from "../ask-answer";
import { commandLine, commandName } from "../dispatch-command";
import {
  type AsOfRead,
  type DispatchClient,
  DispatchNoRouteError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  writeMayBeStored,
  writeOutcomeUnknown,
} from "../dispatch-http";
import {
  dispatchChildRef,
  dispatchIssueRef,
  issueTopic,
  type Owner,
  parseDispatchRef,
} from "../dispatch-owner";
import { turnWord } from "../stored-words";
import { ToolInputError } from "../tool-input-errors";
import { normalizeUUID } from "../uuid";
import { legionRunsPostedIssue, renderAdvice } from "./advice";
import { movedApprovalLine, resolveReplyToAsk, setAskFollow } from "./asks";
import { replyOwnerProblem } from "./check";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalString,
  optionalStringArray,
  type ResolvedArtifact,
  stringArg,
} from "./context";
import { anchor, readRefOwner, resolveArtifact } from "./document-targets";
import {
  dispatchAnswered,
  dispatchNotFound,
  refusalWithCode,
  refuseMissingOfRef,
  refuseMissingPost,
  throughPostCorrections,
  unsettledWithAccount,
  withAccount,
} from "./failures";
import { refuseUnplacedComment } from "./older-server";
import {
  commentRefOf,
  itemReplyTo,
  messageArgumentId,
  messageArgumentProblem,
  messageInReplyTo,
  type ReplyTarget,
  refOwnerName,
  refuseItemOffRef,
  resolveIdPrefix,
} from "./refs";
import {
  commentOwnerResult,
  followsAsk,
  notSubscribed,
  ownerOfComment,
  resolvedTopic,
  withWriteRecipients,
  writeResultDetails,
} from "./results";
import { orDash } from "./steps";

export async function resolveCommentArgument(
  tool: string,
  reference: string,
  client: DispatchClient
): Promise<{
  readonly id: string;
  readonly document?: Pick<Artifact, "id" | "project" | "slug">;
}> {
  const ref = reference.startsWith("dispatch://") ? parseDispatchRef(reference) : null;
  if (ref === null) return { id: reference };
  let id = reference;
  let document: Pick<Artifact, "id" | "project" | "slug"> | undefined;
  if (ref.owner.kind === "issue") {
    const issueKey = ref.owner.issue;
    id = await resolveIdPrefix(tool, "comment", ref.id, refOwnerName(ref), () =>
      client.getComments(issueKey)
    );
  } else {
    const artifact = (await resolveArtifact(client, ref.owner, ref.artifact, { canonical: true }))
      .artifact;
    document = artifact;
    id = await resolveIdPrefix(tool, "comment", ref.id, refOwnerName(ref), () =>
      client.getArtifactComments(artifact.id)
    );
  }
  const read = await client.getComment(id).catch(async (error: unknown) => {
    throw await refuseMissingOfRef(
      error,
      "comment",
      id,
      ref.owner,
      refOwnerName(ref),
      readRefOwner(client, ref.owner, async () => document)
    );
  });
  await refuseItemOffRef(tool, "comment", ref, reference, read.comment, async () =>
    document === undefined ? "" : document.id
  );
  return { id, ...(document === undefined ? {} : { document }) };
}

export async function resolveMessageArgument(
  tool: string,
  argument: "message" | "ref",
  reference: string,
  client: DispatchClient,
  session: string | undefined,
  read: AsOfRead = {}
): Promise<string> {
  const named = messageArgumentId(reference);
  if (named === undefined) throw new ToolInputError(tool, [messageArgumentProblem(argument)]);
  const ref = named.ref;
  if (ref === undefined) return named.id;
  const issueKey = ref.owner.issue;
  const id = await resolveIdPrefix(tool, "message", named.id, issueKey, async () => {
    const [threads, comments] = await Promise.all([
      client.issueMessages(issueKey, read),
      client.getComments(issueKey, read),
    ]);
    const messages = threads.flatMap((thread) => [thread.message, ...(thread.replies ?? [])]);
    const ids = new Set([...messages, ...comments].map((post) => post.id));
    return Array.from(ids, (post) => ({ id: post }));
  });
  const thread = await client
    .getMessageThread(id, session === "" ? undefined : session, read)
    .catch(async (error: unknown) => {
      throw await refuseMissingOfRef(error, "message", id, ref.owner, issueKey, () =>
        client.getIssue(issueKey, [], read)
      );
    });
  await refuseItemOffRef(
    tool,
    "message",
    ref,
    reference,
    { id, issue_key: thread.message.issue_key },
    async () => ""
  );
  return id;
}

function messageIssueKey(message: { readonly issue_key: string | null }): string {
  if (message.issue_key === null) throw new Error("the corrected message names no issue");
  return message.issue_key;
}

async function onNamedComment<T>(
  { args, client, input }: CommandContext,
  write: (id: string) => Promise<T>
): Promise<{
  readonly answer: T;
  readonly document: Pick<Artifact, "id" | "project" | "slug"> | undefined;
}> {
  const reference = stringArg(args, "comment");
  const { id, document } = await resolveCommentArgument(input.tool, reference, client);
  const answer = await write(id).catch((error: unknown) => {
    throw refuseMissingPost(error, { kind: "comment", id });
  });
  return { answer, document };
}

async function writeOnComment<T extends Pick<Comment, "id" | "issue_key" | "artifact_id">>(
  context: CommandContext,
  write: (id: string) => Promise<T>
): Promise<{
  readonly comment: T;
  readonly label: string;
  readonly details: Record<string, unknown>;
}> {
  const { answer: comment, document } = await onNamedComment(context, write);
  return { comment, ...(await commentOwnerResult(context.client, comment, document)) };
}

async function resolveUnlessDecided(
  client: DispatchClient,
  id: string,
  actor: Actor
): Promise<{ readonly comment: Comment; readonly decision?: "accepted" | "rejected" }> {
  try {
    return { comment: await client.resolveComment(id, actor) };
  } catch (error) {
    if (!dispatchAnswered(error, 409) || error.code !== "ALREADY_ACTIONED") throw error;
    const { comment } = await client.getComment(id);
    if (!comment.resolved || comment.suggestion == null) throw error;
    return { comment, decision: comment.suggestion.accepted === true ? "accepted" : "rejected" };
  }
}

export async function resolveCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const {
    answer: { comment, decision },
    document,
  } = await onNamedComment(context, (id) => resolveUnlessDecided(client, id, actor));
  const { label, details } = await commentOwnerResult(client, comment, document);
  if (decision === undefined) {
    return withWriteRecipients(
      { text: `Resolved comment ${comment.id} on ${label}.`, details },
      comment
    );
  }
  const by = comment.resolved_by == null ? "" : ` by ${actorText(comment.resolved_by)}`;
  const at = comment.resolved_at == null ? "" : ` at ${comment.resolved_at}`;
  const text = `Comment ${comment.id} on ${label} was already resolved${by}${at}: its suggestion was ${decision}.`;
  return withWriteRecipients(
    { text, details },
    { write_recipients: { known: true, items: [], event_ids: [] } }
  );
}

export async function reopenCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.reopenComment(id, actor)
  );
  return withWriteRecipients(
    { text: `Reopened comment ${comment.id} on ${label}.`, details },
    comment
  );
}

function acceptedText(suggestion: string, lost: boolean | null | undefined): string {
  if (lost === null) {
    return `The ${suggestion} is accepted, and its thread is resolved. Dispatch did not confirm that the document holds the accepted text: read the document again.`;
  }
  const text = `Accepted ${suggestion}: its replacement is in the document, as a new version, and its thread is resolved.`;
  return lost === true
    ? `${text} A change made at the same time has already taken the accepted text out of the live document: read it again.`
    : text;
}

function acceptedSentenceLine({ lost, sentence }: AcceptSuggestionResponse): string | undefined {
  if (typeof sentence !== "string") {
    return "Dispatch's answer does not say how the sentence reads now, or which version is from before. Read the document.";
  }
  if (lost === true) return undefined;
  return sentence === ""
    ? "The accept removed the whole sentence."
    : `The sentence now reads: "${sentence}"`;
}

function versionBeforeLine({
  before_version: before,
}: AcceptSuggestionResponse): string | undefined {
  if (!before) return undefined;
  return before.exact
    ? `Version ${before.number} holds the text from before.`
    : `Version ${before.number} is the last one from before the accept. No version holds the exact text from before, because an edit came in at the same moment or a save failed.`;
}

export async function acceptSuggestionCommand(
  context: CommandContext
): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.acceptSuggestion(id, actor)
  );
  const closing = versionBeforeLine(comment);
  return withWriteRecipients(
    {
      text: [
        acceptedText(`suggestion ${comment.id} on ${label}`, comment.lost),
        acceptedSentenceLine(comment),
        closing,
      ]
        .filter((line) => line !== undefined)
        .join("\n"),
      ...(closing === undefined ? {} : { closing }),
      details,
    },
    comment
  );
}

export async function rejectSuggestionCommand(
  context: CommandContext
): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.rejectSuggestion(id, actor)
  );
  return withWriteRecipients(
    {
      text: `Rejected suggestion ${comment.id} on ${label}: it is out of the document, and its thread is resolved.`,
      details,
    },
    comment
  );
}

async function threadCommentId(
  tool: string,
  reference: string,
  client: DispatchClient
): Promise<string> {
  if (reference.startsWith("dispatch://")) {
    return (await resolveCommentArgument(tool, reference, client)).id;
  }
  const whole = normalizeUUID(reference);
  if (whole !== undefined) return whole;
  const read = await client.getComment(reference).catch((error: unknown) => {
    throw refuseMissingPost(error, { kind: "comment", id: reference });
  });
  return read.comment.id;
}

async function setFollow(context: CommandContext, follow: boolean): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession: sessionId } = context;
  if (!sessionId) {
    throw new Error(`host session id is required for dispatch ${commandName(input.tool)}`);
  }
  const reference = optionalString(args, "comment");
  if (reference === undefined) return setAskFollow(context, sessionId, follow);
  const id = await threadCommentId(input.tool, reference, client);
  const missing = (error: unknown): never => {
    throw refuseMissingPost(error, { kind: "comment", id });
  };
  if (!follow) {
    const answer = await client.unfollowCommentThread(id, sessionId, actor).catch(missing);
    return withWriteRecipients(
      {
        text: `Left the thread of comment ${id}: its replies no longer reach you; a reply that mentions you still does, the agent that holds the issue's claim still gets every reply (dispatch claim --release ends that for later replies), and so does an agent the issue is routed to.`,
        details: { comment: id },
      },
      answer
    );
  }
  const answer = await client.followCommentThread(id, sessionId, actor).catch(missing);
  return withWriteRecipients(
    {
      text: `Following the thread of comment ${id}: its replies reach you directly.`,
      details: { comment: id },
    },
    answer
  );
}

export function followCommand(context: CommandContext): Promise<DispatchToolResult> {
  return setFollow(context, true);
}

export function unfollowCommand(context: CommandContext): Promise<DispatchToolResult> {
  return setFollow(context, false);
}

export async function followersCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, input, issue } = context;
  const reference = optionalString(args, "comment");
  if (reference === undefined) {
    const key = await client.resolveIssue(issue());
    const subscribers = await client.listIssueSubscribers(key);
    return {
      text: [
        `${key}: ${subscribers.length} subscribers`,
        ...subscribers.map(
          (subscriber) =>
            `${subscriber.session_id} ${orDash(subscriber.state)} ${orDash(subscriber.title)}` +
            (subscriber.unsubscribe_requested === true ? " (unsubscribe requested)" : "")
        ),
      ].join("\n"),
      details: { issue: key, subscribers },
    };
  }
  const id = await threadCommentId(input.tool, reference, client);
  const { followers } = await client.listCommentThreadFollowers(id);
  return {
    text: [
      `Thread of comment ${id}: ${followers.length} followers`,
      ...followers.map(
        (follower) => `${follower.session_id} ${follower.how} ${orDash(follower.title)}`
      ),
    ].join("\n"),
    details: { comment: id, followers },
  };
}

export async function editCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, configUrl } = context;
  const reference = stringArg(args, "comment");
  const { id, document } = await resolveCommentArgument(input.tool, reference, client);
  const comment = await throughPostCorrections(
    configUrl,
    client.editComment(id, { body: stringArg(args, "body"), actor }),
    { kind: "comment", id }
  );
  const { label, details } = await commentOwnerResult(client, comment, document);
  return withWriteRecipients(
    { text: `Edited comment ${comment.id} on ${label}.`, details },
    comment
  );
}

const DELETED_MESSAGE_READS =
  "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
  "reply written before the delete keep the preview of it they carried.";
const DELETED_COMMENT_READS =
  "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
  "reply written before the delete keep the preview of it they carried, and the document's " +
  "events written before the delete keep the name an accepted suggestion gave its version.";

async function throughDelete<T>(
  context: CommandContext,
  call: Promise<T>,
  post: { readonly kind: "comment" | "message"; readonly id: string }
): Promise<T> {
  try {
    return await throughPostCorrections(context.configUrl, call, post);
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "DELETE_CONTENDED") {
      throw refusalWithCode(
        error,
        `${post.kind} ${post.id} stands: run the same dispatch delete-${post.kind} command again`
      );
    }
    throw error;
  }
}

export async function deleteCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input } = context;
  const reference = stringArg(args, "comment");
  const { id, document } = await resolveCommentArgument(input.tool, reference, client);
  const comment = await throughDelete(context, client.deleteComment(id, actor), {
    kind: "comment",
    id,
  });
  const { label, details } = await commentOwnerResult(client, comment, document);
  return withWriteRecipients(
    {
      text: `Deleted comment ${comment.id} on ${label}. ${DELETED_COMMENT_READS}`,
      details,
    },
    comment
  );
}

export async function editMessageCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, configUrl, hostSession } = context;
  const id = await resolveMessageArgument(
    input.tool,
    "message",
    stringArg(args, "message"),
    client,
    hostSession
  );
  const message = await throughPostCorrections(
    configUrl,
    client.editMessage(id, { body: stringArg(args, "body"), actor }),
    { kind: "message", id }
  );
  const issue = messageIssueKey(message);
  return withWriteRecipients(
    {
      text: `Edited message ${message.id} on ${issue}.`,
      details: { issue, message: message.id },
    },
    message
  );
}

export async function deleteMessageCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession } = context;
  const id = await resolveMessageArgument(
    input.tool,
    "message",
    stringArg(args, "message"),
    client,
    hostSession
  );
  const message = await throughDelete(context, client.deleteMessage(id, actor), {
    kind: "message",
    id,
  });
  const issue = messageIssueKey(message);
  return withWriteRecipients(
    {
      text: `Deleted message ${message.id} on ${issue}. ${DELETED_MESSAGE_READS}`,
      details: { issue, message: message.id },
    },
    message
  );
}

export async function commentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, owner } = context;
  const session = optionalString(args, "session");
  if (session !== undefined) return directPostCommand(context, session);
  const replyTo = optionalString(args, "reply_to");
  const named = owner === null && replyTo !== undefined ? normalizeUUID(replyTo) : undefined;
  if (named === undefined) {
    const place = context.documentOwner();
    const artifact = optionalString(args, "artifact");
    return ownedComment(
      context,
      place,
      place.kind === "project" || artifact !== undefined
        ? await context.resolveDocument(place, artifact)
        : undefined
    );
  }
  const parent = await replyParent(context, named);
  switch (parent.kind) {
    case "owned":
      return ownedComment(context, parent.owner, parent.document);
    case "direct":
      return directReplyCommand(context, named, parent.attempt);
    case "no-comment":
      return definitionAnswerCommand(context, named, parent.refusal);
  }
}

function sameButForLineEnds(stored: string, sent: string): boolean {
  const lines = (text: string): string => text.replace(/\r\n?/g, "\n");
  return lines(stored) === lines(sent);
}

function commentConversationReadBack(commentId: string): string {
  return `${commandLine("dispatch_read", { comment: commentId })} reads the conversation back.`;
}

function answerFailure(error: unknown, readBack: string): unknown {
  if (error instanceof DispatchWriteLandedError) {
    error.message = `${error.message} ${readBack}`;
    return error;
  }
  return writeMayBeStored(error) ? withAccount(error, `to look first: ${readBack}`) : error;
}

function mentionsAndDelivery(
  args: CommandContext["args"]
): Pick<CreateCommentInput, "mentions" | "delivery"> {
  const mentions = optionalStringArray(args, "mentions");
  return {
    ...(mentions === undefined ? {} : { mentions: mentions.map((target) => ({ target })) }),
    ...defined("delivery", optionalString(args, "delivery")),
  };
}

async function directPostCommand(
  context: CommandContext,
  session: string
): Promise<DispatchToolResult> {
  const { args, client, postWithPictures } = context;
  const replyTo = itemReplyTo(args, "reply_to");
  const body = await postWithPictures(stringArg(args, "body"), `agent/${session}`, (upload) =>
    client.agentArtifact(session, upload)
  );
  const post = await client.agentComment(session, {
    body,
    ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
    ...(replyTo?.block === undefined ? {} : { reply_to_block: replyTo.block }),
    ...mentionsAndDelivery(args),
  });
  const attempt = post.deliveries?.at(-1);
  const readBack = commentConversationReadBack(post.reply_to ?? post.id);
  return withWriteRecipients(
    {
      text: `Posted comment ${post.id} to the agent of session ${session}; ${arrivalText(attempt, "post")}. ${readBack}`,
      details: {
        session,
        comment: post.id,
        ...(attempt === undefined ? {} : { delivery: attempt.state }),
        ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
      },
    },
    post
  );
}

type ReplyParent =
  | { readonly kind: "owned"; readonly owner: Owner; readonly document?: ResolvedArtifact }
  | { readonly kind: "direct"; readonly attempt: number }
  | { readonly kind: "no-comment"; readonly refusal: unknown };

type Delivered = Pick<MessageDelivery, "attempt"> &
  Partial<Pick<MessageDelivery, "accepted_as" | "withdrawn_at">> & {
    readonly session_id?: string | null;
  };

function newestAttemptThatReached(
  deliveries: readonly Delivered[] | null | undefined,
  session: string | undefined
): number {
  const reached = (deliveries ?? []).filter(
    (delivery) => Boolean(delivery.session_id) && delivery.withdrawn_at == null
  );
  const own = reached.filter((delivery) => delivery.session_id === session);
  const accepted = own.filter((delivery) => delivery.accepted_as === "user_turn");
  const answerable = [accepted, own].find((attempts) => attempts.length > 0) ?? reached;
  return Math.max(1, ...answerable.map((delivery) => delivery.attempt));
}

const isHiddenThread = (error: unknown): boolean =>
  (dispatchAnswered(error, 403) && error.code === "THREAD_FORBIDDEN") ||
  (dispatchAnswered(error, 400) && error.code === "SESSION_REQUIRED");

async function messageAttempt(
  { client, hostSession }: CommandContext,
  id: string
): Promise<number> {
  try {
    const { message, replies } = await client.getMessageThread(id, hostSession || undefined);
    const named = [message, ...(replies ?? [])].find((post) => post.id === id);
    return newestAttemptThatReached(named?.deliveries, hostSession);
  } catch (error) {
    if (isHiddenThread(error) || dispatchNotFound(error, "message")) return 1;
    throw error;
  }
}

async function replyParent(context: CommandContext, id: string): Promise<ReplyParent> {
  const { client, hostSession } = context;
  let parent: Comment;
  try {
    parent = (await client.getComment(id, {}, undefined, hostSession || undefined)).comment;
  } catch (error) {
    if (isHiddenThread(error)) return { kind: "direct", attempt: 1 };
    const refusal = refuseMissingPost(error, { kind: "comment", id });
    if (hostSession && dispatchNotFound(error, "comment")) return { kind: "no-comment", refusal };
    throw refusal;
  }
  const holder = await ownerOfComment(client, parent);
  switch (holder.kind) {
    case "issue":
      return { kind: "owned", owner: holder };
    case "document": {
      const owner: Owner = { kind: "project", project: holder.artifact.project };
      return { kind: "owned", owner, document: { owner, artifact: holder.artifact } };
    }
    case "direct":
      return { kind: "direct", attempt: newestAttemptThatReached(parent.deliveries, hostSession) };
  }
}

const ANSWERS_FOR_ITS_SESSION =
  "dispatch comment --reply-to answers a direct post only for the agent it was sent to";

function replyResult(
  reply: { readonly id: string; readonly body: string; readonly duplicate?: boolean | undefined },
  sent: {
    readonly kind: "comment" | "message";
    readonly details: Readonly<Record<string, string>>;
    readonly to: string;
    readonly body: string;
    readonly follows: string | undefined;
    readonly readBack: string;
  }
): DispatchToolResult {
  const { kind, details, to, body, follows, readBack } = sent;
  if (!sameButForLineEnds(reply.body, body)) {
    const [answered, next] = kind === "comment" ? ["Comment", "post"] : ["Message", "message"];
    return withWriteRecipients(
      {
        text:
          `${answered} ${to} was already answered by ${kind} ${reply.id}; Dispatch kept that reply and ` +
          `posted nothing. Wait for their next ${next} rather than answering this one again.`,
        details: { ...details, posted: false },
      },
      reply
    );
  }
  if (reply.duplicate === true) {
    return withWriteRecipients(
      {
        text:
          `Dispatch already has this exact text in the conversation (${kind} ${reply.id}); ` +
          "nothing new was posted. Send different text if you have more to say.",
        details: { ...details, posted: false, duplicate: true },
      },
      reply
    );
  }
  const threaded =
    follows === undefined ? "" : `, a follow-up threaded under your reply ${follows}`;
  return withWriteRecipients(
    {
      text: `Replied to ${kind} ${to} with ${kind} ${reply.id}${threaded}. ${readBack}`,
      details: { ...details, posted: true, ...(follows === undefined ? {} : { follows }) },
    },
    reply
  );
}

function argumentsAnAnswerDrops(args: CommandContext["args"]): string[] {
  return [
    ...((optionalStringArray(args, "mentions") ?? []).length > 0 ? ["mentions"] : []),
    ...(optionalString(args, "delivery") === undefined ? [] : ["delivery"]),
  ];
}

async function definitionAnswerCommand(
  { args, client, actor, pictures, hostSession }: CommandContext,
  id: string,
  noComment: unknown
): Promise<DispatchToolResult> {
  if (argumentsAnAnswerDrops(args).length > 0 || pictures.length > 0) throw noComment;
  const body = stringArg(args, "body");
  const kept = await client
    .directReply(id, { body, attempt: 1, actor }, { followUp: true })
    .catch((error: unknown) => {
      if (dispatchAnswered(error, 404) && !(error instanceof DispatchNoRouteError)) throw noComment;
      if (dispatchAnswered(error, 403) && error.code === "REPLY_FORBIDDEN") {
        throw refusalWithCode(error, `this call runs as session ${hostSession}`);
      }
      const repeat =
        "run the same command with the same text again: a definition keeps one answer, and Dispatch gives a repeat the answer it kept";
      if (error instanceof DispatchWriteLandedError) {
        error.message = `${error.outcome}: no read shows the answer that a definition keeps, so ${repeat}.`;
        throw error;
      }
      const again = `no read shows whether the definition holds this answer, so ${repeat}`;
      if (error instanceof DispatchWriteUnsettledError) throw unsettledWithAccount(error, again);
      throw writeOutcomeUnknown(error) ? withAccount(error, again) : error;
    });
  const posted = sameButForLineEnds(kept.body, body);
  return {
    text: posted
      ? `Answered the side question of definition ${id}. The answer is kept with the definition, not in a conversation.`
      : `Definition ${id} already holds another answer to its side question; Dispatch kept that one and stored nothing.`,
    details: { definition: id, posted },
  };
}

async function directReplyCommand(
  context: CommandContext,
  id: string,
  attempt: number
): Promise<DispatchToolResult> {
  const { args, client, actor, input, postWithPictures, hostSession } = context;
  if (!hostSession) {
    throw new Error(`${ANSWERS_FOR_ITS_SESSION}, and this call names no session`);
  }
  const dropped = argumentsAnAnswerDrops(args);
  if (dropped.length > 0) {
    throw new ToolInputError(
      input.tool,
      dropped.map(
        (name) =>
          `comment ${id} is a direct post, whose answer reaches its own conversation alone, so ${name} would be dropped: answer it without ${name}, and reach another party with a comment on an issue`
      )
    );
  }
  const body = await postWithPictures(stringArg(args, "body"), `agent/${hostSession}`, (upload) =>
    client.agentArtifact(hostSession, upload)
  );
  const reply = await client
    .directReply(id, { body, attempt, actor }, { followUp: true })
    .catch((error: unknown) => {
      throw dispatchAnswered(error, 403) && error.code === "REPLY_FORBIDDEN"
        ? refusalWithCode(
            error,
            `${ANSWERS_FOR_ITS_SESSION}, and this call runs as session ${hostSession}`
          )
        : answerFailure(error, commentConversationReadBack(id));
    });
  return replyResult(reply, {
    kind: "comment",
    details: { comment: reply.id, reply_to: id },
    to: id,
    body,
    follows: reply.answers == null || reply.answers === id ? undefined : reply.answers,
    readBack: commentConversationReadBack(reply.reply_to ?? id),
  });
}

async function refuseReplyOffOwner(
  { args, client, input }: CommandContext,
  owner: Owner,
  resolved: ResolvedArtifact | undefined
): Promise<void> {
  const document = commentRefOf(optionalString(args, "reply_to") ?? "")?.artifact;
  const sameDocument =
    owner.kind !== "project" ||
    document === undefined ||
    document === optionalString(args, "artifact") ||
    (await resolveArtifact(client, owner, document, { canonical: true })).artifact.id ===
      resolved?.artifact.id;
  const problem = replyOwnerProblem(input.args, owner, sameDocument);
  if (problem !== undefined) throw new ToolInputError(input.tool, [problem]);
}

async function replyToComment(
  { args, client, input }: CommandContext,
  issue: () => string,
  resolved: ResolvedArtifact | undefined
): Promise<ReplyTarget | undefined> {
  const target = itemReplyTo(args, "reply_to");
  if (target === undefined) return undefined;
  const { id } = target;
  const [name, list] =
    resolved?.owner.kind === "project"
      ? [resolvedTopic(resolved).label, () => client.getArtifactComments(resolved.artifact.id)]
      : [issue(), () => client.getComments(issue())];
  const whole = await resolveIdPrefix(input.tool, "comment", id, name, list, {
    refusal: (matched) =>
      matched.length === 0
        ? `reply_to ${id} names no comment on ${name}. The start of an id is looked up there alone: name the comment's own issue or document, or give its whole id.`
        : `reply_to ${id} names ${matched.length} comments on ${name}: ${matched.map(commentChoice).join(", ")}. Write more of the id.`,
  });
  return { ...target, id: whole };
}

function commentChoice({ id, author, body, deleted_at: deletedAt }: Comment): string {
  return `${id} (${actorText(author)}: ${deletedAt == null ? textHead(body) : "deleted"})`;
}

async function ownedComment(
  context: CommandContext,
  owner: Owner,
  resolved: ResolvedArtifact | undefined
): Promise<DispatchToolResult> {
  const { args, client, actor, input, writePictures } = context;
  const issue = (): string => {
    if (owner.kind !== "issue") throw new Error("issue is required");
    return owner.issue;
  };
  const anchored = resolved ? anchor(resolved.artifact, args) : undefined;
  await refuseReplyOffOwner(context, owner, resolved);
  const replyTo = await replyToComment(context, issue, resolved);
  const replyToAskTarget = itemReplyTo(args, "reply_to_ask");
  const replyToAsk =
    replyToAskTarget === undefined
      ? undefined
      : await resolveReplyToAsk(input.tool, client, owner, resolved, replyToAskTarget.id);
  const replyToBlock = replyTo?.block ?? replyToAskTarget?.block;
  const requestedTurn = optionalString(args, "turn") as CreateCommentInput["turn"];
  const under = optionalString(args, "under");
  const after = optionalString(args, "after");
  const respondsTo = optionalString(args, "responds_to");
  const body = await writePictures(owner, stringArg(args, "body"));
  const commentInput: CreateCommentInput = {
    body,
    ...(anchored === undefined ? {} : { anchor: anchored }),
    ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
    ...(replyToBlock === undefined ? {} : { reply_to_block: replyToBlock }),
    ...(replyToAsk === undefined ? {} : { ask_id: replyToAsk }),
    ...(requestedTurn === undefined ? {} : { turn: requestedTurn }),
    ...mentionsAndDelivery(args),
    ...(after === undefined ? {} : { after }),
    ...(respondsTo === undefined ? {} : { responds_to: respondsTo }),
    actor,
  };
  let comment: Advised<CommentWriteResponse>;
  if (under !== undefined) {
    const written = await writeUnder(
      {
        comment: (key, placed) => client.comment(key, { ...commentInput, ...placed }),
        message: (key, reply) =>
          client.message(key, { ...reply, actor }).catch((error: unknown) => {
            throw answerFailure(error, conversationReadBack(reply.in_reply_to ?? under));
          }),
      },
      issue(),
      under,
      body
    );
    if (written.kind === "message") {
      return issueMessageResult(context, issue(), written.message, written.inReplyTo);
    }
    comment = written.comment;
  } else {
    comment = await (resolved?.owner.kind === "project"
      ? client.artifactComment(resolved.artifact.id, commentInput)
      : client.comment(issue(), commentInput)
    ).catch((error: unknown) => {
      throw replyTo === undefined
        ? error
        : answerFailure(error, commentConversationReadBack(replyTo.id));
    });
  }
  refuseUnplacedComment(comment, under, respondsTo);
  const commentOwner = resolved === undefined ? issueTopic(issue()) : resolvedTopic(resolved);
  const commentDetails =
    resolved === undefined
      ? { issue: comment.issue_key, comment: comment.id }
      : writeResultDetails(resolved, { comment: comment.id });
  const askReplied = replyToAsk ?? comment.ask_id ?? undefined;
  const isAskReply = askReplied !== undefined;
  const adviceLines = renderAdvice(input.tool, commentOwner.label, comment.advice, {
    isAskReply,
    replyToOwnAsk:
      askReplied !== undefined &&
      (comment.advice?.your_open_asks?.some((ask) => ask.id === askReplied) ?? false),
    legionRunsIssue: await legionRunsPostedIssue(
      client,
      input.tool,
      comment.issue_key,
      comment.advice,
      isAskReply
    ),
  });
  if (askReplied !== undefined) {
    const askState =
      comment.ask_waiting_on === undefined
        ? ""
        : `; ask now waiting on ${turnWord(comment.ask_waiting_on)}`;
    const moved =
      requestedTurn !== "agent" && comment.ask_waiting_on === "agent"
        ? await movedApprovalLine(client, askReplied)
        : undefined;
    return withWriteRecipients(
      {
        text: [
          `Replied on ask ${askReplied} (comment ${comment.id}${askState}). ${await followsAsk(commentOwner, input.subscriptions)}`,
          ...(moved === undefined ? [] : [moved]),
          ...adviceLines,
        ].join("\n"),
        details: {
          ...commentDetails,
          ask: askReplied,
          follows: { ask: askReplied },
          ...(comment.ask_waiting_on === undefined
            ? {}
            : { ask_waiting_on: comment.ask_waiting_on }),
          ...(comment.advice === undefined ? {} : { advice: comment.advice }),
        },
      },
      comment
    );
  }
  return withWriteRecipients(
    {
      text: [
        `Posted comment ${comment.id}${comment.under === undefined ? "" : ` under ${comment.under}`}${await notSubscribed(commentOwner, input.subscriptions)}`,
        ...joinedThreadLines(comment),
        ...adviceLines,
      ].join("\n"),
      details: {
        ...commentDetails,
        ...(comment.under === undefined ? {} : { under: comment.under }),
        ...(comment.advice === undefined ? {} : { advice: comment.advice }),
      },
    },
    comment
  );
}

function joinedThreadLines({
  joined_thread: thread,
}: Pick<CommentWriteResponse, "joined_thread">): string[] {
  if (thread === undefined) return [];
  return [
    `You now follow this thread: a person's replies in it reach you directly; ${commandLine("dispatch_unfollow", { comment: thread })} leaves it.`,
  ];
}

export async function suggestCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, documentOwner, resolveDocument, issue } = context;
  const resolved = await resolveDocument(documentOwner(), stringArg(args, "artifact"));
  const anchored = anchor(resolved.artifact, args);
  if (anchored === undefined) throw new Error("quote is required");
  const body = optionalString(args, "body");
  const suggestionInput = {
    ...(body === undefined ? {} : { body }),
    anchor: anchored,
    replace_with: stringArg(args, "replace_with"),
    actor,
  };
  const comment =
    resolved.owner.kind === "project"
      ? await client.artifactSuggest(resolved.artifact.id, suggestionInput)
      : await client.suggest(issue(), suggestionInput);
  return withWriteRecipients(
    {
      text: [
        `Posted suggestion ${comment.id}${await notSubscribed(resolvedTopic(resolved), input.subscriptions)}`,
        ...joinedThreadLines(comment),
      ].join("\n"),
      details: writeResultDetails(resolved, { comment: comment.id }),
    },
    comment
  );
}

function conversationReadBack(messageId: string): string {
  return `${commandLine("dispatch_read", { message: messageId })} reads the conversation back.`;
}

export async function messageCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, owner, pictures, postWithPictures, issue, hostSession } = context;
  const target = messageInReplyTo(args);
  const inReplyTo = target?.id;
  const written = stringArg(args, "body");
  if (owner === null && inReplyTo !== undefined) {
    const attempt = await messageAttempt(context, inReplyTo);
    let body = written;
    if (pictures.length > 0) {
      if (!hostSession) {
        throw new Error("host session id is required to send pictures in a direct-message reply");
      }
      body = await postWithPictures(written, `agent/${hostSession}`, (upload) =>
        client.agentArtifact(hostSession, upload)
      );
    }
    const reply = await client
      .messageReply(inReplyTo, { body, attempt, actor }, { followUp: true })
      .catch((error: unknown) => {
        throw answerFailure(error, conversationReadBack(inReplyTo));
      });
    const parent = reply.in_reply_to ?? undefined;
    return replyResult(reply, {
      kind: "message",
      details: { message: reply.id, in_reply_to: inReplyTo },
      to: inReplyTo,
      body,
      follows: parent === inReplyTo ? undefined : parent,
      readBack: conversationReadBack(inReplyTo),
    });
  }
  const issueKey = issue();
  const body = await postWithPictures(written, issueKey, (upload) =>
    client.artifact(issueKey, upload)
  );
  const message = await client
    .message(issueKey, {
      body,
      ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
      ...(target?.block === undefined ? {} : { in_reply_to_block: target.block }),
      actor,
    })
    .catch((error: unknown) => {
      throw inReplyTo === undefined ? error : answerFailure(error, conversationReadBack(inReplyTo));
    });
  return issueMessageResult(context, issueKey, message);
}

async function issueMessageResult(
  context: CommandContext,
  issueKey: string,
  message: WithWriteRecipients<Advised<Message>>,
  repliedTo?: string
): Promise<DispatchToolResult> {
  const { client, input } = context;
  const messageRef = dispatchChildRef(dispatchIssueRef(issueKey), "message", message.id);
  const adviceLines = renderAdvice(input.tool, issueKey, message.advice, {
    legionRunsIssue: await legionRunsPostedIssue(client, input.tool, issueKey, message.advice),
  });
  const head =
    repliedTo === undefined
      ? `Posted message ${message.id} (${messageRef})`
      : `Replied to message ${repliedTo} with message ${message.id} (${messageRef})`;
  return withWriteRecipients(
    {
      text: [
        `${head}${await notSubscribed(issueTopic(issueKey), input.subscriptions)}`,
        ...adviceLines,
      ].join("\n"),
      details: {
        issue: issueKey,
        message: message.id,
        ...(repliedTo === undefined ? {} : { in_reply_to: repliedTo }),
        ...(message.advice === undefined ? {} : { advice: message.advice }),
      },
    },
    message
  );
}

function arrivalText(
  attempt:
    | {
        readonly state: string;
        readonly error?: string | null | undefined;
        readonly delivery: string;
      }
    | undefined,
  post: "message" | "post" = "message"
): string {
  if (attempt === undefined) return "Dispatch recorded no delivery attempt for it";
  if (attempt.state === "failed") {
    return `its delivery failed: ${deliveryCauseText(attempt.error ?? "the listener gave no reason")}`;
  }
  if (attempt.state === "pending") return "its delivery is still on its way";
  if (attempt.state === "queued") {
    return `that agent is stopped, so its delivery is queued: it gets the ${post} if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`;
  }
  return `it reached that agent as ${attempt.delivery}`;
}

export async function sendToAgentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const session = stringArg(args, "session");
  const inReplyTo = optionalString(args, "in_reply_to");
  const message = await client.agentMessage(session, {
    body: stringArg(args, "body"),
    delivery: stringArg(args, "delivery") as MessageDeliveryMode,
    ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
  });
  const attempt = message.deliveries?.at(-1);
  const readBack = conversationReadBack(message.id);
  const arrival = arrivalText(attempt);
  return withWriteRecipients(
    {
      text: `Sent message ${message.id} to the agent of session ${session}; ${arrival}. ${readBack}`,
      details: {
        session,
        message: message.id,
        ...(attempt === undefined ? {} : { delivery: attempt.state }),
        ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
      },
    },
    message
  );
}
