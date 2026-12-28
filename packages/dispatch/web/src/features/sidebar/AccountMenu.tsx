import { Button } from "@legion/design/ui/compact";
import { lazy, type RefObject, Suspense, useId, useRef, useState } from "react";
import { useFocusPlace } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";

const AccountActions = lazy(() => import("./AccountActions"));

export function AccountMenu({
  closeButtonRef, compact, login, onClose, onSignOut, pending, refusal,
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
  const [activated, setActivated] = useState(false);
  const noteFocus = useFocusPlace(() => area.current, () => trigger.current);
  const opener = (
    <Button
      aria-describedby={identity}
      aria-expanded={false}
      aria-haspopup="menu"
      onClick={() => setActivated(true)}
      ref={trigger}
      variant="ghost"
    >
      Dispatch
    </Button>
  );
  return (
    <div ref={area}>
      <div className="flex items-center justify-between">
        <span className="sr-only" id={identity}>Signed in as {login}</span>
        {activated ? (
          <Suspense fallback={opener}>
            <AccountActions
              identity={identity}
              login={login}
              onClose={onClose}
              onSignOut={onSignOut}
              pending={pending}
              trigger={trigger}
            />
          </Suspense>
        ) : opener}
        {compact ? (
          <Button aria-label="Close navigation" onClick={onClose} ref={closeButtonRef} variant="ghost">Close</Button>
        ) : null}
      </div>
      {refusal ? (
        <div className="text-sm text-danger" role="alert">
          {refusal}{" "}
          <Button {...heldPress(pending, onSignOut)} onFocus={noteFocus} pending={pending} variant="ghost">Retry</Button>
        </div>
      ) : null}
    </div>
  );
}
