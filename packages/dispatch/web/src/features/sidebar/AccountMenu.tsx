import { Button, Icon, Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/ui";
import { Link } from "react-router-dom";

import { buildPersonPath } from "../refs/page-routes";

export function AccountMenu({ login, onNavigate, onSignOut, signOutError, signOutPending }: {
  readonly login: string;
  readonly onNavigate: () => void;
  readonly onSignOut: () => void;
  readonly signOutError: string | undefined;
  readonly signOutPending: boolean;
}) {
  return (
    <div className="min-w-0 rounded-md bg-surface text-text">
      <Menu modal={false}>
        <MenuTrigger aria-label="Dispatch">
          <span>Dispatch</span>
          <Icon name="chevron-down" />
        </MenuTrigger>
        <MenuPopup align="start">
          <MenuItem render={<Link onClick={onNavigate} to={buildPersonPath(login)} />}>
            {login}
          </MenuItem>
          <MenuItem disabled={signOutPending} onClick={onSignOut}>Sign out</MenuItem>
        </MenuPopup>
      </Menu>
      <p className="px-2 text-xs text-text-muted">Signed in as <span>{login}</span></p>
      {signOutError === undefined ? null : (
        <p className="flex flex-wrap items-center gap-2 px-2 text-sm text-danger" role="alert">
          {signOutError} <Button onClick={onSignOut} pending={signOutPending} variant="ghost">Retry</Button>
        </p>
      )}
    </div>
  );
}
