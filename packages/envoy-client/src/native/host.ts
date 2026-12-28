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

export interface RoleName {
  readonly role: string;
  readonly project: string;
}

/** One call of the host. */
export interface RoleGiven {
  readonly role: RoleName;
  readonly item: RoleItem;
  /** How many "not-now"s of the role the library had taken in when it started this call. A host that
   *  was given back a higher number answers "not-now", since the library started the call before it
   *  knew. */
  readonly number: number;
  /** Takes the answer in at once, and gives that number back as it is then. Only the first answer to
   *  a call counts. */
  readonly answer: (word: RoleWord) => number;
}

/** What a host is told of its session. */
export type SessionNotice =
  /** No heartbeat was confirmed for two minutes. The roles stay as they are. */
  | { readonly kind: "presence-silent"; readonly since: number }
  | { readonly kind: "presence-answers" }
  /** The service refused a heartbeat as wrong. The next one goes all the same. */
  | { readonly kind: "presence-refused"; readonly code: string };

export interface RoleHost {
  /** Gives one item of a role. The calls of one role start in stored order, and at most 16 of them are
   *  open. A call that throws counts as "not-now". */
  give(given: RoleGiven): void;
  /** Says one word at the moment at which the library knows it, also beside open calls. */
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}
