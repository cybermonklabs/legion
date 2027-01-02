import type { DispatchTokenScope } from "@legion/contracts";
import type { AgentToken } from "@legion/contracts/dispatch-api-v2";
import { Button, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { armHeldClick, heldField } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { usePanelParts } from "../../components/panel-parts-store";
import { QueryError, type QueryErrorProps } from "../../components/QueryError";
import type { DispatchScopeChoice } from "../../lib/dispatch-scope-choices";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dialogGroupLegend } from "../../theme/settings-classes";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AppDialogActions } from "../shell/AppDialog";
import { ModalForm } from "../shell/ModalForm";
import {
  DEFAULT_EXPIRY,
  dateOutOfRange,
  daysLeftLabel,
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
import { ExpiryChoices } from "./ExpiryChoices";

export function tokenPrefix(token: AgentToken): string {
  return `dsp_${token.prefix}`;
}

export function revokerOf(
  token: AgentToken,
  person: string | undefined
): { readonly another: boolean; readonly words: string } {
  const by = token.revoked_by ?? undefined;
  if (by === undefined) return { another: false, words: "" };
  const own = by === person;
  return { another: person !== undefined && !own, words: ` by ${own ? "you" : by}` };
}

export function EditTokenDialog({
  live,
  now,
  offered,
  onCancel,
  onSave,
  person,
  refusal,
  restoreFocusTo,
  saving,
  token,
}: {
  live: boolean;
  now: number;
  offered: readonly DispatchScopeChoice<WritingTokenScope>[];
  onCancel: () => void;
  onSave: (scopes: WritingTokenScope[]) => void;
  person: string | undefined;
  // biome-ignore lint/plugin: a free element prop; the shared design's migration replaces it
  refusal: ReactNode;
  restoreFocusTo: () => HTMLElement | undefined;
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
      ? `revoked ${new Date(token.revoked_at).toLocaleString()}${revokerOf(token, person).words}`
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
      restoreFocusTo={restoreFocusTo}
      title={live ? `Edit ${token.name}` : token.name}
    >
      <p className={`text-xs [overflow-wrap:anywhere] ${textMutedOnSurface}`}>
        {tokenPrefix(token)}
        {standing === undefined ? null : ` · ${standing}`}
      </p>
      <fieldset className="space-y-2">
        <legend className={dialogGroupLegend}>Scopes</legend>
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
      <AppDialogActions>
        {editable ? (
          <>
            <Button onClick={onCancel}>Cancel</Button>
            <Button onClick={armHeldClick} pending={saving} type="submit" variant="primary">
              {saving ? "Saving…" : "Save"}
            </Button>
          </>
        ) : (
          <Button onClick={onCancel}>Close</Button>
        )}
      </AppDialogActions>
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
  refusal: (showsWhatWasSent: boolean) => QueryErrorProps | undefined;
}): ReactNode {
  const labelRef = useRef<HTMLInputElement>(null);
  const dateRef = useRef<HTMLInputElement>(null);
  const dateHeldId = useId();
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<readonly DispatchTokenScope[]>(NEW_TOKEN_SCOPES);
  const [projects, setProjects] = useState<string[]>([]);
  const [choosingProjects, setChoosingProjects] = useState(false);
  const projectRequired = limited && projects.length === 0;
  const choicesWait = usePanelParts() === undefined;
  const createHeld = minting || callerPending || projectRequired || choicesWait;
  const [choice, setChoice] = useState<ExpiryChoice>(DEFAULT_EXPIRY);
  const [date, setDate] = useState("");
  const [dateRead, setDateRead] = useState(false);
  const now = Date.now();
  const range = expiryDateRange(now);
  const expiry = expiryOf(choice, date, now);
  const outOfRange = dateOutOfRange(now);
  const dateHeld = minting && choice === "date";
  const dateError = dateRead && date !== "" && expiry === undefined ? outOfRange : undefined;
  const shown = JSON.stringify([
    name,
    scopes,
    projects,
    choice,
    expiry === undefined ? null : fullDate(expiry),
  ]);
  const [sent, setSent] = useState<string>();
  const refused = refusal(shown === sent);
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
    setSent(shown);
    onMint({ expiresAt, name, projects, scopes: drawn });
  };
  return (
    <ModalForm
      initialFocusRef={labelRef}
      noValidate={minting}
      onCancel={onCancel}
      onSubmit={submit}
      title="New token"
    >
      <Field label="Label">
        <Input
          onChange={(event) => {
            onLabelChange();
            setName(event.target.value);
          }}
          ref={labelRef}
          required
          value={name}
        />
      </Field>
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
            onOpenChange={(next) => setChoosingProjects(next && !minting)}
            open={choosingProjects}
            options={projectKeys ?? []}
            searchLabel="Search projects"
            selected={projects}
          />
        </div>
      )}
      <div className="space-y-2 md:any-pointer-coarse:space-y-4">
        <ExpiryChoices choice={choice} held={minting} onChoose={setChoice} />
        <div className={`space-y-1 ${dateError === undefined ? "" : "pb-1"}`}>
          {choice === "date" ? (
            <Field
              describedBy={dateHeld ? dateHeldId : undefined}
              error={dateError}
              label="Expiry date"
              labelHidden
            >
              <div className="w-44 max-w-full">
                <Input
                  {...heldField(minting)}
                  max={range.max}
                  min={range.min}
                  onBlur={() => setDateRead(true)}
                  onChange={(event) => {
                    if (minting) return;
                    setDateRead(false);
                    setDate(event.target.value);
                  }}
                  onInvalid={() => setDateRead(true)}
                  readOnly={false}
                  ref={dateRef}
                  required
                  type="date"
                  value={date}
                />
              </div>
            </Field>
          ) : null}
          {dateError === undefined || dateHeld ? (
            <div className="grid *:[grid-area:1/1]">
              {choice === "date" && dateError === undefined ? (
                <span aria-hidden="true" className="invisible pb-1 text-xs">
                  {outOfRange}
                </span>
              ) : null}
              {expiry === undefined && !dateHeld ? null : (
                <p className={`text-sm ${textSecondaryOnSurface}`} id={dateHeldId}>
                  {expiry === undefined ? null : (
                    <>
                      Expires{" "}
                      <span className={`font-semibold ${textPrimaryOnSurface}`}>
                        {fullDate(expiry)}
                      </span>
                      {dateHeld ? ". " : null}
                    </>
                  )}
                  {dateHeld ? "The date cannot change while the token is being created." : null}
                </p>
              )}
            </div>
          ) : null}
        </div>
      </div>
      {refused === undefined ? null : <QueryError {...refused} />}
      <AppDialogActions>
        <Button onClick={onCancel}>Cancel</Button>
        <Button
          pending={minting}
          refused={
            callerPending
              ? "Dispatch has not checked which projects the new token needs."
              : projectRequired
                ? "The new token needs a project."
                : choicesWait
                  ? "The expiry choices have not loaded."
                  : undefined
          }
          type="submit"
          variant="primary"
        >
          {minting ? "Creating token…" : "Create token"}
        </Button>
      </AppDialogActions>
    </ModalForm>
  );
}
