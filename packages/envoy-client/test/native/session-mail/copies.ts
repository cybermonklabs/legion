import type { Message } from "./types";

export function contentOf(message: Message) {
  return {
    first_at: message.first_at,
    origin_project: message.project,
    origin_subject: message.origin_subject,
    publication_digest: message.id,
    publisher: message.publisher,
    mention_dedupe_keys: new Map<string, string>(),
    body: message.body,
  };
}
