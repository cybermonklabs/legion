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
