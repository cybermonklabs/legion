import { Button } from "@legion/design/ui";
import {
  type FormEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useEffectEvent,
  useState,
} from "react";

import type { AgentToken } from "../../api/types";
import { LONE_MODIFIERS } from "../../components/focus-place";
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { takesText, useKeymap } from "../shell/keymap";
import { ModalForm } from "../shell/ModalForm";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "../shell/save-before-reload";
import { dialogOpen } from "../shell/useDialog";
import { daysLeftLabel, fullDate, readExpiry } from "./agent-token-expiry";
import {
  heldScopes,
  ReadOnlyScopes,
  TokenScopeChoices,
  WRITING_TOKEN_SCOPES,
  type WritingTokenScope,
} from "./agent-token-scopes";
import { dialogGroupLegend } from "./classes";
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
            <Button onClick={onCancel}>Cancel</Button>
            <Button pending={saving} type="submit" variant="primary">
              {saving ? "Saving…" : "Save"}
            </Button>
          </>
        ) : (
          <Button onClick={onCancel}>Close</Button>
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

interface NewTokenView {
  readonly body?: typeof NewTokenDialogBody;
  readonly failed?: true;
}

export function NewTokenDialog({
  opener,
  ...props
}: NewTokenDialogProps & { opener: RefObject<HTMLButtonElement | null> }): ReactNode {
  const [view, setView] = useState<NewTokenView>(() =>
    ready === undefined ? {} : { body: ready }
  );
  const Body = view.body;
  const waiting = Body === undefined && view.failed !== true;
  const reload = usePersonReload();
  const show = useEffectEvent((next: NewTokenView) => {
    if (dialogOpen()) {
      props.onCancel();
      return;
    }
    opener.current?.focus({ preventScroll: true });
    setView(next);
  });
  const takeBackElsewhere = useEffectEvent((event: Event) => {
    const { target, type } = event;
    if (!(target instanceof Element) || opener.current?.contains(target) === true) return;
    if (type === "focusin" && !takesText(target)) return;
    if (
      event instanceof KeyboardEvent &&
      (event.key === "Escape" || LONE_MODIFIERS[event.key] === true)
    ) {
      return;
    }
    props.onCancel();
  });
  useKeymap(
    "global",
    waiting
      ? [
          {
            effect: "moves the reader",
            id: "new-token.cancel",
            inEditable: true,
            keys: "Escape",
            label: "Cancel New token",
            palette: false,
            run: () => {
              const focused = document.activeElement;
              if (focused === null || !takesText(focused)) {
                opener.current?.focus({ preventScroll: true });
              }
              props.onCancel();
            },
          },
        ]
      : []
  );
  useEffect(() => {
    if (!waiting) return;
    const wait = new AbortController();
    const { signal } = wait;
    for (const type of ["click", "focusin", "keydown"]) {
      document.addEventListener(type, takeBackElsewhere, { capture: true, signal });
    }
    const finish = (next: NewTokenView) => {
      if (signal.aborted) return;
      wait.abort();
      show(next);
    };
    void loadNewToken().then(
      (body) => finish({ body }),
      () => finish({ failed: true })
    );
    return () => wait.abort();
  }, [waiting]);
  if (Body !== undefined) return <Body {...props} />;
  if (waiting) {
    return (
      <p className="sr-only" role="status">
        Loading New token…
      </p>
    );
  }
  return (
    <ModalForm
      onCancel={props.onCancel}
      onSubmit={(event) => event.preventDefault()}
      title="New token"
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
    </ModalForm>
  );
}
