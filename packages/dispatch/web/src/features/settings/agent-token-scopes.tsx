import {
  DISPATCH_TOKEN_SCOPES,
  isExplicitOnlyScope,
} from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { DispatchTokenScope } from "../../api/types";
import { heldChoice } from "../../components/held-press";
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

export type WritingTokenScope = Exclude<DispatchTokenScope, "read">;
export const WRITING_TOKEN_SCOPES: readonly WritingTokenScope[] = DISPATCH_TOKEN_SCOPES.filter(
  (scope): scope is WritingTokenScope => scope !== "read"
);

export const WRITING_SCOPES: readonly DispatchScopeChoice<WritingTokenScope>[] = [
  ACT_AS_YOU,
  APPROVE,
  SET_P0,
  CHANGE_SETTINGS,
  ISSUE_CREATE,
];

export const MINT_SCOPES: readonly DispatchScopeChoice<DispatchTokenScope>[] = [
  ...WRITING_SCOPES,
  READ_ONLY,
];

export function offeredScopes<Id extends DispatchTokenScope>(
  offered: readonly DispatchScopeChoice<Id>[],
  callerScopes: readonly string[] | undefined
): readonly DispatchScopeChoice<Id>[] {
  return offered.filter(
    ({ id }) => !isExplicitOnlyScope(id) || callerScopes?.includes(id) === true
  );
}

export const NEW_TOKEN_SCOPES: readonly DispatchTokenScope[] = WRITING_TOKEN_SCOPES.filter(
  (scope) => !isExplicitOnlyScope(scope)
);

export function heldScopes(scopes: readonly string[] | null): DispatchTokenScope[] {
  return DISPATCH_TOKEN_SCOPES.filter((known) => scopes?.includes(known) ?? false);
}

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
 *  another's by name. `held` is for the boxes while the write they are part of is out: the Edit
 *  dialog's change its Save sent, or the New token dialog's mint. Held, a box is `aria-disabled`,
 *  never disabled, so the box the reader pressed keeps the focus, and a press changes none of the
 *  boxes, which keep showing the set that was sent (`heldChoice`). A held box is dimmed, as the
 *  browser paints a disabled one. */
export function TokenScopeChoices<Id extends DispatchTokenScope>({
  chosen,
  held = false,
  offered,
  onChoose,
  subject,
}: {
  chosen: readonly Id[];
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
              {...heldChoice(held, (event) =>
                onChoose(scopesAfterChoice(offered, chosen, scope.id, event.currentTarget.checked))
              )}
              aria-label={`${scope.label} (${subject})`}
              checked={chosen.includes(scope.id)}
              className={`size-4 shrink-0 rounded refused:opacity-50 ${checkboxAccent}`}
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

const SCOPE_LABELS: Readonly<Record<DispatchTokenScope, string>> = {
  approve: "Approve",
  "issue-create": ISSUE_CREATE.label,
  p0: SET_P0.label,
  person: ACT_AS_YOU.label,
  read: READ_ONLY.label,
  settings: CHANGE_SETTINGS.label,
};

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
