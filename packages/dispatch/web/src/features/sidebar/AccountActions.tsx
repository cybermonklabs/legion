import { Icon } from "@legion/design/ui/compact";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/ui/menu";
import type { RefObject } from "react";
import { Link } from "react-router-dom";
import { heldPress } from "../../components/held-press";
import { buildPersonPath } from "../refs/page-routes";

export default function AccountActions({
  identity,
  login,
  onClose,
  onSignOut,
  pending,
  trigger,
}: {
  identity: string;
  login: string;
  onClose: () => void;
  onSignOut: () => void;
  pending: boolean;
  trigger: RefObject<HTMLButtonElement | null>;
}) {
  return (
    <Menu defaultOpen modal={false} restoreFocusTo={() => trigger.current}>
      <MenuTrigger aria-describedby={identity} ref={trigger}>
        <Icon name="chevron-down" />
        Dispatch
      </MenuTrigger>
      <MenuPopup align="start" aria-label="Account">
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
