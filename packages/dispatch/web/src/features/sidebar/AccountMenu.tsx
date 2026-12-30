import { Button } from "@legion/design/ui";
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
import type AccountActions from "./AccountActions";
import { importAccountActions } from "./account-actions-loader";

type AccountActionsComponent = typeof AccountActions;

function AccountFallback({
  login,
  onClose,
  onSignOut,
  pending,
  trigger,
}: ComponentProps<AccountActionsComponent>) {
  const profile = useRef<HTMLAnchorElement>(null);
  useLayoutEffect(() => {
    if (document.activeElement === document.body) profile.current?.focus({ preventScroll: true });
  }, []);
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <Link
        className="truncate text-sm"
        data-design-focus=""
        onClick={onClose}
        ref={profile}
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
  const [loading, setLoading] = useState(false);
  const [opened, setOpened] = useState<{ Actions: AccountActionsComponent; keyboard: boolean }>();
  const noteFocus = useFocusPlace(
    () => area.current,
    () => trigger.current
  );

  function leaveOpening() {
    opening.current = false;
    setLoading(false);
  }

  async function openAccount(event: MouseEvent<HTMLButtonElement>) {
    const opener = event.currentTarget;
    const keyboard = event.detail === 0;
    opener.focus({ preventScroll: true });
    opening.current = true;
    setLoading(true);
    const Actions = await importAccountActions().then(
      (module) => module.default,
      () => AccountFallback
    );
    if (
      opening.current &&
      trigger.current === opener &&
      opener.ownerDocument.activeElement === opener
    ) {
      setOpened({ Actions, keyboard });
    }
    setLoading(false);
  }

  return (
    <div ref={area}>
      <div className="flex flex-wrap items-center justify-between gap-y-2 [&>button]:border-0 [&>button]:px-2">
        <span className="sr-only" id={identity}>
          Signed in as {login}
        </span>
        {opened ? (
          <opened.Actions
            container={compact ? area : undefined}
            identity={identity}
            keyboard={opened.keyboard}
            login={login}
            onClose={onClose}
            onSignOut={onSignOut}
            pending={pending}
            refusal={refusal}
            trigger={trigger}
          />
        ) : (
          <Button
            aria-describedby={identity}
            aria-expanded={false}
            aria-haspopup="menu"
            icon="chevron-down"
            onBlur={leaveOpening}
            onClick={openAccount}
            onKeyDown={(event) => {
              if (event.key === "Escape" && !event.nativeEvent.isComposing) leaveOpening();
              if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                event.preventDefault();
                event.currentTarget.click();
              }
            }}
            pending={loading}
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
