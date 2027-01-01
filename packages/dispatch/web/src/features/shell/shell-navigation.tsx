import { IconButton, type IconButtonProps } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

export type OpenNavigation = (press: { readonly currentTarget: HTMLButtonElement }) => void;

export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: OpenNavigation;
  readonly hold: (button: HTMLButtonElement) => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

export function ShellNavigationButton({ variant }: Pick<IconButtonProps, "variant">): ReactNode {
  const navigation = useContext(ShellNavigationContext);
  if (navigation === undefined) return null;
  const { hold, onOpen, open } = navigation;
  return (
    <IconButton
      aria-expanded={open}
      aria-haspopup="dialog"
      icon="menu"
      label="Open navigation"
      onClick={onOpen}
      ref={hold}
      variant={variant}
    />
  );
}
