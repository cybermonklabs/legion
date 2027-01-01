import { Button, CONTROL_GAP, CONTROL_TARGET } from "@legion/design/ui";
import {
  type ComponentProps,
  type RefCallback,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { useFocusLossOwner } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { TruncatedText } from "../../components/TruncatedText";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { buildPersonPath } from "../refs/page-routes";
import type AccountActions from "./AccountActions";
import type { OpeningKey } from "./AccountActions";
import { importAccountActions } from "./account-actions-loader";
import { useRefusal } from "./useRefusal";

type AccountActionsComponent = typeof AccountActions;

type AccountState =
  | { readonly kind: "closed" | "loading" | "links" }
  | {
      readonly kind: "menu";
      readonly Actions: AccountActionsComponent;
      readonly replay: OpeningKey | undefined;
    };

const CLOSED: AccountState = { kind: "closed" };

function AccountFallback({
  handOn,
  login,
  onClose,
  onLeave,
  onSignOut,
  pending,
  trigger,
}: Pick<
  ComponentProps<AccountActionsComponent>,
  "login" | "onClose" | "onSignOut" | "pending" | "trigger"
> & { handOn: RefCallback<HTMLElement>; onLeave: () => void }) {
  const profile = useRef<HTMLAnchorElement>(null);
  useLayoutEffect(() => {
    if (document.activeElement === document.body) profile.current?.focus({ preventScroll: true });
  }, []);
  useEffect(() => {
    const watch = new AbortController();
    const options = { capture: true, signal: watch.signal };
    let pressing = false;
    const press = (event: Event) => {
      pressing = event.type === "pointerdown";
    };
    const leave = (event: Event) => {
      const into = event.target;
      if (pressing || !(into instanceof Node)) return;
      if (profile.current?.parentElement?.contains(into) !== true) onLeave();
    };
    for (const type of ["pointerdown", "click", "keydown"]) {
      document.addEventListener(type, press, options);
    }
    for (const type of ["click", "focusin"]) document.addEventListener(type, leave, options);
    return () => watch.abort();
  }, [onLeave]);
  return (
    <div className={`flex min-w-0 flex-wrap items-center pr-3 ${CONTROL_GAP}`} ref={handOn}>
      <Link
        className={`${CONTROL_TARGET} inline-flex min-h-9! min-w-0 items-center text-sm md:min-h-7!`}
        data-design-focus=""
        onClick={onClose}
        ref={profile}
        to={buildPersonPath(login)}
      >
        <TruncatedText title={login}>{login}</TruncatedText>
      </Link>
      <Button {...heldPress(pending, onSignOut)} pending={pending} ref={trigger} variant="plain">
        {pending ? "Signing out…" : "Sign out"}
      </Button>
    </div>
  );
}

export function AccountMenu({
  closeButtonRef,
  compact,
  login,
  onClose,
  onSignOut,
  pending,
  refusal,
}: {
  closeButtonRef: RefObject<HTMLButtonElement | null>;
  compact: boolean;
  login: string;
  onClose: () => void;
  onSignOut: () => void;
  pending: boolean;
  refusal: string | undefined;
}) {
  const identity = useId();
  const area = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const [account, setAccount] = useState(CLOSED);
  const handOn = useFocusHandOff(() => trigger.current);
  const takeLostFocus = useCallback(() => {
    trigger.current?.focus({ preventScroll: true });
    return trigger.current !== null && document.activeElement === trigger.current;
  }, []);
  useFocusLossOwner(area, takeLostFocus);
  const closeFrom = useCallback(
    (kind: AccountState["kind"]) => setAccount((now) => (now.kind === kind ? CLOSED : now)),
    []
  );
  const closeLinks = useCallback(() => closeFrom("links"), [closeFrom]);
  useRefusal(refusal, closeLinks);

  async function openAccount(opener: HTMLButtonElement, replay: OpeningKey | undefined) {
    opener.focus({ preventScroll: true });
    const attempt: AccountState = { kind: "loading" };
    setAccount(attempt);
    const Actions = await importAccountActions().then(
      (module) => module.default,
      () => undefined
    );
    const waits = opener.ownerDocument.activeElement === opener;
    setAccount((now) => {
      if (now !== attempt) return now;
      if (!waits) return CLOSED;
      return Actions === undefined ? { kind: "links" } : { kind: "menu", Actions, replay };
    });
  }

  return (
    <div ref={area}>
      <div
        className={`flex flex-wrap items-center justify-between gap-y-2 ${compact ? "" : "pr-8"}`}
      >
        <span className="sr-only" id={identity}>
          Signed in as {login}
        </span>
        {account.kind === "links" ? (
          <AccountFallback
            handOn={handOn}
            login={login}
            onClose={onClose}
            onLeave={closeLinks}
            onSignOut={onSignOut}
            pending={pending}
            trigger={trigger}
          />
        ) : account.kind === "menu" ? (
          <account.Actions
            container={compact ? area : undefined}
            identity={identity}
            login={login}
            onClose={onClose}
            onSignOut={onSignOut}
            pending={pending}
            refusal={refusal}
            replay={account.replay}
            trigger={trigger}
          />
        ) : (
          <Button
            aria-describedby={identity}
            aria-expanded={false}
            aria-haspopup="menu"
            icon="chevron-down"
            onBlur={() => closeFrom("loading")}
            onClick={(event) =>
              openAccount(event.currentTarget, event.detail === 0 ? "Enter" : undefined)
            }
            onKeyDown={(event) => {
              if (event.key === "Escape" && !event.nativeEvent.isComposing) closeFrom("loading");
              if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                event.preventDefault();
                if (account.kind !== "loading") {
                  void openAccount(
                    event.currentTarget,
                    event.key === "ArrowUp" ? "ArrowUp" : "Enter"
                  );
                }
              }
            }}
            pending={account.kind === "loading"}
            ref={trigger}
            variant="plain"
          >
            Dispatch
          </Button>
        )}
        {compact ? (
          <Button
            aria-label="Close navigation"
            onClick={onClose}
            ref={closeButtonRef}
            variant="plain"
          >
            Close
          </Button>
        ) : null}
      </div>
      {refusal ? (
        <div className="text-sm text-danger" role="alert">
          {refusal}{" "}
          <Button {...heldPress(pending, onSignOut)} pending={pending} ref={handOn} variant="plain">
            Retry
          </Button>
        </div>
      ) : null}
    </div>
  );
}
