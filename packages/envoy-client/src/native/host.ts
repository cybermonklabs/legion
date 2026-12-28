import type { Envelope } from "@legion/contracts";
import type { RoleMailCopy, RoleRefuseRequest } from "@legion/contracts/envoy-native";

export type RefusalReason = RoleRefuseRequest["reason"];

export type RoleItem =
  | { readonly kind: "copy"; readonly mail: RoleMailCopy; readonly envelope: Envelope }
  | { readonly kind: "gap"; readonly at: number };

export type RoleWord = "handled" | "handled-before" | "not-now" | { readonly never: RefusalReason };

export type HoldNotice =
  | { readonly kind: "held"; readonly epoch: bigint }
  | { readonly kind: "pending" }
  | { readonly kind: "lost"; readonly holder?: string }
  | { readonly kind: "not-allowed" };

export type RoleNotice =
  | HoldNotice
  | { readonly kind: "newer"; readonly mail: RoleMailCopy; readonly format: number }
  | { readonly kind: "silent"; readonly since: number }
  | { readonly kind: "answers" };

export interface RoleName {
  readonly role: string;
  readonly project: string;
}

export interface RoleGiven {
  readonly role: RoleName;
  readonly item: RoleItem;
  readonly answer: (word: RoleWord) => void;
}

export type SessionNotice =
  | { readonly kind: "presence-silent"; readonly since: number }
  | { readonly kind: "presence-answers" }
  | { readonly kind: "presence-refused"; readonly code: string }
  | { readonly kind: "presence-unfit"; readonly field: string }
  | { readonly kind: "no-rights" };

export interface RoleHost {
  give(given: RoleGiven): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}
