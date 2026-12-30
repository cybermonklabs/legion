import type { CanonicalScope, SessionMailCopy } from "@legion/contracts/envoy-native";
import type { Message } from "./types";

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
    mention_dedupe_keys: new Map<string, string>(),
    body: message.body,
  };
}
