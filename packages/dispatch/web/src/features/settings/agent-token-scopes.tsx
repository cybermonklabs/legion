import { DISPATCH_TOKEN_SCOPES } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { DispatchTokenScope } from "../../api/types";
import { Pill } from "../../components/Pill";
import { checkboxAccent } from "../../theme/classes";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import {
  ACT_AS_YOU,
  APPROVE,
  type DispatchScopeChoice,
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
];

/** Every word the New token dialog offers, in the order it shows them (`DISPATCH_TOKEN_SCOPES`). */
export const MINT_SCOPES: readonly DispatchScopeChoice<DispatchTokenScope>[] = [
  ACT_AS_YOU,
  APPROVE,
  SET_P0,
  READ_ONLY,
];

/** `offered` without Set P0: what the Edit and New token dialogs offer until Dispatch says the
 *  person at the browser holds `p0` (`offersP0` in `AgentTokensSection`). A build before p0 knows
 *  no such word, and a credential gives no scope it does not hold itself, so a box drawn before
 *  then would be a refusal waiting to happen. */
function withoutSetP0<Id extends DispatchTokenScope>(
  offered: readonly DispatchScopeChoice<Id>[]
): readonly DispatchScopeChoice<Id>[] {
  return offered.filter(({ id }) => id !== "p0");
}

export const WRITING_SCOPES_WITHOUT_P0 = withoutSetP0(WRITING_SCOPES);

export const MINT_SCOPES_WITHOUT_P0 = withoutSetP0(MINT_SCOPES);

/** What the New token dialog starts and resets to, matching Dispatch's current default mint:
 *  `person` and `approve`, independent of the scopes a writing token can hold. */
export const NEW_TOKEN_SCOPES: readonly DispatchTokenScope[] = ["person", "approve"];

/** The words a token holds, `p0` and `read` among them. The route table carries them as plain
 *  strings; `DISPATCH_TOKEN_SCOPES` is the closed list each is one of, so a word this build does
 *  not know is left out rather than drawn as a box nobody can clear, and a token whose list came
 *  back absent holds none. A lost mint is replaced by a token holding this set, so a read-only
 *  token's replacement is read only too. */
export function heldScopes(scopes: readonly string[] | null): DispatchTokenScope[] {
  return DISPATCH_TOKEN_SCOPES.filter((known) => scopes?.includes(known) ?? false);
}

/** The whole set after one box is ticked or cleared: the words `offered` draws, in its order, and
 *  after them each word of `held` it does not draw, kept as it is. The Edit dialog draws Set P0
 *  only once Dispatch says the person at the browser holds `p0`, so a change made there before
 *  then still sends the `p0` its token holds, and no change drops it in silence. No token holds
 *  `approve` without `person`, so ticking Approve ticks Act as you and clearing Act as you clears
 *  Approve, and leaves Set P0, which needs no other scope; and no token holds `read` beside
 *  `approve` or `p0`, since approving and setting P0 are writes, so ticking Read only clears both
 *  and ticking either clears Read only. The server refuses every such pair (400
 *  TOKEN_SCOPES_INPUT), and a form that offered one would be a refusal waiting to happen. No box
 *  is ever disabled for these rules: each press is taken, and the other boxes follow it. */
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
    if (scope === "p0") next.delete("read");
    if (scope === "read") {
      next.delete("approve");
      next.delete("p0");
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
  p0: SET_P0.label,
  person: ACT_AS_YOU.label,
  read: READ_ONLY.label,
};

/** The scopes `held` as the token list shows them: one short label each, on one line, in the
 *  contract's order, or "No scope" for a token that holds none. `subject` names the list. */
export function ScopeLabels({
  held,
  subject,
}: {
  held: readonly DispatchTokenScope[];
  subject: string;
}): ReactNode {
  if (held.length === 0) {
    return <span className={`text-xs ${textMutedOnSurface}`}>No scope</span>;
  }
  return (
    <ul aria-label={`Scopes of ${subject}`} className="flex shrink-0 gap-1">
      {held.map((scope) => (
        <li className="flex" key={scope}>
          <Pill>{SCOPE_LABELS[scope]}</Pill>
        </li>
      ))}
    </ul>
  );
}
