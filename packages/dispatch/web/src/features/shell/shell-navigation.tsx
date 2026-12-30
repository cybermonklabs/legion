import { IconButton, type IconButtonProps } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useLayoutEffect, useRef } from "react";

export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: () => void;
  readonly hold: (button: HTMLButtonElement) => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

export function ShellNavigationButton({ variant }: Pick<IconButtonProps, "variant">): ReactNode {
  const navigation = useContext(ShellNavigationContext);
  const button = useRef<HTMLButtonElement>(null);
  const hold = navigation?.hold;
  useLayoutEffect(() => (button.current === null ? undefined : hold?.(button.current)), [hold]);
  if (navigation === undefined) return null;
  return (
    <IconButton
      aria-expanded={navigation.open}
      aria-haspopup="dialog"
      icon="menu"
      label="Open navigation"
      onClick={navigation.onOpen}
      ref={button}
      variant={variant}
    />
  );
}
