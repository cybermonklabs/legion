import type { Artifact, Comment } from "@legion/contracts/dispatch-api";
import type { Ask } from "@legion/contracts/dispatch-api-asks";
import type { DispatchClient } from "../dispatch-http";
import { documentLabel, documentTopicOf, issueTopic, type OwnerTopic } from "../dispatch-owner";
import { ownerSubscribeLine } from "../dispatch-subscribe";
import { type WriteRecipientRow, writeRecipientsRow } from "../dispatch-write-rows";
import { printableLine } from "../runner-log";
import type { DispatchToolResult, ExecuteDispatchToolInput, ResolvedArtifact } from "./context";

export function documentTopic(artifact: Artifact): OwnerTopic {
  return documentTopicOf(artifact.project, artifact.slug);
}

export function resolvedTopic(resolved: ResolvedArtifact): OwnerTopic {
  if (resolved.owner.kind === "project") return documentTopic(resolved.artifact);
  if (resolved.issue === undefined) throw new Error("issue document is missing its issue");
  return issueTopic(resolved.issue.key);
}

/**
 * What a write says when the session follows none of `owner`'s events: ` (not subscribed to …)`,
 * with the `envoy_subscribe` line that would. Empty when one of the session's subscriptions covers
 * the owner, and when they could not be read (`subscriptions` unset or answering null), since
 * nothing then says what the session receives.
 */
export async function notSubscribed(
  owner: OwnerTopic,
  subscriptions: ExecuteDispatchToolInput["subscriptions"]
): Promise<string> {
  if (ownerSubscribeLine(owner, await subscriptions?.()) === null) return "";
  return ` (not subscribed to ${owner.label}; envoy_subscribe ${owner.topic} for every event on it)`;
}

/** What an ask write says the session follows, with the line that subscribes it to every event on
 *  `owner` when no subscription of its covers the owner (`ownerSubscribeLine`). */
export async function followsAsk(
  owner: OwnerTopic,
  subscriptions: ExecuteDispatchToolInput["subscriptions"]
): Promise<string> {
  const subscribe = ownerSubscribeLine(owner, await subscriptions?.());
  return `You follow this ask: its answer and replies reach you directly.${subscribe === null ? "" : ` ${subscribe}`}`;
}
export function documentResultDetails(artifact: Artifact): Record<string, unknown> {
  return {
    project: artifact.project,
    artifact: artifact.id,
    document: documentLabel(artifact.project, artifact.slug),
  };
}

export function writeResultDetails(
  resolved: ResolvedArtifact,
  fields: Record<string, unknown>
): Record<string, unknown> {
  if (resolved.owner.kind === "project") {
    return { ...documentResultDetails(resolved.artifact), ...fields };
  }
  if (resolved.issue === undefined) throw new Error("issue document is missing its issue");
  return { issue: resolved.issue.key, ...fields };
}

/** Owner and ask ids for a result about one ask; no claim about following. */
export async function askOwnerDetails(
  client: DispatchClient,
  ask: Pick<Ask, "id" | "issue_key" | "artifact_id">,
  artifact?: Artifact
) {
  if (ask.issue_key !== null) {
    return { issue: ask.issue_key, ask: ask.id };
  }
  if (ask.artifact_id === undefined || ask.artifact_id === null) {
    throw new Error("document ask is missing its artifact ID");
  }
  const owner = artifact ?? (await client.getArtifact(ask.artifact_id));
  return { ...documentResultDetails(owner), ask: ask.id };
}

/** Owner label and details for a result about one comment; the artifact is fetched when not supplied. */
export async function commentOwnerResult(
  client: DispatchClient,
  comment: Pick<Comment, "id" | "issue_key" | "artifact_id">,
  artifact?: Artifact
): Promise<{ readonly label: string; readonly details: Record<string, unknown> }> {
  if (comment.issue_key !== null) {
    return { label: comment.issue_key, details: { issue: comment.issue_key, comment: comment.id } };
  }
  if (comment.artifact_id === undefined || comment.artifact_id === null) {
    throw new Error("document comment is missing its artifact ID");
  }
  const owner = artifact ?? (await client.getArtifact(comment.artifact_id));
  return {
    label: documentLabel(owner.project, owner.slug),
    details: { ...documentResultDetails(owner), comment: comment.id },
  };
}

/**
 * Details for a write that made the calling session a follower of the ask (opened it,
 * requested approval through it, followed it): `follows.ask` tells the host to say so once.
 * Editing or resolving an ask records no follower, so those results use askOwnerDetails.
 */
