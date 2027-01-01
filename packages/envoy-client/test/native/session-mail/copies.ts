import {
  type CanonicalScope,
  encodeSessionLiveCopy,
  type NativeHeaders,
  type SessionMailCopy,
} from "@legion/contracts/envoy-native";
import type { Entry, Message } from "./types";

export function maySee(copy: SessionMailCopy, scope: CanonicalScope): boolean {
  return (
    copy.kind === "project_removed" ||
    scope.scope === "all" ||
    !("origin_project" in copy) ||
    copy.origin_project === "" ||
    scope.projects.includes(copy.origin_project)
  );
}

export function contentOf(message: Message) {
  return {
    first_at: message.first_at,
    origin_project: message.project,
    origin_subject: message.origin_subject,
    publication_digest: message.id,
    publisher: message.publisher,
    mention_dedupe_keys: new Map(message.mentions.map((session) => [session, message.id])),
    body: message.body,
  };
}

export function wireOf(
  mailbox_id: string,
  session: string,
  entry: Entry
): { readonly headers: NativeHeaders; readonly body: string } {
  if (entry.type === "gap")
    return {
      headers: [
        ["Envoy-Mailbox-Id", mailbox_id],
        ["Envoy-Mailbox-Before", entry.before.toString()],
        ["Envoy-Log-Id", entry.log_id],
        ["Envoy-Log-Seq", entry.log_seq.toString()],
        ["Envoy-List-Seq", entry.list_seq.toString()],
        ["Envoy-Kind", "gap"],
      ],
      body: "{}",
    };
  const { copy, message } = entry;
  const name = {
    session,
    before: copy.before ?? 0n,
    log_id: copy.log_id,
    log_seq: copy.log_seq,
    list_seq: copy.list_seq ?? 1n,
    message_id: copy.message_id,
  };
  if (message.kind === "project_removed")
    return encodeSessionLiveCopy(mailbox_id, {
      ...name,
      kind: "project_removed",
      first_at: message.first_at,
      origin_project: message.project,
    });
  const encoded = encodeSessionLiveCopy(mailbox_id, {
    ...name,
    ...contentOf(message),
    kind: message.kind === "too_large" ? "too_large" : "message",
  });
  return {
    headers: encoded.headers.map(([key, value]) => [
      key,
      key === "Envoy-Kind" ? message.kind : value,
    ]),
    body: message.isDamaged ? "{" : encoded.body,
  };
}
