import { IconButton, type IconButtonProps } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

export type OpenNavigation = (press: { readonly currentTarget: HTMLButtonElement }) => void;

export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: OpenNavigation;
  readonly hold: (button: HTMLButtonElement) => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

export interface ShellSearchOpening {
  readonly open: boolean;
  readonly onOpen: () => void;
}

export function ShellNavigationButton({ variant }: Pick<IconButtonProps, "variant">): ReactNode {
  const navigation = useContext(ShellNavigationContext);
  if (navigation === undefined) return null;
  return (
    <IconButton
      aria-expanded={navigation.open}
      aria-haspopup="dialog"
      icon="menu"
      label="Open navigation"
      onClick={navigation.onOpen}
      ref={navigation.hold}
      variant={variant}
    />
  );
}
