import { Icon, Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/ui";
import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { heldPress } from "../../components/held-press";
import { buildPersonPath } from "../refs/page-routes";
import { useRefusal } from "./useRefusal";

export type OpeningKey = "ArrowUp" | "Enter";

export default function AccountActions({
  identity,
  login,
  onClose,
  onSignOut,
  pending,
  refusal,
  replay,
  trigger,
}: {
  identity: string;
  login: string;
  onClose: () => void;
  onSignOut: () => void;
  pending: boolean;
  refusal: string | undefined;
  replay: OpeningKey | undefined;
  trigger: RefObject<HTMLButtonElement | null>;
}) {
  const [open, setOpen] = useState(replay === undefined);
  useRefusal(refusal, () => setOpen(false));
  const replayed = useRef(replay === undefined);
  useLayoutEffect(() => {
    trigger.current?.focus({ preventScroll: true });
  }, [trigger]);
  useEffect(() => {
    if (replayed.current) return;
    replayed.current = true;
    if (replay === "ArrowUp") {
      trigger.current?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: replay })
      );
    } else trigger.current?.click();
  }, [replay, trigger]);
  return (
    <Menu modal={false} onOpenChange={setOpen} open={open} restoreFocusTo={() => trigger.current}>
      <MenuTrigger aria-describedby={identity} ref={trigger} variant="plain">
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
