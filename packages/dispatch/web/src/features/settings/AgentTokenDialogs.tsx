import { DISPATCH_SCOPES } from "@legion/contracts/dispatch-api-constants";
import { type FormEvent, type ReactNode, type RefObject, useRef, useState } from "react";

import type { AgentToken, DispatchScope, DispatchTokenScope } from "../../api/types";
import {
  hasFocusVisibleRing,
  primaryButton,
  selectedCardBg,
  selectedCardBorder,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  inputClasses,
  secondaryButton,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";
import {
  DEFAULT_EXPIRY,
  daysLeftLabel,
  EXPIRY_CHOICES,
  type ExpiryChoice,
  expiryDateRange,
  expiryOf,
  fullDate,
  readExpiry,
} from "./agent-token-expiry";
import {
  heldScopes,
  NEW_TOKEN_SCOPES,
  ReadOnlyScopes,
  TokenScopeChoices,
} from "./agent-token-scopes";
import type { DispatchScopeChoice } from "./dispatch-scope-choices";

const submitButton = `min-h-11 ${primaryButton}`;

const groupLegend = `text-xs font-semibold ${textSecondaryOnSurface}`;

/**
 * The small modal the token dialogs share, built as `EpicNameDialog` is: it traps the focus,
 * closes on Escape and on the backdrop, and gives the focus back to the control that opened it
 * (`useDialog`). 512 px wide from `xl`, the whole width below it. Its title wraps rather than
 * being cut, so a token's whole name is in it: a phone has no hover to show a name its card cut.
 */
function TokenDialog({
  children,
  initialFocusRef,
  onCancel,
  onSubmit,
  title,
}: {
  children: ReactNode;
  initialFocusRef?: RefObject<HTMLElement | null>;
  onCancel: () => void;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  /** The dialog's own heading and accessible name. */
  title: string;
}): ReactNode {
  const dialog = useDialog<HTMLFormElement>({ initialFocusRef, onClose: onCancel, open: true });
  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onCancel} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <form
          aria-label={title}
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          onSubmit={onSubmit}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2
            className={`text-base font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}
          >
            {title}
          </h2>
          {children}
        </form>
      </div>
    </>
  );
}

/** A token's prefix as the list and the dialogs show it. */
export function tokenPrefix(token: AgentToken): string {
  return `dsp_${token.prefix}`;
}

/**
 * The dialog a token's Edit opens, and a tap on its name on a phone: its whole name in the
 * title, its prefix and its expiry under it, and its scopes. A live token that writes shows its
 * scope boxes with what each allows, starting from what it holds, and Save sends the whole set
 * the boxes then hold (`onSave`); a set that is what the token holds sends nothing. A read-only
 * token's scopes never change, and an ended token can no longer be changed, so the dialog of
 * either shows its scopes as words, with Close. `live` is whether the token is neither revoked
 * nor expired; `saving` holds Save and the boxes while the change is out; `refusal` is the
 * change's refusal, drawn above the buttons.
 */
export function EditTokenDialog({
  live,
  now,
  offered,
  onCancel,
  onSave,
  refusal,
  saving,
  token,
}: {
  live: boolean;
  now: number;
  offered: readonly DispatchScopeChoice<DispatchScope>[];
  onCancel: () => void;
  onSave: (scopes: DispatchScope[]) => void;
  refusal: ReactNode;
  saving: boolean;
  token: AgentToken;
}): ReactNode {
  const held = heldScopes(token.scopes);
  const editable = live && !held.includes("read");
  // The words of the token's set its boxes stand for, in the contract's order.
  const writing = DISPATCH_SCOPES.filter((scope) => held.includes(scope));
  const [chosen, setChosen] = useState<readonly DispatchScope[]>(writing);
  // An expiry this build cannot read (`readExpiry`) is not named: the line under the title holds
  // the prefix alone.
  const expiry = readExpiry(token.expires_at);
  const standing =
    token.revoked_at !== null
      ? "revoked"
      : expiry === undefined
        ? undefined
        : live
          ? `expires ${fullDate(expiry)}, ${daysLeftLabel(expiry, now)}`
          : `expired ${fullDate(expiry)}`;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    // A held Save is only `aria-disabled`, so its press still submits.
    if (saving) return;
    const same = writing.length === chosen.length && writing.every((each) => chosen.includes(each));
    if (same) onCancel();
    else onSave([...chosen]);
  };
  return (
    <TokenDialog
      onCancel={onCancel}
      onSubmit={submit}
      title={live ? `Edit ${token.name}` : token.name}
    >
      <p className={`text-xs ${textMutedOnSurface}`}>
        {tokenPrefix(token)}
        {standing === undefined ? null : ` · ${standing}`}
      </p>
      <fieldset className="space-y-2">
        <legend className={groupLegend}>Scopes</legend>
        {editable ? (
          <TokenScopeChoices
            chosen={chosen}
            held={saving}
            offered={offered}
            onChoose={setChosen}
            subject={token.name}
          />
        ) : (
          <ReadOnlyScopes held={held} subject={token.name} />
        )}
      </fieldset>
      {refusal}
      <div className="flex items-center justify-end gap-2">
        {editable ? (
          <>
            <button className={secondaryButton} onClick={onCancel} type="button">
              Cancel
            </button>
            <button aria-disabled={saving || undefined} className={submitButton} type="submit">
              Save
            </button>
          </>
        ) : (
          <button className={secondaryButton} onClick={onCancel} type="button">
            Close
          </button>
        )}
      </div>
    </TokenDialog>
  );
}

/** What the New token dialog mints: the label, the scopes its boxes hold and the expiry. */
export interface NewTokenInput {
  readonly expiresAt: Date;
  readonly name: string;
  readonly scopes: readonly DispatchTokenScope[];
}

/**
 * The dialog New token opens: the token's label, its scopes with what each allows (every scope
 * but Set P0 to start with, as a mint that names none gets), and its expiry, 90 days unless the
 * reader picks 7, 30 or 366 days or a date, with the date it gives under the choices. Create
 * token mints it (`onMint`); a label left empty, and a date that is not from tomorrow to 366
 * days ahead, send nothing. `offered` is the boxes the dialog draws; `minting` holds the boxes,
 * the expiry choices, the date and Create token while the mint is out; and `refusal` is the
 * mint's refusal, drawn above the buttons. `onLabelChange` runs on each edit of the label.
 */
export function NewTokenDialog({
  minting,
  offered,
  onCancel,
  onLabelChange,
  onMint,
  refusal,
}: {
  minting: boolean;
  offered: readonly DispatchScopeChoice<DispatchTokenScope>[];
  onCancel: () => void;
  onLabelChange: () => void;
  onMint: (input: NewTokenInput) => void;
  refusal: ReactNode;
}): ReactNode {
  const labelRef = useRef<HTMLInputElement>(null);
  const dateRef = useRef<HTMLInputElement>(null);
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<readonly DispatchTokenScope[]>(NEW_TOKEN_SCOPES);
  const [choice, setChoice] = useState<ExpiryChoice>(DEFAULT_EXPIRY);
  const [date, setDate] = useState("");
  // The dates the date input takes, and the expiry the choice gives, read against the clock as
  // the dialog draws: the choice's words say the date a press now would give.
  const now = Date.now();
  const range = expiryDateRange(now);
  const expiry = expiryOf(choice, date, now);
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    // A held Create token is only `aria-disabled`, so its press still submits.
    if (name.trim() === "" || minting) return;
    const expiresAt = expiryOf(choice, date, Date.now());
    if (expiresAt === undefined) {
      dateRef.current?.reportValidity();
      return;
    }
    // The boxes the dialog draws now, and no word it does not: a Set P0 ticked before a later
    // read of whoami named no p0 is no longer drawn, so the reader no longer sees it, and it is
    // not sent.
    const drawn = scopes.filter((scope) => offered.some(({ id }) => id === scope));
    onMint({ expiresAt, name, scopes: drawn });
  };
  return (
    <TokenDialog initialFocusRef={labelRef} onCancel={onCancel} onSubmit={submit} title="New token">
      <label className={`block text-sm font-medium ${textSecondaryOnSurface}`}>
        Label
        <input
          className={`mt-1 block min-h-11 w-full rounded-lg border px-3 py-2 text-sm font-normal outline-none ${inputClasses(true)} ${textPrimaryOnSurface}`}
          onChange={(event) => {
            onLabelChange();
            setName(event.target.value);
          }}
          ref={labelRef}
          required
          value={name}
        />
      </label>
      <fieldset className="space-y-2">
        <legend className={groupLegend}>Scopes</legend>
        <TokenScopeChoices
          chosen={scopes}
          disabled={minting}
          offered={offered}
          onChoose={setScopes}
          subject="new token"
        />
      </fieldset>
      <fieldset className="space-y-2">
        <legend className={groupLegend}>Expires</legend>
        <div className="flex flex-wrap gap-2">
          {EXPIRY_CHOICES.map(({ id, label }) => (
            <label
              className={`inline-flex min-h-11 cursor-pointer items-center rounded-lg border px-3 text-sm has-focus-visible:ring-2 ${hasFocusVisibleRing} ${
                choice === id
                  ? `${selectedCardBorder} ${selectedCardBg} ${textPrimaryOnSurface}`
                  : `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`
              }`}
              key={id}
            >
              <input
                checked={choice === id}
                className="sr-only"
                disabled={minting}
                name="agent-token-expiry"
                onChange={() => setChoice(id)}
                type="radio"
                value={id}
              />
              {label}
            </label>
          ))}
        </div>
        {choice === "date" ? (
          <input
            aria-invalid={date !== "" && expiry === undefined ? true : undefined}
            aria-label="Expiry date"
            className={`block min-h-11 rounded-lg border px-3 py-2 text-sm outline-none ${inputClasses(true)} ${textPrimaryOnSurface}`}
            disabled={minting}
            max={range.max}
            min={range.min}
            onChange={(event) => setDate(event.target.value)}
            ref={dateRef}
            required
            type="date"
            value={date}
          />
        ) : null}
        {expiry === undefined ? null : (
          <p className={`text-sm ${textSecondaryOnSurface}`}>
            Expires{" "}
            <span className={`font-semibold ${textPrimaryOnSurface}`}>{fullDate(expiry)}</span>
          </p>
        )}
      </fieldset>
      {refusal}
      <div className="flex items-center justify-end gap-2">
        <button className={secondaryButton} onClick={onCancel} type="button">
          Cancel
        </button>
        <button aria-disabled={minting || undefined} className={submitButton} type="submit">
          Create token
        </button>
      </div>
    </TokenDialog>
  );
}