export async function followedAskDetails(
  client: DispatchClient,
  ask: Pick<Ask, "id" | "issue_key" | "artifact_id">,
  artifact?: Artifact
) {
  return { ...(await askOwnerDetails(client, ask, artifact)), follows: { ask: ask.id } };
}

function mergeRecipientAttempts(
  existing: WriteRecipientRow["attempts"],
  incoming: WriteRecipientRow["attempts"]
) {
  const attempts = existing ?? [];
  for (const next of incoming ?? []) {
    const index = attempts.findIndex(
      (prior) =>
        prior.item_id === next.item_id &&
        prior.target === next.target &&
        prior.attempt === next.attempt
    );
    if (index < 0) attempts.push(next);
    else attempts[index] = next;
  }
  return attempts;
}

/** Append only audience information this server actually answered. Missing means an older
 *  server, never nobody. A failed resolution stays unknown even if its partial list is empty. */
export function withWriteRecipients(
  result: DispatchToolResult,
  response: unknown,
  options: { readonly additional?: readonly unknown[]; readonly json?: boolean } = {}
): DispatchToolResult {
  let present = false;
  let known = true;
  const items = new Map<string, WriteRecipientRow>();
  const eventIds = new Set<number>();
  for (const answer of [response, ...(options.additional ?? [])]) {
    if (
      typeof answer !== "object" ||
      answer === null ||
      !("write_recipients" in answer) ||
      answer.write_recipients === undefined
    ) {
      known = false;
      continue;
    }
    present = true;
    const parsed = writeRecipientsRow.safeParse(answer.write_recipients);
    if (!parsed.success) {
      known = false;
      continue;
    }
    known &&= parsed.data.known;
    for (const id of parsed.data.event_ids) eventIds.add(id);
    for (const item of parsed.data.items) {
      if (
        item.kind === "role" &&
        (item.attempts ?? []).some((attempt) => attempt.session_id === undefined && !attempt.kept)
      )
        known = false;
      const key = `${item.kind}:${item.id}`;
      const previous = items.get(key);
      if (
        previous !== undefined &&
        item.kind === "role" &&
        item.state !== "skipped" &&
        item.session_id !== undefined &&
        previous.session_id !== item.session_id
      ) {
        const sessionKey = `session:${item.session_id}`;
        if (!items.has(sessionKey))
          items.set(sessionKey, { kind: "session", id: item.session_id, state: item.state });
      }
      items.set(
        key,
        previous === undefined
          ? item
          : {
              ...previous,
              attempts: mergeRecipientAttempts(previous.attempts, item.attempts),
            }
      );
    }
  }
  if (!present) return result;
  const audience = [...items.values()];
  const holders = new Map<string, WriteRecipientRow>();
  for (const item of audience) {
    if (item.kind !== "role" || item.state === "skipped") continue;
    if (item.session_id !== undefined) holders.set(item.session_id, item);
    for (const attempt of item.attempts ?? []) {
      if (attempt.session_id !== undefined) holders.set(attempt.session_id, item);
    }
  }
  for (const item of audience) {
    const role = item.kind === "session" ? holders.get(item.id) : undefined;
    if (role === undefined) continue;
    role.attempts = mergeRecipientAttempts(role.attempts, item.attempts);
    if (role.state === "attempted" && (item.state === "routed" || item.state === "subscribed"))
      role.state = item.state;
  }
  const recipients = {
    known,
    items: audience.filter((item) => item.kind !== "session" || !holders.has(item.id)),
    event_ids: [...eventIds],
  };
  const names = recipients.items.map((item) => {
    const facts = [
      item.state === "will_keep" ? "no holder; Envoy keeps for the next holder" : item.state,
    ];
    if (item.kind === "role" && item.session_id !== undefined)
      facts.unshift(`holder session:${item.session_id}`);
    for (const attempt of item.attempts ?? []) {
      facts.push(
        `${attempt.target} attempt ${attempt.attempt}: ${attempt.state}, ${attempt.delivery}` +
          (attempt.session_id === undefined ? "" : `, session:${attempt.session_id}`) +
          (attempt.kept ? ", kept" : "")
      );
    }
    return `${item.kind}:${item.id} (${facts.join(", ")})`;
  });
  const line = !known
    ? `Recipients: unknown${names.length === 0 ? "." : `; known recipients: ${names.join("; ")}.`}`
    : names.length === 0
      ? "Recipients: nobody."
      : `Recipients: ${names.join("; ")}.`;
  return {
    ...result,
    text: options.json === true ? result.text : `${result.text}\n${printableLine(line)}`,
    details: { ...result.details, write_recipients: recipients },
  };
}
