import { Button } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useState } from "react";

import type { AgentToken } from "../../api/types";
import {
  borderDefault,
  card,
  dangerText,
  secondaryButton,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { ModalForm } from "../shell/ModalForm";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "../shell/save-before-reload";
import { useDialog } from "../shell/useDialog";
import { daysLeftLabel, fullDate, readExpiry } from "./agent-token-expiry";
import {
  heldScopes,
  ReadOnlyScopes,
  TokenScopeChoices,
  WRITING_TOKEN_SCOPES,
  type WritingTokenScope,
} from "./agent-token-scopes";
import { dialogGroupLegend, dialogSubmitButton } from "./classes";
import type { DispatchScopeChoice } from "./dispatch-scope-choices";
import type { NewTokenDialogBody, NewTokenDialogProps, NewTokenInput } from "./NewTokenDialogBody";

export type { NewTokenInput };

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
      <div className="flex items-center justify-end gap-2">
        {editable ? (
          <>
            {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
            <button className={secondaryButton} onClick={onCancel} type="button">
              Cancel
            </button>
            {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
            <button
              aria-disabled={saving || undefined}
              className={dialogSubmitButton}
              type="submit"
            >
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

let pending: Promise<typeof NewTokenDialogBody> | undefined;
let ready: typeof NewTokenDialogBody | undefined;

function loadNewToken(): Promise<typeof NewTokenDialogBody> {
  pending ??= import("./NewTokenDialogBody")
    .then(({ NewTokenDialogBody }) => (ready = NewTokenDialogBody))
    .catch((error: unknown) => {
      pending = undefined;
      throw error;
    });
  return pending;
}

export function warmNewTokenDialog(): void {
  void loadNewToken().catch(() => undefined);
}

export function NewTokenDialog(props: NewTokenDialogProps): ReactNode {
  const [view, setView] = useState<{ body?: typeof NewTokenDialogBody; failed?: true }>(() =>
    ready === undefined ? {} : { body: ready }
  );
  const Body = view.body;
  const failed = view.failed === true;
  const reload = usePersonReload();
  const panel = useDialog<HTMLElement>({ onClose: props.onCancel, open: failed });
  useEffect(() => {
    if (Body !== undefined || failed) return;
    let watching = true;
    void loadNewToken().then(
      (body) => {
        if (watching) setView({ body });
      },
      () => {
        if (watching) setView({ failed: true });
      }
    );
    return () => {
      watching = false;
    };
  }, [Body, failed]);
  if (Body !== undefined) return <Body {...props} />;
  if (!failed) {
    return (
      <p className="sr-only" role="status">
        Loading New token…
      </p>
    );
  }
  return (
    <section
      aria-label="New token"
      className={`fixed top-1/2 left-1/2 z-(--layer-modal) -translate-x-1/2 -translate-y-1/2 space-y-3 rounded-lg border p-4 shadow-lg ${card} ${borderDefault}`}
      ref={panel.containerRef}
    >
      <p role="alert">
        Could not load New token. Check your connection, then reload the page and try again.
      </p>
      {reload.held ? (
        <p className={`text-sm ${dangerText}`} role="status">
          {UNSAVED_HOLD_WORDS}
        </p>
      ) : null}
      <div className="flex items-center justify-end gap-2">
        <Button onClick={props.onCancel}>Close</Button>
        <Button onClick={reload.press}>Reload to retry</Button>
      </div>
    </section>
  );
}
