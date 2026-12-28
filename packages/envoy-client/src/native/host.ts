import type { RoleMailCopy, RoleRefuseRequest } from "@legion/contracts/envoy-native";

export type RefusalReason = RoleRefuseRequest["reason"];

/** What a host gets of a role: a message, or the word that messages of the role expired or can have
 *  been lost, and when, in milliseconds. */
export type RoleItem =
  | { readonly kind: "copy"; readonly mail: RoleMailCopy }
  | { readonly kind: "gap"; readonly at: number };

/** A host's answer, given once its record is durable. A host never shows an item for which it
 *  answers "not-now", nor a later one of the role before that one has come again. */
export type RoleWord = "handled" | "handled-before" | "not-now" | { readonly never: RefusalReason };

/** What a host is told of a role, once each. `holder` is absent where nobody can say who has it. */
export type HoldNotice =
  | { readonly kind: "held"; readonly epoch: bigint }
  | { readonly kind: "pending" }
  | { readonly kind: "lost"; readonly holder?: string }
  | { readonly kind: "not-allowed" };

/** What a host is told beside that. A role is `silent` once nothing of it had a definite answer for two
 *  minutes, and it `answers` again after that. */
export type RoleNotice =
  | HoldNotice
  | { readonly kind: "newer"; readonly mail: RoleMailCopy }
  | { readonly kind: "silent"; readonly since: number }
  | { readonly kind: "answers" };
