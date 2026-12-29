import { Field, Input, Radio, RadioGroup } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useRef, useState } from "react";

import type { DispatchTokenScope } from "../../api/types";
import { armHeldClick, heldField } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { textPrimaryOnSurface } from "../../theme/classes";
import { inputClasses, secondaryButton, textSecondaryOnSurface } from "../../theme/shell-classes";
import { ModalForm } from "../shell/ModalForm";
import {
  DEFAULT_EXPIRY,
  dateOutOfRange,
  EXPIRY_CHOICES,
  type ExpiryChoice,
  expiryDateRange,
  expiryOf,
  fullDate,
} from "./agent-token-expiry";
import { NEW_TOKEN_SCOPES, TokenScopeChoices } from "./agent-token-scopes";
import { dialogGroupLegend, dialogSubmitButton } from "./classes";
import type { DispatchScopeChoice } from "./dispatch-scope-choices";

export interface NewTokenInput {
  readonly expiresAt: Date;
  readonly name: string;
  readonly projects: readonly string[];
  readonly scopes: readonly DispatchTokenScope[];
}

export interface NewTokenDialogProps {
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
}

export function NewTokenDialogBody({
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
}: NewTokenDialogProps): ReactNode {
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
  const [dateRead, setDateRead] = useState(false);
  const now = Date.now();
  const range = expiryDateRange(now);
  const expiry = expiryOf(choice, date, now);
  const dateError =
    dateRead && date !== "" && expiry === undefined ? dateOutOfRange(now) : undefined;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (name.trim() === "" || createHeld) return;
    const expiresAt = expiryOf(choice, date, Date.now());
    if (expiresAt === undefined) {
      setDateRead(true);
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
        <legend className={dialogGroupLegend}>Scopes</legend>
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
      <div className="space-y-2 md:any-pointer-coarse:space-y-4">
        <RadioGroup<ExpiryChoice>
          label="Expires"
          onValueChange={setChoice}
          readOnly={minting}
          value={choice}
        >
          {EXPIRY_CHOICES.map(({ id, label }) => (
            <Radio
              aria-disabled={minting || undefined}
              key={id}
              label={label}
              onClick={minting ? undefined : armHeldClick}
              value={id}
            />
          ))}
        </RadioGroup>
        {choice === "date" ? (
          <div className="w-44">
            <Field error={dateError} label="Expiry date" labelHidden>
              <Input
                {...heldField(minting)}
                max={range.max}
                min={range.min}
                onBlur={() => setDateRead(true)}
                onInvalid={() => setDateRead(true)}
                onChange={(event) => {
                  setDateRead(false);
                  setDate(event.target.value);
                }}
                ref={dateRef}
                required
                type="date"
                value={date}
              />
            </Field>
          </div>
        ) : null}
        {expiry === undefined ? null : (
          <p className={`text-sm ${textSecondaryOnSurface}`}>
            Expires{" "}
            <span className={`font-semibold ${textPrimaryOnSurface}`}>{fullDate(expiry)}</span>
          </p>
        )}
      </div>
      {refusal}
      <div className="flex items-center justify-end gap-2">
        {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
        <button className={secondaryButton} onClick={onCancel} type="button">
          Cancel
        </button>
        {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
        <button
          aria-disabled={createHeld || undefined}
          className={dialogSubmitButton}
          type="submit"
        >
          {minting ? "Creating token…" : "Create token"}
        </button>
      </div>
    </ModalForm>
  );
}
