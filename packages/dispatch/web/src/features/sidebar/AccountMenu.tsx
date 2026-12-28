import { Button } from "@legion/design/ui/compact";
import {
  type ComponentProps,
  type MouseEvent,
  type RefObject,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { useFocusPlace } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { buildPersonPath } from "../refs/page-routes";
import { importAccountActions } from "./account-actions-loader";
import type AccountActions from "./AccountActions";

type AccountActionsComponent = typeof AccountActions;

function AccountFallback({
  login,
  onClose,
  onSignOut,
  pending,
  trigger,
}: ComponentProps<AccountActionsComponent>) {
  useLayoutEffect(() => {
    if (document.activeElement === document.body) trigger.current?.focus({ preventScroll: true });
  }, [trigger]);
  return (
    <div className="flex min-w-0 items-center gap-2">
      <Link
        className="truncate focus-visible:outline-2 focus-visible:outline-focus"
        onClick={onClose}
        to={buildPersonPath(login)}
      >
        {login}
      </Link>
      <Button {...heldPress(pending, onSignOut)} pending={pending} ref={trigger} variant="ghost">
        {pending ? "Signing out…" : "Sign out"}
      </Button>
    </div>
  );
}

let loadingActions: Promise<AccountActionsComponent> | undefined;

function loadAccountActions() {
  loadingActions ??= importAccountActions().then(
    ({ default: Actions }) => Actions,
    () => AccountFallback
  );
  return loadingActions;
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
  const opening = useRef(false);
  const [Actions, setActions] = useState<AccountActionsComponent>();
  const noteFocus = useFocusPlace(
    () => area.current,
    () => trigger.current
  );

  async function openAccount(event: MouseEvent<HTMLButtonElement>) {
    const opener = event.currentTarget;
    opener.focus({ preventScroll: true });
    opening.current = true;
    const actions = await loadAccountActions();
    if (
      opening.current &&
      trigger.current === opener &&
      opener.ownerDocument.activeElement === opener
    ) {
      setActions(() => actions);
    }
  }

  return (
    <div ref={area}>
      <div className="flex items-center justify-between">
        <span className="sr-only" id={identity}>
          Signed in as {login}
        </span>
        {Actions ? (
          <Actions
            identity={identity}
            login={login}
            onClose={onClose}
            onSignOut={onSignOut}
            pending={pending}
            trigger={trigger}
          />
        ) : (
          <Button
            aria-describedby={identity}
            aria-expanded={false}
            aria-haspopup="menu"
            icon="chevron-down"
            onBlur={() => {
              opening.current = false;
            }}
            onClick={openAccount}
            onKeyDown={(event) => {
              if (event.key === "Escape" && !event.nativeEvent.isComposing) opening.current = false;
            }}
            ref={trigger}
            variant="ghost"
          >
            Dispatch
          </Button>
        )}
        {compact ? (
          <Button
            aria-label="Close navigation"
            onClick={onClose}
            ref={closeButtonRef}
            variant="ghost"
          >
            Close
          </Button>
        ) : null}
      </div>
      {refusal ? (
        <div className="text-sm text-danger" role="alert">
          {refusal}{" "}
          <Button
            {...heldPress(pending, onSignOut)}
            onFocus={noteFocus}
            pending={pending}
            variant="ghost"
          >
            Retry
          </Button>
        </div>
      ) : null}
    </div>
  );
}
