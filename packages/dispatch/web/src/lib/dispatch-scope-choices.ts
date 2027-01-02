import type { DispatchTokenScope } from "@legion/contracts";
import {
  DISPATCH_SIGN_IN_SCOPES,
  type DispatchSignInScope,
} from "@legion/contracts/dispatch-api-constants";

export interface DispatchScopeChoice<Id extends DispatchTokenScope> {
  readonly id: Id;
  readonly label: string;
  readonly allows: string;
}

export const ACT_AS_YOU: DispatchScopeChoice<"person"> = {
  allows: "Reads and writes as you: issues, comments, asks, artifacts and messages.",
  id: "person",
  label: "Act as you",
};

export const APPROVE: DispatchScopeChoice<"approve"> = {
  allows:
    "Reviews documents, answers approvals and agrees with decisions for you, and approves the credentials agents ask you for.",
  id: "approve",
  label: "Approve and control credentials",
};

export const BOX_SIGN_IN_APPROVE: DispatchScopeChoice<"approve"> = {
  allows:
    "Reviews documents, answers approval asks, accepts decisions and agrees with them for you. Revokes your credential grants, machine logins, sign-ins and personal tokens. Creates and approves no credential.",
  id: "approve",
  label: "Approve as you",
};

export const READ_ONLY: DispatchScopeChoice<"read"> = {
  allows: "Only reads: Dispatch refuses it every write, whatever else it holds.",
  id: "read",
  label: "Read only",
};

export const SET_P0: DispatchScopeChoice<"p0"> = {
  allows: "Makes work P0: sets P0, or moves, clears or files work under a P0 issue.",
  id: "p0",
  label: "Set P0",
};

export const CHANGE_SETTINGS: DispatchScopeChoice<"settings"> = {
  allows: "Changes Dispatch settings.",
  id: "settings",
  label: "Change settings",
};

export const ISSUE_CREATE: DispatchScopeChoice<"issue-create"> = {
  allows:
    "Creates Dispatch issues within your existing project access, without acting as you on other routes.",
  id: "issue-create",
  label: "Create issues",
};

const SIGN_IN_SCOPE_CHOICES: Readonly<
  Record<DispatchSignInScope, DispatchScopeChoice<DispatchSignInScope>>
> = { "issue-create": ISSUE_CREATE, p0: SET_P0, person: ACT_AS_YOU };

export const DISPATCH_SIGN_IN_CHOICES: readonly DispatchScopeChoice<DispatchSignInScope>[] =
  DISPATCH_SIGN_IN_SCOPES.map((scope) => SIGN_IN_SCOPE_CHOICES[scope]);

export function signInScopeChoice(
  scope: string
): DispatchScopeChoice<DispatchSignInScope> | undefined {
  return DISPATCH_SIGN_IN_CHOICES.find((choice) => choice.id === scope);
}

export function signInScopeStartsTicked(scope: string): boolean {
  return scope !== SET_P0.id && signInScopeChoice(scope) !== undefined;
}

export function signInScopesText(scopes: readonly string[]): string {
  return scopes.map((scope) => signInScopeChoice(scope)?.label ?? scope).join(", ") || "no scope";
}
