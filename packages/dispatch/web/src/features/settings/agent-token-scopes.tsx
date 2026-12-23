import {
  DISPATCH_TOKEN_SCOPES,
  isExplicitOnlyScope,
} from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { DispatchTokenScope } from "../../api/types";
import { Pill } from "../../components/Pill";
import { checkboxAccent } from "../../theme/classes";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import {
  ACT_AS_YOU,
  APPROVE,
  CHANGE_SETTINGS,
  type DispatchScopeChoice,
  ISSUE_CREATE,
  READ_ONLY,
  SET_P0,
} from "./dispatch-scope-choices";

/** The words a token that writes can hold: the writable subset of `DISPATCH_TOKEN_SCOPES`. */
export type WritingTokenScope = Exclude<DispatchTokenScope, "read">;
export const WRITING_TOKEN_SCOPES: readonly WritingTokenScope[] = DISPATCH_TOKEN_SCOPES.filter(
  (scope): scope is WritingTokenScope => scope !== "read"
);

/** The scopes a token that writes can hold, in the order its Edit dialog shows them. The ids are
 *  the writable subset of `DISPATCH_TOKEN_SCOPES`, so the dialog cannot offer a scope the server
 *  does not mint, and it offers no Read only: no token that writes becomes read only (the server
 *  refuses it, 400 TOKEN_SCOPES_INPUT), since a person makes a new token for that. */
export const WRITING_SCOPES: readonly DispatchScopeChoice<WritingTokenScope>[] = [
  ACT_AS_YOU,
  APPROVE,
  SET_P0,
  CHANGE_SETTINGS,
  ISSUE_CREATE,
];

/** Every word the New token dialog offers, in the order it shows them (`DISPATCH_TOKEN_SCOPES`). */
export const MINT_SCOPES: readonly DispatchScopeChoice<DispatchTokenScope>[] = [
  ...WRITING_SCOPES,
  READ_ONLY,
];

/** `offered` with each explicit-only scope (Set P0, Change settings, Create issues) drawn only
 *  once whoami says the caller holds it (`callerScopes`): an older server cannot grant a scope it
 *  does not name, and a credential gives no scope it does not hold itself. Held scopes stay in
 *  the whole set `scopesAfterChoice` sends. */
export function offeredScopes<Id extends DispatchTokenScope>(
  offered: readonly DispatchScopeChoice<Id>[],
  callerScopes: readonly string[] | undefined
): readonly DispatchScopeChoice<Id>[] {
  return offered.filter(
    ({ id }) => !isExplicitOnlyScope(id) || callerScopes?.includes(id) === true
  );
}

/** What the New token dialog starts and resets to, matching Dispatch's default mint: the writing
 *  token scopes without the ones a maker must name (`DISPATCH_EXPLICIT_ONLY_SCOPES`). */
export const NEW_TOKEN_SCOPES: readonly DispatchTokenScope[] = WRITING_TOKEN_SCOPES.filter(
  (scope) => !isExplicitOnlyScope(scope)
);

/** The words a token holds, `p0` and `read` among them. The route table carries them as plain
 *  strings; `DISPATCH_TOKEN_SCOPES` is the closed list each is one of, so a word this build does
 *  not know is left out rather than drawn as a box nobody can clear, and a token whose list came
 *  back absent holds none. A lost mint is replaced by a token holding this set, so a read-only
 *  token's replacement is read only too. */
export function heldScopes(scopes: readonly string[] | null): DispatchTokenScope[] {
  return DISPATCH_TOKEN_SCOPES.filter((known) => scopes?.includes(known) ?? false);
}

/** The whole set after one box is ticked or cleared: the words `offered` draws, in its order, and
 *  after them each word of `held` it does not draw, kept as it is. Until whoami names an
 *  explicit-only scope (`p0`, `settings` or `issue-create`), the Edit dialog hides that box but
 *  keeps the scope when another box changes. Ticking Approve ticks Act as you; clearing Act as you
 *  clears Approve but leaves the independent Set P0, Change settings and Create issues scopes.
 *  Read only excludes Approve, Set P0, Change settings and Create issues in both directions. The
 *  server refuses every such pair (400 TOKEN_SCOPES_INPUT). No box is disabled for these rules:
 *  each press is taken, and the others follow it. */
function scopesAfterChoice<Id extends DispatchTokenScope>(
  offered: readonly DispatchScopeChoice<Id>[],
  held: readonly Id[],
  scope: Id,
  ticked: boolean
): Id[] {
  const next = new Set<DispatchTokenScope>(held);
  if (ticked) {
    next.add(scope);
    if (scope === "approve") {
      next.add("person");
      next.delete("read");
    }
    if (scope === "p0" || scope === "settings" || scope === "issue-create") next.delete("read");
    if (scope === "read") {
      next.delete("approve");
      next.delete("p0");
      next.delete("settings");
      next.delete("issue-create");
    }
  } else {
    next.delete(scope);
    if (scope === "person") next.delete("approve");
  }
  const drawn = offered.filter((each) => next.has(each.id)).map((each) => each.id);
  const kept = held.filter((each) => next.has(each) && !offered.some(({ id }) => id === each));
  return [...drawn, ...kept];
}

