import { Icon, Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/ui";
import { type RefObject, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { heldPress } from "../../components/held-press";
import { buildPersonPath } from "../refs/page-routes";

export default function AccountActions({
  container,
  identity,
  keyboard,
  login,
  onClose,
  onSignOut,
  pending,
  refusal,
  trigger,
}: {
  container: RefObject<HTMLElement | null> | undefined;
  identity: string;
  keyboard: boolean;
  login: string;
  onClose: () => void;
  onSignOut: () => void;
  pending: boolean;
  refusal: string | undefined;
  trigger: RefObject<HTMLButtonElement | null>;
}) {
  const [open, setOpen] = useState(!keyboard);
  const [shownRefusal, setShownRefusal] = useState(refusal);
  if (shownRefusal !== refusal) {
    setShownRefusal(refusal);
    if (refusal !== undefined) setOpen(false);
  }
  const replayed = useRef(!keyboard);
  useEffect(() => {
    if (replayed.current) return;
    replayed.current = true;
    trigger.current?.focus({ preventScroll: true });
    trigger.current?.click();
  }, [trigger]);
  return (
    <Menu modal={false} onOpenChange={setOpen} open={open} restoreFocusTo={() => trigger.current}>
      <MenuTrigger aria-describedby={identity} ref={trigger}>
        <Icon name="chevron-down" />
        Dispatch
      </MenuTrigger>
      <MenuPopup align="start" aria-label="Account" container={container}>
        <MenuItem render={<Link to={buildPersonPath(login)} />} onClick={onClose}>
          {login}
        </MenuItem>
        <MenuItem closeOnClick={false} {...heldPress(pending, onSignOut)}>
          {pending ? "Signing out…" : "Sign out"}
        </MenuItem>
      </MenuPopup>
    </Menu>
  );
}
