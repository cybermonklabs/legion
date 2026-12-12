import {
  DISPATCH_SIGN_IN_SCOPES,
  type DispatchSignInScope,
} from "@legion/contracts/dispatch-api-constants";

import type { DispatchTokenScope } from "../../api/types";

/** A token scope or a broker consent word, with its checkbox label and authority.
 *  Each caller supplies its own vocabulary; broker consent words are not token scopes. */
export interface DispatchScopeChoice<Id extends string> {
  readonly id: Id;
  readonly label: string;
  readonly allows: string;
}

/** The ten resource choices, in display order. This metadata defines no default grant. */
export const RESOURCE_SCOPE_CHOICES = [
  {
    allows:
      "Read your Inbox, your answers, your replies, your reviews and the credential requests that wait on you, and keep your read marks, pins, snoozes and dismissals.",
    id: "inbox",
    label: "Inbox",
  },
  {
    allows:
      "Answer and decline asks as you, give an ask to another person, reword or follow another session's ask, ask what an ask's words mean, and have an ask reworded.",
    id: "asks",
    label: "Asks",
  },
  {
    allows:
      "Send direct messages and broadcasts to sessions as you, read any session's direct conversations, watch a session's live view, stop a session's turn, and correct and delete your own messages.",
    id: "messages",
    label: "Messages",
  },
  {
    allows:
      "Read a person's page, read and set each project's default assignee, turn off a project's proven sessions, and remove a project's spec source or move it to another branch.",
    id: "people",
    label: "People",
  },
  {
    allows: "Remove another session's subscription to an issue or a document.",
    id: "subscribers",
    label: "Subscriptions",
  },
  {
    allows:
      "Rebuild a document's history, settle or move any proposal, remove a lens, finding, risk or constraint, and remove or retype an answered ask's block.",
    id: "documents",
    label: "Documents",
  },
  {
    allows: "Correct and delete your own comments.",
    id: "comments",
    label: "Comments",
  },
  {
    allows:
      "List your credential grants, machine logins, sign-ins, credential capabilities and personal tokens.",
    id: "credentials",
    label: "Credential lists",
  },
  {
    allows: "Take an issue's claim from a live holder, and release another holder's claim.",
    id: "claims",
    label: "Claims",
  },
  {
    allows: "Retract a check result that another session recorded.",
    id: "results",
    label: "Check results",
  },
] as const satisfies readonly DispatchScopeChoice<DispatchTokenScope>[];

export const APPROVE: DispatchScopeChoice<"approve"> = {
  allows: "Approve documents and decisions, and decide credentials, sign-ins and personal tokens.",
  id: "approve",
  label: "Approve documents and decisions",
};

/** A box sign-in may act on approvals, but its token cannot create or approve credentials. */
export const BOX_SIGN_IN_APPROVE: DispatchScopeChoice<"approve"> = {
  allows:
    "Reviews documents, answers approval asks, settles decision blocks and keeps blocks for you. Revokes your credential grants, machine logins, sign-ins and personal tokens. Creates and approves no credential.",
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

/** What the issue-create grant allows. The consent page names it under the broker's word
 *  `person`, and a Settings token's row names a stored grant of it beside its boxes, which draw
 *  no box for it until INFRA-4117's client stage accepts it as an input. */
export const ISSUE_CREATE_ALLOWS = "Create issues in projects you can access.";

/** The broker's consentable words, separate from the granular Settings token choices.
 *  `person` grants the ten resources and issue creation (`issue-create`), never approve; the
 *  broker takes no consent word of its own for issue creation. Contracts' own key type requires
 *  words for every broker choice. */
const SIGN_IN_SCOPE_CHOICES: Readonly<
  Record<DispatchSignInScope, DispatchScopeChoice<DispatchSignInScope>>
> = {
  p0: SET_P0,
  person: {
    allows: [
      ...RESOURCE_SCOPE_CHOICES.map((scope) => scope.allows),
      ISSUE_CREATE_ALLOWS,
    ].join(" "),
    id: "person",
    label: "Dispatch actions",
  },
};

/** The scopes a Dispatch sign-in may ask a person to approve, in contracts' order
 *  (`DISPATCH_SIGN_IN_SCOPES`, the list the broker and the clients read too), as the consent page
 *  draws them. */
export const DISPATCH_SIGN_IN_CHOICES: readonly DispatchScopeChoice<DispatchSignInScope>[] =
  DISPATCH_SIGN_IN_SCOPES.map((scope) => SIGN_IN_SCOPE_CHOICES[scope]);

/** The choice the consent page draws for `scope`, a word a sign-in asked for, or undefined where
 *  this build knows no such scope: a broker newer than this page may take one, and the page then
 *  shows the word as itself. */
export function signInScopeChoice(
  scope: string
): DispatchScopeChoice<DispatchSignInScope> | undefined {
  return DISPATCH_SIGN_IN_CHOICES.find((choice) => choice.id === scope);
}

/** Whether the consent page starts `scope`, a word a sign-in asked for, ticked: every scope it
 *  draws in its own words but `p0`, which the person ticks for that one sign-in themselves
 *  (dispatch://INFRA-5943/ask/3dfbf22b-74af-4e6d-af17-3bf368aac9fa), so no Approve press gives a
 *  session P0 unasked; and no word this build does not know, which the page draws as itself. */
export function signInScopeStartsTicked(scope: string): boolean {
  return scope !== SET_P0.id && signInScopeChoice(scope) !== undefined;
}

/** `scopes`, the broker words a sign-in asked for or was approved, as a line names them: each
 *  known word by its consent label and an unknown word as itself, so no approved word goes
 *  unnamed; "no scope" where there is none. */
export function signInScopesText(scopes: readonly string[]): string {
  return scopes.map((scope) => signInScopeChoice(scope)?.label ?? scope).join(", ") || "no scope";
}