/** The scope boxes `offered`, each with the line saying what it allows, for the Edit and New
 *  token dialogs. `subject` is the token they belong to, so the boxes of one token are told from
 *  another's by name. `disabled` is for boxes that cannot apply now: the New token dialog's while
 *  its mint is out. `held` is for the Edit dialog's boxes while the change its Save sent is out:
 *  `aria-disabled`, never disabled, so a box the reader presses keeps the focus, and the press
 *  changes none of the boxes, which keep showing the set Save sent. A held box is dimmed, as the
 *  browser paints a disabled one. */
export function TokenScopeChoices<Id extends DispatchTokenScope>({
  chosen,
  disabled = false,
  held = false,
  offered,
  onChoose,
  subject,
}: {
  chosen: readonly Id[];
  disabled?: boolean;
  held?: boolean;
  offered: readonly DispatchScopeChoice<Id>[];
  onChoose: (scopes: Id[]) => void;
  subject: string;
}): ReactNode {
  return (
    <div className="space-y-2">
      {offered.map((scope) => (
        <div key={scope.id}>
          <label
            className={`flex items-center gap-2 text-sm font-medium ${textSecondaryOnSurface}`}
          >
            <input
              aria-disabled={held || undefined}
              aria-label={`${scope.label} (${subject})`}
              checked={chosen.includes(scope.id)}
              className={`size-4 shrink-0 rounded aria-disabled:opacity-50 ${checkboxAccent}`}
              disabled={disabled}
              onChange={(event) => {
                // Held, a press changes nothing: the box, controlled, keeps the set Save sent.
                if (held) return;
                onChoose(scopesAfterChoice(offered, chosen, scope.id, event.target.checked));
              }}
              type="checkbox"
            />
            {scope.label}
          </label>
          <p className={`pl-6 text-xs ${textMutedOnSurface}`}>{scope.allows}</p>
        </div>
      ))}
    </div>
  );
}

/** A read-only token's scopes, shown as words with no box, in its Edit dialog and in the dialog
 *  an ended token's name opens: no token changes to or from read only, a read-only token's
 *  scopes never change, and an ended token's no longer matter, so a person makes a new token
 *  instead. */
export function ReadOnlyScopes({
  held,
  subject,
}: {
  held: readonly DispatchTokenScope[];
  subject: string;
}): ReactNode {
  return (
    <ul aria-label={`What ${subject} may do`} className="space-y-1">
      {MINT_SCOPES.filter((scope) => held.includes(scope.id)).map((scope) => (
        <li className={`text-sm font-medium ${textSecondaryOnSurface}`} key={scope.id}>
          {scope.label}
        </li>
      ))}
    </ul>
  );
}

/** Each scope as the token list names it: a short label, with no description, which the dialogs
 *  give. Keyed by the contract's own type, so a scope contracts adds fails the build until it
 *  has its label here. */
const SCOPE_LABELS: Readonly<Record<DispatchTokenScope, string>> = {
  approve: "Approve",
  "issue-create": ISSUE_CREATE.label,
  p0: SET_P0.label,
  person: ACT_AS_YOU.label,
  read: READ_ONLY.label,
  settings: CHANGE_SETTINGS.label,
};

/** The scopes `held` as the token list shows them: one short label each, in the contract's order,
 *  or "No scope" for a token that holds none. `subject` names the list. The padded labels stand on
 *  one line. `tight` leaves the pills' horizontal padding to the gaps between them, for a card
 *  whose line does not hold the padded pills beside the token prefix (`useTightLine`), and wraps
 *  the labels that still do not fit onto a further line, so no set of scopes widens the page. */
export function ScopeLabels({
  held,
  subject,
  tight = false,
}: {
  held: readonly DispatchTokenScope[];
  subject: string;
  tight?: boolean;
}): ReactNode {
  if (held.length === 0) {
    return <span className={`text-xs ${textMutedOnSurface}`}>No scope</span>;
  }
  return (
    <ul
      aria-label={`Scopes of ${subject}`}
      className={tight ? "flex min-w-0 overflow-hidden gap-1" : "flex shrink-0 gap-1"}
    >
      {held.map((scope) => (
        <li className="flex" key={scope}>
          <Pill className={tight ? "px-0!" : undefined}>{SCOPE_LABELS[scope]}</Pill>
        </li>
      ))}
    </ul>
  );
}
