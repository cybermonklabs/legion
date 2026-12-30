import { IconButton, type IconButtonProps } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useLayoutEffect } from "react";

export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: () => void;
  readonly hold: () => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

export interface ShellSearch {
  readonly open: boolean;
  readonly onOpen: () => void;
}

export const ShellSearchContext = createContext<ShellSearch | undefined>(undefined);

export function ShellSearchButton({ variant }: Pick<IconButtonProps, "variant">): ReactNode {
  const search = useContext(ShellSearchContext);
  if (search === undefined) return null;
  return (
    <IconButton
      aria-expanded={search.open}
      aria-haspopup="dialog"
      icon="search"
      label="Search and actions"
      onClick={search.onOpen}
      variant={variant}
    />
  );
}

export function ShellNavigationButton({ variant }: Pick<IconButtonProps, "variant">): ReactNode {
  const navigation = useContext(ShellNavigationContext);
  const hold = navigation?.hold;
  useLayoutEffect(() => hold?.(), [hold]);
  if (navigation === undefined) return null;
  return (
    <IconButton
      aria-expanded={navigation.open}
      aria-haspopup="dialog"
      icon="menu"
      label="Open navigation"
      onClick={navigation.onOpen}
      variant={variant}
    />
  );
}
