import type { SessionCopyName, SessionMailCopy } from "@legion/contracts/envoy-native";

export type Kind = "message" | "too_large" | "newer_format" | "unreadable";

export function copyOf(kind: Kind, name: SessionCopyName): SessionMailCopy {
  if (kind === "newer_format") return { ...name, kind, word: "later" };
  if (kind === "unreadable") return { ...name, kind, word: "message", fault: "body" };
  return {
    ...name,
    kind,
    first_at: 0,
    publication_digest: "",
    publisher: "",
    mention_dedupe_keys: new Map(),
    origin_subject: "",
    origin_project: "",
    body: "",
  };
}
