import { type FormEvent, type ReactNode, useRef, useState } from "react";

import type { AgentToken, DispatchTokenScope } from "../../api/types";
import { controlPadding } from "../../components/control-names";
import { heldChoice, heldField } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import {
  hasFocusVisibleRing,
  primaryButtonDisabled,
  selectedCardBg,
  selectedCardBorder,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  inputClasses,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButton,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ModalForm } from "../shell/ModalForm";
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
  WRITING_TOKEN_SCOPES,
  type WritingTokenScope,
} from "./agent-token-scopes";
import type { DispatchScopeChoice } from "./dispatch-scope-choices";

const submitButton = `${controlPadding.comfortable} rounded-lg text-sm font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`;

const groupLegend = `text-xs font-semibold ${textSecondaryOnSurface}`;

export function tokenPrefix(token: AgentToken): string {
  return `dsp_${token.prefix}`;
}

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
  offered: readonly DispatchScopeChoice<WritingTokenScope>[];
  onCancel: () => void;
  onSave: (scopes: WritingTokenScope[]) => void;
  // biome-ignore lint/plugin: a free element prop; the shared design's migration replaces it
  refusal: ReactNode;
  saving: boolean;
  token: AgentToken;
}): ReactNode {
  const held = heldScopes(token.scopes);
  const editable = live && !held.includes("read");
  const writing = WRITING_TOKEN_SCOPES.filter((scope) => held.includes(scope));
  const [chosen, setChosen] = useState<readonly WritingTokenScope[]>(writing);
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
    if (saving) return;
    const same = writing.length === chosen.length && writing.every((each) => chosen.includes(each));
    if (same) onCancel();
    else onSave([...chosen]);
  };
  return (
    <ModalForm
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
            {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
            <button className={secondaryButton} onClick={onCancel} type="button">
              Cancel
            </button>
            {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
            <button aria-disabled={saving || undefined} className={submitButton} type="submit">
              {saving ? "Saving…" : "Save"}
            </button>
          </>
        ) : (
          // biome-ignore lint/plugin: a native button; the shared design's migration replaces it
          <button className={secondaryButton} onClick={onCancel} type="button">
            Close
          </button>
        )}
      </div>
    </ModalForm>
  );
}

export interface NewTokenInput {
  readonly expiresAt: Date;
  readonly name: string;
  readonly projects: readonly string[];
  readonly scopes: readonly DispatchTokenScope[];
}

export function NewTokenDialog({
  callerPending,
  limited,
  minting,
  offered,
  onCancel,
  onLabelChange,
  onMint,
  projectError,
  projectKeys,
  refusal,
}: {
  callerPending: boolean;
  limited: boolean;
  minting: boolean;
  offered: readonly DispatchScopeChoice<DispatchTokenScope>[];
  onCancel: () => void;
  onLabelChange: () => void;
  onMint: (input: NewTokenInput) => void;
  projectError: boolean;
  projectKeys: readonly string[] | undefined;
  // biome-ignore lint/plugin: a free element prop; the shared design's migration replaces it
  refusal: ReactNode;
}): ReactNode {
  const labelRef = useRef<HTMLInputElement>(null);
  const dateRef = useRef<HTMLInputElement>(null);
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<readonly DispatchTokenScope[]>(NEW_TOKEN_SCOPES);
  const [projects, setProjects] = useState<string[]>([]);
  const [choosingProjects, setChoosingProjects] = useState(false);
  const projectRequired = limited && projects.length === 0;
  const createHeld = minting || callerPending || projectRequired;
  const [choice, setChoice] = useState<ExpiryChoice>(DEFAULT_EXPIRY);
  const [date, setDate] = useState("");
  const now = Date.now();
  const range = expiryDateRange(now);
  const expiry = expiryOf(choice, date, now);
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (name.trim() === "" || createHeld) return;
    const expiresAt = expiryOf(choice, date, Date.now());
    if (expiresAt === undefined) {
      dateRef.current?.reportValidity();
      return;
    }
    const drawn = scopes.filter((scope) => offered.some(({ id }) => id === scope));
    onMint({ expiresAt, name, projects, scopes: drawn });
  };
  return (
    <ModalForm initialFocusRef={labelRef} onCancel={onCancel} onSubmit={submit} title="New token">
      <label className={`block text-sm font-medium ${textSecondaryOnSurface}`}>
        Label
        {/* biome-ignore lint/plugin: a native input; the shared design's migration replaces it */}
        <input
          className={`mt-1 block w-full ${controlPadding.comfortable} rounded-lg border text-sm font-normal outline-none ${inputClasses(true)} ${textPrimaryOnSurface}`}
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
          held={minting}
          offered={offered}
          onChoose={setScopes}
          subject="new token"
        />
      </fieldset>
      {!limited && scopes.includes("read") ? null : (
        <div className="space-y-1">
          {limited ? <p className="text-sm">Choose at least one project.</p> : null}
          <MultiSelect
            ariaDisabled={minting}
            emptyMessage={projectKeys === undefined ? "Loading projects…" : "No matching project."}
            error={projectError ? "Could not load projects." : null}
            label={limited ? "Projects for new token" : "Projects for private access"}
            onChange={setProjects}
            onOpenChange={setChoosingProjects}
            open={choosingProjects}
            options={projectKeys ?? []}
            searchLabel="Search projects"
            selected={projects}
          />
        </div>
      )}
      <fieldset className="space-y-2">
        <legend className={groupLegend}>Expires</legend>
        <div className="flex flex-wrap gap-2">
          {EXPIRY_CHOICES.map(({ id, label }) => (
            <label
              className={`inline-flex ${controlPadding.comfortable} cursor-pointer items-center rounded-lg border text-sm has-focus-visible:ring-2 has-refused:opacity-50 ${hasFocusVisibleRing} ${
                choice === id
                  ? `${selectedCardBorder} ${selectedCardBg} ${textPrimaryOnSurface}`
                  : `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`
              }`}
              key={id}
            >
              {/* biome-ignore lint/plugin: a native radio input; the shared design's migration replaces it */}
              <input
                {...heldChoice(minting, () => setChoice(id))}
                checked={choice === id}
                className="sr-only"
                name="agent-token-expiry"
                type="radio"
                value={id}
              />
              {label}
            </label>
          ))}
        </div>
        {choice === "date" ? (
          // biome-ignore lint/plugin: a native date input; the shared design's migration replaces it
          <input
            {...heldField(minting)}
            aria-invalid={date !== "" && expiry === undefined ? true : undefined}
            aria-label="Expiry date"
            className={`block ${controlPadding.comfortable} rounded-lg border text-sm outline-none refused:opacity-50 ${inputClasses(true)} ${textPrimaryOnSurface}`}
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
        {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
        <button className={secondaryButton} onClick={onCancel} type="button">
          Cancel
        </button>
        {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
        <button aria-disabled={createHeld || undefined} className={submitButton} type="submit">
          {minting ? "Creating token…" : "Create token"}
        </button>
      </div>
    </ModalForm>
  );
}
